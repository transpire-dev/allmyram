// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package client

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"allmyram.org/internal/runner"
	"allmyram.org/internal/sshsrv"
	"allmyram.org/internal/warden"
)

const (
	servedPort = 8000
	page       = "<h1>books</h1>\n"
	idleDetail = "nothing used a forward for 30m"
)

// servingRun submits a detached run that serves servedPort, and returns its
// ID once the runner has settled into watching it.
func (g *rig) servingRun() string {
	g.t.Helper()
	g.writeLog()
	g.running()
	var stdout, stderr bytes.Buffer
	code := g.client(runnerName).Run(context.Background(), RunRequest{
		Dir: workRepo(g.t, map[string]string{"a.txt": "a\n"}), Job: testJob(), Self: os.Args[0],
		Serve: &runner.Serve{Ports: []int{servedPort}, Idle: 30 * time.Minute}, Detach: true,
	}, &stdout, &stderr)
	if code != 0 {
		g.t.Fatalf("submit exit %d: %s", code, stderr.String())
	}
	id := strings.TrimSpace(stdout.String())
	// The log path is the last thing the runner records until the run ends.
	eventually(g.t, "the runner to record the run's log path", func() bool {
		rec, err := g.runStore().Get(id)
		return err == nil && rec.LogPath != ""
	})
	return id
}

func (g *rig) runStore() *runner.Store {
	return &runner.Store{Dir: filepath.Join(g.runnerCfg.StateDir, "runs")}
}

// endIdle records that the run ended for idling. The runner takes a run whose
// record says it ended as ended.
func (g *rig) endIdle(id string) {
	g.t.Helper()
	rec, err := g.runStore().Get(id)
	if err != nil {
		g.t.Fatal(err)
	}
	rec.State, rec.Reason, rec.FailureDetail, rec.ExitCode = runner.Stopped, "Idle", idleDetail, -1
	rec.Finished = time.Now().UTC()
	if err := g.runStore().Put(rec); err != nil {
		g.t.Fatal(err)
	}
}

// podAt makes every Dial connect to the server at addr.
func (g *rig) podAt(addr string) {
	g.backend.setDial(func(ctx context.Context, _ string, _ netip.AddrPort) (io.ReadWriteCloser, error) {
		var d net.Dialer
		return d.DialContext(ctx, "tcp", addr)
	})
}

// servePage makes the run's server answer every request with page.
func (g *rig) servePage() {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, page)
	}))
	g.t.Cleanup(srv.Close)
	g.podAt(srv.Listener.Addr().String())
}

// podHandler makes the run's server handle each connection with handle.
func (g *rig) podHandler(handle func(*net.TCPConn)) {
	g.t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		g.t.Fatal(err)
	}
	g.t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				handle(conn.(*net.TCPConn))
			}()
		}
	}()
	g.podAt(ln.Addr().String())
}

// wrap serves the rig's runner with its handlers changed by change.
func (g *rig) wrap(change func(map[string]sshsrv.Handler)) {
	g.restartSSH(func() { g.wrapCommands = change })
}

// forwardClient is a client whose forwards probe and ask for status often.
func (g *rig) forwardClient() *Client {
	c := g.client(runnerName)
	c.forwardProbeEvery, c.forwardStatusEvery = 10*time.Millisecond, 20*time.Millisecond
	return c
}

// forwarding is a Forward under way.
type forwarding struct {
	t              *testing.T
	stdout, stderr *lockedBuffer
	interrupt      context.CancelFunc
	code           chan int
}

func startForward(t *testing.T, c *Client, id string, port, localPort int) *forwarding {
	ctx, cancel := context.WithCancel(context.Background())
	f := &forwarding{t: t, stdout: &lockedBuffer{}, stderr: &lockedBuffer{}, interrupt: cancel, code: make(chan int, 1)}
	done := make(chan struct{})
	go func() {
		defer close(done)
		f.code <- c.Forward(ctx, id, port, localPort, f.stdout, f.stderr)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	return f
}

// url waits for the URL.
func (f *forwarding) url() string {
	f.t.Helper()
	eventually(f.t, "the URL", func() bool {
		if len(f.code) > 0 {
			f.t.Fatalf("forward exited %d before printing a URL; stderr %q", <-f.code, f.stderr.String())
		}
		return strings.HasSuffix(f.stdout.String(), "\n")
	})
	out := f.stdout.String()
	if !regexp.MustCompile(`^http://localhost:[0-9]+\n$`).MatchString(out) {
		f.t.Fatalf("stdout %q, want one URL line", out)
	}
	return strings.TrimSpace(out)
}

// addr is the loopback address the URL's port is served on.
func (f *forwarding) addr() string {
	f.t.Helper()
	return "127.0.0.1:" + f.url()[len("http://localhost:"):]
}

// exits waits for the forward to end with code, stdout and stderr.
func (f *forwarding) exits(code int, stdout, stderr string) {
	f.t.Helper()
	if got := waitCode(f.t, f.code, 10*time.Second); got != code {
		f.t.Errorf("exit %d, want %d", got, code)
	}
	if got := f.stdout.String(); got != stdout {
		f.t.Errorf("stdout %q, want %q", got, stdout)
	}
	if got := f.stderr.String(); got != stderr {
		f.t.Errorf("stderr %q, want %q", got, stderr)
	}
}

func eventually(t *testing.T, what string, done func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !done() {
		if time.Now().After(deadline) {
			t.Fatalf("waited 10s for %s", what)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// get fetches url over a connection of its own.
func get(url string) (string, error) {
	c := http.Client{Transport: &http.Transport{DisableKeepAlives: true}, Timeout: 10 * time.Second}
	resp, err := c.Get(url)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	return string(body), err
}

func wantPage(t *testing.T, url string) {
	t.Helper()
	if body, err := get(url); err != nil || body != page {
		t.Errorf("GET %s: %q, %v; want the page", url, body, err)
	}
}

// wantClosed checks that nothing listens on addr any more. A test that calls
// it must not run in parallel: another could be given the freed port.
func wantClosed(t *testing.T, addr string) {
	t.Helper()
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		return
	}
	defer conn.Close()
	// A dial from the very port it dials connects to itself.
	if conn.LocalAddr().String() != conn.RemoteAddr().String() {
		t.Errorf("%s still accepts connections", addr)
	}
}

func idleLine(id string) string {
	return fmt.Sprintf("allmyram forward: run %s ended: Idle (%s)\n", id, idleDetail)
}

func TestForwardFetchesPage(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	id := g.servingRun()
	g.servePage()
	before := g.dials.Load()
	f := startForward(t, g.forwardClient(), id, servedPort, 0)
	url := f.url()
	errs := make(chan error, 8)
	for range cap(errs) {
		go func() {
			body, err := get(url)
			if err == nil && body != page {
				err = fmt.Errorf("got %q", body)
			}
			errs <- err
		}()
	}
	for range cap(errs) {
		if err := <-errs; err != nil {
			t.Errorf("GET: %v", err)
		}
	}
	if n := g.dials.Load() - before; n != 1 {
		t.Errorf("the forward dialled the runner %d times, want once for everything", n)
	}
	f.interrupt()
	f.exits(0, url+"\n", "")
}

func TestForwardWaitsForPort(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	id := g.servingRun()
	g.servePage()
	reason := fmt.Sprintf(runner.NothingListeningDetail, servedPort)
	dial := g.backend.dialFunc()
	var dials atomic.Int32
	g.backend.setDial(func(ctx context.Context, id string, pod netip.AddrPort) (io.ReadWriteCloser, error) {
		if dials.Add(1) <= 3 {
			return nil, syscall.ECONNREFUSED
		}
		return dial(ctx, id, pod)
	})
	f := startForward(t, g.forwardClient(), id, servedPort, 0)
	url := f.url()
	if n := dials.Load(); n != 4 {
		t.Errorf("URL printed after %d probes, want 4", n)
	}
	wantPage(t, url)
	f.interrupt()
	f.exits(0, url+"\n", "allmyram forward: "+reason+"\n")
}

// A run record the runner can't read for a moment says nothing against the
// run, so the wait for its port goes on.
func TestForwardWaitsOutAnUnreadableRecord(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	id := g.servingRun()
	g.servePage()
	dial := g.backend.dialFunc()
	record := filepath.Join(g.runStore().Dir, id+".json")
	var dials atomic.Int32
	g.backend.setDial(func(ctx context.Context, id string, pod netip.AddrPort) (io.ReadWriteCloser, error) {
		if dials.Add(1) > 1 {
			return dial(ctx, id, pod)
		}
		if err := os.WriteFile(record, []byte("{"), 0o644); err != nil {
			t.Error(err)
		}
		return nil, syscall.ECONNREFUSED
	})
	// The second try waits until the record is whole again.
	restored := make(chan struct{})
	var tries atomic.Int32
	g.wrap(func(cmds map[string]sshsrv.Handler) {
		forward := cmds["forward"]
		cmds["forward"] = func(ctx context.Context, s sshsrv.Session) error {
			if tries.Add(1) > 1 {
				select {
				case <-restored:
				case <-ctx.Done():
				}
			}
			return forward(ctx, s)
		}
	})
	whole, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	f := startForward(t, g.forwardClient(), id, servedPort, 0)
	want := "allmyram forward: could not read run " + id + "\n"
	eventually(t, "the reason for waiting", func() bool { return f.stderr.String() == want })
	if err := os.WriteFile(record, whole, 0o644); err != nil {
		t.Fatal(err)
	}
	close(restored)
	wantPage(t, f.url())
	if got := f.stderr.String(); got != want {
		t.Errorf("stderr %q, want %q", got, want)
	}
}

func TestForwardRefusedPort(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	id := g.servingRun()
	f := startForward(t, g.forwardClient(), id, 9000, 0)
	f.exits(1, "", fmt.Sprintf("allmyram forward: run %s does not serve port 9000\n", id))
}

// How the run ended is not the answer to a request the runner refuses, so
// nothing asks for it before the first probe is answered.
func TestForwardRefusalBeforePolling(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	id := g.servingRun()
	g.endIdle(id)
	var statuses atomic.Int32
	probed, release := make(chan struct{}, 1), make(chan struct{})
	g.wrap(func(cmds map[string]sshsrv.Handler) {
		forward, status := cmds["forward"], cmds["status"]
		cmds["forward"] = func(ctx context.Context, s sshsrv.Session) error {
			probed <- struct{}{}
			<-release
			return forward(ctx, s)
		}
		cmds["status"] = func(ctx context.Context, s sshsrv.Session) error {
			statuses.Add(1)
			return status(ctx, s)
		}
	})
	c := g.forwardClient()
	f := startForward(t, c, id, 9000, 0)
	select {
	case <-probed:
	case <-time.After(10 * time.Second):
		t.Fatal("no probe within 10s")
	}
	time.Sleep(5 * c.forwardStatusEvery)
	close(release)
	f.exits(1, "", fmt.Sprintf("allmyram forward: run %s does not serve port 9000\n", id))
	if n := statuses.Load(); n != 0 {
		t.Errorf("asked for status %d times, want none", n)
	}
}

func TestForwardPassesHalfClose(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	id := g.servingRun()
	reply := bytes.Repeat([]byte("0123456789abcdef"), 1<<18) // past the channel's window
	g.podHandler(func(conn *net.TCPConn) {
		asked, err := io.ReadAll(conn)
		if err != nil || string(asked) != "question" {
			return // the probe, or a failure the client sees as no reply
		}
		_, _ = conn.Write(reply)
	})
	f := startForward(t, g.forwardClient(), id, servedPort, 0)
	conn, err := net.Dial("tcp", f.addr())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := io.WriteString(conn, "question"); err != nil {
		t.Fatal(err)
	}
	if err := conn.(*net.TCPConn).CloseWrite(); err != nil {
		t.Fatal(err)
	}
	if got, err := io.ReadAll(conn); err != nil || !bytes.Equal(got, reply) {
		t.Errorf("read %d bytes, %v; want the whole reply of %d", len(got), err, len(reply))
	}
}

// A reply cut short must not look finished, as it would to a client that
// reads until the end of the stream.
func TestForwardResetsReplyCutShort(t *testing.T) {
	t.Parallel()
	const half = "half of the "
	for name, tc := range map[string]struct {
		cut    func(g *rig, id string, f *forwarding, breakPod func())
		stderr string // how it starts, RUN standing for the run's ID; "" for none at all
	}{
		"the connection is lost": {
			func(g *rig, _ string, _ *forwarding, _ func()) { g.drop() },
			`allmyram forward: lost the connection to runner "smaug"`,
		},
		"the pod's connection breaks": {
			func(_ *rig, _ string, _ *forwarding, breakPod func()) { breakPod() },
			"allmyram forward: closed a connection: the connection to port 8000 of run RUN broke\n",
		},
		"the run ends": {
			func(g *rig, id string, _ *forwarding, _ func()) { g.endIdle(id) },
			"allmyram forward: run RUN ended: Idle",
		},
		"the forward is interrupted": {
			func(_ *rig, _ string, f *forwarding, _ func()) { f.interrupt() },
			"",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := newRig(t)
			id := g.servingRun()
			broken := make(chan struct{})
			g.podHandler(func(conn *net.TCPConn) {
				asked, err := io.ReadAll(conn)
				if err != nil || string(asked) != "question" {
					return // the probe
				}
				_, _ = io.WriteString(conn, half)
				select {
				case <-broken:
					_ = conn.SetLinger(0)
				case <-t.Context().Done(): // the rest never comes
				}
			})
			f := startForward(t, g.forwardClient(), id, servedPort, 0)
			conn, err := net.Dial("tcp", f.addr())
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			conn.SetDeadline(time.Now().Add(10 * time.Second))
			if _, err := io.WriteString(conn, "question"); err != nil {
				t.Fatal(err)
			}
			if err := conn.(*net.TCPConn).CloseWrite(); err != nil {
				t.Fatal(err)
			}
			got := make([]byte, len(half))
			if _, err := io.ReadFull(conn, got); err != nil || string(got) != half {
				t.Fatalf("read %q, %v; want %q", got, err, half)
			}
			tc.cut(g, id, f, func() { close(broken) })
			if rest, err := io.ReadAll(conn); !errors.Is(err, syscall.ECONNRESET) {
				t.Errorf("after the reply was cut short: read %q, %v; want a reset", rest, err)
			}
			if tc.stderr == "" {
				if code := waitCode(t, f.code, 10*time.Second); code != 0 || f.stderr.String() != "" {
					t.Errorf("exit %d, stderr %q; want 0 and nothing", code, f.stderr.String())
				}
				return
			}
			want := strings.ReplaceAll(tc.stderr, "RUN", id)
			eventually(t, fmt.Sprintf("stderr to start %q", want), func() bool { return strings.HasPrefix(f.stderr.String(), want) })
		})
	}
}

// A local connection the run never took is reset too: a clean end would look
// like an empty reply.
func TestForwardResetsConnectionNotCarried(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		err    error
		stderr string // RUN stands for the run's ID
	}{
		"port not ready": {syscall.ECONNREFUSED, ""},
		"refused":        {errors.New("no route"), "allmyram forward: closed a connection: could not connect to port 8000 of run RUN (details in the runner's log)\n"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := newRig(t)
			id := g.servingRun()
			g.servePage()
			f := startForward(t, g.forwardClient(), id, servedPort, 0)
			addr := f.addr()
			g.backend.setDial(func(context.Context, string, netip.AddrPort) (io.ReadWriteCloser, error) {
				return nil, tc.err
			})
			conn, err := net.Dial("tcp", addr)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			conn.SetDeadline(time.Now().Add(10 * time.Second))
			if got, err := io.ReadAll(conn); !errors.Is(err, syscall.ECONNRESET) {
				t.Errorf("read %q, %v; want a reset", got, err)
			}
			if got, want := f.stderr.String(), strings.ReplaceAll(tc.stderr, "RUN", id); got != want {
				t.Errorf("stderr %q, want %q", got, want)
			}
		})
	}
}

func TestForwardToRunAlreadyEndedIdle(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	id := g.servingRun()
	g.endIdle(id)
	f := startForward(t, g.forwardClient(), id, servedPort, 0)
	f.exits(122, "", idleLine(id))
}

// Not parallel: see wantClosed.
func TestForwardExitsWhenRunEndsIdle(t *testing.T) {
	g := newRig(t)
	id := g.servingRun()
	g.servePage()
	f := startForward(t, g.forwardClient(), id, servedPort, 0)
	url, addr := f.url(), f.addr()
	g.endIdle(id)
	f.exits(122, url+"\n", idleLine(id))
	wantClosed(t, addr)
}

// A failed connection asks at once how the run stands, whatever the poll.
func TestForwardAsksStatusWhenASessionFails(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	id := g.servingRun()
	g.servePage()
	c := g.forwardClient()
	c.forwardStatusEvery = time.Hour
	f := startForward(t, c, id, servedPort, 0)
	url := f.url()
	g.endIdle(id)
	if body, err := get(url); err == nil {
		t.Errorf("GET from an ended run: %q, want a closed connection", body)
	}
	f.exits(122, url+"\n", idleLine(id))
}

// A status request the runner never answers does not stop the next one.
func TestForwardAsksAgainWhenStatusHangs(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	id := g.servingRun()
	g.servePage()
	var statuses atomic.Int32
	g.wrap(func(cmds map[string]sshsrv.Handler) {
		status := cmds["status"]
		cmds["status"] = func(ctx context.Context, s sshsrv.Session) error {
			if statuses.Add(1) == 1 {
				<-ctx.Done()
				return ctx.Err()
			}
			return status(ctx, s)
		}
	})
	c := g.forwardClient()
	c.forwardOpenTimeout = time.Second
	f := startForward(t, c, id, servedPort, 0)
	url := f.url()
	eventually(t, "the first status request", func() bool { return statuses.Load() > 0 })
	wantPage(t, url)
	g.endIdle(id)
	f.exits(122, url+"\n", idleLine(id))
}

func TestForwardReadyWithSilentServer(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	id := g.servingRun()
	g.podHandler(func(conn *net.TCPConn) {
		line, err := bufio.NewReader(conn).ReadString('\n')
		if err == nil {
			_, _ = io.WriteString(conn, "you said "+line)
		}
	})
	f := startForward(t, g.forwardClient(), id, servedPort, 0)
	conn, err := net.Dial("tcp", f.addr())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := io.WriteString(conn, "hello\n"); err != nil {
		t.Fatal(err)
	}
	if got, err := io.ReadAll(conn); err != nil || string(got) != "you said hello\n" {
		t.Errorf("read %q, %v", got, err)
	}
}

// needIPv6 skips the test on a machine with no IPv6 loopback.
func needIPv6(t *testing.T) {
	t.Helper()
	ln, err := net.Listen("tcp6", "[::1]:0")
	if err != nil {
		t.Skipf("no IPv6 loopback: %v", err)
	}
	ln.Close()
}

// holdPort listens on a free port of host, as another program would, and
// returns the port.
func holdPort(t *testing.T, host string) int {
	t.Helper()
	ln, err := net.Listen("tcp", net.JoinHostPort(host, "0"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	return ln.Addr().(*net.TCPAddr).Port
}

// localhost may name either loopback address, so a program on any address
// that takes in one of them has the port.
func TestForwardLocalPortTaken(t *testing.T) {
	t.Parallel()
	for _, host := range []string{"127.0.0.1", "::1", "::"} {
		t.Run(host, func(t *testing.T) {
			t.Parallel()
			if host != "127.0.0.1" {
				needIPv6(t)
			}
			g := newRig(t)
			port := holdPort(t, host)
			f := startForward(t, g.forwardClient(), "r-0123456789abcdef", servedPort, port)
			eventually(t, "the forward to end", func() bool { return len(f.code) > 0 || g.dials.Load() > 0 })
			if n := g.dials.Load(); n != 0 {
				t.Fatalf("dialled the runner with port %d taken on %s", port, host)
			}
			f.exits(1, "", fmt.Sprintf("allmyram forward: can't listen on local port %d: another program is using it\n", port))
		})
	}
}

func TestForwardPicksAnotherPort(t *testing.T) {
	t.Parallel()
	needIPv6(t)
	taken := holdPort(t, "::1")
	picks := 0
	lns, err := listenLoopback(0, func() (int, error) {
		if picks++; picks == 1 {
			return taken, nil
		}
		return freePort()
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, ln := range lns {
		defer ln.Close()
		if got := ln.Addr().(*net.TCPAddr).Port; got == taken {
			t.Errorf("listens on %s, whose port another program has", ln.Addr())
		}
	}
}

func TestForwardNoFreePort(t *testing.T) {
	t.Parallel()
	taken := holdPort(t, "127.0.0.1")
	lns, err := listenLoopback(0, func() (int, error) { return taken, nil })
	if err == nil || err.Error() != "no free port was found" {
		t.Errorf("listeners %v, error %v; want no free port found", lns, err)
	}
}

func TestForwardServesIPv6Loopback(t *testing.T) {
	t.Parallel()
	needIPv6(t)
	g := newRig(t)
	id := g.servingRun()
	g.servePage()
	f := startForward(t, g.forwardClient(), id, servedPort, 0)
	_, port, err := net.SplitHostPort(f.addr())
	if err != nil {
		t.Fatal(err)
	}
	wantPage(t, "http://"+net.JoinHostPort("::1", port))
	wantPage(t, "http://"+net.JoinHostPort("127.0.0.1", port))
}

// Not parallel: see wantClosed.
func TestForwardInterruptLeavesRun(t *testing.T) {
	g := newRig(t)
	id := g.servingRun()
	g.podHandler(func(conn *net.TCPConn) { _, _ = io.Copy(io.Discard, conn) })
	f := startForward(t, g.forwardClient(), id, servedPort, 0)
	url, addr := f.url(), f.addr()
	open, err := net.Dial("tcp", addr) // a connection under way does not hold it up
	if err != nil {
		t.Fatal(err)
	}
	defer open.Close()
	f.interrupt()
	f.exits(0, url+"\n", "")
	wantClosed(t, addr)
	if rec, err := g.runStore().Get(id); err != nil || rec.State != runner.Running {
		t.Errorf("run %s is %s (%v), want it still running", id, rec.State, err)
	}
}

func TestForwardInterruptWhileWaiting(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	id := g.servingRun()
	g.backend.setDial(func(context.Context, string, netip.AddrPort) (io.ReadWriteCloser, error) {
		return nil, &warden.Error{Message: "gone", Detail: warden.SandboxGoneDetail}
	})
	f := startForward(t, g.forwardClient(), id, servedPort, 0)
	want := "allmyram forward: " + warden.SandboxGoneDetail + "\n"
	eventually(t, "the reason for waiting", func() bool { return f.stderr.String() == want })
	f.interrupt()
	f.exits(0, "", want)
}

func TestForwardReconnects(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	id := g.servingRun()
	g.servePage()
	f := startForward(t, g.forwardClient(), id, servedPort, 0)
	url := f.url()
	wantPage(t, url)
	g.drop()
	wantPage(t, url)
	if errs := f.stderr.String(); !strings.HasPrefix(errs, `allmyram forward: lost the connection to runner "smaug"`) || !strings.HasSuffix(errs, "; reconnecting\n") {
		t.Errorf("stderr %q, want it to say it is reconnecting", errs)
	}
	f.interrupt()
	if code := waitCode(t, f.code, 10*time.Second); code != 0 {
		t.Errorf("exit %d, want 0", code)
	}
}

// A laptop that slept finds its connection silent, not closed.
func TestForwardAfterSleep(t *testing.T) {
	t.Parallel()
	for _, ended := range []bool{false, true} {
		t.Run(fmt.Sprintf("ended=%v", ended), func(t *testing.T) {
			t.Parallel()
			g := newRig(t)
			id := g.servingRun()
			g.servePage()
			c := g.forwardClient()
			c.keepaliveEvery, c.keepaliveTimeout = 20*time.Millisecond, 200*time.Millisecond
			c.giveUp = 100 * time.Millisecond // the sleep outlasts the client's patience
			f := startForward(t, c, id, servedPort, 0)
			url := f.url()
			g.freeze()
			if !ended {
				wantPage(t, url)
				return
			}
			g.endIdle(id)
			if code := waitCode(t, f.code, 10*time.Second); code != ExitIdle {
				t.Errorf("exit %d, want 122", code)
			}
			if errs := f.stderr.String(); !strings.HasSuffix(errs, idleLine(id)) {
				t.Errorf("stderr %q, want it to end %q", errs, idleLine(id))
			}
		})
	}
}

// A connection made while the runner is unreachable is closed after the
// wait, and the forward gives up as attach does.
func TestForwardGivesUpOnUnreachableRunner(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	id := g.servingRun()
	g.servePage()
	c := g.forwardClient()
	c.giveUp, c.forwardOpenTimeout = time.Second, 50*time.Millisecond
	f := startForward(t, c, id, servedPort, 0)
	url := f.url()
	g.stop()
	g.drop()
	if body, err := get(url); err == nil {
		t.Errorf("GET with no runner: %q, want a closed connection", body)
	}
	if len(f.code) > 0 {
		t.Error("the forward ended before the connection was closed")
	}
	if code := waitCode(t, f.code, 10*time.Second); code != ExitRunnerLost {
		t.Errorf("exit %d, want 126", code)
	}
	if errs := f.stderr.String(); !strings.Contains(errs, `allmyram forward: gave up on runner "smaug" after 1s without contact`) {
		t.Errorf("stderr %q, want it to say it gave up", errs)
	}
}

func TestForwardLoopbackOnly(t *testing.T) {
	t.Parallel()
	lns, err := listenLoopback(0, freePort)
	if err != nil {
		t.Fatal(err)
	}
	if len(lns) == 0 {
		t.Fatal("no listeners")
	}
	for _, ln := range lns {
		defer ln.Close()
		if addr := ln.Addr().(*net.TCPAddr); !addr.IP.IsLoopback() || addr.Port != lns[0].Addr().(*net.TCPAddr).Port {
			t.Errorf("listens on %s, want loopback only and the port of %s", addr, lns[0].Addr())
		}
	}
}
