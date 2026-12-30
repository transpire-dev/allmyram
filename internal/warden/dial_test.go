// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

//go:build linux

package warden

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"allmyram.org/internal/cri"
	"allmyram.org/job"
)

// podServer listens on loopback in place of a server in a pod, runs serve
// on each connection, and returns its port.
func podServer(t *testing.T, serve func(*net.TCPConn)) int {
	t.Helper()
	ln, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	t.Cleanup(func() {
		ln.Close()
		wg.Wait()
	})
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			conn, err := ln.AcceptTCP()
			if err != nil {
				return
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer conn.Close()
				serve(conn)
			}()
		}
	}()
	return ln.Addr().(*net.TCPAddr).Port
}

// heldPod is a podServer that hands its connection to the test and keeps it
// open, silent, until the test ends.
func heldPod(t *testing.T) (port int, accepted <-chan *net.TCPConn) {
	t.Helper()
	conns, release := make(chan *net.TCPConn, 1), make(chan struct{})
	port = podServer(t, func(c *net.TCPConn) {
		conns <- c
		<-release
	})
	t.Cleanup(func() { close(release) })
	return port, conns
}

// addressLog records the addresses a server asked to connect to.
type addressLog struct {
	mu    sync.Mutex
	addrs []string
}

func (l *addressLog) add(addr string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.addrs = append(l.addrs, addr)
}

func (l *addressLog) all() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.addrs)
}

// connectError is what connecting returns when it fails with errno.
func connectError(errno syscall.Errno) error {
	return &net.OpError{Op: "dial", Net: "tcp4", Err: os.NewSyscallError("connect", errno)}
}

// toLoopback makes a server confined, and sends its connections to the same
// port on loopback, where podServer listens, recording what it asked for.
func toLoopback(s *server, asked *addressLog) {
	s.probeConfinement = func(context.Context) error { return connectError(syscall.EPERM) }
	s.connectPod = func(ctx context.Context, addr string) (*net.TCPConn, error) {
		asked.add(addr)
		_, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		return connectTCP(ctx, net.JoinHostPort("127.0.0.1", port))
	}
}

// criWithRun is a fake containerd with a pod for one run.
func criWithRun() (*fakeCRI, string) {
	run := job.NewRunID()
	fake := newFakeCRI(false)
	fake.podID = "pod-1"
	fake.sandboxes = []cri.Pod{{ID: "pod-1", Labels: map[string]string{LabelRunID: run}, Ready: true}}
	return fake, run
}

// dialServer serves a run with a pod, its connections sent to loopback.
func dialServer(t *testing.T, tweak func(*server)) (client Client, run string, asked *addressLog) {
	t.Helper()
	cfg, _ := testConfig(t)
	fake, run := criWithRun()
	asked = &addressLog{}
	client = startFakeServer(t, cfg, fake, func(s *server) {
		toLoopback(s, asked)
		if tweak != nil {
			tweak(s)
		}
	})
	return client, run, asked
}

// dialHandler runs handle on one connection and sends it a Dial, which must
// succeed. It returns the runner's end of the connection and a channel that
// closes when handle returns.
func dialHandler(t *testing.T, ctx context.Context, port int, drain time.Duration) (*net.UnixConn, <-chan struct{}) {
	t.Helper()
	cfg, _ := testConfig(t)
	fake, run := criWithRun()
	s := newServer(cfg, fake, newDirSlices(cfg))
	toLoopback(s, &addressLog{})
	s.dialDrain = drain
	ours, theirs := socketPair(t)
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		s.handle(ctx, theirs)
	}()
	if err := json.NewEncoder(ours).Encode(request{Dial: &DialRequest{RunID: run, Port: port}}); err != nil {
		t.Fatal(err)
	}
	wantDialled(t, ours)
	return ours, returned
}

// wantDialled reads a Dial's answer off conn and checks it is a success.
func wantDialled(t *testing.T, conn net.Conn) {
	t.Helper()
	line, err := readLine(conn)
	if err != nil {
		t.Fatalf("read the answer: %v", err)
	}
	var resp DialResponse
	if err := json.Unmarshal(line, &resp); err != nil || resp != (DialResponse{}) {
		t.Fatalf("answer = %s (%v), want a success", line, err)
	}
}

// wantRefusal checks err is an *Error with exactly detail.
func wantRefusal(t *testing.T, err error, detail string) {
	t.Helper()
	var werr *Error
	if !errors.As(err, &werr) || werr.Detail != detail {
		t.Errorf("err = %#v, want an *Error with detail %q", err, detail)
	}
}

// wantNoConnection checks the server connected nowhere.
func wantNoConnection(t *testing.T, asked *addressLog) {
	t.Helper()
	if got := asked.all(); len(got) != 0 {
		t.Errorf("the warden connected to %v", got)
	}
}

// wantClosed checks that conn has been closed from the other end.
func wantClosed(t *testing.T, conn net.Conn, what string) {
	t.Helper()
	setTestDeadline(t, conn)
	if _, err := conn.Read(make([]byte, 1)); err == nil || errors.Is(err, os.ErrDeadlineExceeded) {
		t.Errorf("%s is still open: read err = %v", what, err)
	}
}

func setTestDeadline(t *testing.T, conn net.Conn) {
	t.Helper()
	if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
}

func TestDialRelaysBothWays(t *testing.T) {
	t.Run("client closes first", func(t *testing.T) {
		// The pod answers only once it has read to the end, so the answer
		// also shows that the client's half-close is carried over and
		// leaves the other direction open.
		port := podServer(t, func(c *net.TCPConn) {
			b, _ := io.ReadAll(c)
			fmt.Fprintf(c, "got %s", b)
		})
		client, run, _ := dialServer(t, nil)
		conn, err := client.Dial(boundedCtx(t), run, port)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		setTestDeadline(t, conn)
		if _, err := io.WriteString(conn, "hello"); err != nil {
			t.Fatal(err)
		}
		if err := conn.(*net.UnixConn).CloseWrite(); err != nil {
			t.Fatal(err)
		}
		if got, err := io.ReadAll(conn); err != nil || string(got) != "got hello" {
			t.Errorf("read %q, %v; want the pod's answer, then its close", got, err)
		}
	})
	t.Run("pod closes first", func(t *testing.T) {
		port := podServer(t, func(c *net.TCPConn) { _, _ = io.WriteString(c, "bye") })
		client, run, _ := dialServer(t, nil)
		conn, err := client.Dial(boundedCtx(t), run, port)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		setTestDeadline(t, conn)
		if got, err := io.ReadAll(conn); err != nil || string(got) != "bye" {
			t.Errorf("read %q, %v; want the pod's bytes, then its close", got, err)
		}
	})
}

// The context given to Dial bounds the dialling, not the stream it returns.
func TestDialStreamOutlivesItsContext(t *testing.T) {
	port := podServer(t, func(c *net.TCPConn) { _, _ = io.Copy(c, c) })
	client, run, _ := dialServer(t, nil)
	ctx, cancel := context.WithCancel(context.Background())
	conn, err := client.Dial(ctx, run, port)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	cancel()
	setTestDeadline(t, conn)
	if _, err := io.WriteString(conn, "x"); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(conn, make([]byte, 1)); err != nil {
		t.Errorf("the stream ended with Dial's context: %v", err)
	}
}

func TestDialRefusesBadRunID(t *testing.T) {
	client, _, asked := dialServer(t, nil)
	_, err := client.Dial(boundedCtx(t), "r-../../etc", 8000)
	if err == nil || !strings.Contains(err.Error(), "not of the form") {
		t.Errorf("err = %v, want the run id refused", err)
	}
	wantNoConnection(t, asked)
}

func TestDialRefusesPortOutOfRange(t *testing.T) {
	client, run, asked := dialServer(t, nil)
	for _, port := range []int{0, 65536} {
		_, err := client.Dial(boundedCtx(t), run, port)
		if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("port %d is not", port)) {
			t.Errorf("port %d: err = %v, want the port refused", port, err)
		}
	}
	wantNoConnection(t, asked)
}

func TestDialRunWithoutPod(t *testing.T) {
	client, _, asked := dialServer(t, nil)
	_, err := client.Dial(boundedCtx(t), job.NewRunID(), 8000)
	wantRefusal(t, err, SandboxGoneDetail)
	wantNoConnection(t, asked)
}

// noAddressCRI is a containerd whose pods have no address, as CRI reports a
// sandbox that is no longer ready.
type noAddressCRI struct{ *fakeCRI }

func (noAddressCRI) PodIP(context.Context, string) (string, error) { return "", nil }

// Go takes an empty host for this machine, so a pod with no address must
// not reach the connect.
func TestDialPodWithoutAddress(t *testing.T) {
	client, run, asked := dialServer(t, func(s *server) { s.cri = noAddressCRI{s.cri.(*fakeCRI)} })
	_, err := client.Dial(boundedCtx(t), run, 8000)
	if err == nil || !strings.Contains(err.Error(), "no address") {
		t.Errorf("err = %v, want the pod's missing address reported", err)
	}
	wantNoConnection(t, asked)
}

func TestDialNothingListening(t *testing.T) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	client, run, _ := dialServer(t, nil)
	_, err = client.Dial(boundedCtx(t), run, port)
	wantRefusal(t, err, fmt.Sprintf("nothing is listening on port %d; a server must listen on 0.0.0.0, not 127.0.0.1", port))
}

func TestDialUsesCRIAddressOnly(t *testing.T) {
	port := podServer(t, func(*net.TCPConn) {})
	client, run, asked := dialServer(t, nil)
	conn, err := client.Dial(boundedCtx(t), run, port)
	if err != nil {
		t.Fatal(err)
	}
	conn.Close()
	// 10.78.0.9 is the fake containerd's PodIP.
	want := []string{fmt.Sprintf("10.78.0.9:%d", port)}
	if got := asked.all(); !slices.Equal(got, want) {
		t.Errorf("connected to %v, want %v", got, want)
	}
}

func TestDialPayloadExact(t *testing.T) {
	const payload = "GET / HTTP/1.0\r\n\r\n"
	for _, tc := range []struct {
		name     string
		together bool
	}{{"in one write", true}, {"separately", false}} {
		t.Run(tc.name, func(t *testing.T) {
			received := make(chan string, 1)
			port := podServer(t, func(c *net.TCPConn) {
				b, _ := io.ReadAll(c)
				received <- string(b)
			})
			client, run, _ := dialServer(t, nil)
			conn, err := net.Dial("unix", client.Socket)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			setTestDeadline(t, conn)
			line, err := json.Marshal(request{Dial: &DialRequest{RunID: run, Port: port}})
			if err != nil {
				t.Fatal(err)
			}
			first, rest := string(line)+"\n", payload
			if tc.together {
				first, rest = first+payload, ""
			}
			if _, err := io.WriteString(conn, first); err != nil {
				t.Fatal(err)
			}
			wantDialled(t, conn)
			if _, err := io.WriteString(conn, rest); err != nil {
				t.Fatal(err)
			}
			if err := conn.(*net.UnixConn).CloseWrite(); err != nil {
				t.Fatal(err)
			}
			if got := waitSignal(t, received, "the pod to read to the end"); got != payload {
				t.Errorf("the pod received %q, want %q", got, payload)
			}
		})
	}
}

// A pod that keeps its side open in silence cannot hold the handler after
// the client has gone.
func TestDialDrainBound(t *testing.T) {
	port, accepted := heldPod(t)
	conn, returned := dialHandler(t, context.Background(), port, 200*time.Millisecond)
	waitSignal(t, accepted, "the pod to accept")
	conn.Close()
	waitSignal(t, returned, "the handler to return")
}

// The drain time bounds silence, not the whole of what is left to send.
func TestDialDrainKeepsSlowResponse(t *testing.T) {
	const drain, interval, chunks = 500 * time.Millisecond, 100 * time.Millisecond, 12
	port := podServer(t, func(c *net.TCPConn) {
		_, _ = io.ReadAll(c)
		for range chunks {
			time.Sleep(interval)
			if _, err := io.WriteString(c, "x"); err != nil {
				return
			}
		}
	})
	conn, returned := dialHandler(t, context.Background(), port, drain)
	setTestDeadline(t, conn)
	if err := conn.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	if got, err := io.ReadAll(conn); err != nil || string(got) != strings.Repeat("x", chunks) {
		t.Errorf("read %q, %v; want all %d bytes", got, err, chunks)
	}
	waitSignal(t, returned, "the handler to return")
}

func TestDialEndsAtShutdown(t *testing.T) {
	port, accepted := heldPod(t)
	ctx, shutDown := context.WithCancel(context.Background())
	defer shutDown()
	conn, returned := dialHandler(t, ctx, port, time.Hour)
	pod := waitSignal(t, accepted, "the pod to accept")
	shutDown()
	waitSignal(t, returned, "the handler to return")
	wantClosed(t, conn, "the runner's connection")
	wantClosed(t, pod, "the pod's connection")
}

// Stop ends the run's streams: a sandbox that is killed closes no
// connection of its own.
func TestDialEndsAtStop(t *testing.T) {
	port, accepted := heldPod(t)
	client, run, _ := dialServer(t, func(s *server) { s.dialDrain = time.Hour })
	conn, err := client.Dial(boundedCtx(t), run, port)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	pod := waitSignal(t, accepted, "the pod to accept")
	if _, err := client.Stop(boundedCtx(t), run); err != nil {
		t.Fatal(err)
	}
	wantClosed(t, conn, "the runner's connection")
	wantClosed(t, pod, "the pod's connection")
}

// heldRemoveCRI is a containerd that, asked to remove a pod, says so on
// removing and waits for proceed. With err set the removal then fails.
type heldRemoveCRI struct {
	*fakeCRI
	removing, proceed chan struct{}
	err               error
}

func (c heldRemoveCRI) RemovePod(ctx context.Context, id string) error {
	c.removing <- struct{}{}
	select {
	case <-c.proceed:
	case <-ctx.Done():
		return ctx.Err()
	}
	if c.err != nil {
		return c.err
	}
	return c.fakeCRI.RemovePod(ctx, id)
}

// A Dial can still find the pod after Stop has cancelled what was in
// progress; it must end with the pod's removal, even one that fails.
func TestDialDuringStopEnds(t *testing.T) {
	for _, tc := range []struct {
		name      string
		removeErr error
	}{{"pod removed", nil}, {"removal failed", errFake}} {
		t.Run(tc.name, func(t *testing.T) {
			port, accepted := heldPod(t)
			held := heldRemoveCRI{removing: make(chan struct{}, 1), proceed: make(chan struct{}), err: tc.removeErr}
			client, run, _ := dialServer(t, func(s *server) {
				held.fakeCRI = s.cri.(*fakeCRI)
				s.cri = held
				s.dialDrain = time.Hour
			})
			stopped := make(chan error, 1)
			go func() {
				_, err := client.Stop(boundedCtx(t), run)
				stopped <- err
			}()
			waitSignal(t, held.removing, "Stop to reach the pod's removal")
			conn, err := client.Dial(boundedCtx(t), run, port)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			pod := waitSignal(t, accepted, "the pod to accept")
			close(held.proceed)
			if err := waitSignal(t, stopped, "Stop to return"); (err != nil) != (tc.removeErr != nil) {
				t.Errorf("Stop: %v, want the removal's result, %v", err, tc.removeErr)
			}
			wantClosed(t, conn, "the runner's connection")
			wantClosed(t, pod, "the pod's connection")
		})
	}
}

// A preview's server that is not up yet is no news; a warden that cannot
// dial is. The test's log leaves out Debug lines.
func TestDialFailureLogLevel(t *testing.T) {
	refused := connectError(syscall.ECONNREFUSED)
	for _, tc := range []struct {
		name   string
		tweak  func(*server)
		logged bool
	}{
		{"nothing listening", func(s *server) {
			s.connectPod = func(context.Context, string) (*net.TCPConn, error) { return nil, refused }
		}, false},
		{"not shown confined", func(s *server) {
			s.probeConfinement = func(context.Context) error { return refused }
		}, true},
		{"containerd failed", func(s *server) { s.cri.(*fakeCRI).listErr = errFake }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logs := &logBuffer{}
			client, run, _ := dialServer(t, func(s *server) {
				s.log = slog.New(slog.NewTextHandler(logs, nil))
				tc.tweak(s)
			})
			if _, err := client.Dial(boundedCtx(t), run, 8000); err == nil {
				t.Fatal("Dial succeeded")
			}
			if got := strings.Contains(logs.String(), `level=WARN msg="dial failed" run_id=`+run); got != tc.logged {
				t.Errorf("logged a warning: %v, want %v:\n%s", got, tc.logged, logs)
			}
		})
	}
}

func TestDialCheck(t *testing.T) {
	const inconclusive = "this runner could not show that the warden's connections are confined, so it serves no previews"
	for _, tc := range []struct {
		name   string
		probe  error
		detail string // "" when confined
	}{
		{"connected", nil, "this runner cannot confine the warden's connections, so it serves no previews"},
		{"EPERM", connectError(syscall.EPERM), ""},
		{"EACCES", connectError(syscall.EACCES), ""},
		{"EAFNOSUPPORT", connectError(syscall.EAFNOSUPPORT), "this runner's warden cannot open connections; upgrade the runner's install"},
		{"refused", connectError(syscall.ECONNREFUSED), inconclusive},
		{"timed out", &net.OpError{Op: "dial", Net: "tcp4", Err: context.DeadlineExceeded}, inconclusive},
	} {
		t.Run(tc.name, func(t *testing.T) {
			port := podServer(t, func(*net.TCPConn) {})
			client, run, asked := dialServer(t, func(s *server) {
				s.probeConfinement = func(context.Context) error { return tc.probe }
			})
			checkErr := client.DialCheck(boundedCtx(t))
			conn, dialErr := client.Dial(boundedCtx(t), run, port)
			if tc.detail == "" {
				if checkErr != nil || dialErr != nil {
					t.Fatalf("DialCheck = %v, Dial = %v; want both to succeed", checkErr, dialErr)
				}
				conn.Close()
				return
			}
			wantRefusal(t, checkErr, tc.detail)
			wantRefusal(t, dialErr, tc.detail)
			wantNoConnection(t, asked)
		})
	}
}

func TestOtherOperationsStillDecode(t *testing.T) {
	client, cfg, fake := liveServer(t)
	run := stageRun(t, cfg)
	if _, err := client.Create(boundedCtx(t), paddedCreate(t, run, maxRequestBytes)); err != nil {
		t.Fatalf("Create of maxRequestBytes: %v", err)
	}
	if st, err := client.Status(boundedCtx(t), run); err != nil || st.State != StateRunning {
		t.Errorf("Status = %+v, %v; want running", st, err)
	}
	if _, err := client.Create(boundedCtx(t), paddedCreate(t, stageRun(t, cfg), maxRequestBytes+1)); err == nil {
		t.Error("a request over maxRequestBytes was answered")
	}
	if n := fake.runPods.Load(); n != 1 {
		t.Errorf("RunPod called %d times, want 1", n)
	}
}

func TestReadRequestLineBound(t *testing.T) {
	for _, tc := range []struct {
		name, in string
		want     int // the line's length, or -1 for a refusal
	}{
		{"at the bound", strings.Repeat("x", maxRequestBytes) + "\nrest", maxRequestBytes},
		{"over the bound", strings.Repeat("x", maxRequestBytes+1) + "\n", -1},
		{"no newline", strings.Repeat("x", 2*maxRequestBytes), -1},
		{"cut short", "{}", -1},
	} {
		line, err := readRequestLine(bufio.NewReader(strings.NewReader(tc.in)))
		if tc.want < 0 {
			if err == nil {
				t.Errorf("%s: read %d bytes, want a refusal", tc.name, len(line))
			}
		} else if err != nil || len(line) != tc.want {
			t.Errorf("%s: read %d bytes, %v; want %d", tc.name, len(line), err, tc.want)
		}
	}
}
