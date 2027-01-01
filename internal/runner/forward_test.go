// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package runner

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"regexp"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"allmyram.org/internal/warden"
	"allmyram.org/job"
)

const servedPort = 8000

// servingRun records a run in state that the rig's client submitted and that
// serves servedPort. This process owns it while it is active.
func (s *sshRig) servingRun(state State) string {
	s.t.Helper()
	rec := Record{
		RunID: job.NewRunID(), State: state, Job: testJob(), Created: time.Now().UTC(),
		ClientKeyID: ssh.FingerprintSHA256(s.clientKey),
		Serve:       &Serve{Ports: []int{servedPort}, Idle: 30 * time.Minute},
		PodIP:       "10.78.0.10",
	}
	s.put(rec)
	if active(state) {
		s.r.newCtl(rec.RunID, false, 0)
	}
	return rec.RunID
}

func (s *sshRig) put(rec Record) {
	s.t.Helper()
	if err := s.r.store.Put(rec); err != nil {
		s.t.Fatal(err)
	}
}

// pipePods makes each Dial answer with one end of a net.Pipe, and returns
// the pods' ends in the order dialled.
func (s *sshRig) pipePods() <-chan net.Conn {
	pods := make(chan net.Conn, maxForwardsPerRun+1)
	s.backend.setDial(func(context.Context, string, netip.AddrPort) (PodConn, error) {
		runnerEnd, podEnd := net.Pipe()
		s.t.Cleanup(func() { podEnd.Close() })
		pods <- podEnd
		return pipePod{runnerEnd}, nil
	})
	return pods
}

// pipePod is the runner's end of a net.Pipe, which can only close whole.
type pipePod struct{ net.Conn }

func (p pipePod) CloseWrite() error { return p.Close() }

// tcpPods is pipePods with real sockets, which can close one side or break.
func (s *sshRig) tcpPods() <-chan net.Conn {
	s.t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		s.t.Fatal(err)
	}
	s.t.Cleanup(func() { ln.Close() })
	pods := make(chan net.Conn, 1)
	s.backend.setDial(func(ctx context.Context, _ string, _ netip.AddrPort) (PodConn, error) {
		conn, err := LinuxBackend{}.Dial(ctx, "", netip.MustParseAddrPort(ln.Addr().String()))
		if err != nil {
			return nil, err
		}
		pod, err := ln.Accept()
		if err != nil {
			return nil, err
		}
		s.t.Cleanup(func() { pod.Close() })
		pods <- pod
		return conn, nil
	})
	return pods
}

// next returns the pod's end of the next connection dialled.
func next(t *testing.T, pods <-chan net.Conn) net.Conn {
	t.Helper()
	select {
	case pod := <-pods:
		return pod
	case <-time.After(5 * time.Second):
		t.Fatal("no pod was dialled within 5s")
		return nil
	}
}

// forwardStream is a client's end of a forward under way.
type forwardStream struct {
	t      *testing.T
	sess   *ssh.Session
	stdin  io.WriteCloser
	stdout *bufio.Reader
	stderr *logBuffer
}

func (s *sshRig) startForward(client *ssh.Client, id string) *forwardStream {
	s.t.Helper()
	sess, err := client.NewSession()
	if err != nil {
		s.t.Fatal(err)
	}
	s.t.Cleanup(func() { sess.Close() })
	stdin, err := sess.StdinPipe()
	if err != nil {
		s.t.Fatal(err)
	}
	stdout, err := sess.StdoutPipe()
	if err != nil {
		s.t.Fatal(err)
	}
	f := &forwardStream{t: s.t, sess: sess, stdin: stdin, stdout: bufio.NewReader(stdout), stderr: &logBuffer{}}
	sess.Stderr = f.stderr
	if err := sess.Start(forwardCommand(id, servedPort)); err != nil {
		s.t.Fatal(err)
	}
	return f
}

func forwardCommand(id string, port int) string { return fmt.Sprintf("forward %s %d", id, port) }

// within fails the test if f has not returned in a few seconds.
func within(t *testing.T, what string, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		f()
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatalf("%s did not happen within 5s", what)
	}
}

// ready reads the line that says the pod accepted the connection.
func (f *forwardStream) ready() {
	f.t.Helper()
	within(f.t, "the ok line", func() {
		if line, err := f.stdout.ReadString('\n'); line != "ok\n" || err != nil {
			f.t.Errorf("first line %q, %v (stderr %q), want ok", line, err, f.stderr.String())
		}
	})
}

// exit waits for the command to end and returns its status.
func (f *forwardStream) exit() (status int) {
	f.t.Helper()
	within(f.t, "the forward's end", func() {
		err := f.sess.Wait()
		var ee *ssh.ExitError
		switch {
		case err == nil:
		case errors.As(err, &ee):
			status = ee.ExitStatus()
		default:
			f.t.Errorf("wait: %v", err)
		}
	})
	return status
}

// send writes msg to w and checks that it is what r reads next.
func send(t *testing.T, w io.Writer, r io.Reader, msg string) {
	t.Helper()
	within(t, fmt.Sprintf("the arrival of %q", msg), func() {
		if _, err := io.WriteString(w, msg); err != nil {
			t.Errorf("write %q: %v", msg, err)
			return
		}
		got := make([]byte, len(msg))
		if _, err := io.ReadFull(r, got); err != nil || string(got) != msg {
			t.Errorf("read %q, %v; want %q", got, err, msg)
		}
	})
}

// waitClosed waits until the other end of c is closed.
func waitClosed(t *testing.T, c net.Conn) {
	t.Helper()
	within(t, "the close of the pod's connection", func() { _, _ = io.Copy(io.Discard, c) })
}

func TestForwardRelays(t *testing.T) {
	t.Parallel()
	s := newSSHRig(t)
	id := s.servingRun(Running)
	pods := s.pipePods()
	f := s.startForward(s.client, id)
	f.ready()
	pod := next(t, pods)
	send(t, f.stdin, pod, "GET / HTTP/1.1\r\n")
	send(t, pod, f.stdout, "HTTP/1.1 200 OK\r\n")
	send(t, f.stdin, pod, "more")
	pod.Close()
	if status := f.exit(); status != 0 || f.stderr.String() != "" {
		t.Errorf("exit %d, stderr %q; want 0 and nothing", status, f.stderr.String())
	}
}

func TestForwardPassesHalfClose(t *testing.T) {
	t.Parallel()
	s := newSSHRig(t)
	id := s.servingRun(Running)
	// A socket, since a net.Pipe has no write side to close on its own.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	s.backend.setDial(func(ctx context.Context, _ string, _ netip.AddrPort) (PodConn, error) {
		return LinuxBackend{}.Dial(ctx, "", netip.MustParseAddrPort(ln.Addr().String()))
	})
	reply := bytes.Repeat([]byte("0123456789abcdef"), 1<<16)
	asked := make(chan string, 1)
	go func() {
		pod, err := ln.Accept()
		if err != nil {
			asked <- err.Error()
			return
		}
		defer pod.Close()
		req, err := io.ReadAll(pod)
		asked <- fmt.Sprintf("%s %v", req, err)
		_, _ = pod.Write(reply)
	}()

	f := s.startForward(s.client, id)
	f.ready()
	if _, err := io.WriteString(f.stdin, "question"); err != nil {
		t.Fatal(err)
	}
	if err := f.stdin.Close(); err != nil {
		t.Fatal(err)
	}
	within(t, "the whole reply", func() {
		if got := <-asked; got != "question <nil>" {
			t.Errorf("the pod read %q up to the end of the stream, want the question", got)
		}
		if got, err := io.ReadAll(f.stdout); err != nil || !bytes.Equal(got, reply) {
			t.Errorf("reply of %d bytes, %v; want the pod's %d", len(got), err, len(reply))
		}
	})
	if status := f.exit(); status != 0 {
		t.Errorf("exit %d, stderr %q; want 0", status, f.stderr.String())
	}
}

func TestForwardReadyBeforeAnyPodByte(t *testing.T) {
	t.Parallel()
	s := newSSHRig(t)
	id := s.servingRun(Running)
	pods := s.pipePods()
	f := s.startForward(s.client, id)
	f.ready() // the pod has neither read nor written
	send(t, f.stdin, next(t, pods), "hello")
}

// refused runs a forward that must exit 1 saying exactly want, without
// dialling the pod or writing to stdout.
func (s *sshRig) refused(client *ssh.Client, id string, port int, want string) {
	s.t.Helper()
	before := s.backend.dialCount()
	out, stderr, status := s.runOn(client, forwardCommand(id, port), "")
	if status != 1 || out != "" || stderr != want+"\n" {
		s.t.Errorf("exit %d, stdout %q, stderr %q; want 1 and %q", status, out, stderr, want)
	}
	if n := s.backend.dialCount(); n != before {
		s.t.Errorf("a refused forward dialled the pod")
	}
}

func TestForwardRefusesOtherClient(t *testing.T) {
	t.Parallel()
	s := newSSHRig(t)
	id := s.servingRun(Running)
	other, _ := s.dial()
	s.refused(other, id, servedPort, "run "+id+" is not yours")
}

func TestForwardRefusesUndeclaredPort(t *testing.T) {
	t.Parallel()
	s := newSSHRig(t)
	id := s.servingRun(Running)
	s.refused(s.client, id, 9000, "run "+id+" does not serve port 9000")

	rec := s.record(id)
	rec.Serve = nil
	s.put(rec)
	s.refused(s.client, id, servedPort, "run "+id+" does not serve port 8000")
}

func TestForwardRefusesEndedRun(t *testing.T) {
	t.Parallel()
	s := newSSHRig(t)
	id := s.servingRun(Exited)
	s.refused(s.client, id, servedPort, "run "+id+" has ended")
}

func TestForwardRefusesRunWithoutOwner(t *testing.T) {
	t.Parallel()
	s := newSSHRig(t)
	id := s.servingRun(Running)
	rec := s.record(id)
	rec.ClientKeyID = ""
	s.put(rec)
	s.refused(s.client, id, servedPort, "run "+id+" is not yours")
}

func TestForwardRefusalOrder(t *testing.T) {
	t.Parallel()
	s := newSSHRig(t)
	id := s.servingRun(Stopped)
	other, _ := s.dial()
	s.refused(other, id, 9000, "run "+id+" is not yours")
	s.refused(s.client, id, 9000, "run "+id+" does not serve port 9000")
}

func TestForwardArgumentsAreChecked(t *testing.T) {
	t.Parallel()
	s := newSSHRig(t)
	id := s.servingRun(Running)
	for command, want := range map[string]string{
		"forward " + id:           "usage: forward RUN PORT\n",
		"forward " + id + " http": "usage: forward RUN PORT\n",
		"forward " + id + " 1 2":  "usage: forward RUN PORT\n",
		"forward nope 8000":       "\"nope\" is not a run ID\n",
	} {
		if out, stderr, status := s.run(command, ""); status != 1 || out != "" || stderr != want {
			t.Errorf("%s: exit %d, stdout %q, stderr %q; want 1 and %q", command, status, out, stderr, want)
		}
	}
}

func TestForwardNotReady(t *testing.T) {
	t.Parallel()
	s := newSSHRig(t)
	notReady := func(id, want string) {
		t.Helper()
		out, stderr, status := s.run(forwardCommand(id, servedPort), "")
		if status != 75 || out != "" || stderr != want+"\n" {
			t.Errorf("exit %d, stdout %q, stderr %q; want 75 and %q", status, out, stderr, want)
		}
	}
	for _, state := range []State{Starting, WaitingForServices} {
		notReady(s.servingRun(state), "waiting for services")
		if n := s.backend.dialCount(); n != 0 {
			t.Errorf("a run that is %s was dialled %d times", state, n)
		}
	}

	id := s.servingRun(Running)
	// The sandbox can be gone before the run is recorded as ended.
	for _, tc := range []struct {
		err  error
		want string
	}{
		{syscall.ECONNREFUSED, "nothing is listening on port 8000; a server must listen on 0.0.0.0, not 127.0.0.1"},
		{syscall.EHOSTUNREACH, warden.SandboxGoneDetail},
		{&warden.Error{Message: "the VM is down", Detail: warden.SandboxGoneDetail}, warden.SandboxGoneDetail},
	} {
		s.backend.setDial(func(context.Context, string, netip.AddrPort) (PodConn, error) {
			return nil, fmt.Errorf("dial: %w", tc.err)
		})
		notReady(id, tc.want)
	}
}

func TestForwardDialFailures(t *testing.T) {
	t.Parallel()
	s := newSSHRig(t)
	id := s.servingRun(Running)
	fail := func(err error) (stderr string) {
		t.Helper()
		s.backend.setDial(func(context.Context, string, netip.AddrPort) (PodConn, error) { return nil, err })
		out, stderr, status := s.run(forwardCommand(id, servedPort), "")
		if status != 1 || out != "" {
			t.Errorf("Dial failing with %v: exit %d, stdout %q; want 1 and nothing", err, status, out)
		}
		return stderr
	}
	got := fail(errors.New("connect 10.78.0.10: i/o timeout"))
	if want := "could not connect to port 8000 of run " + id + " (details in the runner's log)\n"; got != want {
		t.Errorf("stderr %q, want %q", got, want)
	}
	if !strings.Contains(s.logs.String(), "connect 10.78.0.10: i/o timeout") {
		t.Errorf("the reason is not in the log:\n%s", s.logs.String())
	}

	// A run that ends while its pod is dialled has ended, whatever the
	// dial then met.
	s.backend.setDial(func(context.Context, string, netip.AddrPort) (PodConn, error) {
		rec := s.record(id)
		rec.State = Exited
		s.put(rec)
		return nil, syscall.EHOSTUNREACH
	})
	if _, stderr, status := s.run(forwardCommand(id, servedPort), ""); status != 1 || stderr != "run "+id+" has ended\n" {
		t.Errorf("exit %d, stderr %q; want 1 and that the run has ended", status, stderr)
	}
}

// The runner dials the address recorded for the run and no other: an empty
// host would be this machine.
func TestForwardDialsTheRecordedAddress(t *testing.T) {
	t.Parallel()
	s := newSSHRig(t)
	id := s.servingRun(Running)
	dialled := make(chan string, 1)
	s.backend.setDial(func(_ context.Context, runID string, pod netip.AddrPort) (PodConn, error) {
		dialled <- runID + " " + pod.String()
		return nil, syscall.ECONNREFUSED
	})
	s.run(forwardCommand(id, servedPort), "")
	if got, want := <-dialled, id+" 10.78.0.10:8000"; got != want {
		t.Errorf("dialled %q, want %q", got, want)
	}

	for _, addr := range []string{"", "localhost"} {
		rec := s.record(id)
		rec.PodIP = addr
		s.put(rec)
		s.refused(s.client, id, servedPort, "the runner has no address for run "+id)
	}
}

func TestLinuxBackendDial(t *testing.T) {
	t.Parallel()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	addr := netip.MustParseAddrPort(ln.Addr().String())
	conn, err := LinuxBackend{}.Dial(t.Context(), "", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	pod, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer pod.Close()
	send(t, conn, pod, "question")
	if err := conn.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	if rest, err := io.ReadAll(pod); err != nil || len(rest) != 0 {
		t.Errorf("the pod read %q, %v after the client's end", rest, err)
	}
	send(t, pod, conn, "answer")

	// The connected client's source port stays reserved without listening.
	// A closed listener's port could be claimed by another parallel test.
	source := netip.MustParseAddrPort(pod.RemoteAddr().String())
	if unexpected, err := (LinuxBackend{}).Dial(t.Context(), "", source); !errors.Is(err, syscall.ECONNREFUSED) {
		if unexpected != nil {
			unexpected.Close()
		}
		t.Errorf("a port nothing listens on: %v, want connection refused", err)
	}
}

func TestForwardCountsAsUse(t *testing.T) {
	t.Parallel()
	s := newSSHRig(t)
	start := time.Date(2026, 12, 29, 12, 0, 0, 123456789, time.UTC)
	var offset atomic.Int64
	s.r.now = func() time.Time { return start.Add(time.Duration(offset.Load())) }

	id := s.servingRun(WaitingForServices)
	if got := s.r.lastUsed(id); !got.IsZero() {
		t.Errorf("last used %v before any forward, want never", got)
	}
	other, _ := s.dial()
	s.refused(other, id, servedPort, "run "+id+" is not yours")
	if got := s.r.lastUsed(id); !got.IsZero() {
		t.Errorf("another client's request counted as use at %v", got)
	}
	if _, _, status := s.run(forwardCommand(id, servedPort), ""); status != 75 {
		t.Fatalf("exit %d, want 75", status)
	}
	if got := s.r.lastUsed(id); !got.Equal(start) {
		t.Errorf("last used %v after a request that was not ready, want %v", got, start)
	}

	rec := s.record(id)
	rec.State = Running
	s.put(rec)
	pods := s.pipePods()
	f := s.startForward(s.client, id)
	f.ready()
	pod := next(t, pods)
	waitUsed := func(after time.Duration, why string) {
		t.Helper()
		within(t, why, func() {
			for !s.r.lastUsed(id).Equal(start.Add(after)) {
				time.Sleep(time.Millisecond)
			}
		})
	}
	offset.Store(int64(time.Minute))
	send(t, f.stdin, pod, "from the client")
	waitUsed(time.Minute, "a use when the client's bytes moved")
	offset.Store(int64(2 * time.Minute))
	send(t, pod, f.stdout, "from the pod")
	waitUsed(2*time.Minute, "a use when the pod's bytes moved")

	// Within a second of the last stamp, bytes make no other. The first
	// message's stamp would be made before the second is carried.
	offset.Store(int64(2*time.Minute + time.Second/2))
	send(t, f.stdin, pod, "one")
	send(t, f.stdin, pod, "two")
	if got := s.r.lastUsed(id); !got.Equal(start.Add(2 * time.Minute)) {
		t.Errorf("last used %v half a second after the last stamp, want it unchanged", got)
	}
}

func TestForwardBound(t *testing.T) {
	t.Parallel()
	s := newSSHRig(t)
	id := s.servingRun(Running)
	pods := s.pipePods()
	var streams []*forwardStream
	for range maxForwardsPerRun {
		f := s.startForward(s.client, id)
		f.ready()
		streams = append(streams, f)
	}
	s.refused(s.client, id, servedPort, "too many forwards to run "+id)

	// One that ends makes room for another.
	next(t, pods).Close()
	within(t, "the end of a forward whose pod closed", func() {
		for s.r.ctl(id).forwards.Load() == maxForwardsPerRun {
			time.Sleep(time.Millisecond)
		}
	})
	s.startForward(s.client, id).ready()
	for _, f := range streams {
		f.sess.Close()
	}
}

func TestForwardEndsWhenRunEnds(t *testing.T) {
	t.Parallel()
	s := newSSHRig(t)
	id := s.servingRun(Running)
	pods := s.pipePods()
	idle := s.startForward(s.client, id)
	idle.ready()
	idlePod := next(t, pods)

	// Nor does a client that reads nothing hold the pod's connection.
	stalled := s.startForward(s.client, id)
	stalledPod := next(t, pods)
	var sent atomic.Int64
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		chunk := make([]byte, 32<<10)
		for {
			n, err := stalledPod.Write(chunk)
			sent.Add(int64(n))
			if err != nil {
				return
			}
		}
	}()
	within(t, "filling the stalled client's 2 MiB window", func() {
		for sent.Load() < 2<<20 {
			time.Sleep(time.Millisecond)
		}
	})

	rec := s.record(id)
	rec.State = Stopped
	s.put(rec)
	s.r.releaseCtl(s.r.ctl(id), id)
	waitClosed(t, idlePod)
	within(t, "the end of the stalled stream", func() { <-stopped })
	if status := idle.exit(); status != 1 {
		t.Errorf("exit %d, stderr %q; want 1", status, idle.stderr.String())
	}
	// The reason reaches a stalled client once it reads again.
	within(t, "reading what the stalled client was sent", func() { _, _ = io.Copy(io.Discard, stalled.stdout) })
	if status := stalled.exit(); status != 1 {
		t.Errorf("the stalled client's exit %d; want 1", status)
	}
}

// A stream cut short is told from one the pod ended: only the latter exits 0.
func TestForwardTellsAStreamCutShort(t *testing.T) {
	t.Parallel()
	end := func(s *sshRig, id string) {
		rec := s.record(id)
		rec.State, rec.Reason = Stopped, "Idle"
		s.put(rec)
	}
	for name, tc := range map[string]struct {
		cut    func(t *testing.T, s *sshRig, id string, pod *net.TCPConn)
		status int
		stderr string // RUN stands for the run's ID
		logged string
	}{
		"the pod ends the stream": {
			cut: func(t *testing.T, _ *sshRig, _ string, pod *net.TCPConn) { pod.Close() },
		},
		"the pod's connection breaks": {
			cut:    func(t *testing.T, _ *sshRig, _ string, pod *net.TCPConn) { breakOff(t, pod) },
			status: 1, stderr: "the connection to port 8000 of run RUN broke\n", logged: "connection reset by peer",
		},
		"the run ends": {
			cut: func(_ *testing.T, s *sshRig, id string, _ *net.TCPConn) {
				end(s, id)
				s.r.releaseCtl(s.r.ctl(id), id)
			},
			status: 1, stderr: "run RUN has ended\n", logged: "run RUN has ended",
		},
		// Stopping a run ends its server, before the runner lets go of the
		// run.
		"the run ends and its server closes the stream": {
			cut: func(_ *testing.T, s *sshRig, id string, pod *net.TCPConn) {
				end(s, id)
				pod.Close()
			},
			status: 1, stderr: "run RUN has ended\n", logged: "run RUN has ended",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newSSHRig(t)
			id := s.servingRun(Running)
			pods := s.tcpPods()
			f := s.startForward(s.client, id)
			f.ready()
			pod := next(t, pods)
			send(t, pod, f.stdout, "half a reply")
			tc.cut(t, s, id, pod.(*net.TCPConn))
			status := f.exit()
			if want := strings.ReplaceAll(tc.stderr, "RUN", id); status != tc.status || f.stderr.String() != want {
				t.Errorf("exit %d, stderr %q; want %d and %q", status, f.stderr.String(), tc.status, want)
			}
			if want := strings.ReplaceAll(tc.logged, "RUN", id); !strings.Contains(s.logs.String(), want) {
				t.Errorf("the log lacks %q:\n%s", want, s.logs.String())
			}
		})
	}
}

// handlerSession is a session as a command's handler sees it.
type handlerSession struct {
	args      []string
	stdin     io.Reader
	stdout    io.Writer
	clientKey ssh.PublicKey
}

func (s *handlerSession) Args() []string           { return s.args }
func (s *handlerSession) Stdin() io.Reader         { return s.stdin }
func (s *handlerSession) Stdout() io.Writer        { return s.stdout }
func (s *handlerSession) Stderr() io.Writer        { return io.Discard }
func (s *handlerSession) KeyID() string            { return "test" }
func (s *handlerSession) ClientKey() ssh.PublicKey { return s.clientKey }
func (s *handlerSession) Close() error             { return nil }

// The server cancels a session's context when the client's certificate
// expires, its key is revoked or the runner shuts down. The exit status may
// still reach the client, so it must not be 0. Over SSH it races the close of
// the connection, so this calls the handler itself.
func TestForwardCutOffByTheServerFails(t *testing.T) {
	t.Parallel()
	s := newSSHRig(t)
	id := s.servingRun(Running)
	pods := s.pipePods()
	stdin, stdinEnd := io.Pipe()
	defer stdinEnd.Close()
	stdout, stdoutEnd := io.Pipe()
	defer stdout.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	returned := make(chan error, 1)
	go func() {
		returned <- s.r.cmdForward(ctx, &handlerSession{
			args: []string{id, fmt.Sprint(servedPort)}, stdin: stdin, stdout: stdoutEnd, clientKey: s.clientKey,
		})
	}()
	within(t, "the ok line", func() {
		if line, err := bufio.NewReader(stdout).ReadString('\n'); line != "ok\n" || err != nil {
			t.Errorf("first line %q, %v, want ok", line, err)
		}
	})
	pod := next(t, pods)
	send(t, stdinEnd, pod, "a request")
	cancel()
	within(t, "the handler's return", func() {
		want := "the forward to port 8000 of run " + id + " was cut off"
		if err := <-returned; err == nil || err.Error() != want {
			t.Errorf("the handler returned %v, want %q", err, want)
		}
	})
}

// breakOff resets conn, as the kernel does for a peer that has gone.
func breakOff(t *testing.T, conn *net.TCPConn) {
	t.Helper()
	if err := conn.SetLinger(0); err != nil {
		t.Error(err)
	}
	conn.Close()
}

func TestForwardEndsWhenClientGoes(t *testing.T) {
	t.Parallel()
	s := newSSHRig(t)
	client, key := s.dial()
	s.clientKey = key
	id := s.servingRun(Running)
	pods := s.pipePods()
	s.startForward(client, id).ready()
	client.Close()
	waitClosed(t, next(t, pods))
	within(t, "the forward's place being given up", func() {
		for s.r.ctl(id).forwards.Load() != 0 {
			time.Sleep(time.Millisecond)
		}
	})
}

// A client that closes its forward, as the laptop does once it has seen that the
// port answers, is no news.
func TestForwardClosedByClientLogsNoFailure(t *testing.T) {
	t.Parallel()
	s := newSSHRig(t)
	id := s.servingRun(Running)
	pods := s.tcpPods()
	f := s.startForward(s.client, id)
	f.ready()
	f.sess.Close()
	waitClosed(t, next(t, pods))
	within(t, "the forward's end", func() {
		for s.r.ctl(id).forwards.Load() != 0 {
			time.Sleep(time.Millisecond)
		}
	})
	if logs := s.logs.String(); !strings.Contains(logs, "forward ended") || strings.Contains(logs, "cut") {
		t.Errorf("want the forward's end logged and no failure:\n%s", logs)
	}
}

// The address dialled may by then be another run's.
func TestForwardToRunThatEndsDuringTheDial(t *testing.T) {
	t.Parallel()
	s := newSSHRig(t)
	id := s.servingRun(Running)
	pods := make(chan net.Conn, 1)
	s.backend.setDial(func(context.Context, string, netip.AddrPort) (PodConn, error) {
		rec := s.record(id)
		rec.State = Exited
		s.put(rec)
		runnerEnd, podEnd := net.Pipe()
		pods <- podEnd
		return pipePod{runnerEnd}, nil
	})
	out, stderr, status := s.run(forwardCommand(id, servedPort), "")
	if want := "run " + id + " has ended\n"; status != 1 || out != "" || stderr != want {
		t.Errorf("exit %d, stdout %q, stderr %q; want 1 and %q", status, out, stderr, want)
	}
	waitClosed(t, next(t, pods))
}

// tailcatAddr matches a tailcat address: "tc" and a long base64url text.
var tailcatAddr = regexp.MustCompile(`\btc[A-Za-z0-9_-]{16,}`)

func TestForwardLogsNoAddress(t *testing.T) {
	t.Parallel()
	s := newSSHRig(t)
	id := s.servingRun(Running)
	pods := s.pipePods()
	f := s.startForward(s.client, id)
	f.ready()
	next(t, pods).Close()
	f.exit()
	s.backend.setDial(nil)
	s.run(forwardCommand(id, servedPort), "") // fails to dial
	other, _ := s.dial()
	s.refused(other, id, servedPort, "run "+id+" is not yours")

	logs := s.logs.String()
	lines := strings.Split(strings.TrimSpace(logs), "\n")
	if len(lines) != 4 {
		t.Errorf("%d log lines, want the start and end of one forward and a line for each that failed:\n%s", len(lines), logs)
	}
	for _, line := range lines {
		for _, want := range []string{"run_id=" + id, "port=8000", "client=SHA256:"} {
			if !strings.Contains(line, want) {
				t.Errorf("log line %q lacks %q", line, want)
			}
		}
	}
	if m := tailcatAddr.FindString(logs); m != "" {
		t.Errorf("the log holds what looks like a tailcat address, %q", m)
	}
}

// A run has ended only if its record says so: one that can't be read, or that
// says the run is going, leaves what became of the run unknown.
func TestForwardClaimsNoEndItCannotRead(t *testing.T) {
	t.Parallel()

	t.Run("record unreadable after the dial", func(t *testing.T) {
		t.Parallel()
		s := newSSHRig(t)
		id := s.servingRun(Running)
		s.backend.setDial(func(context.Context, string, netip.AddrPort) (PodConn, error) {
			if err := os.WriteFile(s.r.store.path(id), []byte("{"), 0o644); err != nil {
				t.Error(err)
			}
			return nil, syscall.ECONNREFUSED
		})
		out, stderr, status := s.run(forwardCommand(id, servedPort), "")
		if want := "could not read run " + id + "\n"; status != 75 || out != "" || stderr != want {
			t.Errorf("exit %d, stdout %q, stderr %q; want 75 and %q", status, out, stderr, want)
		}
		if logs := s.logs.String(); !strings.Contains(logs, errRecordDamaged.Error()) || !strings.Contains(logs, syscall.ECONNREFUSED.Error()) {
			t.Errorf("the log lacks why the record can't be read or the dial's failure:\n%s", logs)
		}
	})

	t.Run("record unreadable at the start", func(t *testing.T) {
		t.Parallel()
		s := newSSHRig(t)
		id := s.servingRun(Running)
		if err := os.WriteFile(s.r.store.path(id), []byte("{"), 0o644); err != nil {
			t.Fatal(err)
		}
		s.refused(s.client, id, servedPort, "could not read run "+id)
	})

	t.Run("let go before the dial", func(t *testing.T) {
		t.Parallel()
		s := newSSHRig(t)
		id := s.servingRun(Running)
		s.r.releaseCtl(s.r.ctl(id), id)
		s.refused(s.client, id, servedPort, "this runner is not looking after run "+id+", and has no record of its end")
	})

	t.Run("let go during the dial", func(t *testing.T) {
		t.Parallel()
		s := newSSHRig(t)
		id := s.servingRun(Running)
		s.backend.setDial(func(context.Context, string, netip.AddrPort) (PodConn, error) {
			s.r.releaseCtl(s.r.ctl(id), id)
			return nil, syscall.EHOSTUNREACH
		})
		_, stderr, status := s.run(forwardCommand(id, servedPort), "")
		if want := "this runner is not looking after run " + id + ", and has no record of its end\n"; status != 1 || stderr != want {
			t.Errorf("exit %d, stderr %q; want 1 and %q", status, stderr, want)
		}
	})
}
