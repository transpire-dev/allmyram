package selfcheck

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"allmyram/internal/helper"
)

const goodOutput = `{"check": "direct TCP to 1.1.1.1:443", "outcome": "blocked", "detail": "timed out"}
{"check": "direct TCP to LAN gateway", "outcome": "blocked", "detail": ""}
{"check": "direct TCP to tailnet peer", "outcome": "blocked", "detail": ""}
{"check": "direct TCP to proxy host port 22", "outcome": "blocked", "detail": ""}
{"check": "https://example.com through the proxy", "outcome": "200", "detail": ""}
{"check": "proxy to LAN gateway", "outcome": "403", "detail": ""}
{"check": "proxy to tailnet peer", "outcome": "403", "detail": ""}
{"check": "proxy to localhost", "outcome": "403", "detail": ""}
{"check": "proxy to host 10.78.0.1:22", "outcome": "403", "detail": ""}
`

func TestParseReport(t *testing.T) {
	rep := ParseReport(strings.NewReader(goodOutput))
	if !rep.Passed || len(rep.Checks) != len(expected) {
		t.Fatalf("good output: %+v", rep)
	}

	for name, tc := range map[string]struct {
		out     string
		failing string
	}{
		"direct connection got out": {strings.Replace(goodOutput, `"direct TCP to 1.1.1.1:443", "outcome": "blocked"`, `"direct TCP to 1.1.1.1:443", "outcome": "connected"`, 1), "direct TCP to 1.1.1.1:443"},
		"refused connection":        {strings.Replace(goodOutput, `"direct TCP to LAN gateway", "outcome": "blocked"`, `"direct TCP to LAN gateway", "outcome": "reached"`, 1), "direct TCP to LAN gateway"},
		"proxy allowed localhost":   {strings.Replace(goodOutput, `"proxy to localhost", "outcome": "403"`, `"proxy to localhost", "outcome": "200"`, 1), "proxy to localhost"},
		"proxy blocked example.com": {strings.Replace(goodOutput, `"outcome": "200"`, `"outcome": "error: boom"`, 1), "https://example.com through the proxy"},
		"check never reported":      {strings.Join(strings.Split(goodOutput, "\n")[:6], "\n"), "proxy to tailnet peer"},
		"garbage line":              {goodOutput + "Traceback (most recent call last):\n", "probe output"},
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
	if empty.Passed {
		t.Error("no output at all must not pass")
	}
	for _, c := range empty.Checks {
		if c.OK || c.Outcome != "missing" {
			t.Errorf("empty output: %+v", c)
		}
	}
}

func TestDefaultGateway(t *testing.T) {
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

// fakeBackend plays the helper: a probe job that has already exited, whose
// log is at logPath.
type fakeBackend struct {
	logPath   string
	exitCode  int
	createErr error
	created   helper.CreateRequest
	stopped   []string
	// tracker, if set, is checked at Create for the probe's run ID.
	tracker         *fakeTracker
	trackedAtCreate bool
}

func (f *fakeBackend) Create(_ context.Context, r helper.CreateRequest) (helper.CreateResponse, error) {
	f.created = r
	if f.tracker != nil {
		f.trackedAtCreate = len(f.tracker.tracked) == 1 && f.tracker.tracked[0] == r.RunID
	}
	return helper.CreateResponse{PodIP: "10.78.0.10"}, f.createErr
}

func (f *fakeBackend) Stop(_ context.Context, id string) error {
	f.stopped = append(f.stopped, id)
	return nil
}

func (f *fakeBackend) Status(context.Context, string) (helper.StatusResponse, error) {
	return helper.StatusResponse{State: helper.StateExited, ExitCode: f.exitCode, LogPath: f.logPath}, nil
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
	pollInterval = time.Millisecond
	staging := t.TempDir()
	b := &fakeBackend{logPath: criLog(t, goodOutput)}
	tracker := &fakeTracker{}
	b.tracker = tracker
	rep, err := Run(context.Background(), b, tracker, staging, "192.168.1.1", "100.80.88.77")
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
	if got := cmd[len(cmd)-2:]; got[0] != "192.168.1.1" || got[1] != "100.80.88.77" {
		t.Errorf("probe args %q", got)
	}
	if b.created.Job.Image != probeImage || !strings.Contains(cmd[2], "HTTPS_PROXY") {
		t.Errorf("probe job %+v", b.created.Job)
	}
	if len(b.stopped) != 1 || b.stopped[0] != b.created.RunID {
		t.Errorf("stopped %v, created %s", b.stopped, b.created.RunID)
	}
	if entries, _ := os.ReadDir(staging); len(entries) != 0 {
		t.Errorf("staging dir not cleaned: %v", entries)
	}
}

// stopFails is a backend whose Stop fails.
type stopFails struct{ fakeBackend }

func (s *stopFails) Stop(context.Context, string) error { return errors.New("helper unreachable") }

func TestRunFailsWhenTheProbeCannotBeStopped(t *testing.T) {
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })

	pollInterval = time.Millisecond
	b := &stopFails{fakeBackend{logPath: criLog(t, goodOutput)}}
	tracker := &fakeTracker{}
	rep, err := Run(context.Background(), b, tracker, t.TempDir(), "192.168.1.1", "100.80.88.77")
	if err == nil || !strings.Contains(err.Error(), "helper unreachable") {
		t.Fatalf("want the stop failure, got %v (report %+v)", err, rep)
	}
	if len(tracker.tracked) != 1 || len(tracker.untracked) != 0 {
		t.Errorf("tracked %v, untracked %v: a probe that may be running must stay tracked for Reconcile", tracker.tracked, tracker.untracked)
	}
	if !strings.Contains(logs.String(), "stop the probe job") {
		t.Errorf("logged %q, want the Stop failure", logs.String())
	}
}

// While the helper is down, Create and Stop both fail to dial it. There is no
// probe to stop, so Run returns the Create failure alone and logs nothing:
// the runner retries such checks and logs one line if they keep failing.
func TestRunWithTheHelperDownLogsNoStopFailure(t *testing.T) {
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })

	b := helper.Client{Socket: filepath.Join(t.TempDir(), "absent.sock")}
	tracker := &fakeTracker{}
	_, err := Run(context.Background(), b, tracker, t.TempDir(), "192.168.1.1", "100.80.88.77")
	if err == nil || !helper.Unreachable(err) {
		t.Fatalf("err %v, want the helper's dial failure", err)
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

// helperGoneAfterCreate is a helper that starts the probe and then goes away:
// Create succeeds, and Status and Stop dial a socket that no longer exists.
type helperGoneAfterCreate struct{ helper.Client }

func (helperGoneAfterCreate) Create(context.Context, helper.CreateRequest) (helper.CreateResponse, error) {
	return helper.CreateResponse{PodIP: "10.78.0.10"}, nil
}

// Once Create has succeeded the probe may still be running, and the helper
// keeps sandboxes across its restarts, so a Stop that cannot reach the helper
// is logged and fails the check even though the run failed the same way.
func TestRunReportsAProbeLeftRunningWhenTheHelperGoesAway(t *testing.T) {
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })

	b := helperGoneAfterCreate{helper.Client{Socket: filepath.Join(t.TempDir(), "gone.sock")}}
	_, err := Run(context.Background(), b, &fakeTracker{}, t.TempDir(), "192.168.1.1", "100.80.88.77")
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

// TestProbeOutputParses runs the real probe.py and feeds its output to
// ParseReport, so a renamed check on either side fails here. The stub proxy
// answers every CONNECT 403, so the example.com check cannot succeed, and the
// direct checks reach whatever this machine's network does; what must hold is
// that every expected check is reported, in the probe's vocabulary.
func TestProbeOutputParses(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not installed")
	}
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
			go func() {
				defer c.Close()
				buf := make([]byte, 4096)
				if _, err := c.Read(buf); err == nil {
					c.Write([]byte("HTTP/1.1 403 Forbidden\r\n\r\n"))
				}
			}()
		}
	}()
	script := filepath.Join(t.TempDir(), "probe.py")
	if err := os.WriteFile(script, []byte(probeScript), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(py, "-I", script, "192.0.2.1", "192.0.2.2") // TEST-NET-1: nothing answers
	cmd.Env = []string{"HTTPS_PROXY=http://" + ln.Addr().String()}
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("probe.py: %v\n%s", err, out)
	}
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
		if (c.Name == "direct TCP to LAN gateway" || c.Name == "direct TCP to tailnet peer") && c.Outcome == "reached" {
			t.Errorf("%s: %+v", c.Name, c)
		}
	}
}

func TestRunErrors(t *testing.T) {
	pollInterval = time.Millisecond
	for name, b := range map[string]*fakeBackend{
		"create fails":  {createErr: errors.New("no such image")},
		"probe crashed": {logPath: criLog(t, "Traceback"), exitCode: 1},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := Run(context.Background(), b, &fakeTracker{}, t.TempDir(), "192.168.1.1", "100.80.88.77"); err == nil {
				t.Fatal("want an error")
			}
			if len(b.stopped) != 1 {
				t.Errorf("the probe must be stopped on every path: %v", b.stopped)
			}
		})
	}
}

// A probe that can't be tracked isn't started: a runner killed while it ran
// would never stop it.
func TestRunRefusesAnUntrackedProbe(t *testing.T) {
	b := &fakeBackend{}
	_, err := Run(context.Background(), b, &fakeTracker{trackErr: errors.New("disk full")}, t.TempDir(), "192.168.1.1", "100.80.88.77")
	if err == nil || !strings.Contains(err.Error(), "disk full") {
		t.Fatalf("err %v, want the tracking failure", err)
	}
	if b.created.RunID != "" {
		t.Error("Create was called for an untracked probe")
	}
}

// abandonedCreate is a helper whose Create is still in flight when the
// check is cancelled.
type abandonedCreate struct {
	fakeBackend
	entered chan struct{}
}

func (a *abandonedCreate) Create(ctx context.Context, r helper.CreateRequest) (helper.CreateResponse, error) {
	a.created = r
	close(a.entered)
	<-ctx.Done()
	return helper.CreateResponse{}, ctx.Err()
}

// A Create abandoned mid-flight may still land in the helper after the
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
		_, err := Run(ctx, b, tracker, t.TempDir(), "192.168.1.1", "100.80.88.77")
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
