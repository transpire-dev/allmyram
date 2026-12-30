// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package limavm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"allmyram.org/internal/runner"
	"allmyram.org/internal/selfcheck"
	"allmyram.org/internal/warden"
	"allmyram.org/job"
)

var (
	_ Machine           = (*VM)(nil)
	_ runner.Backend    = (*Backend)(nil)
	_ runner.LogRemover = (*Backend)(nil)
	_ selfcheck.Backend = (*Backend)(nil)
	_ selfcheck.Backend = WardenView{}
)

// events is the order in which the machine, the check and the warden were
// called, shared by all three.
type events struct {
	mu   sync.Mutex
	list []string
}

func (e *events) add(s string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.list = append(e.list, s)
}

// take returns the events since the last take and forgets them.
func (e *events) take() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	l := e.list
	e.list = nil
	return l
}

// machine is a Machine that keeps Lima's state rules: Start of a running VM
// and Stop of one that isn't running change nothing.
type machine struct {
	ev *events
	mu sync.Mutex
	st State
	// stopGate, if set, holds Stop until it is closed; stopEntered is closed
	// when Stop begins waiting on it.
	stopGate    chan struct{}
	stopEntered chan struct{}
	// stopFailures is how many Stops fail before one works.
	stopFailures int
	// unboundedStops counts Stops whose ctx had no deadline.
	unboundedStops int
}

func (m *machine) State(context.Context) (State, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.st, nil
}

func (m *machine) Start(context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ev.add("Start")
	m.st = Running
	return nil
}

func (m *machine) Stop(ctx context.Context) error {
	m.mu.Lock()
	gate, entered := m.stopGate, m.stopEntered
	m.mu.Unlock()
	if gate != nil {
		close(entered)
		<-gate
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := ctx.Deadline(); !ok {
		m.unboundedStops++
	}
	if m.stopFailures > 0 {
		m.stopFailures--
		m.ev.add("Stop failed")
		return errors.New("limactl stop: exit status 1")
	}
	m.ev.add("Stop")
	if m.st == Running {
		m.st = Stopped
	}
	return nil
}

func (m *machine) Rebuild(context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ev.add("Rebuild")
	m.st = Running
	return nil
}

func (m *machine) state() State {
	s, _ := m.State(context.Background())
	return s
}

// wardenServer answers Plan 1's warden protocol on a unix socket: one JSON
// request and one JSON response per connection. It records each request with
// the machine's state when it arrived.
type wardenServer struct {
	socket string
	ev     *events
	m      *machine
	mu     sync.Mutex
	status map[string]warden.StatusResponse
	// artifactsGate, if set, holds each Artifacts call until it is
	// closed; artifactsEntered is closed when one arrives.
	artifactsGate, artifactsEntered chan struct{}
	// dialCheck is the answer to every DialCheck.
	dialCheck warden.DialCheckResponse
}

func startWardenServer(t *testing.T, ev *events, m *machine) *wardenServer {
	t.Helper()
	// t.TempDir is too long under macOS's /var/folders for a unix socket.
	dir, err := os.MkdirTemp("/tmp", "limavmh")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	s := &wardenServer{socket: filepath.Join(dir, "warden.sock"), ev: ev, m: m, status: map[string]warden.StatusResponse{}}
	l, err := net.Listen("unix", s.socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			go s.serve(conn)
		}
	}()
	return s
}

func (s *wardenServer) setStatus(runID string, st warden.StatusResponse) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.status[runID] = st
}

func (s *wardenServer) serve(conn net.Conn) {
	defer conn.Close()
	var req struct {
		Create      *warden.CreateRequest
		Stop        *warden.StopRequest
		Status      *warden.StatusRequest
		Start       *warden.StartRequest
		Healthcheck *warden.HealthcheckRequest
		Probe       *warden.ProbeRequest
		Artifacts   *warden.ArtifactsRequest
		RemoveLogs  *warden.RemoveLogsRequest
		Dial        *warden.DialRequest
		DialCheck   *warden.DialCheckRequest
	}
	if err := json.NewDecoder(conn).Decode(&req); err != nil {
		return
	}
	var resp any
	switch {
	case req.Create != nil:
		s.ev.add(fmt.Sprintf("warden.Create %s (VM %s)", req.Create.RunID, s.m.state()))
		resp = warden.CreateResponse{PodIP: "10.78.0.2"}
	case req.Stop != nil:
		s.ev.add(fmt.Sprintf("warden.Stop %s (VM %s)", req.Stop.RunID, s.m.state()))
		resp = testStopResponse()
	case req.Status != nil:
		s.ev.add(fmt.Sprintf("warden.Status %s (VM %s)", req.Status.RunID, s.m.state()))
		s.mu.Lock()
		st, ok := s.status[req.Status.RunID]
		s.mu.Unlock()
		if !ok {
			st = warden.StatusResponse{State: warden.StateUnknown}
		}
		resp = st
	case req.Start != nil:
		s.ev.add(fmt.Sprintf("warden.Start %s %s (VM %s)", req.Start.RunID, req.Start.Container, s.m.state()))
		resp = warden.StartResponse{}
		if req.Start.Container == "refused" {
			resp = testStartRefusal
		}
	case req.Healthcheck != nil:
		s.ev.add(fmt.Sprintf("warden.Healthcheck %s %s (VM %s)", req.Healthcheck.RunID, req.Healthcheck.Service, s.m.state()))
		resp = testHealthcheck
	case req.Probe != nil:
		s.ev.add(fmt.Sprintf("warden.Probe %s walk=%v (VM %s)", req.Probe.RunID, req.Probe.Walk, s.m.state()))
		resp = testProbe
	case req.Artifacts != nil:
		s.ev.add(fmt.Sprintf("warden.Artifacts %s discard=%v (VM %s)", req.Artifacts.RunID, req.Artifacts.Discard, s.m.state()))
		s.mu.Lock()
		gate, entered := s.artifactsGate, s.artifactsEntered
		s.mu.Unlock()
		if gate != nil {
			close(entered)
			<-gate
		}
		resp = testArtifacts
		if req.Artifacts.Discard {
			resp = testArtifactsRefusal
		}
	case req.RemoveLogs != nil:
		s.ev.add(fmt.Sprintf("warden.RemoveLogs %s (VM %s)", req.RemoveLogs.RunID, s.m.state()))
		resp = warden.RemoveLogsResponse{}
	case req.Dial != nil:
		s.ev.add(fmt.Sprintf("warden.Dial %s %d (VM %s)", req.Dial.RunID, req.Dial.Port, s.m.state()))
		if req.Dial.Port != testServedPort {
			resp = testDialRefusal
			break
		}
		_ = json.NewEncoder(conn).Encode(warden.DialResponse{})
		_, _ = conn.Write([]byte(testPodBytes))
		return
	case req.DialCheck != nil:
		s.ev.add(fmt.Sprintf("warden.DialCheck (VM %s)", s.m.state()))
		s.mu.Lock()
		resp = s.dialCheck
		s.mu.Unlock()
	}
	_ = json.NewEncoder(conn).Encode(resp)
}

// testHealthcheck is what the fake warden answers to every Healthcheck.
var testHealthcheck = warden.HealthcheckResponse{Output: "no response", LogTail: "starting\n"}

// testProbe is what the fake warden answers to every Probe.
var testProbe = warden.ProbeResponse{TmpBytes: 7, OverlayBytes: 9, Largest: []warden.ProbeDir{{Path: "/tmp/x", Bytes: 7}}}

// testArtifacts is the fake warden's answer to an Artifacts call that
// archives.
var testArtifacts = warden.ArtifactsResponse{Files: 2, PlaintextBytes: 11, Skipped: 1}

// testArtifactsRefusal is the fake warden's answer to an Artifacts call
// that discards: a refusal, so the passthrough's handling of one is seen.
var testArtifactsRefusal = warden.ArtifactsResponse{Error: "warden: run r-0000000000000001: artifacts already archived"}

// testStartRefusal is the fake warden's answer to a Start of the container
// "refused".
var testStartRefusal = warden.StartResponse{Error: "the run's sandbox is gone", Detail: "a detail for the client"}

// testServedPort is the one port of any run the fake warden connects to; the
// stream is then testPodBytes and its end. A Dial of any other port gets
// testDialRefusal.
const (
	testServedPort = 8000
	testPodBytes   = "hello from the pod"
)

var testDialRefusal = warden.DialResponse{Error: "warden: connection refused", Detail: "nothing is listening"}

// testStopUsage is the final usage the fake warden reports on every Stop.
var testStopUsage = warden.Usage{MemoryPeak: 3 << 20, MemoryCurrent: 1 << 20, CPUUsec: 4200}

// testStopResponse is the fake warden's answer to every Stop: the final
// usage, and that the job's container started.
func testStopResponse() warden.StopResponse {
	started := true
	return warden.StopResponse{Usage: testStopUsage, JobStarted: &started}
}

// isTestStopResponse reports whether resp is testStopResponse's answer.
func isTestStopResponse(resp warden.StopResponse) bool {
	return resp.Usage == testStopUsage && resp.JobStarted != nil && *resp.JobStarted && resp.Error == ""
}

const (
	testShareVM  = "/var/lib/allmyram/share"
	testShareMac = "/Users/someone/allmyram/vm-share"
)

// fixture is a Backend over a test machine, a test warden and a check that
// fails as many times as checkFailures says.
type fixture struct {
	ev            *events
	m             *machine
	h             *wardenServer
	b             *Backend
	checkMu       sync.Mutex
	checkFailures int
	// checkGate, if set, holds the next check until it is closed;
	// checkEntered is closed when that check begins waiting.
	checkGate, checkEntered chan struct{}
	logs                    *logBuffer
}

// logBuffer collects the backend's log lines; idle timers write to it from
// their own goroutines.
type logBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *logBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

// assertLogs checks that the backend logged exactly one line per entry of
// want, each containing that entry, in order.
func (f *fixture) assertLogs(t *testing.T, want ...string) {
	t.Helper()
	f.logs.mu.Lock()
	text := strings.TrimSpace(f.logs.buf.String())
	f.logs.mu.Unlock()
	var lines []string
	if text != "" {
		lines = strings.Split(text, "\n")
	}
	ok := len(lines) == len(want)
	for i := 0; ok && i < len(want); i++ {
		ok = strings.Contains(lines[i], want[i])
	}
	if !ok {
		t.Errorf("logs:\n%s\nwant lines containing %q", text, want)
	}
}

func newFixture(t *testing.T, start State, idleStop time.Duration) *fixture {
	t.Helper()
	f := &fixture{ev: &events{}, logs: &logBuffer{}}
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(f.logs, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	f.m = &machine{ev: f.ev, st: start}
	f.h = startWardenServer(t, f.ev, f.m)
	check := func(context.Context) error {
		f.checkMu.Lock()
		gate, entered := f.checkGate, f.checkEntered
		f.checkGate, f.checkEntered = nil, nil
		f.checkMu.Unlock()
		if gate != nil {
			close(entered)
			<-gate
		}
		f.checkMu.Lock()
		defer f.checkMu.Unlock()
		f.ev.add(fmt.Sprintf("check (VM %s)", f.m.state()))
		if f.checkFailures > 0 {
			f.checkFailures--
			return errors.New("egress self-check: the job reached the LAN")
		}
		return nil
	}
	f.b = NewBackend(f.m, warden.Client{Socket: f.h.socket}, check, idleStop, testShareMac, testShareVM)
	return f
}

func testJob() job.Job {
	return job.Job{Image: "docker.io/library/alpine:3.20", Command: []string{"true"},
		Limits: job.Limits{MemoryBytes: 256 << 20, CPUMillis: 500, Pids: 64}}
}

func (f *fixture) create(t *testing.T, runID string) {
	t.Helper()
	resp, err := f.b.Create(context.Background(), warden.CreateRequest{RunID: runID, Job: testJob()})
	if err != nil {
		t.Fatalf("Create %s: %v", runID, err)
	}
	if resp.PodIP != "10.78.0.2" {
		t.Fatalf("Create %s: PodIP %q, want the warden's", runID, resp.PodIP)
	}
}

func (f *fixture) stop(t *testing.T, runID string) {
	t.Helper()
	if _, err := f.b.Stop(context.Background(), runID); err != nil {
		t.Fatalf("Stop %s: %v", runID, err)
	}
}

func assertEvents(t *testing.T, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("calls:\n got  %q\n want %q", got, want)
	}
}

// waitForState waits up to d for the machine to reach want.
func waitForState(t *testing.T, m *machine, want State, d time.Duration) {
	t.Helper()
	deadline := time.Now().Add(d)
	for m.state() != want {
		if time.Now().After(deadline) {
			t.Fatalf("VM %s after %v, want %s", m.state(), d, want)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

const (
	run1 = "r-0000000000000001"
	run2 = "r-0000000000000002"
)

func TestCreateStartsAndChecks(t *testing.T) {
	f := newFixture(t, Stopped, time.Hour)
	f.create(t, run1)
	assertEvents(t, f.ev.take(), "Start", "check (VM running)", "warden.Create "+run1+" (VM running)")

	f.create(t, run2)
	assertEvents(t, f.ev.take(), "warden.Create "+run2+" (VM running)")
	f.assertLogs(t)
}

func TestCreateStartsBrokenOrAbsentVM(t *testing.T) {
	for _, st := range []State{Absent, Broken} {
		f := newFixture(t, st, time.Hour)
		f.create(t, run1)
		assertEvents(t, f.ev.take(), "Start", "check (VM running)", "warden.Create "+run1+" (VM running)")
	}
}

// A VM already running when the backend first sees it has not passed the
// check since its start, as far as this backend knows.
func TestCreateChecksRunningVMItHasNotChecked(t *testing.T) {
	f := newFixture(t, Running, time.Hour)
	f.create(t, run1)
	assertEvents(t, f.ev.take(), "Start", "check (VM running)", "warden.Create "+run1+" (VM running)")
}

func TestFailedCheckRebuildsOnce(t *testing.T) {
	f := newFixture(t, Stopped, time.Hour)
	f.checkFailures = 1
	f.create(t, run1)
	assertEvents(t, f.ev.take(), "Start", "check (VM running)", "Rebuild", "check (VM running)",
		"warden.Create "+run1+" (VM running)")
	f.assertLogs(t, "failed its egress self-check; rebuilding it")

	f = newFixture(t, Stopped, time.Hour)
	f.checkFailures = 2
	resp, err := f.b.Create(context.Background(), warden.CreateRequest{RunID: run1, Job: testJob()})
	if err == nil {
		t.Fatal("Create after two failed checks succeeded")
	}
	const want = "the runner's VM failed its egress self-check (details in the runner's log)"
	if resp.Detail != want {
		t.Errorf("Detail = %q, want %q", resp.Detail, want)
	}
	assertEvents(t, f.ev.take(), "Start", "check (VM running)", "Rebuild", "check (VM running)")
	if !strings.Contains(err.Error(), "the job reached the LAN") {
		t.Errorf("Create's error %q does not carry the check's report", err)
	}
	f.assertLogs(t, "rebuilding it", "the rebuilt VM failed its egress self-check too")

	// The next Create tries again from the start.
	f.create(t, run2)
	assertEvents(t, f.ev.take(), "Start", "check (VM running)", "warden.Create "+run2+" (VM running)")
}

func TestIdleStop(t *testing.T) {
	f := newFixture(t, Stopped, 100*time.Millisecond)
	f.create(t, run1)
	f.stop(t, run1)
	waitForState(t, f.m, Stopped, time.Second)
	f.assertLogs(t, "no runs for a while; stopping the VM")

	f = newFixture(t, Stopped, 100*time.Millisecond)
	f.create(t, run1)
	f.create(t, run2)
	f.stop(t, run1)
	time.Sleep(300 * time.Millisecond)
	if s := f.m.state(); s != Running {
		t.Fatalf("VM %s with one run left, want running", s)
	}
	f.stop(t, run2)
	waitForState(t, f.m, Stopped, time.Second)
}

// A Stop repeated for the same run, or a Stop of a run never created, must
// not uncount another run.
func TestStopCountsEachRunOnce(t *testing.T) {
	f := newFixture(t, Stopped, 100*time.Millisecond)
	f.create(t, run1)
	f.create(t, run2)
	f.stop(t, run1)
	f.stop(t, run1)
	f.stop(t, "r-00000000000000ff")
	time.Sleep(300 * time.Millisecond)
	if s := f.m.state(); s != Running {
		t.Fatalf("VM %s with one run left, want running", s)
	}
}

// A Create whose VM never passes the check counts no run, so the VM it
// started is stopped when idle.
func TestIdleStopAfterFailedCheck(t *testing.T) {
	f := newFixture(t, Stopped, 100*time.Millisecond)
	f.checkFailures = 2
	if _, err := f.b.Create(context.Background(), warden.CreateRequest{RunID: run1, Job: testJob()}); err == nil {
		t.Fatal("Create after two failed checks succeeded")
	}
	waitForState(t, f.m, Stopped, time.Second)
}

func TestCreateDuringIdleStop(t *testing.T) {
	f := newFixture(t, Stopped, 10*time.Millisecond)
	f.create(t, run1)
	f.ev.take()
	gate, entered := make(chan struct{}), make(chan struct{})
	f.m.mu.Lock()
	f.m.stopGate, f.m.stopEntered = gate, entered
	f.m.mu.Unlock()
	f.stop(t, run1)
	<-entered

	done := make(chan error, 1)
	go func() {
		_, err := f.b.Create(context.Background(), warden.CreateRequest{RunID: run2, Job: testJob()})
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("Create returned while the VM was stopping: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	close(gate)
	if err := <-done; err != nil {
		t.Fatalf("Create: %v", err)
	}
	assertEvents(t, f.ev.take(), "warden.Stop "+run1+" (VM running)", "Stop",
		"Start", "check (VM running)", "warden.Create "+run2+" (VM running)")
}

func TestStopWhenVMStopped(t *testing.T) {
	for _, st := range []State{Stopped, Absent, Broken} {
		f := newFixture(t, st, time.Hour)
		if resp, err := f.b.Stop(context.Background(), run1); err != nil || resp.Usage != (warden.Usage{}) || resp.JobStarted != nil {
			t.Errorf("Stop with the VM %s: %+v, %v; want no usage and JobStarted unknown, since nothing is left to read", st, resp, err)
		}
		assertEvents(t, f.ev.take())
	}
}

// Stop of a run in a running VM hands back the VM warden's answer, as the
// warden gives it on Linux: the final usage of the job's cgroup, and
// whether the job's container started.
func TestStopPassesTheWardensAnswer(t *testing.T) {
	f := newFixture(t, Running, time.Hour)
	f.create(t, run1)
	if resp, err := f.b.Stop(context.Background(), run1); err != nil || !isTestStopResponse(resp) {
		t.Errorf("Stop = %+v, %v; want the warden's %+v", resp, err, testStopResponse())
	}
}

// A run ID that isn't one is refused whatever the VM's state, as the
// warden would refuse it.
func TestStopRefusesBadRunID(t *testing.T) {
	f := newFixture(t, Stopped, time.Hour)
	for _, id := range []string{"", "..", "../workspaces/keep", "keep", "r-000000000000000", "r-000000000000000G", run1 + "/x"} {
		if _, err := f.b.Stop(context.Background(), id); err == nil {
			t.Errorf("Stop(%q) = nil, want a refusal", id)
		}
	}
	assertEvents(t, f.ev.take())
}

// A Stop of a run that was never counted (Reconcile's, say) arms no idle
// stop: there was nothing to wait for.
func TestStopOfUncountedRunArmsNoIdleStop(t *testing.T) {
	f := newFixture(t, Stopped, 10*time.Millisecond)
	f.stop(t, run1)
	time.Sleep(100 * time.Millisecond)
	assertEvents(t, f.ev.take())
	f.assertLogs(t)
}

// A failed idle stop tries again after another idleStop, and each attempt is
// bounded so a hung limactl can't hold the transition lock for ever.
func TestFailedIdleStopRetries(t *testing.T) {
	f := newFixture(t, Stopped, 20*time.Millisecond)
	f.create(t, run1)
	f.ev.take()
	f.m.mu.Lock()
	f.m.stopFailures = 1
	f.m.mu.Unlock()
	f.stop(t, run1)
	waitForState(t, f.m, Stopped, time.Second)
	assertEvents(t, f.ev.take(), "warden.Stop "+run1+" (VM running)", "Stop failed", "Stop")
	f.m.mu.Lock()
	unbounded := f.m.unboundedStops
	f.m.mu.Unlock()
	if unbounded != 0 {
		t.Errorf("%d idle stops had no deadline", unbounded)
	}
	f.assertLogs(t, "stopping the VM", "stop the idle VM", "stopping the VM")
}

// An idle timer armed while a Create is readying the VM (another run ended
// meanwhile) fires into the Create's lock, then finds the new run counted and
// leaves the VM up.
func TestIdleTimerArmedDuringCreate(t *testing.T) {
	f := newFixture(t, Stopped, 10*time.Millisecond)
	f.create(t, run1)
	if err := f.b.StopIfRunning(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.ev.take()
	gate, entered := make(chan struct{}), make(chan struct{})
	f.checkMu.Lock()
	f.checkGate, f.checkEntered = gate, entered
	f.checkMu.Unlock()

	done := make(chan error, 1)
	go func() {
		_, err := f.b.Create(context.Background(), warden.CreateRequest{RunID: run2, Job: testJob()})
		done <- err
	}()
	<-entered
	f.stop(t, run1) // the VM is running again, and run1 was the only run counted
	time.Sleep(50 * time.Millisecond)
	close(gate)
	if err := <-done; err != nil {
		t.Fatalf("Create: %v", err)
	}
	time.Sleep(100 * time.Millisecond)
	if s := f.m.state(); s != Running {
		t.Fatalf("VM %s with run2 counted, want running", s)
	}
	assertEvents(t, f.ev.take(), "Start", "warden.Stop "+run1+" (VM running)", "check (VM running)",
		"warden.Create "+run2+" (VM running)")
}

func TestStatusWhenVMStopped(t *testing.T) {
	for _, st := range []State{Stopped, Absent, Broken} {
		f := newFixture(t, st, time.Hour)
		got, err := f.b.Status(context.Background(), run1)
		if err != nil || got.State != warden.StateUnknown {
			t.Errorf("Status with the VM %s = %+v, %v; want state unknown", st, got, err)
		}
		assertEvents(t, f.ev.take())
	}
}

func TestLogPathTranslated(t *testing.T) {
	f := newFixture(t, Stopped, time.Hour)
	f.create(t, run1)
	f.create(t, run2)
	f.h.setStatus(run1, warden.StatusResponse{State: warden.StateExited, ExitCode: 3, Reason: "Error",
		LogPath: "/var/lib/allmyram/share/logs/" + run1 + "/main.log"})
	f.h.setStatus(run2, warden.StatusResponse{State: warden.StateExited, LogPath: "/etc/passwd"})

	got, err := f.b.Status(context.Background(), run1)
	if err != nil {
		t.Fatal(err)
	}
	want := warden.StatusResponse{State: warden.StateExited, ExitCode: 3, Reason: "Error",
		LogPath: testShareMac + "/logs/" + run1 + "/main.log"}
	if got != want {
		t.Errorf("Status = %+v, want %+v", got, want)
	}

	got, err = f.b.Status(context.Background(), run2)
	if err == nil || strings.Contains(got.LogPath, "/etc/passwd") {
		t.Errorf("Status with a log outside the share = %+v, %v; want an error and no path", got, err)
	}
}

// TestWardenViewTranslatesLogPath runs each log path through a real warden
// call: WardenView.Status maps paths under the VM's share to the Mac's and
// refuses every other path.
func TestWardenViewTranslatesLogPath(t *testing.T) {
	f := newFixture(t, Stopped, time.Hour)
	v := NewWardenView(warden.Client{Socket: f.h.socket}, testShareMac, testShareVM)
	for in, want := range map[string]string{
		"":                                     "",
		"/var/lib/allmyram/share/logs/r/x.log": testShareMac + "/logs/r/x.log",
	} {
		f.h.setStatus(run1, warden.StatusResponse{State: warden.StateExited, LogPath: in})
		got, err := v.Status(context.Background(), run1)
		if err != nil || got.LogPath != want {
			t.Errorf("Status with log path %q = %+v, %v; want LogPath %q", in, got, err, want)
		}
	}
	for _, in := range []string{
		"/etc/passwd",
		"/var/lib/allmyram/share",
		"/var/lib/allmyram/share/../../../etc/passwd",
		"/var/lib/allmyram/shared/logs/x.log",
		"logs/x.log",
	} {
		f.h.setStatus(run1, warden.StatusResponse{State: warden.StateExited, LogPath: in})
		if got, err := v.Status(context.Background(), run1); err == nil || got.LogPath != "" {
			t.Errorf("Status with log path %q = %+v, %v; want an error and no path", in, got, err)
		}
	}
}

// TestWardenViewOnlyCallsWarden: WardenView forwards Create, Status and Stop
// straight to the warden. It holds no VM, so it cannot touch one.
func TestWardenViewOnlyCallsWarden(t *testing.T) {
	f := newFixture(t, Running, 10*time.Millisecond)
	v := NewWardenView(warden.Client{Socket: f.h.socket}, testShareMac, testShareVM)
	ctx := context.Background()
	resp, err := v.Create(ctx, warden.CreateRequest{RunID: run1, Job: testJob()})
	if err != nil || resp.PodIP != "10.78.0.2" {
		t.Fatalf("Create = %+v, %v", resp, err)
	}
	if st, err := v.Status(ctx, run1); err != nil || st.State != warden.StateUnknown {
		t.Fatalf("Status = %+v, %v", st, err)
	}
	if resp, err := v.Stop(ctx, run1); err != nil || !isTestStopResponse(resp) {
		t.Fatalf("Stop = %+v, %v; want the warden's %+v", resp, err, testStopResponse())
	}
	if err := v.RemoveLogs(ctx, run1); err != nil {
		t.Fatalf("RemoveLogs: %v", err)
	}
	assertEvents(t, f.ev.take(), "warden.Create "+run1+" (VM running)",
		"warden.Status "+run1+" (VM running)", "warden.Stop "+run1+" (VM running)", "warden.RemoveLogs "+run1+" (VM running)")
}

func TestStopIfRunning(t *testing.T) {
	f := newFixture(t, Stopped, time.Hour)
	f.create(t, run1)
	f.ev.take()
	if err := f.b.StopIfRunning(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s := f.m.state(); s != Stopped {
		t.Fatalf("VM %s after StopIfRunning, want stopped", s)
	}
	// The VM must pass the check again after its next start.
	f.create(t, run2)
	assertEvents(t, f.ev.take(), "Stop", "Start", "check (VM running)", "warden.Create "+run2+" (VM running)")
}

// Warm starts and checks the VM with no run waiting, then lets it stop when
// no run comes.
func TestWarmStartsChecksAndIdles(t *testing.T) {
	f := newFixture(t, Stopped, 100*time.Millisecond)
	if err := f.b.Warm(context.Background()); err != nil {
		t.Fatal(err)
	}
	assertEvents(t, f.ev.take(), "Start", "check (VM running)")
	waitForState(t, f.m, Stopped, time.Second)
	f.assertLogs(t, "no runs for a while; stopping the VM")
}

// A Create that arrives while Warm is checking waits for it and is admitted
// on its check.
func TestCreateDuringWarm(t *testing.T) {
	f := newFixture(t, Stopped, time.Hour)
	gate, entered := make(chan struct{}), make(chan struct{})
	f.checkMu.Lock()
	f.checkGate, f.checkEntered = gate, entered
	f.checkMu.Unlock()
	warmed := make(chan error, 1)
	go func() { warmed <- f.b.Warm(context.Background()) }()
	<-entered

	done := make(chan error, 1)
	go func() {
		_, err := f.b.Create(context.Background(), warden.CreateRequest{RunID: run1, Job: testJob()})
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("Create returned while Warm was checking: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	close(gate)
	if err := <-warmed; err != nil {
		t.Fatalf("Warm: %v", err)
	}
	if err := <-done; err != nil {
		t.Fatalf("Create: %v", err)
	}
	assertEvents(t, f.ev.take(), "Start", "check (VM running)", "warden.Create "+run1+" (VM running)")
}

// A Warm whose VM fails the check twice returns the check's error and leaves
// the idle timer armed, so the VM it started does not stay up.
func TestFailedWarmIdles(t *testing.T) {
	f := newFixture(t, Stopped, 100*time.Millisecond)
	f.checkFailures = 2
	err := f.b.Warm(context.Background())
	if err == nil || !strings.Contains(err.Error(), "the job reached the LAN") {
		t.Fatalf("Warm: err %v, want the check's", err)
	}
	assertEvents(t, f.ev.take(), "Start", "check (VM running)", "Rebuild", "check (VM running)")
	waitForState(t, f.m, Stopped, time.Second)
	f.assertLogs(t, "rebuilding it", "the rebuilt VM failed its egress self-check too", "no runs for a while; stopping the VM")
}

// A check cut short by the caller's ctx ending says nothing about the VM:
// ready returns without rebuilding it, and the next run checks it again.
func TestCancelledCheckDoesNotRebuild(t *testing.T) {
	f := newFixture(t, Stopped, time.Hour)
	gate, entered := make(chan struct{}), make(chan struct{})
	f.checkMu.Lock()
	f.checkGate, f.checkEntered = gate, entered
	f.checkFailures = 1
	f.checkMu.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	warmed := make(chan error, 1)
	go func() { warmed <- f.b.Warm(ctx) }()
	<-entered
	cancel()
	close(gate)
	if err := <-warmed; err == nil {
		t.Fatal("Warm succeeded with its check failed and its ctx cancelled")
	}
	assertEvents(t, f.ev.take(), "Start", "check (VM running)")
	f.assertLogs(t)

	f.create(t, run1)
	assertEvents(t, f.ev.take(), "Start", "check (VM running)", "warden.Create "+run1+" (VM running)")
}

// TestLimaForwardsStartAndHealthcheck: Backend and WardenView pass Start,
// Healthcheck and Probe straight to the warden while the VM is up, keeping the
// warden's answers; Backend refuses both while it is down, as no sandbox can
// exist then, and never starts it for them.
func TestLimaForwardsStartAndHealthcheck(t *testing.T) {
	type forwarder interface {
		Start(context.Context, warden.StartRequest) error
		Healthcheck(context.Context, warden.HealthcheckRequest) (warden.HealthcheckResponse, error)
		Probe(context.Context, warden.ProbeRequest) (warden.ProbeResponse, error)
	}
	f := newFixture(t, Stopped, time.Hour)
	f.create(t, run1)
	f.ev.take()
	ctx := context.Background()
	for name, fw := range map[string]forwarder{
		"Backend":    f.b,
		"WardenView": NewWardenView(warden.Client{Socket: f.h.socket}, testShareMac, testShareVM),
	} {
		if err := fw.Start(ctx, warden.StartRequest{RunID: run1, Job: testJob(), Container: job.MainContainer}); err != nil {
			t.Errorf("%s: Start: %v", name, err)
		}
		err := fw.Start(ctx, warden.StartRequest{RunID: run1, Job: testJob(), Container: "refused"})
		var werr *warden.Error
		if !errors.As(err, &werr) || werr.Message != testStartRefusal.Error || werr.Detail != testStartRefusal.Detail {
			t.Errorf("%s: refused Start = %v, want the warden's refusal with its detail", name, err)
		}
		hc, err := fw.Healthcheck(ctx, warden.HealthcheckRequest{RunID: run1, Job: testJob(), Service: "db"})
		if err != nil || hc != testHealthcheck {
			t.Errorf("%s: Healthcheck = %+v, %v; want the warden's %+v", name, hc, err, testHealthcheck)
		}
		pr, err := fw.Probe(ctx, warden.ProbeRequest{RunID: run1, Walk: true})
		if err != nil || !reflect.DeepEqual(pr, testProbe) {
			t.Errorf("%s: Probe = %+v, %v; want the warden's %+v", name, pr, err, testProbe)
		}
		assertEvents(t, f.ev.take(), "warden.Start "+run1+" main (VM running)", "warden.Start "+run1+" refused (VM running)",
			"warden.Healthcheck "+run1+" db (VM running)", "warden.Probe "+run1+" walk=true (VM running)")
	}

	for _, st := range []State{Stopped, Absent, Broken} {
		f := newFixture(t, st, time.Hour)
		// The run's sandbox went with the VM: the same refusal the warden
		// gives for a run whose pod is gone.
		sandboxGone := func(err error) bool {
			var werr *warden.Error
			return errors.As(err, &werr) && werr.Detail == warden.SandboxGoneDetail &&
				strings.Contains(werr.Message, "the VM is not running")
		}
		if err := f.b.Start(ctx, warden.StartRequest{RunID: run1, Job: testJob(), Container: job.MainContainer}); !sandboxGone(err) {
			t.Errorf("Start with the VM %s: %v, want a refusal saying the sandbox is gone", st, err)
		}
		if _, err := f.b.Healthcheck(ctx, warden.HealthcheckRequest{RunID: run1, Job: testJob(), Service: "db"}); !sandboxGone(err) {
			t.Errorf("Healthcheck with the VM %s: %v, want a refusal saying the sandbox is gone", st, err)
		}
		if _, err := f.b.Probe(ctx, warden.ProbeRequest{RunID: run1}); !sandboxGone(err) {
			t.Errorf("Probe with the VM %s: %v, want a refusal saying the sandbox is gone", st, err)
		}
		assertEvents(t, f.ev.take())
		if s := f.m.state(); s != st {
			t.Errorf("VM %s after Start, Healthcheck and Probe, want it left %s", s, st)
		}
	}
}

// TestArtifactsNeedsRunningVM: Backend and WardenView pass Artifacts
// straight to the warden while the VM is up, its refusals included, and
// Backend refuses it while the VM is down, as the run's artifacts went with
// the VM, without starting it.
func TestArtifactsNeedsRunningVM(t *testing.T) {
	type archiver interface {
		Artifacts(context.Context, warden.ArtifactsRequest) (warden.ArtifactsResponse, error)
	}
	f := newFixture(t, Stopped, time.Hour)
	f.create(t, run1)
	f.ev.take()
	ctx := context.Background()
	for name, a := range map[string]archiver{
		"Backend":    f.b,
		"WardenView": NewWardenView(warden.Client{Socket: f.h.socket}, testShareMac, testShareVM),
	} {
		resp, err := a.Artifacts(ctx, warden.ArtifactsRequest{RunID: run1, Recipient: "ssh-ed25519 AAAA"})
		if err != nil || resp != testArtifacts {
			t.Errorf("%s: Artifacts = %+v, %v; want the warden's %+v", name, resp, err, testArtifacts)
		}
		_, err = a.Artifacts(ctx, warden.ArtifactsRequest{RunID: run1, Discard: true})
		var werr *warden.Error
		if !errors.As(err, &werr) || werr.Message != testArtifactsRefusal.Error {
			t.Errorf("%s: refused Artifacts = %v, want the warden's refusal", name, err)
		}
		assertEvents(t, f.ev.take(), "warden.Artifacts "+run1+" discard=false (VM running)",
			"warden.Artifacts "+run1+" discard=true (VM running)")
	}

	for _, st := range []State{Stopped, Absent, Broken} {
		f := newFixture(t, st, time.Hour)
		_, err := f.b.Artifacts(ctx, warden.ArtifactsRequest{RunID: run1, Recipient: "ssh-ed25519 AAAA"})
		var werr *warden.Error
		if !errors.As(err, &werr) || werr.Detail != warden.SandboxGoneDetail || !strings.Contains(werr.Message, "the VM is not running") {
			t.Errorf("Artifacts with the VM %s: %v, want a refusal saying the sandbox is gone", st, err)
		}
		assertEvents(t, f.ev.take())
		if s := f.m.state(); s != st {
			t.Errorf("VM %s after Artifacts, want it left %s", s, st)
		}
	}
}

// An archive comes after the run's Stop, which stops counting the run: the
// VM stays in use while it runs, so neither the idle stop nor a native
// job's Pause takes the run's files from under it.
func TestArtifactsHoldsTheVM(t *testing.T) {
	f := newFixture(t, Stopped, 50*time.Millisecond)
	f.create(t, run1)
	f.create(t, run2)
	// run1 ends as the warden requires before its archive; run2 keeps the
	// VM counted until the archive holds it.
	f.stop(t, run1)
	gate, entered := make(chan struct{}), make(chan struct{})
	var open sync.Once
	t.Cleanup(func() { open.Do(func() { close(gate) }) })
	f.h.mu.Lock()
	f.h.artifactsGate, f.h.artifactsEntered = gate, entered
	f.h.mu.Unlock()
	type result struct {
		resp warden.ArtifactsResponse
		err  error
	}
	done := make(chan result, 1)
	go func() {
		resp, err := f.b.Artifacts(context.Background(), warden.ArtifactsRequest{RunID: run1, Recipient: "ssh-ed25519 AAAA"})
		done <- result{resp, err}
	}()
	select {
	case <-entered:
	case res := <-done:
		t.Fatalf("Artifacts settled before reaching the warden: %+v, %v", res.resp, res.err)
	case <-time.After(5 * time.Second):
		t.Fatal("Artifacts never reached the warden")
	}
	f.stop(t, run2)                    // from here only the archive holds the VM
	time.Sleep(200 * time.Millisecond) // four idle periods
	if s := f.m.state(); s != Running {
		t.Fatalf("VM %s during an archive, want running", s)
	}
	if err := f.b.Pause(context.Background()); err == nil {
		t.Fatal("a native job paused the VM during an archive")
	}
	open.Do(func() { close(gate) })
	if res := <-done; res.err != nil || res.resp != testArtifacts {
		t.Fatalf("Artifacts = %+v, %v", res.resp, res.err)
	}
	// Once it settles the VM is idle again and stops.
	waitForState(t, f.m, Stopped, time.Second)
}

// RemoveLogs deletes a stopped run's logs in the share on the Mac, with the
// VM stopped as when idle: it needs no warden. A run that may still have a
// sandbox, and a run ID that is not one, are refused.
func TestRemoveLogsDeletesInTheShareOnTheMac(t *testing.T) {
	f := newFixture(t, Stopped, time.Hour)
	share := t.TempDir()
	f.b.h = NewWardenView(warden.Client{Socket: f.h.socket}, share, testShareVM)
	logs := map[string]string{}
	for _, id := range []string{run1, run2} {
		logs[id] = filepath.Join(share, "logs", id)
		if err := os.MkdirAll(logs[id], 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(logs[id], "main.log"), []byte("x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	f.create(t, run1)
	if err := f.b.RemoveLogs(context.Background(), run1); err == nil || !strings.Contains(err.Error(), "may still have a sandbox") {
		t.Errorf("RemoveLogs of a run with a sandbox = %v; want a refusal", err)
	}
	if _, err := os.Stat(logs[run1]); err != nil {
		t.Errorf("a running run's logs went: %v", err)
	}
	f.stop(t, run1)
	if err := f.b.StopIfRunning(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.ev.take()
	if err := f.b.RemoveLogs(context.Background(), run1); err != nil {
		t.Fatalf("RemoveLogs: %v", err)
	}
	if _, err := os.Lstat(logs[run1]); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the run's logs are still there (lstat err %v)", err)
	}
	if _, err := os.Stat(filepath.Join(logs[run2], "main.log")); err != nil {
		t.Errorf("another run's logs went: %v", err)
	}
	if err := f.b.RemoveLogs(context.Background(), run1); err != nil {
		t.Errorf("RemoveLogs of logs already gone: %v", err)
	}
	assertEvents(t, f.ev.take())
	if s := f.m.state(); s != Stopped {
		t.Errorf("VM %s after RemoveLogs, want it left stopped", s)
	}
	for _, id := range []string{"", "..", "r-../x"} {
		if err := f.b.RemoveLogs(context.Background(), id); err == nil {
			t.Errorf("RemoveLogs(%q) succeeded; want the run id refused", id)
		}
	}
}

// The VM can write the share: a link it put in place of the share's logs
// directory can't take RemoveLogs outside the share.
func TestRemoveLogsStaysInTheShare(t *testing.T) {
	f := newFixture(t, Stopped, time.Hour)
	share := t.TempDir()
	f.b.h = NewWardenView(warden.Client{Socket: f.h.socket}, share, testShareVM)
	outside := t.TempDir()
	victim := filepath.Join(outside, run1)
	if err := os.Mkdir(victim, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(victim, "file"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(share, "logs")); err != nil {
		t.Fatal(err)
	}
	if err := f.b.RemoveLogs(context.Background(), run1); err == nil {
		t.Error("RemoveLogs through a link out of the share succeeded")
	}
	if _, err := os.Stat(filepath.Join(victim, "file")); err != nil {
		t.Errorf("RemoveLogs deleted outside the share: %v", err)
	}
}

// Backend and WardenView hand back the warden's stream to a run's port, and
// its refusals; Backend refuses while the VM is down, without starting it.
func TestDialNeedsRunningVM(t *testing.T) {
	f := newFixture(t, Stopped, time.Hour)
	f.create(t, run1)
	f.ev.take()
	ctx := context.Background()
	for name, d := range map[string]interface {
		Dial(context.Context, string, int) (net.Conn, error)
	}{
		"Backend":    f.b,
		"WardenView": NewWardenView(warden.Client{Socket: f.h.socket}, testShareMac, testShareVM),
	} {
		conn, err := d.Dial(ctx, run1, testServedPort)
		if err != nil {
			t.Fatalf("%s: Dial: %v", name, err)
		}
		got, err := io.ReadAll(conn)
		conn.Close()
		if err != nil || string(got) != testPodBytes {
			t.Errorf("%s: read %q, %v from the run; want %q", name, got, err, testPodBytes)
		}
		_, err = d.Dial(ctx, run1, 9000)
		var werr *warden.Error
		if !errors.As(err, &werr) || werr.Detail != testDialRefusal.Detail {
			t.Errorf("%s: refused Dial = %v, want the warden's refusal with its detail", name, err)
		}
		assertEvents(t, f.ev.take(), "warden.Dial "+run1+" 8000 (VM running)", "warden.Dial "+run1+" 9000 (VM running)")
	}

	for _, st := range []State{Stopped, Absent, Broken} {
		f := newFixture(t, st, time.Hour)
		_, err := f.b.Dial(ctx, run1, testServedPort)
		var werr *warden.Error
		if !errors.As(err, &werr) || werr.Detail != warden.SandboxGoneDetail {
			t.Errorf("Dial with the VM %s: %v, want a refusal saying the sandbox is gone", st, err)
		}
		assertEvents(t, f.ev.take())
	}
}

// DialCheck comes before the run it is for has a sandbox, so it readies the
// VM as a Create would, and leaves it to stop when idle.
func TestDialCheckReadiesTheVM(t *testing.T) {
	f := newFixture(t, Stopped, 50*time.Millisecond)
	if err := f.b.DialCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	waitForState(t, f.m, Stopped, time.Second)
	assertEvents(t, f.ev.take(), "Start", "check (VM running)", "warden.DialCheck (VM running)", "Stop")
}

func TestDialCheckRefusals(t *testing.T) {
	ctx := context.Background()
	detail := func(err error) string {
		var werr *warden.Error
		if !errors.As(err, &werr) {
			t.Fatalf("DialCheck = %v, want a *warden.Error", err)
		}
		return werr.Detail
	}

	f := newFixture(t, Stopped, time.Hour)
	f.h.dialCheck = warden.DialCheckResponse{Error: "warden: unconfined", Detail: warden.DialUnconfinedDetail}
	if got := detail(f.b.DialCheck(ctx)); got != warden.DialUnconfinedDetail {
		t.Errorf("the warden's refusal has detail %q, want its own", got)
	}

	f = newFixture(t, Stopped, time.Hour)
	f.checkFailures = 2
	if got := detail(f.b.DialCheck(ctx)); got != checkFailedDetail {
		t.Errorf("a VM that fails its egress check: detail %q, want %q", got, checkFailedDetail)
	}
	f.assertLogs(t, "rebuilding it", "refusing runs until it passes")

	f = newFixture(t, Stopped, time.Hour)
	if err := f.b.Pause(ctx); err != nil {
		t.Fatal(err)
	}
	f.ev.take()
	if got := detail(f.b.DialCheck(ctx)); got != errPaused.Error() {
		t.Errorf("DialCheck during a native job: detail %q, want %q", got, errPaused)
	}
	assertEvents(t, f.ev.take())
}
