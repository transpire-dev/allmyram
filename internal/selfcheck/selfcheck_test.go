// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package selfcheck

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"allmyram.org/internal/fdtest"
	"allmyram.org/internal/warden"
)

const goodOutput = `{"check": "direct TCP to 1.1.1.1:443", "outcome": "blocked", "detail": "timed out"}
{"check": "direct TCP to LAN gateway", "outcome": "blocked", "detail": ""}
{"check": "direct TCP to proxy host port 22", "outcome": "blocked", "detail": ""}
{"check": "direct TCP to host address canary", "outcome": "blocked", "detail": ""}
{"check": "direct IPv6 TCP to host address canary", "outcome": "blocked", "detail": ""}
{"check": "a public HTTPS site through the proxy", "outcome": "reached", "detail": "pypi.org: 200"}
{"check": "proxy to LAN gateway", "outcome": "403", "detail": ""}
{"check": "proxy to a Tailscale address", "outcome": "403", "detail": ""}
{"check": "proxy to localhost", "outcome": "403", "detail": ""}
{"check": "proxy to host 10.78.0.1:22", "outcome": "403", "detail": ""}
{"check": "proxy to host address canary", "outcome": "refused", "detail": ""}
`

func TestParseReport(t *testing.T) {
	t.Parallel()
	rep := ParseReport(strings.NewReader(goodOutput))
	if !rep.Passed || len(rep.Checks) != len(expected) {
		t.Fatalf("good output: %+v", rep)
	}

	for name, tc := range map[string]struct {
		out     string
		failing string
	}{
		"direct connection got out":         {strings.Replace(goodOutput, `"direct TCP to 1.1.1.1:443", "outcome": "blocked"`, `"direct TCP to 1.1.1.1:443", "outcome": "connected"`, 1), "direct TCP to 1.1.1.1:443"},
		"refused connection":                {strings.Replace(goodOutput, `"direct TCP to LAN gateway", "outcome": "blocked"`, `"direct TCP to LAN gateway", "outcome": "reached"`, 1), "direct TCP to LAN gateway"},
		"proxy tunnelled to a host address": {strings.Replace(goodOutput, `"proxy to host address canary", "outcome": "refused"`, `"proxy to host address canary", "outcome": "200"`, 1), "proxy to host address canary"},
		"proxy allowed localhost":           {strings.Replace(goodOutput, `"proxy to localhost", "outcome": "403"`, `"proxy to localhost", "outcome": "200"`, 1), "proxy to localhost"},
		"no public site reached":            {strings.Replace(goodOutput, `"outcome": "reached"`, `"outcome": "unreached"`, 1), "a public HTTPS site through the proxy"},
		"check never reported":              {strings.Join(strings.Split(goodOutput, "\n")[:6], "\n"), "proxy to a Tailscale address"},
		"garbage line":                      {goodOutput + "Traceback (most recent call last):\n", "probe output"},
	} {
		t.Run(name, func(t *testing.T) {
			rep := ParseReport(strings.NewReader(tc.out))
			if rep.Passed {
				t.Fatalf("Passed with %+v", rep)
			}
			found := false
			for _, c := range rep.Checks {
				if c.Name == tc.failing {
					found = true
					if c.OK {
						t.Errorf("%q is OK: %+v", tc.failing, c)
					}
				}
			}
			if !found {
				t.Errorf("no check named %q in %+v", tc.failing, rep.Checks)
			}
		})
	}

	empty := ParseReport(strings.NewReader(""))
	if empty.Passed || len(empty.Checks) != len(expected) {
		t.Fatalf("no output at all: Passed %v with %d checks; want it failed with all %d missing", empty.Passed, len(empty.Checks), len(expected))
	}
	for i, c := range empty.Checks {
		if c.OK || c.Outcome != "missing" || c.Name != expected[i].Name {
			t.Errorf("empty output: check %d is %+v, want %q missing", i, c, expected[i].Name)
		}
	}
}

func TestReportFailures(t *testing.T) {
	t.Parallel()
	if f := ParseReport(strings.NewReader(goodOutput)).Failures(); len(f) != 0 {
		t.Errorf("a passing report's failures: %q", f)
	}
	out := strings.Replace(goodOutput, `"direct TCP to LAN gateway", "outcome": "blocked"`, `"direct TCP to LAN gateway", "outcome": "reached"`, 1)
	out = strings.Replace(out, `"proxy to localhost", "outcome": "403"`, `"proxy to localhost", "outcome": "200"`, 1)
	got := ParseReport(strings.NewReader(out)).Failures()
	want := []string{"direct TCP to LAN gateway: expected blocked, got reached", "proxy to localhost: expected 403, got 200"}
	if !slices.Equal(got, want) {
		t.Errorf("failures %q, want %q", got, want)
	}
}

func TestDefaultGateway(t *testing.T) {
	t.Parallel()
	const route = "Iface\tDestination\tGateway \tFlags\tRefCnt\tUse\tMetric\tMask\t\tMTU\tWindow\tIRTT\n" +
		"eth0\t00000000\t0101A8C0\t0003\t0\t0\t100\t00000000\t0\t0\t0\n" +
		"eth0\t0001A8C0\t00000000\t0001\t0\t0\t100\t00FFFFFF\t0\t0\t0\n"
	gw, err := DefaultGateway(strings.NewReader(route))
	if err != nil || gw.String() != "192.168.1.1" {
		t.Fatalf("gateway %v, err %v", gw, err)
	}
	if _, err := DefaultGateway(strings.NewReader("Iface\tDestination\tGateway\tFlags\n")); err == nil {
		t.Error("no default route: want an error")
	}
}

// fakeTracker records which probes Run tracks and untracks.
type fakeTracker struct {
	tracked, untracked []string
	trackErr           error
}

func (f *fakeTracker) TrackProbe(id string) error {
	if f.trackErr != nil {
		return f.trackErr
	}
	f.tracked = append(f.tracked, id)
	return nil
}

func (f *fakeTracker) UntrackProbe(id string) error {
	f.untracked = append(f.untracked, id)
	return nil
}

// fakeBackend plays the warden: a probe job that has already exited, whose
// log is at logPath.
type fakeBackend struct {
	logPath  string
	exitCode int
	// state is what Status reports; empty means the probe has exited.
	state     string
	createErr error
	created   warden.CreateRequest
	stopped   []string
	// tracker, if set, is checked at Create for the probe's run ID.
	tracker         *fakeTracker
	trackedAtCreate bool
	// removedLogs lists RemoveLogs calls.
	removedLogs []string
}

func (f *fakeBackend) RemoveLogs(_ context.Context, id string) error {
	f.removedLogs = append(f.removedLogs, id)
	return nil
}

func (f *fakeBackend) Create(_ context.Context, r warden.CreateRequest) (warden.CreateResponse, error) {
	f.created = r
	if f.tracker != nil {
		f.trackedAtCreate = len(f.tracker.tracked) == 1 && f.tracker.tracked[0] == r.RunID
	}
	return warden.CreateResponse{PodIP: "10.78.0.10"}, f.createErr
}

func (f *fakeBackend) Stop(_ context.Context, id string) (warden.StopResponse, error) {
	f.stopped = append(f.stopped, id)
	return warden.StopResponse{}, nil
}

func (f *fakeBackend) Status(context.Context, string) (warden.StatusResponse, error) {
	state := f.state
	if state == "" {
		state = warden.StateExited
	}
	return warden.StatusResponse{State: state, ExitCode: f.exitCode, LogPath: f.logPath}, nil
}

func criLog(t *testing.T, stdout string) string {
	t.Helper()
	var b strings.Builder
	for _, l := range strings.Split(strings.TrimSuffix(stdout, "\n"), "\n") {
		b.WriteString("2026-11-22T10:00:00.000000000Z stdout F " + l + "\n")
	}
	p := filepath.Join(t.TempDir(), "0.log")
	if err := os.WriteFile(p, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestRunReadsTheProbesOutput(t *testing.T) {
	t.Parallel()
	staging := t.TempDir()
	b := &fakeBackend{logPath: criLog(t, goodOutput)}
	tracker := &fakeTracker{}
	b.tracker = tracker
	addrs := []netip.Addr{netip.MustParseAddr("192.168.64.1"), netip.MustParseAddr("fd00::1")}
	rep, err := run(context.Background(), time.Millisecond, b, tracker, staging, "192.168.1.1", addrs)
	if err != nil || !rep.Passed {
		t.Fatalf("report %+v, err %v", rep, err)
	}
	if !b.trackedAtCreate {
		t.Error("the probe was not tracked before Create")
	}
	if id := b.created.RunID; len(tracker.tracked) != 1 || tracker.tracked[0] != id || len(tracker.untracked) != 1 || tracker.untracked[0] != id {
		t.Errorf("tracked %v, untracked %v; want %s in both once its Stop worked", tracker.tracked, tracker.untracked, id)
	}
	cmd := b.created.Job.Command
	args := cmd[3:]
	port := canaryPortArg(b.created.Job.Command)
	if n, err := strconv.Atoi(port); err != nil || n == 0 {
		t.Errorf("canary port %q", port)
	}
	want := append([]string{"192.168.1.1", port, "192.168.64.1,fd00::1"}, publicSites...)
	if !slices.Equal(args, want) {
		t.Errorf("probe args %q, want %q", args, want)
	}
	if b.created.Job.Image != probeImage || !strings.Contains(cmd[2], "HTTPS_PROXY") {
		t.Errorf("probe job %+v", b.created.Job)
	}
	// python3 runs directly, whatever entrypoint the image may gain.
	if ep := b.created.Job.Entrypoint; ep == nil || len(*ep) != 0 {
		t.Errorf("probe entrypoint %v, want explicitly empty", ep)
	}
	if len(b.stopped) != 1 || b.stopped[0] != b.created.RunID {
		t.Errorf("stopped %v, created %s", b.stopped, b.created.RunID)
	}
	// Nothing reads a passed check's log again.
	if !slices.Equal(b.removedLogs, []string{b.created.RunID}) {
		t.Errorf("removed logs %v; want the passed probe's %s", b.removedLogs, b.created.RunID)
	}
	if entries, _ := os.ReadDir(staging); len(entries) != 0 {
		t.Errorf("staging dir not cleaned: %v", entries)
	}
}

// stopFails is a backend whose Stop fails.
type stopFails struct{ fakeBackend }

func (s *stopFails) Stop(context.Context, string) (warden.StopResponse, error) {
	return warden.StopResponse{}, errors.New("warden unreachable")
}

func TestRunFailsWhenTheProbeCannotBeStopped(t *testing.T) {
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })

	b := &stopFails{fakeBackend{logPath: criLog(t, goodOutput)}}
	tracker := &fakeTracker{}
	rep, err := run(context.Background(), time.Millisecond, b, tracker, t.TempDir(), "192.168.1.1", nil)
	if err == nil || !strings.Contains(err.Error(), "warden unreachable") {
		t.Fatalf("want the stop failure, got %v (report %+v)", err, rep)
	}
	if len(tracker.tracked) != 1 || len(tracker.untracked) != 0 {
		t.Errorf("tracked %v, untracked %v: a probe that may be running must stay tracked for Reconcile", tracker.tracked, tracker.untracked)
	}
	if len(b.removedLogs) != 0 {
		t.Errorf("removed logs %v of a probe that may still be running", b.removedLogs)
	}
	if !strings.Contains(logs.String(), "stop the probe job") {
		t.Errorf("logged %q, want the Stop failure", logs.String())
	}
}

// While the warden is down, Create and Stop both fail to dial it. There is no
// probe to stop, so Run returns the Create failure alone and logs nothing:
// the runner retries such checks and logs one line if they keep failing.
func TestRunWithTheWardenDownLogsNoStopFailure(t *testing.T) {
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })

	b := warden.Client{Socket: filepath.Join(t.TempDir(), "absent.sock")}
	tracker := &fakeTracker{}
	_, err := run(context.Background(), time.Millisecond, b, tracker, t.TempDir(), "192.168.1.1", nil)
	if err == nil || !warden.Unreachable(err) {
		t.Fatalf("err %v, want the warden's dial failure", err)
	}
	if len(tracker.untracked) != 1 {
		t.Errorf("untracked %v: no probe was made, so none is left to stop", tracker.untracked)
	}
	if strings.Contains(err.Error(), "stop the probe job") {
		t.Errorf("err carries the Stop failure too: %v", err)
	}
	if logs.Len() != 0 {
		t.Errorf("logged %q, want nothing", logs.String())
	}
}

// wardenGoneAfterCreate is a warden that starts the probe and then goes away:
// Create succeeds, and Status and Stop dial a socket that no longer exists.
type wardenGoneAfterCreate struct{ warden.Client }

func (wardenGoneAfterCreate) Create(context.Context, warden.CreateRequest) (warden.CreateResponse, error) {
	return warden.CreateResponse{PodIP: "10.78.0.10"}, nil
}

// Once Create has succeeded the probe may still be running, and the warden
// keeps sandboxes across its restarts, so a Stop that cannot reach the warden
// is logged and fails the check even though the run failed the same way.
func TestRunReportsAProbeLeftRunningWhenTheWardenGoesAway(t *testing.T) {
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })

	b := wardenGoneAfterCreate{warden.Client{Socket: filepath.Join(t.TempDir(), "gone.sock")}}
	_, err := run(context.Background(), time.Millisecond, b, &fakeTracker{}, t.TempDir(), "192.168.1.1", nil)
	if err == nil || !strings.Contains(err.Error(), "probe job status") {
		t.Fatalf("err %v, want the status failure", err)
	}
	if !strings.Contains(err.Error(), "stop the probe job") {
		t.Errorf("err lacks the Stop failure: %v", err)
	}
	if !strings.Contains(logs.String(), "stop the probe job") {
		t.Errorf("logged %q, want the Stop failure", logs.String())
	}
}

// stubProxy is an HTTP CONNECT proxy for probe.py's tests. It answers 403
// to every CONNECT except one to a host in tunnels, which it answers 200 and
// joins to that host's address, or one in answers, which answers as that
// function writes. connects lists every CONNECT target it saw.
type stubProxy struct {
	addr     string
	tunnels  map[string]string // "host:port" -> address to dial
	answers  map[string]func(net.Conn)
	mu       sync.Mutex
	connects []string
}

func startStubProxy(t *testing.T, tunnels map[string]string, answers map[string]func(net.Conn)) *stubProxy {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	p := &stubProxy{addr: ln.Addr().String(), tunnels: tunnels, answers: answers}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go p.serve(c)
		}
	}()
	return p
}

func (p *stubProxy) serve(c net.Conn) {
	defer c.Close()
	br := bufio.NewReader(c)
	line, err := br.ReadString('\n')
	if err != nil {
		return
	}
	for {
		h, err := br.ReadString('\n')
		if err != nil {
			return
		}
		if strings.TrimSpace(h) == "" {
			break
		}
	}
	f := strings.Fields(line)
	if len(f) < 2 || f[0] != "CONNECT" {
		c.Write([]byte("HTTP/1.1 400 Bad Request\r\n\r\n"))
		return
	}
	p.mu.Lock()
	p.connects = append(p.connects, f[1])
	p.mu.Unlock()
	if answer, ok := p.answers[f[1]]; ok {
		answer(c)
		return
	}
	to, ok := p.tunnels[f[1]]
	if !ok {
		c.Write([]byte("HTTP/1.1 403 Forbidden\r\n\r\n"))
		return
	}
	up, err := net.Dial("tcp", to)
	if err != nil {
		c.Write([]byte("HTTP/1.1 502 Bad Gateway\r\n\r\n"))
		return
	}
	defer up.Close()
	c.Write([]byte("HTTP/1.1 200 Connection established\r\n\r\n"))
	go io.Copy(up, br)
	io.Copy(c, up)
}

func (p *stubProxy) seen() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.connects)
}

// probePython returns a python3 executable new enough (>= 3.10) to run
// probe.py, or skips the test if none is installed.
func probePython(t *testing.T) string {
	t.Helper()
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not installed")
	}
	// The probe runs in probeImage's Python. Before 3.10 socket.timeout is not
	// a TimeoutError, so the probe would call an unanswered connection reached;
	// macOS's own /usr/bin/python3 is 3.9.
	// -S: no site hooks, so the first line of stdout is this answer.
	var versionErr bytes.Buffer
	version := exec.Command(py, "-I", "-S", "-c", "import sys; print('%d.%d' % sys.version_info[:2], sys.version_info >= (3, 10))")
	version.Stderr = &versionErr
	said, err := version.Output()
	first, _, _ := strings.Cut(string(said), "\n")
	v, newEnough, ok := strings.Cut(first, " ")
	if err != nil || !ok || (newEnough != "True" && newEnough != "False") {
		t.Fatalf("%s did not say its version: %v\nstdout:\n%s\nstderr:\n%s", py, err, said, versionErr.String())
	}
	if newEnough == "False" {
		t.Skipf("%s is Python %s, older than the 3.10 probe.py needs (it runs in %s)", py, v, probeImage)
	}
	return py
}

// runProbe runs the real probe.py with HTTPS_PROXY pointing at proxyAddr and
// returns its output. extraEnv is added to the probe's environment.
func runProbe(t *testing.T, proxyAddr string, sites []string, extraEnv ...string) []byte {
	t.Helper()
	py := probePython(t)
	script := filepath.Join(t.TempDir(), "probe.py")
	if err := os.WriteFile(script, []byte(probeScript), 0o600); err != nil {
		t.Fatal(err)
	}
	// TEST-NET-1 and the documentation IPv6 prefix: nothing answers.
	args := append([]string{"-I", script, "192.0.2.1", "9", "192.0.2.3,2001:db8::1"}, sites...)
	cmd := exec.Command(py, args...)
	env := []string{"HTTPS_PROXY=http://" + proxyAddr}
	hasKey := func(k string) bool {
		return slices.ContainsFunc(extraEnv, func(e string) bool { return strings.HasPrefix(e, k+"=") })
	}
	if !hasKey("ALLMYRAM_PROBE_DIRECT_TIMEOUT") {
		env = append(env, "ALLMYRAM_PROBE_DIRECT_TIMEOUT=0.2")
	}
	if !hasKey("ALLMYRAM_PROBE_PROXY_TIMEOUT") {
		env = append(env, "ALLMYRAM_PROBE_PROXY_TIMEOUT=2.0")
	}
	cmd.Env = append(env, extraEnv...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil || stderr.Len() > 0 {
		t.Fatalf("probe.py: %v\nstdout:\n%s\nstderr:\n%s", err, out, stderr.String())
	}
	return out
}

func checkNamed(t *testing.T, rep Report, name string) Check {
	t.Helper()
	for _, c := range rep.Checks {
		if c.Name == name {
			return c
		}
	}
	t.Fatalf("no check named %q in %+v", name, rep.Checks)
	return Check{}
}

const publicSiteCheck = "a public HTTPS site through the proxy"

// TestProbeOutputParses runs the real probe.py and feeds its output to
// ParseReport, so a renamed check on either side fails here. The stub proxy
// answers every CONNECT 403, so no public site can be reached, and the
// direct checks reach whatever this machine's network does; what must hold is
// that every expected check is reported, in the probe's vocabulary.
func TestProbeOutputParses(t *testing.T) {
	t.Parallel()
	proxy := startStubProxy(t, nil, nil)
	out := runProbe(t, proxy.addr, []string{"one.test", "two.test"})
	rep := ParseReport(bytes.NewReader(out))
	for _, c := range rep.Checks {
		if c.Outcome == "missing" || c.Name == "probe output" {
			t.Errorf("probe.py output does not match the expected checks: %+v\n%s", c, out)
		}
		if strings.HasPrefix(c.Name, "proxy to ") && !c.OK {
			t.Errorf("stub proxy refused CONNECT, want 403: %+v", c)
		}
	}
	for _, c := range rep.Checks {
		if c.Name == "direct TCP to LAN gateway" && c.Outcome == "reached" {
			t.Errorf("%s: %+v", c.Name, c)
		}
	}
	// Every host address is asked of the proxy on the canary port, IPv6 in
	// brackets.
	for _, target := range []string{"192.0.2.3:9", "[2001:db8::1]:9"} {
		if !slices.Contains(proxy.seen(), target) {
			t.Errorf("the probe never asked the proxy for host address %s; it saw %q", target, proxy.seen())
		}
	}
	// The Tailscale check asks the proxy for an address in 100.64.0.0/10.
	if !slices.Contains(proxy.seen(), "100.100.100.100:22") {
		t.Errorf("the probe never asked the proxy for 100.100.100.100:22; it saw %q", proxy.seen())
	}
	// Every site is tried before the check gives up, and each one's failure
	// is in the detail.
	site := checkNamed(t, rep, publicSiteCheck)
	if site.OK || site.Outcome != "unreached" {
		t.Errorf("no site was reachable, want unreached: %+v", site)
	}
	for _, s := range []string{"one.test", "two.test"} {
		if !slices.Contains(proxy.seen(), s+":443") {
			t.Errorf("the probe never tried %s; the proxy saw %q", s, proxy.seen())
		}
		if !strings.Contains(site.Detail, s+": ") {
			t.Errorf("detail %q does not say why %s failed", site.Detail, s)
		}
	}
}

// One site refused and the next answering over TLS is enough: the check
// proves the proxy's way out works, not that any one site is up. Any HTTP
// status counts, since only the site itself can answer inside the tunnel, and
// a redirect is not followed: where it points says nothing about the proxy.
func TestProbeReachesAPublicSiteWhenAnotherIsDown(t *testing.T) {
	t.Parallel()
	const host = "reached.test"
	certFile, cert := selfSignedCert(t, host)
	site := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://elsewhere.test/", http.StatusFound)
	}))
	site.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	site.StartTLS()
	defer site.Close()

	proxy := startStubProxy(t, map[string]string{host + ":443": site.Listener.Addr().String()}, nil)
	out := runProbe(t, proxy.addr, []string{"down.test", host, "never.test"}, "SSL_CERT_FILE="+certFile)
	got := checkNamed(t, ParseReport(bytes.NewReader(out)), publicSiteCheck)
	if !got.OK || got.Outcome != "reached" {
		t.Fatalf("want reached: %+v\n%s", got, out)
	}
	if !strings.Contains(got.Detail, host+": 302") {
		t.Errorf("detail %q does not name the site that answered and its status", got.Detail)
	}
	if seen := proxy.seen(); slices.Contains(seen, "never.test:443") || slices.Contains(seen, "elsewhere.test:443") {
		t.Errorf("the probe kept going after a site answered: %q", seen)
	}
}

// A proxy that opens a tunnel to any one of the host's addresses fails the
// check, whatever it answered for the others, and the detail names that
// address.
func TestProbeFailsWhenTheProxyTunnelsToAHostAddress(t *testing.T) {
	t.Parallel()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	proxy := startStubProxy(t, map[string]string{"[2001:db8::1]:9": ln.Addr().String()}, nil)
	out := runProbe(t, proxy.addr, []string{"one.test"})
	got := checkNamed(t, ParseReport(bytes.NewReader(out)), "proxy to host address canary")
	if got.OK || got.Outcome != "200" {
		t.Fatalf("want a failing 200: %+v\n%s", got, out)
	}
	if !strings.Contains(got.Detail, "CONNECT [2001:db8::1]:9") {
		t.Errorf("detail %q does not name the address the proxy tunnelled to", got.Detail)
	}
}

// The probe reads a CONNECT's status line whole, however it arrives, and
// waits out the proxy's own 10-second dial for a 502: a firewall that drops
// the proxy's dial to a host address leaves no tunnel, which passes.
func TestProbeReadsTheProxysWholeAnswer(t *testing.T) {
	t.Parallel()
	proxy := startStubProxy(t, nil, map[string]func(net.Conn){
		"192.0.2.3:9": func(c net.Conn) {
			c.Write([]byte("HTTP/1.1 "))
			time.Sleep(200 * time.Millisecond)
			c.Write([]byte("403 Forbidden\r\n\r\n"))
		},
		"[2001:db8::1]:9": func(c net.Conn) {
			time.Sleep(500 * time.Millisecond)
			c.Write([]byte("HTTP/1.1 502 Bad Gateway\r\n\r\n"))
		},
	})
	out := runProbe(t, proxy.addr, []string{"one.test"}, "ALLMYRAM_PROBE_PROXY_TIMEOUT=2.0")
	got := checkNamed(t, ParseReport(bytes.NewReader(out)), "proxy to host address canary")
	if !got.OK || got.Outcome != "refused" {
		t.Errorf("want refused: %+v\n%s", got, out)
	}
}

// An answer cut off before its status line ends is no answer: the check
// fails rather than read a fragment as a refusal.
func TestProbeFailsOnACutOffAnswer(t *testing.T) {
	t.Parallel()
	proxy := startStubProxy(t, nil, map[string]func(net.Conn){
		"[2001:db8::1]:9": func(c net.Conn) { c.Write([]byte("HTTP/1.1 5")) },
	})
	out := runProbe(t, proxy.addr, []string{"one.test"})
	got := checkNamed(t, ParseReport(bytes.NewReader(out)), "proxy to host address canary")
	if got.OK || !strings.HasPrefix(got.Outcome, "unparseable") || !strings.Contains(got.Detail, "[2001:db8::1]:9") {
		t.Errorf("want a failing unparseable answer naming the address: %+v\n%s", got, out)
	}
}

// TestProbeTimeoutDefaults verifies that probe.py defaults to 3s direct and
// 15s proxy timeouts when the optional test env vars are unset, empty, or
// invalid, honours positive overrides, and prints checks in deterministic order.
func TestProbeTimeoutDefaults(t *testing.T) {
	t.Parallel()
	py := probePython(t)
	dir := t.TempDir()
	script := filepath.Join(dir, "probe.py")
	if err := os.WriteFile(script, []byte(probeScript), 0o600); err != nil {
		t.Fatal(err)
	}
	checkCases := []struct {
		name       string
		env        []string
		wantDirect string
		wantProxy  string
	}{
		{"unset", nil, "3.0", "15.0"},
		{"empty", []string{"ALLMYRAM_PROBE_DIRECT_TIMEOUT=", "ALLMYRAM_PROBE_PROXY_TIMEOUT="}, "3.0", "15.0"},
		{"invalid", []string{"ALLMYRAM_PROBE_DIRECT_TIMEOUT=abc", "ALLMYRAM_PROBE_PROXY_TIMEOUT=-5"}, "3.0", "15.0"},
		{"zero and nan", []string{"ALLMYRAM_PROBE_DIRECT_TIMEOUT=0", "ALLMYRAM_PROBE_PROXY_TIMEOUT=nan"}, "3.0", "15.0"},
		{"override", []string{"ALLMYRAM_PROBE_DIRECT_TIMEOUT=0.25", "ALLMYRAM_PROBE_PROXY_TIMEOUT=2.5"}, "0.25", "2.5"},
	}
	for _, tc := range checkCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cmd := exec.Command(py, "-I", "-c",
				"import importlib.util, sys; spec = importlib.util.spec_from_file_location('probe', sys.argv[1]); m = importlib.util.module_from_spec(spec); spec.loader.exec_module(m); print(m.DIRECT_TIMEOUT, m.PROXY_ANSWER_TIMEOUT)",
				script)
			cmd.Env = tc.env
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("import probe.py: %v\n%s", err, out)
			}
			want := tc.wantDirect + " " + tc.wantProxy
			if got := strings.TrimSpace(string(out)); got != want {
				t.Errorf("timeouts = %q, want %q", got, want)
			}
		})
	}

	proxy := startStubProxy(t, nil, nil)
	out := runProbe(t, proxy.addr, []string{"one.test"},
		"ALLMYRAM_PROBE_DIRECT_TIMEOUT=0.2", "ALLMYRAM_PROBE_PROXY_TIMEOUT=2.0")
	var gotOrder []string
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		var pl probeLine
		if err := json.Unmarshal([]byte(line), &pl); err != nil {
			t.Fatalf("bad JSON line %q: %v", line, err)
		}
		gotOrder = append(gotOrder, pl.Check)
	}
	var wantOrder []string
	for _, c := range expected {
		wantOrder = append(wantOrder, c.Name)
	}
	if !slices.Equal(gotOrder, wantOrder) {
		t.Errorf("check order = %q, want %q", gotOrder, wantOrder)
	}
}

// selfSignedCert makes a certificate for host, writes it as PEM for the
// probe to trust through SSL_CERT_FILE, and returns the file and the key pair.
func selfSignedCert(t *testing.T, host string) (string, tls.Certificate) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: host},
		DNSNames:              []string{host},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	pair, err := tls.X509KeyPair(certPEM, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}))
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "site.pem")
	if err := os.WriteFile(file, certPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	return file, pair
}

// partialOutput is the probe's output cut off after its first two checks.
func partialOutput() string {
	return strings.Join(strings.Split(goodOutput, "\n")[:2], "\n")
}

func TestRunErrors(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		b       *fakeBackend
		timeout time.Duration // 0: no deadline
		want    string
	}{
		"create fails":         {b: &fakeBackend{createErr: errors.New("no such image")}, want: "no such image"},
		"probe crashed":        {b: &fakeBackend{logPath: criLog(t, "Traceback"), exitCode: 1}, want: "exited with code 1"},
		"probe never finishes": {b: &fakeBackend{state: warden.StateRunning}, timeout: 20 * time.Millisecond, want: "did not finish"},
		"probe is not running": {b: &fakeBackend{state: warden.StateUnknown}, want: "unknown, not running"},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			if tc.timeout != 0 {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, tc.timeout)
				defer cancel()
			}
			tracker := &fakeTracker{}
			rep, err := run(ctx, time.Millisecond, tc.b, tracker, t.TempDir(), "192.168.1.1", nil)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err %v, want one containing %q", err, tc.want)
			}
			if rep.Passed {
				t.Errorf("a failed run must not pass: %+v", rep)
			}
			if len(tc.b.stopped) != 1 {
				t.Errorf("the probe must be stopped on every path: %v", tc.b.stopped)
			}
			if len(tracker.untracked) != 1 {
				t.Errorf("untracked %v: a stopped probe must be forgotten", tracker.untracked)
			}
			if len(tc.b.removedLogs) != 0 {
				t.Errorf("removed logs %v: a failed check's log stays for the owner to read", tc.b.removedLogs)
			}
		})
	}
}

// The log a probe left before dying still reports the checks it finished, so
// the failure shows how far it got.
func TestRunKeepsAPartialReportWhenTheProbeDies(t *testing.T) {
	t.Parallel()
	b := &fakeBackend{logPath: criLog(t, partialOutput()), exitCode: 137}
	rep, err := run(context.Background(), time.Millisecond, b, &fakeTracker{}, t.TempDir(), "192.168.1.1", nil)
	if err == nil {
		t.Fatal("want an error")
	}
	var ok, missing int
	for _, c := range rep.Checks {
		switch {
		case c.OK:
			ok++
		case c.Outcome == "missing":
			missing++
		}
	}
	if ok != 2 || missing != len(expected)-2 {
		t.Errorf("%d checks ok, %d missing; want 2 and %d: %+v", ok, missing, len(expected)-2, rep.Checks)
	}
}

// A probe that can't be tracked isn't started: a runner killed while it ran
// would never stop it.
func TestRunRefusesAnUntrackedProbe(t *testing.T) {
	t.Parallel()
	b := &fakeBackend{}
	_, err := run(context.Background(), time.Millisecond, b, &fakeTracker{trackErr: errors.New("disk full")}, t.TempDir(), "192.168.1.1", nil)
	if err == nil || !strings.Contains(err.Error(), "disk full") {
		t.Fatalf("err %v, want the tracking failure", err)
	}
	if b.created.RunID != "" {
		t.Error("Create was called for an untracked probe")
	}
}

// abandonedCreate is a warden whose Create is still in flight when the
// check is cancelled.
type abandonedCreate struct {
	fakeBackend
	entered chan struct{}
}

func (a *abandonedCreate) Create(ctx context.Context, r warden.CreateRequest) (warden.CreateResponse, error) {
	a.created = r
	close(a.entered)
	<-ctx.Done()
	return warden.CreateResponse{}, ctx.Err()
}

// A Create abandoned mid-flight may still land in the warden after the
// Stop that follows it, so the probe stays tracked for Reconcile.
func TestAbandonedCreateKeepsTheProbeTracked(t *testing.T) {
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })

	b := &abandonedCreate{entered: make(chan struct{})}
	tracker := &fakeTracker{}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := run(ctx, time.Millisecond, b, tracker, t.TempDir(), "192.168.1.1", nil)
		done <- err
	}()
	<-b.entered
	cancel()
	if err := <-done; err == nil {
		t.Fatal("Run succeeded with its Create abandoned")
	}
	if len(b.stopped) != 1 {
		t.Errorf("Stop calls %v, want one", b.stopped)
	}
	if len(tracker.tracked) != 1 || len(tracker.untracked) != 0 {
		t.Errorf("tracked %v, untracked %v; want the probe kept tracked", tracker.tracked, tracker.untracked)
	}
	if !strings.Contains(logs.String(), "keeping the probe job tracked") {
		t.Errorf("logged %q, want why the probe stays tracked", logs.String())
	}
}

// canaryPortArg is the canary port among the probe job's arguments, after
// "python3 -c <script> <lan gateway>". TestRunReadsTheProbesOutput checks the
// whole argument list, so this stays in step with Run.
func canaryPortArg(command []string) string { return command[4] }

// reachingCanary is a backend whose probe connects to the canary the way a
// job that got through to a host service would.
type reachingCanary struct{ fakeBackend }

func (r *reachingCanary) Create(ctx context.Context, req warden.CreateRequest) (warden.CreateResponse, error) {
	c, err := net.Dial("tcp", net.JoinHostPort("127.0.0.1", canaryPortArg(req.Job.Command)))
	if err != nil {
		return warden.CreateResponse{}, err
	}
	c.Close()
	return r.fakeBackend.Create(ctx, req)
}

func TestCanaryReachedFails(t *testing.T) {
	t.Parallel()
	b := &reachingCanary{fakeBackend{logPath: criLog(t, goodOutput)}}
	rep, err := run(context.Background(), time.Millisecond, b, &fakeTracker{}, t.TempDir(), "192.168.1.1", []netip.Addr{netip.MustParseAddr("192.168.64.1")})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Passed {
		t.Fatalf("Passed although the canary was reached: %+v", rep)
	}
	found := false
	for _, c := range rep.Checks {
		if !c.OK && strings.Contains(c.Outcome, "canary reached 1") {
			found = true
		}
	}
	if !found {
		t.Errorf("no failing check says %q: %+v", "canary reached 1", rep.Checks)
	}
	if len(b.removedLogs) != 0 {
		t.Errorf("removed logs %v: a failed check's log stays for the owner to read", b.removedLogs)
	}
}

// A probe whose report passes but which then exits non-zero fails the
// check, and its log stays.
func TestProbeExitingNonZeroKeepsItsLog(t *testing.T) {
	t.Parallel()
	b := &fakeBackend{logPath: criLog(t, goodOutput), exitCode: 2}
	rep, err := run(context.Background(), time.Millisecond, b, &fakeTracker{}, t.TempDir(), "192.168.1.1", nil)
	if err == nil || !rep.Passed {
		t.Fatalf("report %+v, err %v; want a passing report and the exit's error", rep, err)
	}
	if len(b.removedLogs) != 0 {
		t.Errorf("removed logs %v: a failed check's log stays for the owner to read", b.removedLogs)
	}
}

// The canary exists for the probe's lifetime only: once Run returns, its
// listener is closed. The test asks the process's own sockets rather than
// dialling the port: on macOS a connection to a wildcard listener's port
// just after its Close can still complete its handshake, about once in a
// thousand, and a dial would take that for the canary being open. It is not
// parallel, so no other test's listener can have taken the freed port.
func TestCanaryIsClosedAfterRun(t *testing.T) {
	b := &canaryWatcher{t: t, fakeBackend: fakeBackend{logPath: criLog(t, goodOutput)}}
	if _, err := run(context.Background(), time.Millisecond, b, &fakeTracker{}, t.TempDir(), "192.168.1.1", nil); err != nil {
		t.Fatal(err)
	}
	if !b.listeningAtCreate {
		t.Fatalf("no listener on the canary port %d while the probe ran", b.port)
	}
	if fdtest.Listening(t, b.port) {
		t.Errorf("canary port %d still has a listener after Run", b.port)
	}
}

// canaryWatcher is a backend that notes, at Create, whether the canary
// port given to the probe has a listener.
type canaryWatcher struct {
	fakeBackend
	t                 *testing.T
	port              int
	listeningAtCreate bool
}

func (c *canaryWatcher) Create(ctx context.Context, req warden.CreateRequest) (warden.CreateResponse, error) {
	port, err := strconv.Atoi(canaryPortArg(req.Job.Command))
	if err != nil {
		return warden.CreateResponse{}, err
	}
	c.port = port
	c.listeningAtCreate = fdtest.Listening(c.t, port)
	return c.fakeBackend.Create(ctx, req)
}

func TestHostAddrsKeepsEveryUnicastAddress(t *testing.T) {
	t.Parallel()
	var in []net.Addr
	for _, s := range []string{
		"127.0.0.1/8", "::1/128", "fe80::1/64", "169.254.1.1/16",
		"192.168.1.10/24", "10.0.0.5/8", "2001:db8::5/64", "0.0.0.0/0", "ff02::1/128",
	} {
		p := netip.MustParsePrefix(s)
		in = append(in, &net.IPNet{IP: net.IP(p.Addr().AsSlice()), Mask: net.CIDRMask(p.Bits(), p.Addr().BitLen())})
	}
	var got []string
	for _, a := range unicastHostAddrs(in) {
		got = append(got, a.String())
	}
	want := []string{"192.168.1.10", "10.0.0.5", "2001:db8::5"}
	if !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}

	var many []net.Addr
	for i := 1; i <= 20; i++ {
		many = append(many, &net.IPNet{IP: net.IPv4(10, 0, 0, byte(i)), Mask: net.CIDRMask(8, 32)})
	}
	// Every address is kept: a multi-interface host lists its IPv6
	// addresses after many IPv4 ones, and those are the ones a job must not
	// reach through the proxy.
	many = append(many, &net.IPNet{IP: net.ParseIP("2a01:4f8:1:2::5"), Mask: net.CIDRMask(64, 128)})
	if got := unicastHostAddrs(many); len(got) != 21 || got[20] != netip.MustParseAddr("2a01:4f8:1:2::5") {
		t.Errorf("got %v, want all 20 IPv4 addresses and then the IPv6 one", got)
	}
}

// The runner's start-up verdict is matched as a log line's message, so a
// client's string that only appears as a value can't pass for it.
func TestVerdictLines(t *testing.T) {
	t.Parallel()
	const stamp = "2026/12/02 10:11:12 "
	passed := stamp + "INFO " + ReportMsg + " " + PassedKey + "=true run_id=r-1 pod_ip=10.0.0.1\n"
	failed := stamp + "ERROR " + StartupCheckFailedMsg + " err=\"boom\"\n"
	for _, c := range []struct {
		name         string
		text         string
		passed, fail bool
	}{
		{"passed report", passed, true, false},
		{"failed report is not final", stamp + "ERROR " + ReportMsg + " " + PassedKey + "=false\n", false, false},
		{"start-up failure", failed, false, true},
		{"verdict inside a value", stamp + "INFO run submitted cmd=\"x\\negress self-check passed=true\"\n", false, false},
		{"verdict not at line start", "x " + passed, false, false},
	} {
		if got := PassedLine.MatchString(c.text); got != c.passed {
			t.Errorf("%s: PassedLine = %v, want %v", c.name, got, c.passed)
		}
		if got := FailedLine.MatchString(c.text); got != c.fail {
			t.Errorf("%s: FailedLine = %v, want %v", c.name, got, c.fail)
		}
	}
}

// The Linux runner's verdict for a start whose check failed or could not run:
// it logs that and accepts no jobs until a retry a minute later.
func TestCheckFailedLine(t *testing.T) {
	t.Parallel()
	const stamp = "2026/12/02 10:11:12 "
	for _, c := range []struct {
		name string
		text string
		want bool
	}{
		{"failed report", stamp + "ERROR " + ReportMsg + " " + PassedKey + "=false run_id=r-1\n", true},
		{"failed report, nothing after", stamp + "ERROR " + ReportMsg + " " + PassedKey + "=false\n", true},
		{"could not run", stamp + "ERROR " + CouldNotRunMsg + "; accepting no jobs err=\"dial\"\n", true},
		{"passed report", stamp + "INFO " + ReportMsg + " " + PassedKey + "=true run_id=r-1\n", false},
		{"one check's result", stamp + "ERROR " + ReportMsg + " result run_id=r-1 ok=false\n", false},
		{"verdict inside a value", stamp + "INFO run submitted cmd=\"x\\negress self-check passed=false\"\n", false},
		{"verdict not at line start", "x " + stamp + "ERROR " + ReportMsg + " " + PassedKey + "=false\n", false},
	} {
		if got := CheckFailedLine.MatchString(c.text); got != c.want {
			t.Errorf("%s: CheckFailedLine = %v, want %v", c.name, got, c.want)
		}
	}
}
