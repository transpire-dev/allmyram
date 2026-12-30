// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package runner

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"
	"unsafe"

	"allmyram.org/internal/telemetry"
	"allmyram.org/internal/warden"
	"allmyram.org/job"
)

var errWardenDown = errors.New("warden: dial unix /run/allmyram/warden.sock: connection refused")

// skipIfRoot skips tests that cause a failure by removing permissions: root
// ignores them.
func skipIfRoot(t *testing.T) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("running as root, which ignores file permissions")
	}
}

// waitLog waits until the runner has logged a line containing s. A record is
// visible as soon as it is stored, before the code that stored it logs.
func (g *testRig) waitLog(s string) {
	g.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(g.logs.String(), s) {
		if time.Now().After(deadline) {
			g.t.Fatalf("never logged %q:\n%s", s, g.logs)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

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

func TestFailedStartIsRecordedWhileItsStopIsRetried(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	// Submit gives up waiting on the Stop at once: the outcome must be on
	// the record however soon Submit answers.
	g.r.stopWait = 0
	repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
	g.backend.createErr = errors.New("boom")
	g.backend.stopErr = errWardenDown
	id, err := g.r.Submit(context.Background(), SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap})
	if err == nil || !strings.HasPrefix(err.Error(), "failed to start") {
		t.Fatalf("err %v", err)
	}
	if rec := g.record(id); rec.State != Stopped || rec.Reason != "StartFailed" || !rec.TeardownPending {
		t.Fatalf("record %+v: want StartFailed recorded at once, with its teardown still pending", rec)
	}
	g.waitStops(3) // retried
	g.backend.setStopErr(nil)
	rec := g.waitFor(id, tornDown)
	if rec.State != Stopped || rec.Reason != "StartFailed" {
		t.Errorf("record %+v, want Stopped/StartFailed once Stop works", rec)
	}
	g.waitLog("ended run after retrying")
	if n := strings.Count(g.logs.String(), "could not end run"); n != 1 {
		t.Errorf("logged the failing Stop %d times, want once:\n%s", n, g.logs)
	}
}

func TestCancelDuringCreate(t *testing.T) {
	t.Parallel()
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
	// The warden needs the Create call abandoned before it is told to Stop.
	events := g.backend.eventLog()
	created, stopped := slices.Index(events, "create-returned"), slices.Index(events, "stop")
	if created < 0 || stopped < 0 || created > stopped {
		t.Errorf("events %v: Create must return before Stop", events)
	}
	assertEmpty(t, g.cfg.StagingRoot)
}

func TestCancelWhoseStopFails(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	// Cancel gives up waiting on the Stop at once: the outcome must be on
	// the record however soon Cancel answers.
	g.r.stopWait = 0
	ends := g.collectRunEnds()
	repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
	id, err := g.r.Submit(context.Background(), SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap})
	if err != nil {
		t.Fatal(err)
	}
	g.backend.setStopErr(errWardenDown)
	err = g.r.Cancel(context.Background(), id)
	if err == nil || !strings.Contains(err.Error(), "not stopped yet") || strings.Contains(err.Error(), "/run/") {
		t.Fatalf("Cancel err %v, want a short not-stopped-yet message", err)
	}
	if rec := g.record(id); rec.Reason != "Cancelled" || !rec.TeardownPending {
		t.Fatalf("record %+v: want Cancelled with its teardown pending until a Stop works", rec)
	}
	g.backend.setStopErr(nil)
	if rec := g.waitFor(id, tornDown); rec.State != Stopped || rec.Reason != "Cancelled" {
		t.Errorf("record %+v, want Stopped/Cancelled once Stop works", rec)
	}
	if e := nextRunEnd(t, ends); e.RunID != id || e.Reason != "Cancelled" {
		t.Errorf("run end %+v, want %s Cancelled", e, id)
	}
	assertNoRunEnd(t, ends)
}

// A cancel that lands after start's last check for one, while the run is
// still recorded Starting, ends the run Cancelled and Submit still succeeds.
func TestCancelJustAfterCreateReturns(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	g.r.stopWait = 0
	ends := g.collectRunEnds()
	repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
	g.r.testHookCreated = func(id string) {
		if err := g.r.Cancel(context.Background(), id); err != nil && !strings.Contains(err.Error(), "not stopped yet") {
			t.Errorf("Cancel: %v", err)
		}
	}
	id, err := g.r.Submit(context.Background(), SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap})
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	if rec := g.waitFor(id, tornDown); rec.State != Stopped || rec.Reason != "Cancelled" {
		t.Errorf("record %+v, want Stopped/Cancelled", rec)
	}
	if got := g.backend.stopped(); len(got) == 0 || got[0] != id {
		t.Errorf("Stop calls %v: the cancelled run's sandbox must be stopped", got)
	}
	if e := nextRunEnd(t, ends); e.RunID != id || e.Reason != "Cancelled" {
		t.Errorf("run end %+v, want %s Cancelled", e, id)
	}
	assertNoRunEnd(t, ends)
	if strings.Contains(g.logs.String(), "level=ERROR") {
		t.Errorf("logged an error for a cancel:\n%s", g.logs)
	}
}

func TestRecordFailureAfterCreateStillStops(t *testing.T) {
	t.Parallel()
	skipIfRoot(t)
	g := newTestRig(t)
	g.r.stopWait = 100 * time.Millisecond
	repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
	runs := filepath.Join(g.cfg.StateDir, "runs")
	g.backend.onCreate = func(warden.CreateRequest) {
		if err := os.Chmod(runs, 0o555); err != nil { // record writes now fail
			t.Error(err)
		}
	}
	t.Cleanup(func() { os.Chmod(runs, 0o755) })
	id, err := g.r.Submit(context.Background(), SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap})
	if err == nil || !strings.Contains(err.Error(), "could not record the run") {
		t.Fatalf("err %v", err)
	}
	// runs/ is still read-only so endStep cannot finish recording and ctl.done
	// stays open; stopAndWait returns after stopWait, so poll briefly for the
	// first endStep to finish stopping the sandbox and unmapping its pod IP.
	deadline := time.Now().Add(2 * time.Second)
	for {
		stopped := g.backend.stopped()
		if len(stopped) > 0 && stopped[0] == id && g.r.RunIDFor(netip.MustParseAddr("10.78.0.10")) == "" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("after stopWait with runs/ read-only: Stop calls %v, RunIDFor(10.78.0.10)=%q; want %s stopped and unmapped", stopped, g.r.RunIDFor(netip.MustParseAddr("10.78.0.10")), id)
		}
		time.Sleep(5 * time.Millisecond)
	}
	if rec := g.record(id); rec.State != Starting {
		t.Fatalf("record %+v", rec)
	}
	if err := os.Chmod(runs, 0o755); err != nil {
		t.Fatal(err)
	}
	if rec := g.waitFor(id, finished); rec.State != Stopped || rec.Reason != "StartFailed" {
		t.Errorf("record %+v", rec)
	}
}

func TestCloseDuringCreateStillStops(t *testing.T) {
	t.Parallel()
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
	// Close must not cut short the Stop that follows an abandoned Create,
	// and the run ended because the runner stopped, as Reconcile would say.
	if rec := g.record(id); rec.State != Stopped || rec.Reason != "RunnerRestarted" || rec.TeardownPending {
		t.Errorf("record %+v, want Stopped/RunnerRestarted and torn down", rec)
	}
	events := g.backend.eventLog()
	if !slices.Equal(events, []string{"create-returned", "stop"}) {
		t.Errorf("events %v", events)
	}
}

func tornDown(rec Record) bool { return finished(rec) && !rec.TeardownPending }

// useWorkspaceRoot makes the rig's warden move workspaces into a workspace
// root of its own, as the real one does.
func (g *testRig) useWorkspaceRoot() string {
	g.t.Helper()
	root := filepath.Join(filepath.Dir(g.cfg.StagingRoot), "workspaces")
	if err := os.Mkdir(root, 0o755); err != nil {
		g.t.Fatal(err)
	}
	g.cfg.WorkspaceRoot, g.r.cfg.WorkspaceRoot = root, root
	g.backend.stagingRoot, g.backend.workspaceRoot = g.cfg.StagingRoot, root
	return root
}

// otherGroup returns a group this user is in other than gid, or skips.
func otherGroup(t *testing.T, gid uint32) int {
	t.Helper()
	groups, err := os.Getgroups()
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range groups {
		if uint32(g) != gid {
			return g
		}
	}
	t.Skip("this user is in only one group, so a job's chgrp can't be imitated")
	return 0
}

// A job runs as the runner's user, so it owns its /workspace and can take
// away the group write the warden needs to move it back to staging. Its
// exit must still reach the client, and the run must still be torn down.
func TestJobThatChangesItsWorkspaceStillEnds(t *testing.T) {
	t.Parallel()
	for name, spoil := range map[string]func(t *testing.T, ws string){
		"chmod 0755": func(t *testing.T, ws string) {
			skipIfRoot(t)
			if err := os.Chmod(ws, 0o755); err != nil {
				t.Fatal(err)
			}
		},
		// The runner, as owner, can't even open it for reading.
		"chmod 000": func(t *testing.T, ws string) {
			skipIfRoot(t)
			if err := os.Chmod(ws, 0); err != nil {
				t.Fatal(err)
			}
		},
		"chgrp": func(t *testing.T, ws string) {
			fi, err := os.Stat(ws)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Chown(ws, -1, otherGroup(t, fi.Sys().(*syscall.Stat_t).Gid)); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSSHRig(t)
			wsRoot := s.useWorkspaceRoot()
			repo, snap := s.seed(map[string]string{"a.txt": "a\n"})
			id, err := s.r.Submit(context.Background(), SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap})
			if err != nil {
				t.Fatal(err)
			}
			spoil(t, filepath.Join(wsRoot, id))
			s.backend.setStatus(id, warden.StatusResponse{State: warden.StateExited, ExitCode: 3, Reason: "Error"})
			if rec := s.waitFor(id, tornDown); rec.State != Exited || rec.ExitCode != 3 {
				t.Errorf("record %+v, want Exited 3", rec)
			}
			out, _, status := s.run("attach "+id, "")
			if status != 0 || !strings.Contains(out, `"exit_code":3`) {
				t.Errorf("attach %d %q, want the job's exit code", status, out)
			}
			assertEmpty(t, wsRoot)
			assertEmpty(t, s.cfg.StagingRoot)
		})
	}
}

// readOnlyTree fills dir with a directory a job made read-only, holding a
// file and a directory with no permissions at all.
func readOnlyTree(t *testing.T, dir string) {
	t.Helper()
	skipIfRoot(t)
	sub := filepath.Join(dir, "sub")
	if err := os.MkdirAll(filepath.Join(sub, "locked"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub, "f"), []byte("x"), 0o444); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(sub, "locked"), 0); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(sub, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { // so the test's own temp dir can go
		os.Chmod(sub, 0o755)
		os.Chmod(filepath.Join(sub, "locked"), 0o755)
	})
}

func TestReadOnlyWorkspaceIsRemoved(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	wsRoot := g.useWorkspaceRoot()
	repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
	id, err := g.r.Submit(context.Background(), SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap})
	if err != nil {
		t.Fatal(err)
	}
	readOnlyTree(t, filepath.Join(wsRoot, id))
	g.backend.setStatus(id, warden.StatusResponse{State: warden.StateExited, ExitCode: 0, Reason: "Completed"})
	if rec := g.waitFor(id, tornDown); rec.State != Exited || rec.ExitCode != 0 {
		t.Errorf("record %+v", rec)
	}
	assertEmpty(t, g.cfg.StagingRoot)
	if strings.Contains(g.logs.String(), "remove staged workspace") {
		t.Errorf("removal failed:\n%s", g.logs)
	}
}

func TestReconcileEndsRunsWhoseJobsChangedTheirWorkspace(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	wsRoot := g.useWorkspaceRoot()
	now := time.Now().UTC()
	running := Record{RunID: "r-0000000000000001", JobStarted: true, State: Running, Job: testJob(), Created: now}
	ended := Record{RunID: "r-0000000000000002", JobStarted: true, State: Exited, Reason: "Completed", Job: testJob(), Created: now, Finished: now}
	for _, rec := range []Record{running, ended} {
		if err := g.r.store.Put(rec); err != nil {
			t.Fatal(err)
		}
	}
	// The running run's workspace is in the warden's root, chmodded by its
	// job; the ended run left a read-only tree in staging.
	ws := filepath.Join(wsRoot, running.RunID)
	if err := os.Mkdir(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	readOnlyTree(t, ws)
	leftover := filepath.Join(g.cfg.StagingRoot, ended.RunID)
	if err := os.Mkdir(leftover, 0o770); err != nil {
		t.Fatal(err)
	}
	readOnlyTree(t, leftover)

	if err := g.r.Reconcile(context.Background()); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if rec := g.record(running.RunID); rec.State != Stopped || rec.Reason != "RunnerRestarted" || rec.TeardownPending {
		t.Errorf("record %+v, want Stopped/RunnerRestarted and torn down", rec)
	}
	assertEmpty(t, wsRoot)
	assertEmpty(t, g.cfg.StagingRoot)
}

// The client is told how a run ended as soon as the runner knows, even
// while the warden keeps refusing to tear the sandbox down; the runner
// keeps trying and keeps saying so.
func TestExitIsRecordedWhileTeardownFails(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	g.r.teardownReminder = 60 * time.Millisecond
	repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
	id, err := g.r.Submit(context.Background(), SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap})
	if err != nil {
		t.Fatal(err)
	}
	g.backend.setStopErr(errWardenDown)
	g.backend.setStatus(id, warden.StatusResponse{State: warden.StateExited, ExitCode: 3, Reason: "Error"})
	rec := g.waitFor(id, finished)
	if rec.State != Exited || rec.ExitCode != 3 || !rec.TeardownPending {
		t.Fatalf("record %+v, want Exited 3 with its teardown pending", rec)
	}
	deadline := time.Now().Add(2 * time.Second)
	for !strings.Contains(g.logs.String(), "still not stopped") {
		if time.Now().After(deadline) {
			t.Fatalf("no reminder that the teardown keeps failing:\n%s", g.logs)
		}
		time.Sleep(10 * time.Millisecond)
	}
	g.backend.setStopErr(nil)
	g.waitFor(id, tornDown)
	g.waitLog("ended run after retrying")
	logs := g.logs.String()
	stops, reminders := len(g.backend.stopped()), strings.Count(logs, "still not stopped")
	if strings.Count(logs, "could not end run") != 1 || reminders >= stops-1 {
		t.Errorf("%d Stop attempts logged as 1 failure and %d reminders; want one failure and rate-limited reminders:\n%s", stops, reminders, logs)
	}
}

// A run Reconcile can't stop is recorded as ended by the restart, and the
// runner starts anyway and keeps trying to stop it.
// A record an earlier runner wrote may hold the job's environments; the
// first start after the upgrade rewrites it without them, even when the
// run's teardown is still pending and its Stop keeps failing.
func TestReconcileRewritesRecordsHoldingEnvironments(t *testing.T) {
	t.Parallel()
	for name, pending := range map[string]bool{"torn down": false, "teardown pending": true} {
		t.Run(name, func(t *testing.T) {
			g := newTestRig(t)
			if pending {
				g.backend.setStopErr(errWardenDown)
			}
			now := time.Now().UTC()
			j := testJob()
			j.Env = map[string]string{"TOKEN": "job-secret"}
			ended := Record{RunID: "r-0000000000000001", JobStarted: true, State: Exited, Reason: "Completed",
				TeardownPending: pending, Job: j, Created: now, Finished: now}
			b, err := json.Marshal(ended)
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(g.r.store.Dir, ended.RunID+".json")
			if err := os.MkdirAll(g.r.store.Dir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, b, 0o644); err != nil {
				t.Fatal(err)
			}
			if err := g.r.Reconcile(context.Background()); err != nil {
				t.Fatalf("Reconcile: %v", err)
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(raw), "job-secret") {
				t.Errorf("record still holds the environment:\n%s", raw)
			}
			if rec := g.record(ended.RunID); rec.State != Exited || rec.Reason != "Completed" || !rec.Finished.Equal(now) || rec.TeardownPending != pending {
				t.Errorf("record %+v, want it otherwise unchanged", rec)
			}
			if pending {
				g.backend.setStopErr(nil)
				g.waitFor(ended.RunID, tornDown)
			}
		})
	}
}

func TestReconcileCarriesOnWhenStopFails(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	rec := Record{RunID: "r-0000000000000001", JobStarted: true, State: Running, Job: testJob(), Created: time.Now().UTC()}
	if err := g.r.store.Put(rec); err != nil {
		t.Fatal(err)
	}
	g.backend.setStopErr(errWardenDown)
	if err := g.r.Reconcile(context.Background()); err != nil {
		t.Fatalf("Reconcile refused to start over a run it could not stop: %v", err)
	}
	got := g.record(rec.RunID)
	if got.State != Stopped || got.Reason != "RunnerRestarted" || !got.TeardownPending {
		t.Errorf("record %+v, want Stopped/RunnerRestarted with its teardown pending", got)
	}
	if !strings.Contains(g.logs.String(), "could not stop run left from before the restart") {
		t.Errorf("failure not logged:\n%s", g.logs)
	}
	g.backend.setStopErr(nil)
	g.waitFor(rec.RunID, tornDown)
}

// A run left waiting for its services has nobody waiting for them any more.
func TestReconcileWaiting(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	rec := Record{RunID: "r-0000000000000001", State: WaitingForServices, WaitingFor: []string{"db"},
		PodIP: "10.78.0.10", Job: testJob(), Created: time.Now().UTC()}
	if err := g.r.store.Put(rec); err != nil {
		t.Fatal(err)
	}
	if err := g.r.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	got := g.record(rec.RunID)
	if got.State != Stopped || got.Reason != "RunnerRestarted" || got.TeardownPending || got.WaitingFor != nil {
		t.Errorf("record %+v, want Stopped/RunnerRestarted, torn down and waiting for nothing", got)
	}
	if stops := g.backend.stopped(); !slices.Equal(stops, []string{rec.RunID}) {
		t.Errorf("Stop calls %v, want one for %s", stops, rec.RunID)
	}
}

// Leftover files never keep the runner from starting.
func TestReconcileCarriesOnWhenCleanupFails(t *testing.T) {
	t.Parallel()
	skipIfRoot(t)
	g := newTestRig(t)
	rec := Record{RunID: "r-0000000000000001", JobStarted: true, State: Exited, Reason: "Completed", Job: testJob(), Created: time.Now().UTC()}
	if err := g.r.store.Put(rec); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(g.cfg.StagingRoot, rec.RunID), 0o770); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(g.cfg.StagingRoot, 0o555); err != nil { // its entries can't be removed
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(g.cfg.StagingRoot, 0o770) })
	if err := g.r.Reconcile(context.Background()); err != nil {
		t.Fatalf("Reconcile refused to start over a leftover file: %v", err)
	}
	if !strings.Contains(g.logs.String(), "remove staged workspace") {
		t.Errorf("cleanup failure not logged:\n%s", g.logs)
	}
}

// A runner that died while making a repo leaves its temporary directory
// behind; the next start removes it and leaves real repos alone.
func TestReconcileRemovesUnfinishedRepos(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	_, sha := g.seed(map[string]string{"a.txt": "a\n"})
	leftover := filepath.Join(g.cfg.RepoDir, ".new-"+sha+"-123456")
	if err := os.MkdirAll(filepath.Join(leftover, "objects"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := g.r.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(leftover); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("unfinished repo still there: %v", err)
	}
	if _, err := os.Stat(filepath.Join(g.cfg.RepoDir, sha+".git")); err != nil {
		t.Errorf("real repo gone: %v", err)
	}
}

// Stopping the runner stops its jobs: nothing else would hold them to their
// time limits until the next start.
func TestCloseStopsActiveRuns(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
	var ids []string
	for range 2 {
		id, err := g.r.Submit(context.Background(), SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	g.r.Close()
	for _, id := range ids {
		if rec := g.record(id); rec.State != Stopped || rec.Reason != "RunnerRestarted" || rec.TeardownPending {
			t.Errorf("record %+v, want Stopped/RunnerRestarted and torn down", rec)
		}
		if !slices.Contains(g.backend.stopped(), id) {
			t.Errorf("%s was not stopped", id)
		}
	}
	assertEmpty(t, g.cfg.StagingRoot)
}

// A Stop that fails at shutdown is tried once; the record says so and
// Reconcile finishes the job at the next start.
func TestCloseWhenStopFails(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
	id, err := g.r.Submit(context.Background(), SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap})
	if err != nil {
		t.Fatal(err)
	}
	g.backend.setStopErr(errWardenDown)
	done := make(chan struct{})
	go func() { g.r.Close(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Close kept retrying a Stop that fails")
	}
	if rec := g.record(id); rec.Reason != "RunnerRestarted" || !rec.TeardownPending {
		t.Errorf("record %+v, want RunnerRestarted with its teardown pending", rec)
	}
	if !strings.Contains(g.logs.String(), "could not end run") {
		t.Errorf("failed Stop at shutdown not logged:\n%s", g.logs)
	}
}

// A runner killed while its egress probe ran left a sandbox with no run
// record; the probe's marker lets the next start stop it.
func TestReconcileStopsLeftoverProbe(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	const probe = "r-00000000000000aa"
	if err := g.r.TrackProbe(probe); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(g.cfg.StagingRoot, probe), 0o770); err != nil {
		t.Fatal(err)
	}
	g.backend.setStopErr(errWardenDown)
	if err := g.r.Reconcile(context.Background()); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if !strings.Contains(g.logs.String(), "could not stop") || !strings.Contains(g.logs.String(), probe) {
		t.Errorf("the failed probe Stop is not logged:\n%s", g.logs)
	}
	g.waitStops(2) // retried in the background
	g.backend.setStopErr(nil)
	deadline := time.Now().Add(2 * time.Second)
	for {
		_, err := os.Stat(filepath.Join(g.cfg.StateDir, "probes", probe))
		if errors.Is(err, fs.ErrNotExist) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("probe marker still there: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !slices.Contains(g.backend.stopped(), probe) {
		t.Errorf("Stop calls %v, want the probe", g.backend.stopped())
	}
	assertEmpty(t, g.cfg.StagingRoot)
	if recs, _ := g.r.store.List(); len(recs) != 0 {
		t.Errorf("a probe became a run record: %+v", recs)
	}
}

func TestProbeTracking(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	const probe = "r-00000000000000bb"
	if err := g.r.TrackProbe("../escape"); err == nil {
		t.Error("tracked a probe that is not a run ID")
	}
	if err := g.r.TrackProbe(probe); err != nil {
		t.Fatal(err)
	}
	if err := g.r.UntrackProbe(probe); err != nil {
		t.Fatal(err)
	}
	if err := g.r.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := g.backend.stopped(); len(got) != 0 {
		t.Errorf("Stop calls %v for an untracked probe", got)
	}
}

// A warden that never answers Stop must not hold up the runner's start, and
// the log must say what happened.
func TestReconcileStopHasADeadline(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	g.r.stopTimeout = 50 * time.Millisecond
	g.backend.hangStop = true
	rec := Record{RunID: "r-0000000000000001", JobStarted: true, State: Running, Job: testJob(), Created: time.Now().UTC()}
	if err := g.r.store.Put(rec); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- g.r.Reconcile(context.Background()) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Reconcile: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Reconcile waited on a Stop that never returns")
	}
	if !strings.Contains(g.logs.String(), "did not finish stopping the run within 50ms") {
		t.Errorf("the overrun is not logged:\n%s", g.logs)
	}
	g.backend.mu.Lock()
	g.backend.hangStop = false
	g.backend.mu.Unlock()
	g.waitFor(rec.RunID, tornDown)
}

// The exit status is recorded before the Stop, so attach never waits on a
// slow teardown to learn it.
func TestExitIsRecordedBeforeTheStop(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	g.r.stopTimeout = 3 * time.Second
	repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
	id, err := g.r.Submit(context.Background(), SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap})
	if err != nil {
		t.Fatal(err)
	}
	release := g.backend.holdStop(t)
	g.backend.setStatus(id, warden.StatusResponse{State: warden.StateExited, ExitCode: 4, Reason: "Error"})
	rec := g.waitFor(id, finished) // within 2s, while Stop is held open
	if rec.ExitCode != 4 || !rec.TeardownPending {
		t.Errorf("record %+v, want exit 4 with the teardown pending", rec)
	}
	release()
}

// Cancelling a run that has ended but whose sandbox can't be stopped must
// not report success.
func TestCancelOfAnEndedRunWithTeardownPending(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	rec := Record{RunID: "r-0000000000000001", JobStarted: true, State: Exited, Reason: "Completed", Job: testJob(),
		Created: time.Now().UTC(), TeardownPending: true}
	if err := g.r.store.Put(rec); err != nil {
		t.Fatal(err)
	}
	err := g.r.Cancel(context.Background(), rec.RunID)
	if err == nil || !strings.Contains(err.Error(), "not stopped yet") || !strings.Contains(err.Error(), StillStopping) {
		t.Errorf("Cancel = %v, want it to say the sandbox is not stopped yet, with StillStopping", err)
	}
}

// At shutdown each run gets one bounded attempt at its Stop, never a
// retry that could run past the unit's TimeoutStopSec.
func TestShutdownMakesOneStopAttempt(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	g.r.poll = time.Millisecond
	repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
	const runs = 8
	for range runs {
		if _, err := g.r.Submit(context.Background(), SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap}); err != nil {
			t.Fatal(err)
		}
	}
	g.backend.mu.Lock()
	g.backend.stopErr = errWardenDown
	g.backend.stopDelay = 20 * time.Millisecond // the poll ticker is ready when it fails
	g.backend.mu.Unlock()
	g.r.Close()
	if n := len(g.backend.stopped()); n != runs {
		t.Errorf("%d Stop calls for %d runs at shutdown, want one each", n, runs)
	}
}

// Close waits for a start in flight: a sandbox whose Create was under way
// when the runner stopped is stopped before Close returns.
func TestCloseWaitsForAStartInFlight(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
	g.backend.blockCreate = make(chan struct{})
	g.backend.createEntered = make(chan struct{}, 1)
	go g.r.Submit(context.Background(), SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap})
	<-g.backend.createEntered
	g.r.Close()
	recs, err := g.r.store.List()
	if err != nil || len(recs) != 1 {
		t.Fatalf("records %+v, %v", recs, err)
	}
	if rec := recs[0]; rec.State != Stopped || rec.Reason != "RunnerRestarted" || rec.TeardownPending {
		t.Errorf("record %+v when Close returned, want Stopped/RunnerRestarted and torn down", rec)
	}
	if got := g.backend.stopped(); len(got) != 1 {
		t.Errorf("Stop calls %v when Close returned, want the run's", got)
	}
	if _, err := g.r.Submit(context.Background(), SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap}); err == nil || !strings.Contains(err.Error(), "shutting down") {
		t.Errorf("Submit after Close: %v, want a refusal", err)
	}
}

// Staging belongs to the run, not to the request: a client that hangs up
// while its snapshot extracts still gets its run.
func TestStagingOutlivesTheRequest(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
	ctx, hangUp := context.WithCancel(context.Background())
	g.r.testHookStaging = func(string) { hangUp() }
	id, err := g.r.Submit(ctx, SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap})
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	if rec := g.record(id); rec.State != Running {
		t.Errorf("record %+v, want Running", rec)
	}
}

// A cancel that arrives while the snapshot extracts interrupts it.
func TestCancelDuringStaging(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
	g.r.testHookStaging = func(id string) { g.r.ctl(id).requestCancel() }
	id, err := g.r.Submit(context.Background(), SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap})
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	if rec := g.record(id); rec.State != Stopped || rec.Reason != "Cancelled" {
		t.Errorf("record %+v, want Stopped/Cancelled", rec)
	}
	if n := g.backend.createCount(); n != 0 {
		t.Errorf("Create called %d times", n)
	}
	assertEmpty(t, g.cfg.StagingRoot)
}

// A run whose record can't be read may still have a sandbox: its run ID is
// the file's name, and Reconcile stops it.
func TestReconcileStopsTheSandboxOfAnUnreadableRecord(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	const id = "r-00000000000000bd"
	if err := os.MkdirAll(filepath.Join(g.cfg.StateDir, "runs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(g.cfg.StateDir, "runs", id+".json"), []byte("{half"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(g.cfg.StagingRoot, id), 0o770); err != nil {
		t.Fatal(err)
	}
	if err := g.r.Reconcile(context.Background()); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if !slices.Contains(g.backend.stopped(), id) {
		t.Errorf("Stop calls %v, want %s", g.backend.stopped(), id)
	}
	assertEmpty(t, g.cfg.StagingRoot)
}

// A keyed submit reads only the record its key names, so another run's
// damaged record does not refuse it, and a repeat still finds its run.
func TestKeyedSubmitWithAnotherRunsRecordUnreadable(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
	if err := os.MkdirAll(filepath.Join(g.cfg.StateDir, "runs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(g.cfg.StateDir, "runs", "r-00000000000000bd.json"), []byte("{half"), 0o644); err != nil {
		t.Fatal(err)
	}
	req := SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap, IdempotencyKey: "k"}
	first, err := g.r.Submit(context.Background(), req)
	if err != nil {
		t.Fatalf("keyed Submit: %v", err)
	}
	if again, err := g.r.Submit(context.Background(), req); err != nil || again != first {
		t.Errorf("repeated keyed Submit: %q %v, want %q", again, err, first)
	}
	if n := g.backend.createCount(); n != 1 {
		t.Errorf("Create called %d times, want 1", n)
	}
}

// A keyed run that a runner from before the idempotency index recorded is
// found by a repeat of its submit once Reconcile has indexed it.
func TestReconcileIndexesKeysOfEarlierRuns(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
	req := SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap, IdempotencyKey: "k"}
	old := Record{
		RunID: job.NewRunID(), ContentHash: req.Job.ContentHash(snap), IdempotencyKey: "k",
		Repo: repo, Snapshot: snap, Job: req.Job, State: Exited, Reason: "Completed",
		Created: time.Now().UTC(), Finished: time.Now().UTC(),
	}
	if err := g.r.store.Put(old); err != nil {
		t.Fatal(err)
	}
	if err := g.r.Reconcile(context.Background()); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if id, err := g.r.Submit(context.Background(), req); err != nil || id != old.RunID {
		t.Errorf("repeated keyed Submit: %q %v, want %q", id, err, old.RunID)
	}
	if n := g.backend.createCount(); n != 0 {
		t.Errorf("Create called %d times, want 0", n)
	}
}

// Two clients that happen to send the same key get a run each.
func TestKeyedSubmitIsPerClient(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
	ids := map[string]bool{}
	for range 2 {
		key, _ := testClientKey(t)
		id, err := g.r.Submit(context.Background(), SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap, IdempotencyKey: "k", ClientKey: key})
		if err != nil {
			t.Fatal(err)
		}
		ids[id] = true
	}
	if len(ids) != 2 {
		t.Errorf("two clients' submits under one key gave runs %v, want two", ids)
	}
}

// attachInBackground runs attach for id and returns its output when done.
func (s *sshRig) attachInBackground(id string) <-chan string {
	out := make(chan string, 1)
	go func() {
		stdout, _, _ := s.run("attach "+id, "")
		out <- stdout
	}()
	return out
}

// attachStreaming runs attach for id and sends each line of its output as it
// arrives, closing the channel when attach ends.
func (s *sshRig) attachStreaming(id string) <-chan string {
	s.t.Helper()
	sess, err := s.client.NewSession()
	if err != nil {
		s.t.Fatal(err)
	}
	out, err := sess.StdoutPipe()
	if err != nil {
		s.t.Fatal(err)
	}
	if err := sess.Start("attach " + id); err != nil {
		s.t.Fatal(err)
	}
	lines := make(chan string)
	// A test that stops reading early must not leave the reader or the
	// session behind.
	stop := make(chan struct{})
	s.t.Cleanup(func() { close(stop); sess.Close() })
	go func() {
		defer close(lines)
		sc := bufio.NewScanner(out)
		for sc.Scan() {
			select {
			case lines <- sc.Text():
			case <-stop:
				return
			}
		}
		sess.Wait()
	}()
	return lines
}

// A job the runner stops (here by a cancel) may write until its Stop has
// finished, which is after its outcome is recorded. Attach follows the log
// from the start and reads all of it.
func TestAttachReadsOutputWrittenAfterTheOutcome(t *testing.T) {
	t.Parallel()
	s := newSSHRig(t)
	s.r.stopWait = 0 // Cancel answers while the Stop is held below
	repo, snap := s.seed(map[string]string{"a.txt": "a\n"})
	id, err := s.r.Submit(context.Background(), SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap})
	if err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(t.TempDir(), "main.log")
	if err := os.WriteFile(logPath, []byte(criLine("stdout", "F", "early")), 0o644); err != nil {
		t.Fatal(err)
	}
	s.backend.setStatus(id, warden.StatusResponse{State: warden.StateRunning, LogPath: logPath})
	s.waitFor(id, func(rec Record) bool { return rec.LogPath != "" })
	stopping, finishStop := make(chan struct{}), make(chan struct{})
	releaseStop := sync.OnceFunc(func() { close(finishStop) })
	t.Cleanup(releaseStop) // a failed test must not leave the runner's Close waiting on the Stop
	s.backend.mu.Lock()
	s.backend.onStop = func(string) {
		close(stopping)
		<-finishStop
	}
	s.backend.mu.Unlock()
	// The late line is written only once attach has seen the run ended.
	sawEnd := make(chan struct{})
	var sawEndOnce sync.Once
	s.r.testHookAttachFollow = func(rec Record) {
		if !active(rec.State) {
			sawEndOnce.Do(func() { close(sawEnd) })
		}
	}
	lines := s.attachStreaming(id)
	// attach is following the log before the run ends and the late line is
	// written.
	select {
	case l := <-lines:
		if !strings.Contains(l, b64("early\n")) {
			t.Fatalf("attach's first line %q, want the early frame", l)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("attach sent nothing")
	}
	if err := s.r.Cancel(context.Background(), id); err == nil || !strings.Contains(err.Error(), "not stopped yet") {
		t.Fatalf("Cancel err %v, want not stopped yet while the Stop is held", err)
	}
	<-stopping
	if rec := s.record(id); rec.Reason != "Cancelled" || !rec.TeardownPending {
		t.Fatalf("record %+v, want the outcome recorded and the teardown under way", rec)
	}
	<-sawEnd
	f, err := os.OpenFile(logPath, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString(criLine("stdout", "F", "late"))
	f.Close()
	releaseStop()
	var rest []string
	for l := range lines {
		rest = append(rest, l)
	}
	got := strings.Join(rest, "\n")
	if !strings.Contains(got, b64("late\n")) || !strings.Contains(got, `"reason":"Cancelled"`) {
		t.Errorf("attach output %q, want the late line and the Cancelled ending", got)
	}
	if strings.Contains(got, "output_may_be_incomplete") {
		t.Errorf("attach output %q says output may be incomplete, though the teardown finished", got)
	}
}

// A run that ends before the monitor's first status poll still shows its
// output: its ending asks the warden for the log path before the Stop.
func TestAttachShowsOutputOfARunEndedBeforeItsFirstPoll(t *testing.T) {
	t.Parallel()
	s := newSSHRig(t)
	s.r.poll = time.Hour // the monitor never polls
	repo, snap := s.seed(map[string]string{"a.txt": "a\n"})
	id, err := s.r.Submit(context.Background(), SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap})
	if err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(t.TempDir(), "main.log")
	if err := os.WriteFile(logPath, []byte(criLine("stdout", "F", "early")), 0o644); err != nil {
		t.Fatal(err)
	}
	s.backend.setStatus(id, warden.StatusResponse{State: warden.StateRunning, LogPath: logPath})
	if err := s.r.Cancel(context.Background(), id); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	if rec := s.record(id); !tornDown(rec) || rec.LogPath != logPath {
		t.Fatalf("record %+v, want it torn down with its log path", rec)
	}
	got := <-s.attachInBackground(id)
	if !strings.Contains(got, b64("early\n")) || !strings.Contains(got, `"reason":"Cancelled"`) {
		t.Errorf("attach output %q, want the run's output and the Cancelled ending", got)
	}
}

// Attach that comes while a cancelled run's ending is still learning its log
// path waits for the path and shows the output.
func TestAttachWaitsForTheLogPathOfARunBeingEnded(t *testing.T) {
	t.Parallel()
	s := newSSHRig(t)
	s.r.stopWait = 0 // Cancel answers at once
	repo, snap := s.seed(map[string]string{"a.txt": "a\n"})
	// The monitor's first poll is held until the run is cancelled and
	// finds no log path; the ending's own Status call is held until attach
	// has seen the run ended with no log path.
	firstPoll, finishFirstPoll := make(chan struct{}), make(chan struct{})
	endingAsks, finishEndingAsk := make(chan struct{}), make(chan struct{})
	releaseFirst := sync.OnceFunc(func() { close(finishFirstPoll) })
	releaseEnding := sync.OnceFunc(func() { close(finishEndingAsk) })
	t.Cleanup(releaseFirst)
	t.Cleanup(releaseEnding)
	calls := 0
	s.backend.mu.Lock()
	s.backend.onStatus = func(string) {
		calls++ // Status calls for one run come from one goroutine at a time
		switch calls {
		case 1:
			close(firstPoll)
			<-finishFirstPoll
		case 2:
			close(endingAsks)
			<-finishEndingAsk
		}
	}
	s.backend.mu.Unlock()
	id, err := s.r.Submit(context.Background(), SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap})
	if err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(t.TempDir(), "main.log")
	if err := os.WriteFile(logPath, []byte(criLine("stdout", "F", "early")), 0o644); err != nil {
		t.Fatal(err)
	}
	<-firstPoll
	if err := s.r.Cancel(context.Background(), id); err == nil || !strings.Contains(err.Error(), "not stopped yet") || !strings.Contains(err.Error(), StillStopping) {
		t.Fatalf("Cancel err %v, want not stopped yet, with StillStopping, while the ending is held", err)
	}
	releaseFirst()
	<-endingAsks
	sawEndWithoutPath := make(chan struct{})
	var sawOnce sync.Once
	s.r.testHookAttachFollow = func(rec Record) {
		if !active(rec.State) && rec.LogPath == "" {
			sawOnce.Do(func() { close(sawEndWithoutPath) })
		}
	}
	out := s.attachInBackground(id)
	<-sawEndWithoutPath
	s.backend.setStatus(id, warden.StatusResponse{State: warden.StateRunning, LogPath: logPath})
	releaseEnding()
	got := <-out
	if !strings.Contains(got, b64("early\n")) || !strings.Contains(got, `"reason":"Cancelled"`) || strings.Contains(got, "output_may_be_incomplete") {
		t.Errorf("attach output %q, want the run's output and the Cancelled ending", got)
	}
}

// If the sandbox can't be stopped, attach doesn't wait forever: it says the
// output may be incomplete and ends.
func TestAttachSaysOutputMayBeIncompleteWhileTeardownFails(t *testing.T) {
	t.Parallel()
	s := newSSHRig(t)
	s.r.outputWait = 300 * time.Millisecond
	s.r.stopWait = 0 // Cancel answers at once
	repo, snap := s.seed(map[string]string{"a.txt": "a\n"})
	id, err := s.r.Submit(context.Background(), SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap})
	if err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(t.TempDir(), "main.log")
	if err := os.WriteFile(logPath, []byte(criLine("stdout", "F", "early")), 0o644); err != nil {
		t.Fatal(err)
	}
	s.backend.setStatus(id, warden.StatusResponse{State: warden.StateRunning, LogPath: logPath})
	s.waitFor(id, func(rec Record) bool { return rec.LogPath != "" })
	s.backend.setStopErr(errWardenDown)
	if err := s.r.Cancel(context.Background(), id); err == nil || !strings.Contains(err.Error(), "not stopped yet") {
		t.Fatalf("Cancel err %v, want not stopped yet while Stop fails", err)
	}
	select {
	case got := <-s.attachInBackground(id):
		if !strings.Contains(got, `"output_may_be_incomplete":true`) || !strings.Contains(got, b64("early\n")) {
			t.Errorf("attach output %q, want the output so far and a warning it may be incomplete", got)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("attach kept following a run whose teardown keeps failing")
	}
}

// A job that exited on its own wrote everything before it exited, so a
// failing teardown doesn't make attach wait or warn.
func TestAttachOfAnExitedRunDoesNotWaitOnTeardown(t *testing.T) {
	t.Parallel()
	s := newSSHRig(t)
	s.r.outputWait = time.Hour
	repo, snap := s.seed(map[string]string{"a.txt": "a\n"})
	id, err := s.r.Submit(context.Background(), SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap})
	if err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(t.TempDir(), "main.log")
	if err := os.WriteFile(logPath, []byte(criLine("stdout", "F", "done")), 0o644); err != nil {
		t.Fatal(err)
	}
	s.backend.setStopErr(errWardenDown)
	s.backend.setStatus(id, warden.StatusResponse{State: warden.StateExited, ExitCode: 0, Reason: "Completed", LogPath: logPath})
	select {
	case got := <-s.attachInBackground(id):
		if !strings.Contains(got, b64("done\n")) || strings.Contains(got, "output_may_be_incomplete") {
			t.Errorf("attach output %q", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("attach waited on the teardown of a run that exited on its own")
	}
}

// A Create that failed may still have started the job (its undo can fail
// too), so attach waits on a failed start's teardown as on any run the
// runner stopped; once the Stop works and says the job never started,
// attach ends without a warning.
func TestAttachOfAFailedStartWaitsOnTeardown(t *testing.T) {
	t.Parallel()
	s := newSSHRig(t)
	s.r.outputWait = time.Hour
	s.r.stopWait = 0
	s.backend.createErr = errors.New("boom")
	s.backend.setStopErr(errWardenDown)
	repo, snap := s.seed(map[string]string{"a.txt": "a\n"})
	id, err := s.r.Submit(context.Background(), SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap})
	if err == nil {
		t.Fatal("Submit succeeded though Create failed")
	}
	if rec := s.record(id); rec.Reason != "StartFailed" || !rec.TeardownPending {
		t.Fatalf("record %+v, want StartFailed with its teardown pending", rec)
	}
	s.backend.setJobStarted(id, false) // the warden's failed Create left a pod without the job
	out := s.attachInBackground(id)
	select {
	case got := <-out:
		t.Fatalf("attach ended with %q while the run's Stop kept failing", got)
	case <-time.After(300 * time.Millisecond):
	}
	s.backend.setStopErr(nil)
	select {
	case got := <-out:
		if !strings.Contains(got, `"reason":"StartFailed"`) || strings.Contains(got, "output_may_be_incomplete") {
			t.Errorf("attach output %q, want the StartFailed ending and no warning", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("attach waited on a failed start after its Stop worked")
	}
}

// A run whose record couldn't be written after Create may have its job
// running, since Create started it: attach warns that its output may be
// incomplete.
func TestAttachAfterARecordFailureWarnsOutputMayBeIncomplete(t *testing.T) {
	t.Parallel()
	skipIfRoot(t)
	s := newSSHRig(t)
	s.r.outputWait = 300 * time.Millisecond
	s.r.stopWait = 0
	s.backend.stopErr = errWardenDown
	runs := filepath.Join(s.cfg.StateDir, "runs")
	s.backend.onCreate = func(warden.CreateRequest) {
		if err := os.Chmod(runs, 0o555); err != nil { // record writes now fail
			t.Error(err)
		}
	}
	t.Cleanup(func() { os.Chmod(runs, 0o755) })
	repo, snap := s.seed(map[string]string{"a.txt": "a\n"})
	id, err := s.r.Submit(context.Background(), SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap})
	if err == nil || !strings.Contains(err.Error(), "could not record the run") {
		t.Fatalf("err %v, want the record failure", err)
	}
	if err := os.Chmod(runs, 0o755); err != nil {
		t.Fatal(err)
	}
	if rec := s.waitFor(id, finished); rec.Reason != "StartFailed" || !rec.TeardownPending {
		t.Fatalf("record %+v, want StartFailed with its teardown pending", rec)
	}
	select {
	case got := <-s.attachInBackground(id):
		if !strings.Contains(got, `"output_may_be_incomplete":true`) {
			t.Errorf("attach output %q, want the output-may-be-incomplete warning", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("attach did not end")
	}
}

// A run whose record could not be written after Create is ended while the
// runs directory is read-only, so the first attempt to learn its log path
// gets the path but cannot record it. The ending is retried, and once the
// directory is writable again the path is recorded and attach shows the
// output, whether the Stop failed meanwhile or worked.
func TestAttachAfterARecordFailureFollowsTheOutput(t *testing.T) {
	t.Parallel()
	for name, stopFails := range map[string]bool{"stop fails": true, "stop works": false} {
		t.Run(name, func(t *testing.T) {
			skipIfRoot(t)
			s := newSSHRig(t)
			s.r.outputWait = 300 * time.Millisecond
			s.r.stopWait = 0
			if stopFails {
				s.backend.stopErr = errWardenDown // the ending keeps retrying
			}
			logPath := filepath.Join(t.TempDir(), "main.log")
			if err := os.WriteFile(logPath, []byte(criLine("stdout", "F", "early")), 0o644); err != nil {
				t.Fatal(err)
			}
			runs := filepath.Join(s.cfg.StateDir, "runs")
			s.backend.onCreate = func(req warden.CreateRequest) {
				s.backend.setStatus(req.RunID, warden.StatusResponse{State: warden.StateRunning, LogPath: logPath})
				if err := os.Chmod(runs, 0o555); err != nil { // record writes now fail
					t.Error(err)
				}
			}
			t.Cleanup(func() { os.Chmod(runs, 0o755) })
			repo, snap := s.seed(map[string]string{"a.txt": "a\n"})
			id, err := s.r.Submit(context.Background(), SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap})
			if err == nil || !strings.Contains(err.Error(), "could not record the run") {
				t.Fatalf("err %v, want the record failure", err)
			}
			s.waitStops(1) // the first attempt has asked for the log path, with runs/ still read-only
			if err := os.Chmod(runs, 0o755); err != nil {
				t.Fatal(err)
			}
			s.waitFor(id, func(rec Record) bool { return rec.LogPath == logPath })
			select {
			case got := <-s.attachInBackground(id):
				if !strings.Contains(got, b64("early\n")) || strings.Contains(got, `"output_may_be_incomplete":true`) != stopFails {
					t.Errorf("attach output %q, want the run's output, with the output-may-be-incomplete warning only if the Stop fails", got)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("attach did not end")
			}
		})
	}
}

// b64 is data as attach's frames carry it.
func b64(data string) string { return base64.StdEncoding.EncodeToString([]byte(data)) }

// An attempt already under way when shutdown begins is the run's last: a
// further one could take the shutdown past the unit's stop timeout.
func TestShutdownMakesNoAttemptAfterOneInFlight(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	g.r.poll = time.Millisecond
	repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
	id, err := g.r.Submit(context.Background(), SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap})
	if err != nil {
		t.Fatal(err)
	}
	g.backend.mu.Lock()
	g.backend.stopErr = errWardenDown
	g.backend.stopDelay = 300 * time.Millisecond
	g.backend.mu.Unlock()
	g.backend.setStatus(id, warden.StatusResponse{State: warden.StateExited, ExitCode: 0, Reason: "Completed"})
	g.waitStops(2) // retrying; the second attempt is under way for 300ms
	before := len(g.backend.stopped())
	g.r.Close()
	if after := len(g.backend.stopped()); after != before {
		t.Errorf("%d Stop calls after shutdown began, want none beyond the one in flight", after-before)
	}
}

// collectRunEnds gathers the runner's run-end reports.
func (g *testRig) collectRunEnds() <-chan telemetry.RunEnd {
	ends := make(chan telemetry.RunEnd, 16)
	g.r.OnRunEnd(func(e telemetry.RunEnd) { ends <- e })
	return ends
}

// nextRunEnd waits up to 2 s for a run-end report.
func nextRunEnd(t *testing.T, ends <-chan telemetry.RunEnd) telemetry.RunEnd {
	t.Helper()
	select {
	case e := <-ends:
		return e
	case <-time.After(2 * time.Second):
		t.Fatal("no run-end report within 2s")
		return telemetry.RunEnd{}
	}
}

// assertNoRunEnd checks that no further run-end report arrives.
func assertNoRunEnd(t *testing.T, ends <-chan telemetry.RunEnd) {
	t.Helper()
	select {
	case e := <-ends:
		t.Errorf("unexpected run-end report %+v", e)
	case <-time.After(100 * time.Millisecond):
	}
}

func TestUsedGiBMinutesFromPolls(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	g.r.poll = 50 * time.Millisecond
	ends := g.collectRunEnds()
	repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
	id, err := g.r.Submit(context.Background(), SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap})
	if err != nil {
		t.Fatal(err)
	}
	usage := warden.Usage{MemoryCurrent: gibibyte, MemoryPeak: gibibyte, CPUUsec: 5e6}
	g.backend.setStatus(id, warden.StatusResponse{State: warden.StateRunning, Usage: usage})
	start := time.Now()
	before := g.backend.statusCount(id)
	for g.backend.statusCount(id) < before+3 {
		time.Sleep(5 * time.Millisecond)
	}
	exited := time.Now()
	g.backend.setStatus(id, warden.StatusResponse{State: warden.StateExited, Reason: "Completed", Usage: usage})
	e := nextRunEnd(t, ends)
	end := time.Now()
	// Memory is counted from the first 1 GiB poll, at most one poll after
	// start, until the poll that saw the exit, which came before end.
	lo, hi := (exited.Sub(start) - g.r.poll).Minutes(), end.Sub(start).Minutes()
	if e.UsedGiBMinutes < lo || e.UsedGiBMinutes > hi {
		t.Errorf("used GiB-minutes %v, want between %v and %v", e.UsedGiBMinutes, lo, hi)
	}
	if e.RunID != id || e.Reason != "Completed" || e.MemoryPeak != gibibyte || e.CoreMinutes != 5e6/60e6 {
		t.Errorf("run end %+v", e)
	}
	assertNoRunEnd(t, ends)
}

func TestRunEndUsesStopUsage(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	ends := g.collectRunEnds()
	repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
	g.backend.stopUsage = warden.Usage{MemoryPeak: 3 * gibibyte, CPUUsec: 120e6}
	id, err := g.r.Submit(context.Background(), SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap})
	if err != nil {
		t.Fatal(err)
	}
	if err := g.r.Cancel(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	e := nextRunEnd(t, ends)
	if e.RunID != id || e.Reason != "Cancelled" || e.ExitCode != -1 || e.MemoryPeak != 3*gibibyte || e.CoreMinutes != 2 {
		t.Errorf("run end %+v, want Cancelled with the Stop's peak of 3 GiB and 2 core-minutes", e)
	}
	if e.MemoryLimit != testJob().Limits.MemoryBytes {
		t.Errorf("memory limit %d, want the job's %d", e.MemoryLimit, testJob().Limits.MemoryBytes)
	}
	assertNoRunEnd(t, ends)
}

// The warden's Stop can fail after it has read the job's cgroup; that usage
// still counts, even though a later Stop reports none.
func TestRunEndKeepsUsageFromAFailedStop(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	ends := g.collectRunEnds()
	g.r.stopWait = 100 * time.Millisecond
	repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
	id, err := g.r.Submit(context.Background(), SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap})
	if err != nil {
		t.Fatal(err)
	}
	g.backend.mu.Lock()
	g.backend.stopErr = errWardenDown
	g.backend.stopUsage = warden.Usage{MemoryPeak: 3 * gibibyte, CPUUsec: 120e6}
	g.backend.mu.Unlock()
	if err := g.r.Cancel(context.Background(), id); err == nil {
		t.Fatal("Cancel succeeded while Stop fails")
	}
	g.backend.mu.Lock()
	g.backend.stopErr = nil
	g.backend.stopUsage = warden.Usage{}
	g.backend.mu.Unlock()
	e := nextRunEnd(t, ends)
	if e.MemoryPeak != 3*gibibyte || e.CoreMinutes != 2 {
		t.Errorf("run end %+v, want the failed Stop's peak of 3 GiB and 2 core-minutes", e)
	}
	g.waitLog("ended run after retrying")
	assertNoRunEnd(t, ends)
}

func TestRunEndReserved(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	ends := g.collectRunEnds()
	j := testJob()
	j.Limits.MemoryBytes = 2 * gibibyte
	created := time.Now().UTC().Add(-time.Hour)
	rec := Record{RunID: "r-0000000000000001", JobStarted: true, State: Exited, Reason: "Completed", Job: j,
		Created: created, Finished: created.Add(30 * time.Second), TeardownPending: true}
	if err := g.r.store.Put(rec); err != nil {
		t.Fatal(err)
	}
	if err := g.r.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	e := nextRunEnd(t, ends)
	if e.ReservedGiBMinutes != 1 || e.MemoryLimit != 2*gibibyte {
		t.Errorf("run end %+v, want 1 reserved GiB-minute", e)
	}
	if !e.Created.Equal(rec.Created) || !e.Finished.Equal(rec.Finished) || e.Reason != "Completed" {
		t.Errorf("run end %+v, want the record's times and reason", e)
	}
	assertNoRunEnd(t, ends)
}

// Egress probes and runs whose record can't be read are stopped by
// Reconcile, but they are not runs anyone asked for, so they report no end.
func TestNoRunEndForProbe(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	ends := g.collectRunEnds()
	if err := g.r.TrackProbe("r-00000000000000aa"); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(g.cfg.StateDir, "runs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(g.cfg.StateDir, "runs", "r-00000000000000bd.json"), []byte("{half"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := g.r.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"r-00000000000000aa", "r-00000000000000bd"} {
		if !slices.Contains(g.backend.stopped(), id) {
			t.Errorf("Stop calls %v, want %s", g.backend.stopped(), id)
		}
	}
	assertNoRunEnd(t, ends)
	if got := g.r.RunGauges(); len(got) != 0 {
		t.Errorf("run gauges %+v, want none", got)
	}
}

func TestRunEndForStartFailed(t *testing.T) {
	t.Parallel()
	for name, setup := range map[string]func(g *testRig, j *job.Job){
		"create fails":    func(g *testRig, j *job.Job) { g.backend.createErr = errors.New("boom") },
		"missing workdir": func(g *testRig, j *job.Job) { j.WorkingDir = "nope" },
	} {
		t.Run(name, func(t *testing.T) {
			g := newTestRig(t)
			ends := g.collectRunEnds()
			repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
			j := testJob()
			setup(g, &j)
			id, err := g.r.Submit(context.Background(), SubmitRequest{Job: j, Repo: repo, Snapshot: snap})
			if err == nil {
				t.Fatal("Submit succeeded")
			}
			e := nextRunEnd(t, ends)
			rec := g.record(id)
			if e.RunID != id || e.Reason != "StartFailed" || e.ExitCode != -1 || e.MemoryLimit != j.Limits.MemoryBytes ||
				!e.Created.Equal(rec.Created) || !e.Finished.Equal(rec.Finished) {
				t.Errorf("run end %+v, want StartFailed with the record's times %+v", e, rec)
			}
			if e.MemoryPeak != 0 || e.UsedGiBMinutes != 0 || e.CoreMinutes != 0 {
				t.Errorf("run end %+v, want no usage", e)
			}
			assertNoRunEnd(t, ends)
		})
	}
}

func TestOnLogPathOnce(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	paths := make(chan [2]string, 16)
	g.r.OnLogPath(func(runID, logPath string) { paths <- [2]string{runID, logPath} })
	repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
	id, err := g.r.Submit(context.Background(), SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap})
	if err != nil {
		t.Fatal(err)
	}
	g.backend.setStatus(id, warden.StatusResponse{State: warden.StateRunning, LogPath: "/logs/main.log"})
	before := g.backend.statusCount(id)
	for g.backend.statusCount(id) < before+3 {
		time.Sleep(5 * time.Millisecond)
	}
	g.backend.setStatus(id, warden.StatusResponse{State: warden.StateExited, LogPath: "/logs/main.log"})
	g.waitFor(id, tornDown)
	close(paths)
	var got [][2]string
	for p := range paths {
		got = append(got, p)
	}
	if want := [][2]string{{id, "/logs/main.log"}}; !slices.Equal(got, want) {
		t.Errorf("log paths reported %v, want %v", got, want)
	}
}

func TestRunGauges(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
	id, err := g.r.Submit(context.Background(), SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap})
	if err != nil {
		t.Fatal(err)
	}
	g.backend.setStatus(id, warden.StatusResponse{State: warden.StateRunning,
		Usage: warden.Usage{MemoryCurrent: 512 << 20, MemoryPeak: gibibyte, CPUUsec: 1500000}})
	want := []telemetry.RunGauge{{RunID: id, Memory: 512 << 20, CPU: 1500 * time.Millisecond}}
	deadline := time.Now().Add(2 * time.Second)
	for !slices.Equal(g.r.RunGauges(), want) {
		if time.Now().After(deadline) {
			t.Fatalf("run gauges %+v, want %+v", g.r.RunGauges(), want)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := g.r.Cancel(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	if got := g.r.RunGauges(); len(got) != 0 {
		t.Errorf("run gauges after the run ended %+v, want none", got)
	}
}

// Ending a run again once its end and teardown are recorded, as a second
// ender racing the first would, changes nothing and reports nothing.
func TestEndingAnEndedRunReportsNothing(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	ends := g.collectRunEnds()
	repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
	id, err := g.r.Submit(context.Background(), SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap})
	if err != nil {
		t.Fatal(err)
	}
	g.backend.setStatus(id, warden.StatusResponse{State: warden.StateExited, Reason: "Completed"})
	nextRunEnd(t, ends)
	before := g.waitFor(id, tornDown)
	if err := g.r.endStep(&ending{runID: id, o: outcomeCancelled}); err != nil {
		t.Fatal(err)
	}
	assertNoRunEnd(t, ends)
	if after := g.record(id); after.Reason != "Completed" || after.TeardownPending || !after.Finished.Equal(before.Finished) {
		t.Errorf("record %+v after ending it again, want it unchanged from %+v", after, before)
	}
}

// Active reports whether a run's record is Starting, WaitingForServices or
// Running.
func TestActive(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	for _, st := range []State{Starting, WaitingForServices, Running, Exited, Stopped} {
		rec := Record{RunID: "r-active-" + strings.ToLower(string(st)), State: st, Job: testJob(), Created: time.Now().UTC()}
		if err := g.r.store.Put(rec); err != nil {
			t.Fatal(err)
		}
		want := st == Starting || st == WaitingForServices || st == Running
		if got := g.r.Active(rec.RunID); got != want {
			t.Errorf("Active for a %s run = %v, want %v", st, got, want)
		}
	}
	if g.r.Active("r-0000000000000099") {
		t.Error("Active for a run with no record = true")
	}
}

// SetLog replaces the logger the runner was made with.
func TestSetLog(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	rec := Record{RunID: "r-0000000000000001", JobStarted: true, State: Running, Job: testJob(), Created: time.Now().UTC()}
	if err := g.r.store.Put(rec); err != nil {
		t.Fatal(err)
	}
	logs := &logBuffer{}
	g.r.SetLog(slog.New(slog.NewTextHandler(logs, nil)))
	g.backend.setStopErr(errWardenDown)
	if err := g.r.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(logs.String(), "could not stop run left from before the restart") {
		t.Errorf("the new logger got:\n%s", logs)
	}
	if g.logs.String() != "" {
		t.Errorf("the old logger still got:\n%s", g.logs)
	}
	g.backend.setStopErr(nil)
	g.waitFor(rec.RunID, tornDown)
}

// A probe whose sandbox is stopped but whose marker can't be removed is
// retried for the marker alone: its Stop is not repeated on every attempt.
func TestProbeEndingRetriesOnlyTheMarker(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	const probe = "r-00000000000000cc"
	// A non-empty directory where the marker file goes makes its removal fail.
	if err := os.MkdirAll(filepath.Join(g.cfg.StateDir, "probes", probe, "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	e := &ending{runID: probe, probe: true, o: outcomeRunnerRestarted}
	for range 3 {
		if err := g.r.endStep(e); err == nil {
			t.Fatal("endStep succeeded although the marker can't be removed")
		}
	}
	if got := g.backend.stopped(); len(got) != 1 {
		t.Errorf("Stop calls %v, want one", got)
	}
	if err := os.RemoveAll(filepath.Join(g.cfg.StateDir, "probes", probe)); err != nil {
		t.Fatal(err)
	}
	if err := g.r.endStep(e); err != nil {
		t.Errorf("endStep once the marker can go: %v", err)
	}
}

// Close while a snapshot extracts interrupts it: the run ends as
// RunnerRestarted with nothing staged, no sandbox is created, and Close
// returns.
func TestCloseDuringStaging(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
	closed := make(chan struct{})
	g.r.testHookStaging = func(string) {
		go func() { g.r.Close(); close(closed) }()
		for g.r.ctx.Err() == nil {
			time.Sleep(time.Millisecond)
		}
	}
	id, err := g.r.Submit(context.Background(), SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap})
	if err == nil || !strings.Contains(err.Error(), "shutting down") {
		t.Fatalf("Submit: %v, want a shutting-down failure", err)
	}
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("Close did not return")
	}
	if rec := g.record(id); rec.State != Stopped || rec.Reason != "RunnerRestarted" || rec.TeardownPending {
		t.Errorf("record %+v, want Stopped/RunnerRestarted and torn down", rec)
	}
	if n := g.backend.createCount(); n != 0 {
		t.Errorf("Create called %d times", n)
	}
	assertEmpty(t, g.cfg.StagingRoot)
}

// Ending a run asks the warden for a log path the monitor never saw before
// stopping the sandbox; a warden that never answers holds up the Stop, and
// so Cancel, only briefly, and the run goes on to end without the path.
func TestEndingDoesNotWaitOnAHungStatus(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	g.r.poll = time.Hour // the monitor never polls
	g.r.logPathWait = 50 * time.Millisecond
	repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
	id, err := g.r.Submit(context.Background(), SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap})
	if err != nil {
		t.Fatal(err)
	}
	g.backend.mu.Lock()
	g.backend.hangStatus = true
	g.backend.mu.Unlock()
	done := make(chan error, 1)
	go func() { done <- g.r.Cancel(context.Background(), id) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Cancel: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Cancel waited on the hung Status")
	}
	if rec := g.record(id); rec.Reason != "Cancelled" || rec.TeardownPending || rec.LogPath != "" {
		t.Errorf("record %+v, want Cancelled, torn down, with no log path", rec)
	}
	if !strings.Contains(g.logs.String(), "could not learn the log path of a run being ended") {
		t.Errorf("runner log %q, want the failed log-path lookup", g.logs)
	}
}

// usePads gives the rig's runner a pads store, as a pads_root in its
// config would, and returns its root.
func (g *testRig) usePads() string {
	g.t.Helper()
	root := filepath.Join(filepath.Dir(g.cfg.StagingRoot), "pads")
	g.cfg.PadsRoot, g.r.cfg.PadsRoot = root, root
	if err := g.r.openPads(); err != nil {
		g.t.Fatal(err)
	}
	// A run's teardown publishes its pads, and publish flushes the whole
	// filesystem first. On Linux that waits for every write to the disk,
	// a concurrent `go test ./...`'s build cache among them, so a busy CI
	// machine takes seconds, past what these tests allow a teardown. The
	// rig's tests are about when the runner publishes, not about the
	// flush; pads_test.go's publish with the real one (no-op off Linux),
	// and TestPublishFlushesBeforeMovingTheCloneIn checks it is called.
	g.r.pads.flush = func(string) error { return nil }
	// Pads keep read-only directories, which t.TempDir's cleanup can't empty.
	g.t.Cleanup(func() { makeRemovable(root) })
	return root
}

// padJob is testJob asking for pads.
func padJob(pads ...job.Pad) job.Job {
	j := testJob()
	j.Pads = pads
	return j
}

var targetPad = job.Pad{Name: "target", Scope: job.PadRepo, Path: "/work/target"}

// writeInPad makes the rig's warden write a file into the run's staged pad
// at Create, as the job would through the pad's mount.
func (g *testRig) writeInPad(pad, file, content string) {
	g.backend.onCreate = func(req warden.CreateRequest) {
		path := filepath.Join(g.cfg.StagingRoot, req.RunID+".pads", pad, file)
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			g.t.Error(err)
		}
	}
}

// versions returns how many pad versions the store holds.
func (g *testRig) versions() int {
	g.t.Helper()
	vs, err := g.r.pads.listVersions()
	if err != nil {
		g.t.Fatal(err)
	}
	return len(vs)
}

func TestPadsNeedAPadsRoot(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
	_, err := g.r.Submit(context.Background(), SubmitRequest{Job: padJob(targetPad), Repo: repo, Snapshot: snap})
	if err == nil || err.Error() != "this runner has no scratch pads (no pads_root in its config)" {
		t.Errorf("Submit err %v", err)
	}
	if recs, _ := g.r.store.List(); len(recs) != 0 || g.backend.createCount() != 0 {
		t.Errorf("records %v, %d Creates: a refused job must leave nothing", recs, g.backend.createCount())
	}
}

func TestSubmitChecksTheBranch(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	g.usePads()
	repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
	_, err := g.r.Submit(context.Background(), SubmitRequest{Job: padJob(targetPad), Repo: repo, Snapshot: snap, Branch: "a\nb"})
	if err == nil || !strings.Contains(err.Error(), "control character") {
		t.Errorf("Submit err %v, want the branch refused", err)
	}
}

func TestRunPublishesItsPad(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	root := g.usePads()
	repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
	g.writeInPad("target", "f", "hello")
	small := targetPad
	small.SoftMaxBytes = 3
	req := SubmitRequest{Job: padJob(small), Repo: repo, Snapshot: snap, Branch: "main"}
	id, err := g.r.Submit(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	g.backend.setStatus(id, warden.StatusResponse{State: warden.StateExited, ExitCode: 0, Reason: "Completed"})
	rec := g.waitFor(id, tornDown)
	want := []PadResult{{Name: "target", Scope: job.PadRepo, Published: true, Bytes: 5,
		OverSoftMax: true, SoftMaxBytes: 3, Copied: !canReflink(root)}}
	if !slices.Equal(rec.PadResults, want) || rec.Branch != "main" {
		t.Errorf("record %+v, want branch main and pad results %+v", rec, want)
	}
	assertEmpty(t, g.cfg.StagingRoot)

	// The next run on the branch starts from what the first left, staged
	// where the warden can move it.
	staging, err := os.Stat(g.cfg.StagingRoot)
	if err != nil {
		t.Fatal(err)
	}
	stagingGid := staging.Sys().(*syscall.Stat_t).Gid
	var seen string
	g.backend.onCreate = func(req warden.CreateRequest) {
		pads := filepath.Join(g.cfg.StagingRoot, req.RunID+".pads")
		for _, dir := range []string{pads, filepath.Join(pads, "target")} {
			fi, err := os.Lstat(dir)
			if err != nil {
				t.Error(err)
				continue
			}
			if fi.Mode() != fs.ModeDir|fs.ModeSetgid|0o770 || fi.Sys().(*syscall.Stat_t).Gid != stagingGid {
				t.Errorf("%s has mode %v and group %d, want %v and the staging group %d",
					dir, fi.Mode(), fi.Sys().(*syscall.Stat_t).Gid, fs.ModeDir|fs.ModeSetgid|0o770, stagingGid)
			}
		}
		b, err := os.ReadFile(filepath.Join(pads, "target", "f"))
		if err != nil {
			t.Error(err)
		}
		seen = string(b)
	}
	if _, err := g.r.Submit(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if seen != "hello" {
		t.Errorf("second run's pad held %q, want the first run's hello", seen)
	}
}

func TestPublishByOutcome(t *testing.T) {
	t.Parallel()
	exited := func(code int, reason string) func(g *testRig, id string) {
		return func(g *testRig, id string) {
			g.backend.setStatus(id, warden.StatusResponse{State: warden.StateExited, ExitCode: code, Reason: reason})
		}
	}
	for _, tc := range []struct {
		reason    string
		limit     time.Duration
		end       func(g *testRig, id string)
		published bool
	}{
		{reason: "Completed", end: exited(0, "Completed"), published: true},
		{reason: "Error", end: exited(1, "Error"), published: true},
		{reason: "OOMKilled", end: exited(137, "OOMKilled"), published: true},
		{reason: "TimedOut", limit: 50 * time.Millisecond, end: func(*testRig, string) {}, published: true},
		{reason: "Cancelled", end: func(g *testRig, id string) {
			if err := g.r.Cancel(context.Background(), id); err != nil {
				g.t.Error(err)
			}
		}},
		{reason: "RunnerRestarted", end: func(g *testRig, id string) { g.r.Close() }},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			g := newTestRig(t)
			g.usePads()
			repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
			g.writeInPad("target", "f", "hello")
			j := padJob(targetPad)
			j.TimeLimit = tc.limit
			id, err := g.r.Submit(context.Background(), SubmitRequest{Job: j, Repo: repo, Snapshot: snap, Branch: "main"})
			if err != nil {
				t.Fatal(err)
			}
			tc.end(g, id)
			rec := g.waitFor(id, tornDown)
			if rec.Reason != tc.reason {
				t.Fatalf("record %+v, want %s", rec, tc.reason)
			}
			if n := g.versions(); n != map[bool]int{true: 1, false: 0}[tc.published] {
				t.Errorf("%d pad versions, want published=%v", n, tc.published)
			}
			if len(rec.PadResults) != 1 || rec.PadResults[0].Published != tc.published || rec.PadResults[0].Error != "" {
				t.Errorf("pad results %+v, want one with published=%v", rec.PadResults, tc.published)
			}
			assertEmpty(t, g.cfg.StagingRoot)
		})
	}
	t.Run("StartFailed", func(t *testing.T) {
		g := newTestRig(t)
		g.usePads()
		repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
		g.writeInPad("target", "f", "hello")
		g.backend.createErr = errors.New("boom")
		id, err := g.r.Submit(context.Background(), SubmitRequest{Job: padJob(targetPad), Repo: repo, Snapshot: snap})
		if err == nil {
			t.Fatal("Submit succeeded though Create failed")
		}
		if rec := g.waitFor(id, tornDown); rec.Reason != "StartFailed" {
			t.Fatalf("record %+v", rec)
		}
		if n := g.versions(); n != 0 {
			t.Errorf("%d pad versions after a failed start, want none", n)
		}
		assertEmpty(t, g.cfg.StagingRoot)
	})
	// A running run whose sandbox vanished ends Stopped/Error: the job did
	// not exit, and what its pad holds may be cut off mid-write.
	t.Run("sandbox gone", func(t *testing.T) {
		g := newTestRig(t)
		g.usePads()
		repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
		g.writeInPad("target", "f", "hello")
		id, err := g.r.Submit(context.Background(), SubmitRequest{Job: padJob(targetPad), Repo: repo, Snapshot: snap})
		if err != nil {
			t.Fatal(err)
		}
		g.backend.setStatus(id, warden.StatusResponse{State: warden.StateUnknown})
		rec := g.waitFor(id, tornDown)
		if rec.State != Stopped || rec.Reason != "Error" {
			t.Fatalf("record %+v, want Stopped/Error", rec)
		}
		if n := g.versions(); n != 0 {
			t.Errorf("%d pad versions after the sandbox vanished, want none", n)
		}
		want := []PadResult{{Name: "target", Scope: job.PadRepo, Copied: g.r.padsCopied}}
		if !slices.Equal(rec.PadResults, want) {
			t.Errorf("pad results %+v, want %+v", rec.PadResults, want)
		}
		assertEmpty(t, g.cfg.StagingRoot)
	})
}

func TestReadOnlyPadIsNotPublished(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	root := g.usePads()
	repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
	deps := job.Pad{Name: "deps", Scope: job.PadGlobal, Path: "/deps", ReadOnly: true}
	g.writeInPad("target", "f", "hello")
	id, err := g.r.Submit(context.Background(), SubmitRequest{Job: padJob(targetPad, deps), Repo: repo, Snapshot: snap})
	if err != nil {
		t.Fatal(err)
	}
	g.backend.setStatus(id, warden.StatusResponse{State: warden.StateExited, ExitCode: 0, Reason: "Completed"})
	rec := g.waitFor(id, tornDown)
	copied := !canReflink(root)
	want := []PadResult{
		{Name: "target", Scope: job.PadRepo, Published: true, Bytes: 5, Copied: copied},
		{Name: "deps", Scope: job.PadGlobal, Copied: copied},
	}
	if !slices.Equal(rec.PadResults, want) {
		t.Errorf("pad results %+v, want %+v", rec.PadResults, want)
	}
	if n := g.versions(); n != 1 {
		t.Errorf("%d pad versions, want only target's", n)
	}
	assertEmpty(t, g.cfg.StagingRoot)
}

func TestPadCloneFailureFailsTheStart(t *testing.T) {
	t.Parallel()
	skipIfRoot(t)
	g := newTestRig(t)
	root := g.usePads()
	repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
	// The branch's latest version can't be read.
	clone := filepath.Join(filepath.Dir(root), "clone")
	if err := os.MkdirAll(filepath.Join(clone, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	version, _, err := g.r.pads.publish(padRef{Scope: job.PadRepo, Repo: repo, Name: "target", Branch: "main"}, clone, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(version, "sub"), 0); err != nil {
		t.Fatal(err)
	}
	id, err := g.r.Submit(context.Background(), SubmitRequest{Job: padJob(targetPad), Repo: repo, Snapshot: snap, Branch: "main"})
	const detail = `could not prepare scratch pad "target"`
	if err == nil || !strings.Contains(err.Error(), detail) {
		t.Fatalf("Submit err %v, want %q", err, detail)
	}
	rec := g.record(id)
	if rec.State != Stopped || rec.Reason != "StartFailed" || rec.FailureDetail != detail {
		t.Errorf("record %+v", rec)
	}
	if g.backend.createCount() != 0 {
		t.Error("Create was called for a run whose pad could not be prepared")
	}
	g.waitLog("prepare scratch pad")
	assertEmpty(t, g.cfg.StagingRoot)
}

// A cancel that arrives while a pad clones stops the clone, and the run's
// staged pads are removed as for any other clone failure.
func TestCancelDuringPadClone(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	root := g.usePads()
	repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
	clone := filepath.Join(filepath.Dir(root), "clone")
	for _, f := range []string{"a/1", "a/2", "b/3", "c"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(clone, f)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(clone, f), []byte(f), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := g.r.pads.publish(padRef{Scope: job.PadRepo, Repo: repo, Name: "target", Branch: "main"}, clone, 0); err != nil {
		t.Fatal(err)
	}
	var cloneErr error
	g.r.pads.clone = func(ctx context.Context, src, dst string) error {
		g.r.ctl(strings.TrimSuffix(filepath.Base(filepath.Dir(dst)), ".pads")).requestCancel()
		cloneErr = cloneTree(ctx, src, dst)
		return cloneErr
	}
	id, err := g.r.Submit(context.Background(), SubmitRequest{Job: padJob(targetPad), Repo: repo, Snapshot: snap, Branch: "main"})
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	if !errors.Is(cloneErr, context.Canceled) {
		t.Errorf("the clone returned %v, want context.Canceled", cloneErr)
	}
	if rec := g.record(id); rec.State != Stopped || rec.Reason != "Cancelled" {
		t.Errorf("record %+v, want Stopped/Cancelled", rec)
	}
	if n := g.backend.createCount(); n != 0 {
		t.Errorf("Create called %d times", n)
	}
	assertEmpty(t, g.cfg.StagingRoot)
}

// A run that ended Completed but whose sandbox was still up across a
// restart is ended again by Reconcile as RunnerRestarted; its writable pad
// is not published, and its result says why. A read-only pad needs no
// reason, and neither does a run whose job Reconcile's Stop says never
// started: its outcome publishes nothing. When that Stop can't tell (no
// pod), the restart, or pads being unavailable, is still the reason.
func TestUnpublishedPadSaysWhy(t *testing.T) {
	t.Parallel()
	yes, no := true, false
	for _, tc := range []struct {
		name, reason, want string
		jobStarted         *bool // what Reconcile's Stop says
		pads               bool
	}{
		{"runner restarted", "Completed", "the runner restarted before publishing", &yes, true},
		{"pads unavailable", "Completed", "this runner's scratch pads are unavailable", &yes, false},
		{"job never started", "TimedOut", "", &no, true},
		// Reconcile never publishes, so the restart is the reason even when
		// the warden can't tell whether the job ran.
		{"the warden can't tell", "Completed", "the runner restarted before publishing", nil, true},
		{"pads unavailable and the warden can't tell", "Completed", "this runner's scratch pads are unavailable", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newTestRig(t)
			if tc.pads {
				g.usePads()
			}
			deps := job.Pad{Name: "deps", Scope: job.PadGlobal, Path: "/deps", ReadOnly: true}
			now := time.Now().UTC()
			rec := Record{RunID: "r-0000000000000003", State: Exited, Reason: tc.reason, Job: padJob(targetPad, deps),
				Created: now, Finished: now, TeardownPending: true}
			if err := g.r.store.Put(rec); err != nil {
				t.Fatal(err)
			}
			if tc.jobStarted != nil {
				g.backend.setJobStarted(rec.RunID, *tc.jobStarted)
			}
			if err := os.MkdirAll(filepath.Join(g.cfg.StagingRoot, rec.RunID+".pads", "target"), 0o770); err != nil {
				t.Fatal(err)
			}
			if err := g.r.Reconcile(context.Background()); err != nil {
				t.Fatal(err)
			}
			got := g.record(rec.RunID)
			want := []PadResult{
				{Name: "target", Scope: job.PadRepo, Error: tc.want, Copied: g.r.padsCopied},
				{Name: "deps", Scope: job.PadGlobal, Copied: g.r.padsCopied},
			}
			if got.Reason != tc.reason || !slices.Equal(got.PadResults, want) || got.JobStarted != (tc.jobStarted != nil && *tc.jobStarted) {
				t.Errorf("record %+v, want %s with pad results %+v", got, tc.reason, want)
			}
			if tc.pads && g.versions() != 0 {
				t.Errorf("%d pad versions, want none", g.versions())
			}
			assertEmpty(t, g.cfg.StagingRoot)
		})
	}
}

func TestReconcileSweepsPads(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	root := g.usePads()
	now := time.Now().UTC()
	ended := Record{RunID: "r-0000000000000002", JobStarted: true, State: Exited, Reason: "Completed", Job: padJob(targetPad), Created: now, Finished: now}
	if err := g.r.store.Put(ended); err != nil {
		t.Fatal(err)
	}
	leftover := filepath.Join(g.cfg.StagingRoot, ended.RunID+".pads", "target")
	if err := os.MkdirAll(leftover, 0o770); err != nil {
		t.Fatal(err)
	}
	readOnlyTree(t, leftover)
	unfinished := filepath.Join(root, "repo", strings.Repeat("a", 40), "target", "tmp", "x")
	if err := os.MkdirAll(unfinished, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := g.r.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	assertEmpty(t, g.cfg.StagingRoot)
	assertEmpty(t, filepath.Dir(unfinished))
}

// A job owns its pad directory as it does its /workspace, and can take away
// what the warden needs to move it back; the runner restores it and stops
// again, and the pad is still published.
func TestJobThatChangesItsPadStillEnds(t *testing.T) {
	t.Parallel()
	for name, spoil := range map[string]func(t *testing.T, pad string){
		"chmod 000": func(t *testing.T, pad string) {
			skipIfRoot(t)
			if err := os.Chmod(pad, 0); err != nil {
				t.Fatal(err)
			}
		},
		"chgrp": func(t *testing.T, pad string) {
			fi, err := os.Stat(pad)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Chown(pad, -1, otherGroup(t, fi.Sys().(*syscall.Stat_t).Gid)); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			g := newTestRig(t)
			wsRoot := g.useWorkspaceRoot()
			g.usePads()
			repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
			g.writeInPad("target", "f", "hello")
			id, err := g.r.Submit(context.Background(), SubmitRequest{Job: padJob(targetPad), Repo: repo, Snapshot: snap})
			if err != nil {
				t.Fatal(err)
			}
			spoil(t, filepath.Join(wsRoot, id+".pad-target"))
			g.backend.setStatus(id, warden.StatusResponse{State: warden.StateExited, ExitCode: 0, Reason: "Completed"})
			rec := g.waitFor(id, tornDown)
			if len(rec.PadResults) != 1 || !rec.PadResults[0].Published {
				t.Errorf("pad results %+v, want target published", rec.PadResults)
			}
			if n := len(g.backend.stopped()); n != 2 {
				t.Errorf("%d Stop calls, want a second after restoring the pad", n)
			}
			g.waitLog("restored them and stopping again")
			assertEmpty(t, wsRoot)
			assertEmpty(t, g.cfg.StagingRoot)
		})
	}
}

// New opens the pads store and says whether pads are cloned; a store it
// can't open leaves the runner refusing jobs that ask for pads.
func TestNewOpensPads(t *testing.T) {
	logs := &logBuffer{}
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(logs, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	g := newTestRig(t)
	repo, snap := g.seed(map[string]string{"a.txt": "a\n"})

	cfg := g.cfg
	cfg.PadsRoot = filepath.Join(t.TempDir(), "pads")
	r := New(cfg, g.backend)
	t.Cleanup(r.Close)
	if r.pads == nil || !strings.Contains(logs.String(), map[bool]string{true: "pads are plain copies", false: "pads are cloned"}[r.padsCopied]) {
		t.Errorf("pads %v; log:\n%s", r.pads, logs)
	}

	notADir := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(notADir, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	cfg.PadsRoot = filepath.Join(notADir, "pads")
	r = New(cfg, g.backend)
	t.Cleanup(r.Close)
	r.SetEgressReady(true)
	if !strings.Contains(logs.String(), "scratch pads are unavailable") {
		t.Errorf("log:\n%s", logs)
	}
	_, err := r.Submit(context.Background(), SubmitRequest{Job: padJob(targetPad), Repo: repo, Snapshot: snap})
	if err == nil || err.Error() != "this runner's scratch pads are unavailable (details in the runner's log)" {
		t.Errorf("Submit err %v", err)
	}
}

// Opening the pads checks that a directory moves from the staging root into
// the pads root, as publishing needs, and leaves nothing behind.
func TestOpenPadsChecksPublishRename(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	root := g.usePads()
	if strings.Contains(g.logs.String(), "can't be published") {
		t.Errorf("log:\n%s", g.logs)
	}
	assertEmpty(t, g.cfg.StagingRoot)
	assertEmpty(t, filepath.Join(root, "tmp"))
}

// A pads root that a staged directory can't be renamed into (in production,
// a separate filesystem or bind mount: EXDEV) is logged with both
// directories, and pads stay available.
func TestOpenPadsLogsAFailedPublishRename(t *testing.T) {
	t.Parallel()
	skipIfRoot(t)
	g := newTestRig(t)
	root := g.usePads()
	tmp := filepath.Join(root, "tmp")
	if err := os.Chmod(tmp, 0o500); err != nil {
		t.Fatal(err)
	}
	if err := g.r.openPads(); err != nil {
		t.Fatal(err)
	}
	g.waitLog("scratch pads can't be published")
	for _, want := range []string{"staging_root=" + g.cfg.StagingRoot, "pads_root=" + root, "permission denied"} {
		if !strings.Contains(g.logs.String(), want) {
			t.Errorf("log lacks %q:\n%s", want, g.logs)
		}
	}
	assertEmpty(t, g.cfg.StagingRoot)
	if err := os.Chmod(tmp, 0o700); err != nil {
		t.Fatal(err)
	}
	repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
	if _, err := g.r.Submit(context.Background(), SubmitRequest{Job: padJob(targetPad), Repo: repo, Snapshot: snap}); err != nil {
		t.Errorf("Submit of a pad job: %v", err)
	}
}

// padRunWithLog submits a run with the given pads, whose job has exited with
// Completed and left one line of output.
func (s *sshRig) padRunWithLog(pads ...job.Pad) string {
	s.t.Helper()
	repo, snap := s.seed(map[string]string{"a.txt": "a\n"})
	id, err := s.r.Submit(context.Background(), SubmitRequest{Job: padJob(pads...), Repo: repo, Snapshot: snap, Branch: "main"})
	if err != nil {
		s.t.Fatal(err)
	}
	logPath := filepath.Join(s.t.TempDir(), "main.log")
	if err := os.WriteFile(logPath, []byte(criLine("stdout", "F", "done")), 0o644); err != nil {
		s.t.Fatal(err)
	}
	s.backend.setStatus(id, warden.StatusResponse{State: warden.StateExited, ExitCode: 0, Reason: "Completed", LogPath: logPath})
	return id
}

// A run's pads are published after its Stop; attach waits for that and sends
// what became of them.
func TestAttachCarriesPadResults(t *testing.T) {
	t.Parallel()
	s := newSSHRig(t)
	s.r.poll = 10 * time.Millisecond
	root := s.usePads()
	s.writeInPad("target", "f", "hello")
	s.backend.mu.Lock()
	s.backend.stopDelay = 400 * time.Millisecond
	s.backend.mu.Unlock()
	id := s.padRunWithLog(targetPad)
	var final finalLine
	select {
	case got := <-s.attachInBackground(id):
		lines := strings.Split(strings.TrimSpace(got), "\n")
		if err := json.Unmarshal([]byte(lines[len(lines)-1]), &final); err != nil {
			t.Fatalf("attach output %q: %v", got, err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("attach did not end")
	}
	want := []PadResult{{Name: "target", Scope: job.PadRepo, Published: true, Bytes: 5, Copied: !canReflink(root)}}
	if !slices.Equal(final.Pads, want) || final.PadsPending {
		t.Errorf("final line %+v, want pads %+v", final, want)
	}
}

// If the pads are not published within padResultWait, attach says so.
func TestAttachSaysPadsPending(t *testing.T) {
	t.Parallel()
	s := newSSHRig(t)
	s.r.poll = 10 * time.Millisecond
	s.r.padResultWait = 100 * time.Millisecond
	s.usePads()
	release := s.backend.holdStop(t)
	id := s.padRunWithLog(targetPad)
	select {
	case got := <-s.attachInBackground(id):
		if !strings.Contains(got, `"pads_pending":true`) || strings.Contains(got, `"pads":`) {
			t.Errorf("attach output %q, want pads_pending and no pads", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("attach waited past padResultWait")
	}
	release()
}

// A run with nothing to publish has nothing to wait for.
func TestAttachDoesNotWaitWithoutWritablePads(t *testing.T) {
	t.Parallel()
	s := newSSHRig(t)
	s.r.poll = 10 * time.Millisecond
	s.usePads()
	release := s.backend.holdStop(t)
	deps := job.Pad{Name: "deps", Scope: job.PadGlobal, Path: "/deps", ReadOnly: true}
	id := s.padRunWithLog(deps)
	select {
	case got := <-s.attachInBackground(id):
		if strings.Contains(got, "pads") {
			t.Errorf("attach output %q, want no pad information yet", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("attach waited for the Stop of a run with no writable pads")
	}
	release()
}

// A final write that only adds the pads of a run whose end was already
// reported does not report the end again.
func TestFinalWriteThatOnlyAddsPadsDoesNotReportTheEndAgain(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	ends := g.collectRunEnds()
	repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
	id, err := g.r.Submit(context.Background(), SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap})
	if err != nil {
		t.Fatal(err)
	}
	g.backend.setStatus(id, warden.StatusResponse{State: warden.StateExited, Reason: "Completed"})
	nextRunEnd(t, ends)
	g.waitFor(id, tornDown)
	pads := []PadResult{{Name: "target", Scope: job.PadRepo, Published: true}}
	if err := g.r.recordFinalEnd(id, outcomeCancelled, pads, nil, true); err != nil {
		t.Fatal(err)
	}
	assertNoRunEnd(t, ends)
	if rec := g.record(id); !slices.Equal(rec.PadResults, pads) || rec.Reason != "Completed" {
		t.Errorf("record %+v, want the pads added to the Completed run", rec)
	}
}

// padEnding submits a run with a writable pad and returns its ID and an
// ending of it as Completed, for a test to step by hand. The run's monitor
// never polls: once the first step records the run's end, a polling monitor
// would see it and end the run alongside the test, racing its publish and
// cleanup.
func (g *testRig) padEnding() (string, *ending) {
	g.t.Helper()
	g.r.poll = time.Hour
	repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
	g.writeInPad("target", "f", "hello")
	id, err := g.r.Submit(context.Background(), SubmitRequest{Job: padJob(targetPad), Repo: repo, Snapshot: snap, Branch: "main"})
	if err != nil {
		g.t.Fatal(err)
	}
	return id, &ending{runID: id, o: outcome{state: Exited, reason: "Completed"}}
}

// If the write that records the outcome fails but the Stop works, the record
// is still active when the pads are published; they publish as the outcome
// says, and the retry records the results.
func TestPadsPublishWhenTheOutcomeCouldNotBeRecorded(t *testing.T) {
	t.Parallel()
	skipIfRoot(t)
	g := newTestRig(t)
	g.usePads()
	id, e := g.padEnding()
	runs := filepath.Join(g.cfg.StateDir, "runs")
	if err := os.Chmod(runs, 0o555); err != nil { // record writes now fail
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(runs, 0o755) })
	if err := g.r.endStep(e); err == nil {
		t.Fatal("endStep succeeded though its records could not be written")
	}
	if len(e.pads) != 1 || !e.pads[0].Published || e.pads[0].Error != "" {
		t.Fatalf("pad results %+v, want target published", e.pads)
	}
	if err := os.Chmod(runs, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := g.r.endStep(e); err != nil {
		t.Fatal(err)
	}
	rec := g.record(id)
	if rec.Reason != "Completed" || rec.TeardownPending || !slices.Equal(rec.PadResults, e.pads) {
		t.Errorf("record %+v, want Completed with the pad results", rec)
	}
	if n := g.versions(); n != 1 {
		t.Errorf("%d pad versions, want 1", n)
	}
}

// A Stop that fails and then works publishes the pad once and records its
// results once.
func TestPadsPublishOnceWhenTheFirstStopFails(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	g.usePads()
	ends := g.collectRunEnds()
	id, e := g.padEnding()
	g.backend.setStopErr(errWardenDown)
	if err := g.r.endStep(e); err == nil {
		t.Fatal("endStep succeeded though the Stop failed")
	}
	if n := g.versions(); n != 0 {
		t.Fatalf("%d pad versions published before the Stop worked", n)
	}
	g.backend.setStopErr(nil)
	if err := g.r.endStep(e); err != nil {
		t.Fatal(err)
	}
	rec := g.record(id)
	if len(rec.PadResults) != 1 || !rec.PadResults[0].Published || rec.TeardownPending {
		t.Errorf("record %+v, want the pad published and the teardown done", rec)
	}
	if n := g.versions(); n != 1 {
		t.Errorf("%d pad versions, want 1", n)
	}
	nextRunEnd(t, ends)
	assertNoRunEnd(t, ends)
}

// If the final record write fails after the pads were published, the retry
// records their results without publishing again.
func TestPadsPublishOnceWhenTheFinalWriteFails(t *testing.T) {
	t.Parallel()
	skipIfRoot(t)
	g := newTestRig(t)
	g.usePads()
	id, e := g.padEnding()
	runs := filepath.Join(g.cfg.StateDir, "runs")
	t.Cleanup(func() { os.Chmod(runs, 0o755) })
	g.backend.mu.Lock()
	g.backend.onStop = func(string) { // the outcome is recorded; the final write is not
		if err := os.Chmod(runs, 0o555); err != nil {
			t.Error(err)
		}
	}
	g.backend.mu.Unlock()
	if err := g.r.endStep(e); err == nil {
		t.Fatal("endStep succeeded though the final write failed")
	}
	g.backend.mu.Lock()
	g.backend.onStop = nil
	g.backend.mu.Unlock()
	if n := g.versions(); n != 1 {
		t.Fatalf("%d pad versions after the first attempt, want 1", n)
	}
	if rec := g.record(id); rec.Reason != "Completed" || !rec.TeardownPending || rec.PadResults != nil {
		t.Fatalf("record %+v, want the outcome recorded and the teardown pending", rec)
	}
	if err := os.Chmod(runs, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := g.r.endStep(e); err != nil {
		t.Fatal(err)
	}
	rec := g.record(id)
	if len(rec.PadResults) != 1 || !rec.PadResults[0].Published || rec.TeardownPending {
		t.Errorf("record %+v, want the pad results and the teardown done", rec)
	}
	if n := g.versions(); n != 1 {
		t.Errorf("%d pad versions after the retry, want 1", n)
	}
}

// A client that goes away while attach waits for the pads ends the wait.
func TestAttachPadWaitEndsWhenTheClientGoes(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	g.r.padResultWait = time.Minute
	rec := Record{RunID: "r-0000000000000001", JobStarted: true, State: Exited, Reason: "Completed", TeardownPending: true,
		Job: padJob(targetPad), Created: time.Now().UTC(), Finished: time.Now().UTC()}
	if err := g.r.store.Put(rec); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := g.r.waitForTeardownResults(ctx, rec, false)
		done <- err
	}()
	time.Sleep(3 * g.r.poll)
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("waitForTeardownResults err %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the pad wait outlived the client")
	}
}

// A cancelled run publishes nothing, so attach does not wait for its Stop.
func TestAttachDoesNotWaitForTheStopOfACancelledRun(t *testing.T) {
	t.Parallel()
	s := newSSHRig(t)
	s.r.poll = 10 * time.Millisecond
	s.r.stopWait = 0 // Cancel answers while the Stop runs
	s.r.outputWait = 100 * time.Millisecond
	s.usePads()
	release := s.backend.holdStop(t)
	repo, snap := s.seed(map[string]string{"a.txt": "a\n"})
	id, err := s.r.Submit(context.Background(), SubmitRequest{Job: padJob(targetPad), Repo: repo, Snapshot: snap, Branch: "main"})
	if err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(t.TempDir(), "main.log")
	if err := os.WriteFile(logPath, []byte(criLine("stdout", "F", "early")), 0o644); err != nil {
		t.Fatal(err)
	}
	s.backend.setStatus(id, warden.StatusResponse{State: warden.StateRunning, LogPath: logPath})
	s.waitFor(id, func(rec Record) bool { return rec.LogPath != "" })
	if err := s.r.Cancel(context.Background(), id); err != nil && !strings.Contains(err.Error(), "not stopped yet") {
		t.Fatal(err)
	}
	select {
	case got := <-s.attachInBackground(id):
		if !strings.Contains(got, `"reason":"Cancelled"`) || strings.Contains(got, "pads") {
			t.Errorf("attach output %q, want the Cancelled final line without pad information", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("attach waited for the Stop of a cancelled run")
	}
	release()
}

func TestSubmitServeRefusedWhenBackendCannotDial(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		err  error
		want string
	}{
		"with a detail":    {&warden.Error{Message: "warden: /host/path", Detail: warden.DialUnconfinedDetail}, warden.DialUnconfinedDetail},
		"without a detail": {&warden.Error{Message: "warden: /host/path"}, "details in the runner's log"},
		"no answer":        {errors.New("warden: dial unix /host/path"), "details in the runner's log"},
	} {
		t.Run(name, func(t *testing.T) {
			g := newTestRig(t)
			repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
			g.backend.dialCheckErr = tc.err
			req := SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap, Serve: &Serve{Ports: []int{8000}, Idle: 30 * time.Minute}}
			id, err := g.r.Submit(t.Context(), req)
			if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "/host/path") {
				t.Fatalf("Submit err %v, want %q and no host path", err, tc.want)
			}
			if rec := g.record(id); rec.State != Stopped || rec.Reason != "StartFailed" || rec.TeardownPending || !strings.Contains(rec.FailureDetail, tc.want) {
				t.Errorf("record %+v, want Stopped/StartFailed with detail %q", rec, tc.want)
			}
			if g.r.Active(id) {
				t.Error("the refused run is still active")
			}
			if n := g.backend.createCount(); n != 0 {
				t.Errorf("Create called %d times, want none", n)
			}
			if logs := g.logs.String(); !strings.Contains(logs, "/host/path") {
				t.Errorf("the warden's full error is not in the runner's log: %q", logs)
			}

			// A batch job on the same runner is unaffected.
			req.Serve = nil
			if _, err := g.r.Submit(t.Context(), req); err != nil {
				t.Errorf("a run without serve: %v", err)
			}
		})
	}
}

// The check may start a Mac's VM, so a cancel and a shutdown both interrupt
// it, and each is recorded as itself.
func TestDialCheckIsInterrupted(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		interrupt func(g *testRig, id string) error
		reason    string
		wantErr   string // in Submit's error; "" for none
	}{
		"cancel":   {func(g *testRig, id string) error { return g.r.Cancel(context.Background(), id) }, "Cancelled", ""},
		"shutdown": {func(g *testRig, _ string) error { g.r.Close(); return nil }, "RunnerRestarted", "shutting down"},
	} {
		t.Run(name, func(t *testing.T) {
			g := newTestRig(t)
			repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
			g.backend.dialCheckEntered = make(chan struct{}, 1)
			submitted := make(chan error, 1)
			go func() {
				_, err := g.r.Submit(context.Background(), SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap, Serve: &Serve{Ports: []int{8000}, Idle: 30 * time.Minute}})
				submitted <- err
			}()
			<-g.backend.dialCheckEntered
			recs, err := g.r.store.List()
			if err != nil || len(recs) != 1 {
				t.Fatalf("records %v %v", recs, err)
			}
			if err := tc.interrupt(g, recs[0].RunID); err != nil {
				t.Fatal(err)
			}
			err = <-submitted
			if tc.wantErr == "" && err != nil || tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
				t.Errorf("Submit err %v, want %q", err, tc.wantErr)
			}
			if rec := g.record(recs[0].RunID); rec.State != Stopped || rec.Reason != tc.reason || rec.TeardownPending {
				t.Errorf("record %+v, want Stopped/%s", rec, tc.reason)
			}
			if n := g.backend.createCount(); n != 0 {
				t.Errorf("Create called %d times", n)
			}
		})
	}
}

// idleRig is a rig for a test in a synctest bubble, whose clock moves
// minutes at once: it polls no more often than a real runner.
func idleRig(t *testing.T) *testRig {
	t.Helper()
	g := newTestRig(t)
	g.r.SetPollInterval(time.Second)
	return g
}

// submitServing submits j as a run that serves, and returns its ID and when
// Submit answered.
func (g *testRig) submitServing(j job.Job, idle time.Duration) (id string, answered time.Time) {
	g.t.Helper()
	repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
	id, err := g.r.Submit(g.t.Context(), SubmitRequest{Job: j, Repo: repo, Snapshot: snap, Serve: &Serve{Ports: []int{servedPort}, Idle: idle}})
	if err != nil {
		g.t.Fatal(err)
	}
	return id, time.Now()
}

// endsIdle fails the test unless the run is still going just before after
// has passed since from, and has then ended Idle with detail and been
// stopped.
func (g *testRig) endsIdle(id string, from time.Time, after time.Duration, detail string) {
	g.t.Helper()
	time.Sleep(time.Until(from.Add(after - time.Millisecond)))
	synctest.Wait()
	if rec := g.record(id); !active(rec.State) {
		g.t.Fatalf("the run ended %v after the clock started, want %v; record %+v", rec.Finished.Sub(from), after, rec)
	}
	time.Sleep(time.Minute)
	synctest.Wait()
	rec := g.record(id)
	if rec.State != Stopped || rec.Reason != "Idle" || rec.ExitCode != -1 || rec.FailureDetail != detail || rec.TeardownPending {
		g.t.Errorf("record %+v, want Stopped/Idle/-1 with detail %q", rec, detail)
	}
	if got := rec.Finished.Sub(from); got != after {
		g.t.Errorf("the run ended %v after the clock started, want %v", got, after)
	}
	if got := g.backend.stopped(); !slices.Contains(got, id) {
		g.t.Errorf("Stop calls %v, want one for %s", got, id)
	}
}

// waitForever makes the rig's services stay unhealthy without failing.
func (g *testRig) waitForever() job.Job {
	hc := fastCheck()
	hc.Interval, hc.StartInterval, hc.StartPeriod = time.Second, time.Second, 24*time.Hour
	g.backend.healthcheck = alwaysUnhealthy("no response")
	return waitingJob(hc)
}

func TestIdleStopsServingRun(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		g := idleRig(t)
		id, answered := g.submitServing(testJob(), 2*time.Minute)
		g.endsIdle(id, answered, 2*time.Minute, "nothing used a forward for 2m")
	})
}

func TestIdleClockStartsAtSubmit(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		g := idleRig(t)
		id, answered := g.submitServing(g.waitForever(), 2*time.Minute)
		if rec := g.record(id); rec.State != WaitingForServices {
			t.Fatalf("record %+v, want WaitingForServices", rec)
		}
		g.endsIdle(id, answered, 2*time.Minute, "nothing used a forward for 2m")
		if slices.Contains(g.backend.opLog(), "start main") {
			t.Error("the job's container was started")
		}
	})
}

// The clock started while the run waited goes on once its job runs.
func TestIdleClockSpansWaitingAndRunning(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		g := idleRig(t)
		j := g.waitForever()
		g.backend.healthcheck = func(_ context.Context, _ string, n int) (warden.HealthcheckResponse, error) {
			return warden.HealthcheckResponse{Healthy: n >= 60}, nil
		}
		id, answered := g.submitServing(j, 2*time.Minute)
		time.Sleep(90 * time.Second)
		synctest.Wait()
		if rec := g.record(id); rec.State != Running {
			t.Fatalf("record %+v, want Running", rec)
		}
		g.endsIdle(id, answered, 2*time.Minute, "nothing used a forward for 2m")
	})
}

func TestIdleClockNotRunningDuringCreate(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		g := idleRig(t)
		g.backend.onCreate = func(warden.CreateRequest) { time.Sleep(5 * time.Minute) }
		submitted := time.Now()
		id, answered := g.submitServing(testJob(), 2*time.Minute)
		if took := answered.Sub(submitted); took < 5*time.Minute {
			t.Fatalf("Submit answered after %v, want Create to have taken 5m", took)
		}
		g.endsIdle(id, answered, 2*time.Minute, "nothing used a forward for 2m")
	})
}

func TestUseDefersIdle(t *testing.T) {
	t.Parallel()
	for name, jobFor := range map[string]func(*testRig) job.Job{
		"running":              func(*testRig) job.Job { return testJob() },
		"waiting for services": (*testRig).waitForever,
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				g := idleRig(t)
				id, answered := g.submitServing(jobFor(g), 2*time.Minute)
				time.Sleep(90 * time.Second)
				g.r.used(id, time.Now())
				g.endsIdle(id, answered, 3*time.Minute+30*time.Second, "nothing used a forward for 2m")
			})
		})
	}
}

// A use can land after the timer has fired but before the runner has acted
// on it: the run goes on, and the timer is set for the new stop.
func TestUseAsIdleTimerFires(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		g := idleRig(t)
		const id = "r-0123456789abcdef"
		ctl := g.r.newCtl(id, false, 0)
		defer g.r.releaseCtl(ctl, id)
		g.r.startIdleClock(id, 2*time.Minute)
		limit := g.r.newTimeLimit(time.Hour)
		defer limit.timer.Stop()
		timer := g.r.newIdleTimer(ctl, id)
		defer timer.stop()

		<-timer.fired()
		g.r.used(id, time.Now())
		if g.r.ranOut(limit, timer) != nil {
			t.Fatal("the clock ran out though the run had just been used")
		}
		reset := time.Now()
		<-timer.fired()
		if got := time.Since(reset); got != 2*time.Minute {
			t.Errorf("the timer fired again after %v, want 2m", got)
		}
		if g.r.ranOut(limit, timer) == nil {
			t.Error("the clock did not run out though nothing used the run")
		}
	})
}

// The runner's wall clock may be stepped. Times that keep their monotonic
// reading, which String shows as m=, are compared by it, so a step neither
// stops a run in use nor keeps an unused one.
func TestIdleClockIgnoresWallClockSteps(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	const id = "r-0123456789abcdef"
	ctl := g.r.newCtl(id, false, 0)
	defer g.r.releaseCtl(ctl, id)
	g.r.startIdleClock(id, 2*time.Minute)
	if at := g.r.idleStopAt(id); !strings.Contains(at.String(), " m=") {
		t.Errorf("the stop of a run never used, %v, has no monotonic reading", at)
	}
	g.r.used(id, time.Now())
	if at := g.r.idleStopAt(id); !strings.Contains(at.String(), " m=") {
		t.Errorf("the stop of a used run, %v, has no monotonic reading", at)
	}
}

func TestBatchRunHasNoIdleClock(t *testing.T) {
	t.Parallel()
	for name, jobFor := range map[string]func(*testRig) job.Job{
		"running":              func(*testRig) job.Job { return testJob() },
		"waiting for services": (*testRig).waitForever,
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				g := idleRig(t)
				id := g.mustSubmit(jobFor(g))
				time.Sleep(time.Hour)
				synctest.Wait()
				if rec := g.record(id); !active(rec.State) {
					t.Errorf("record %+v, want the run still going after an hour", rec)
				}
			})
		})
	}
}

func TestTimeLimitStillCeiling(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		g := idleRig(t)
		j := testJob()
		j.TimeLimit = 5 * time.Minute
		id, answered := g.submitServing(j, time.Hour)
		for time.Since(answered) < 6*time.Minute {
			g.r.used(id, time.Now())
			time.Sleep(10 * time.Second)
		}
		synctest.Wait()
		rec := g.record(id)
		if rec.State != Exited || rec.Reason != "TimedOut" || rec.FailureDetail != "" {
			t.Errorf("record %+v, want Exited/TimedOut with no detail", rec)
		}
		if got := rec.Finished.Sub(answered); got != 5*time.Minute {
			t.Errorf("ended after %v, want the 5m time limit", got)
		}
	})
}

// cutoffCases are the last use of a run with a five-minute time limit and a
// two-minute idle length, and how the run must end once both have passed.
var cutoffCases = map[string]struct {
	lastUse time.Duration
	reason  string
}{
	"the time limit came first": {3*time.Minute + time.Millisecond, "TimedOut"},
	"both came at once":         {3 * time.Minute, "TimedOut"},
	"the idle clock came first": {3*time.Minute - time.Millisecond, "Idle"},
}

// A monitor held up past both cutoffs reports the one that came first,
// whichever of them it noticed.
func TestIdleOrTimeLimitWhicheverCameFirst(t *testing.T) {
	t.Parallel()
	for where, jobFor := range map[string]func(*testRig) job.Job{
		"running":              func(*testRig) job.Job { return testJob() },
		"waiting for services": (*testRig).waitForever,
	} {
		for name, tc := range cutoffCases {
			t.Run(where+", "+name, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					g := idleRig(t)
					// The first look at the clock once the run is going, as
					// the idle timer first fires, takes until minute six.
					var stall atomic.Bool
					var wake time.Time
					g.r.now = func() time.Time {
						if stall.CompareAndSwap(true, false) {
							time.Sleep(time.Until(wake))
						}
						return time.Now()
					}
					j := jobFor(g)
					j.TimeLimit = 5 * time.Minute
					id, answered := g.submitServing(j, 2*time.Minute)
					synctest.Wait() // until the monitor has set its timers
					wake = answered.Add(6 * time.Minute)
					stall.Store(true)
					time.Sleep(tc.lastUse)
					g.r.used(id, time.Now())
					time.Sleep(10 * time.Minute)
					synctest.Wait()
					if rec := g.record(id); rec.Reason != tc.reason {
						t.Errorf("the run ended %s (%s) at %v, want %s", rec.Reason, rec.State, rec.Finished.Sub(answered), tc.reason)
					}
				})
			})
		}
	}
}

// A slow status answer can keep watch from its timers until both have fired,
// and it then sees them in no particular order: hence many runs.
func TestIdleAndTimeLimitPassDuringStatus(t *testing.T) {
	t.Parallel()
	for name, tc := range cutoffCases {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				g := idleRig(t)
				start := time.Now()
				g.backend.onStatus = func(string) {
					if time.Since(start) > 4*time.Minute+30*time.Second {
						time.Sleep(time.Until(start.Add(6 * time.Minute)))
					}
				}
				j := testJob()
				j.TimeLimit = 5 * time.Minute
				repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
				var ids []string
				for range 8 {
					id, err := g.r.Submit(t.Context(), SubmitRequest{Job: j, Repo: repo, Snapshot: snap, Serve: &Serve{Ports: []int{servedPort}, Idle: 2 * time.Minute}})
					if err != nil {
						t.Fatal(err)
					}
					ids = append(ids, id)
				}
				if d := time.Since(start); d != 0 {
					t.Fatalf("submitting took %v of the bubble's time", d)
				}
				for _, at := range []time.Duration{90 * time.Second, tc.lastUse} {
					time.Sleep(time.Until(start.Add(at)))
					for _, id := range ids {
						g.r.used(id, time.Now())
					}
				}
				time.Sleep(10 * time.Minute)
				synctest.Wait()
				got := map[string]int{}
				for _, id := range ids {
					got[g.record(id).Reason]++
				}
				if got[tc.reason] != len(ids) {
					t.Errorf("runs ended %v, want every one %s", got, tc.reason)
				}
			})
		})
	}
}

func TestIdleDoesNotPublishPads(t *testing.T) {
	t.Parallel()
	if publishes(Stopped, "Idle", true) {
		t.Error("a run stopped for want of use would publish its pads")
	}
}

func TestStatusShowsIdleStop(t *testing.T) {
	t.Parallel()
	s := newSSHRig(t)
	start := time.Date(2026, 12, 29, 12, 0, 0, 123456789, time.FixedZone("elsewhere", 3600))
	s.r.now = func() time.Time { return start }
	idleStop := func(id string) (at string, shown bool) {
		t.Helper()
		out, stderr, status := s.run("status "+id, "")
		if status != 0 {
			t.Fatalf("status: %d %q", status, stderr)
		}
		var st struct {
			IdleStopAt *string `json:"idle_stop_at"`
		}
		if err := json.Unmarshal([]byte(out), &st); err != nil {
			t.Fatalf("status output %q: %v", out, err)
		}
		if st.IdleStopAt == nil {
			return "", false
		}
		return *st.IdleStopAt, true
	}

	id, _ := s.submitServing(testJob(), 30*time.Minute)
	if at, _ := idleStop(id); at != "2026-12-29T11:30:00.123456789Z" {
		t.Errorf("idle_stop_at %q before any use, want the submit time plus 30m in UTC", at)
	}
	s.r.used(id, start.Add(10*time.Minute))
	if at, _ := idleStop(id); at != "2026-12-29T11:40:00.123456789Z" {
		t.Errorf("idle_stop_at %q, want the last use plus 30m in UTC", at)
	}
	if err := s.r.Cancel(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	if at, shown := idleStop(id); shown {
		t.Errorf("idle_stop_at %q for a run that has ended, want none", at)
	}
	repo, snap := s.seed(map[string]string{"b.txt": "b\n"})
	batch, err := s.r.Submit(t.Context(), SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap})
	if err != nil {
		t.Fatal(err)
	}
	if at, shown := idleStop(batch); shown {
		t.Errorf("idle_stop_at %q for a batch run, want none", at)
	}
}

// wallSet returns at as a clock set back by back would have read it: another
// wall time, and the same monotonic reading. No exported function makes one,
// so it changes the wall seconds in package time's own representation.
func wallSet(t *testing.T, at time.Time, back time.Duration) time.Time {
	t.Helper()
	const nsecBits = 30
	set := at
	*(*uint64)(unsafe.Pointer(&set)) -= uint64(back/time.Second) << nsecBits
	if d := set.Sub(at); d != 0 {
		t.Fatalf("the monotonic reading moved by %v", d)
	}
	if d := at.Round(0).Sub(set.Round(0)); d != back {
		t.Fatalf("the wall time moved back by %v, want %v", d, back)
	}
	return set
}

// The stop is told by the clock as it stands when status is asked, though it
// was set back since the idle clock started.
func TestStatusShowsIdleStopAfterWallClockStep(t *testing.T) {
	t.Parallel()
	s := newSSHRig(t)
	start := time.Now()
	later := wallSet(t, start.Add(10*time.Minute), 20*time.Minute)
	var clock atomic.Pointer[time.Time]
	clock.Store(&start)
	s.r.now = func() time.Time { return *clock.Load() }
	id, _ := s.submitServing(testJob(), 30*time.Minute)
	clock.Store(&later)

	out, stderr, status := s.run("status "+id, "")
	if status != 0 {
		t.Fatalf("status: %d %q", status, stderr)
	}
	var st struct {
		IdleStopAt string `json:"idle_stop_at"`
	}
	if err := json.Unmarshal([]byte(out), &st); err != nil {
		t.Fatalf("status output %q: %v", out, err)
	}
	// Twenty minutes are left, and the clock reads ten minutes before start.
	if want := start.Add(10 * time.Minute).UTC().Format(time.RFC3339Nano); st.IdleStopAt != want {
		t.Errorf("idle_stop_at %s, want %s", st.IdleStopAt, want)
	}
}

func TestShortDuration(t *testing.T) {
	t.Parallel()
	for d, want := range map[time.Duration]string{
		time.Minute:                         "1m",
		2 * time.Minute:                     "2m",
		30 * time.Minute:                    "30m",
		90 * time.Second:                    "1m30s",
		100 * time.Second:                   "1m40s",
		time.Hour:                           "1h",
		10 * time.Hour:                      "10h",
		90 * time.Minute:                    "1h30m",
		70 * time.Minute:                    "1h10m",
		time.Hour + 10*time.Second:          "1h0m10s",
		time.Minute + 1500*time.Millisecond: "1m1.5s",
	} {
		if got := shortDuration(d); got != want {
			t.Errorf("shortDuration(%v) = %q, want %q", d, got, want)
		}
	}
}
