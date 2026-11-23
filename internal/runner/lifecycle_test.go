package runner

import (
	"context"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"allmyram/internal/helper"
)

var errHelperDown = errors.New("helper: dial unix /run/allmyram/helper.sock: connection refused")

// waitStops waits until Stop has been called at least n times.
func (g *testRig) waitStops(n int) {
	g.t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for len(g.backend.stopped()) < n {
		if time.Now().After(deadline) {
			g.t.Fatalf("Stop called %d times, want at least %d", len(g.backend.stopped()), n)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestFailedStartIsNotEndedUntilStopped(t *testing.T) {
	g := newTestRig(t)
	g.r.stopWait = 100 * time.Millisecond
	repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
	g.backend.createErr = errors.New("boom")
	g.backend.stopErr = errHelperDown
	id, err := g.r.Submit(context.Background(), SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap})
	if err == nil || !strings.HasPrefix(err.Error(), "failed to start") {
		t.Fatalf("err %v", err)
	}
	if rec := g.record(id); rec.State != Starting {
		t.Fatalf("record %+v: a run whose sandbox could not be stopped must not be recorded as ended", rec)
	}
	g.waitStops(3) // retried
	g.backend.setStopErr(nil)
	rec := g.waitFor(id, finished)
	if rec.State != Stopped || rec.Reason != "StartFailed" {
		t.Errorf("record %+v, want Stopped/StartFailed once Stop works", rec)
	}
	if n := strings.Count(g.logs.String(), "could not end run"); n != 1 {
		t.Errorf("logged the failing Stop %d times, want once:\n%s", n, g.logs)
	}
	if !strings.Contains(g.logs.String(), "ended run after retrying") {
		t.Errorf("recovery not logged:\n%s", g.logs)
	}
}

func TestCancelDuringCreate(t *testing.T) {
	g := newTestRig(t)
	repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
	g.backend.blockCreate = make(chan struct{})
	g.backend.createEntered = make(chan struct{}, 1)
	type result struct {
		id  string
		err error
	}
	submitted := make(chan result, 1)
	go func() {
		id, err := g.r.Submit(context.Background(), SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap})
		submitted <- result{id, err}
	}()
	<-g.backend.createEntered
	recs, err := g.r.store.List()
	if err != nil || len(recs) != 1 {
		t.Fatalf("records %v %v", recs, err)
	}
	id := recs[0].RunID
	if err := g.r.Cancel(context.Background(), id); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	if res := <-submitted; res.id != id || res.err != nil {
		t.Errorf("Submit = %q, %v", res.id, res.err)
	}
	if rec := g.record(id); rec.State != Stopped || rec.Reason != "Cancelled" {
		t.Errorf("record %+v, want Stopped/Cancelled", rec)
	}
	// The helper needs the Create call abandoned before it is told to Stop.
	events := g.backend.eventLog()
	created, stopped := slices.Index(events, "create-returned"), slices.Index(events, "stop")
	if created < 0 || stopped < 0 || created > stopped {
		t.Errorf("events %v: Create must return before Stop", events)
	}
	assertEmpty(t, g.cfg.StagingRoot)
}

func TestCancelWhoseStopFails(t *testing.T) {
	g := newTestRig(t)
	g.r.stopWait = 100 * time.Millisecond
	repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
	id, err := g.r.Submit(context.Background(), SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap})
	if err != nil {
		t.Fatal(err)
	}
	g.backend.setStopErr(errHelperDown)
	err = g.r.Cancel(context.Background(), id)
	if err == nil || !strings.Contains(err.Error(), "not stopped yet") || strings.Contains(err.Error(), "/run/") {
		t.Fatalf("Cancel err %v, want a short not-stopped-yet message", err)
	}
	if rec := g.record(id); rec.State != Running {
		t.Fatalf("record %+v: still running until a Stop works", rec)
	}
	g.backend.setStopErr(nil)
	if rec := g.waitFor(id, finished); rec.State != Stopped || rec.Reason != "Cancelled" {
		t.Errorf("record %+v, want Stopped/Cancelled once Stop works", rec)
	}
}

func TestRecordFailureAfterCreateStillStops(t *testing.T) {
	g := newTestRig(t)
	g.r.stopWait = 100 * time.Millisecond
	repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
	runs := filepath.Join(g.cfg.StateDir, "runs")
	g.backend.onCreate = func(helper.CreateRequest) {
		if err := os.Chmod(runs, 0o555); err != nil { // record writes now fail
			t.Error(err)
		}
	}
	t.Cleanup(func() { os.Chmod(runs, 0o755) })
	id, err := g.r.Submit(context.Background(), SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap})
	if err == nil || !strings.Contains(err.Error(), "could not record the run") {
		t.Fatalf("err %v", err)
	}
	if got := g.backend.stopped(); len(got) == 0 || got[0] != id {
		t.Errorf("Stop calls %v: the unrecorded sandbox must be stopped", got)
	}
	if rec := g.record(id); rec.State != Starting {
		t.Fatalf("record %+v", rec)
	}
	if g.r.RunIDFor(netip.MustParseAddr("10.78.0.10")) != id {
		t.Error("pod IP not mapped while the sandbox may still exist")
	}
	if err := os.Chmod(runs, 0o755); err != nil {
		t.Fatal(err)
	}
	if rec := g.waitFor(id, finished); rec.State != Stopped || rec.Reason != "StartFailed" {
		t.Errorf("record %+v", rec)
	}
}

func TestCloseDuringCreateStillStops(t *testing.T) {
	g := newTestRig(t)
	repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
	g.backend.blockCreate = make(chan struct{})
	g.backend.createEntered = make(chan struct{}, 1)
	submitted := make(chan error, 1)
	var id string
	go func() {
		var err error
		id, err = g.r.Submit(context.Background(), SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap})
		submitted <- err
	}()
	<-g.backend.createEntered
	g.r.Close()
	if err := <-submitted; err == nil {
		t.Fatal("Submit succeeded though Create was abandoned")
	}
	// Close must not cut short the Stop that follows an abandoned Create.
	if rec := g.record(id); rec.State != Stopped || rec.Reason != "StartFailed" {
		t.Errorf("record %+v, want Stopped/StartFailed", rec)
	}
	events := g.backend.eventLog()
	if !slices.Equal(events, []string{"create-returned", "stop"}) {
		t.Errorf("events %v", events)
	}
}
