// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package runner

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"allmyram.org/job"
)

// putRunWithLogs stores a record of a run in state st, finished at
// finished (zero for one still active), whose job log is a real file under
// the fake warden's log root, and returns its ID.
func (g *testRig) putRunWithLogs(st State, finished time.Time, teardownPending bool) string {
	g.t.Helper()
	id := job.NewRunID()
	dir := filepath.Join(g.backend.logRoot, id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		g.t.Fatal(err)
	}
	logPath := filepath.Join(dir, "main.log")
	if err := os.WriteFile(logPath, []byte("2026-12-19T00:00:00Z stdout F hello\n"), 0o644); err != nil {
		g.t.Fatal(err)
	}
	rec := Record{RunID: id, Job: testJob(), State: st, LogPath: logPath, TeardownPending: teardownPending,
		Created: finished.Add(-time.Minute), Finished: finished}
	if !active(st) {
		rec.Reason, rec.ExitCode = "Completed", 0
	}
	if err := g.r.store.Put(rec); err != nil {
		g.t.Fatal(err)
	}
	return id
}

// floorByLogs makes the data filesystem read as under its floor while the
// fake warden's log root holds more run directories than the returned
// value, which starts as no limit (never low); -1 makes it always low.
func (g *testRig) floorByLogs() *atomic.Int64 {
	g.t.Helper()
	var keep atomic.Int64
	keep.Store(math.MaxInt64)
	g.r.dataFloor = func() (uint64, error) {
		entries, err := os.ReadDir(g.backend.logRoot)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return 0, err
		}
		if int64(len(entries)) > keep.Load() {
			return aboveFilesystem, nil
		}
		return 1, nil
	}
	return &keep
}

func (g *testRig) logsThere(runID string) bool {
	g.t.Helper()
	_, err := os.Stat(filepath.Join(g.backend.logRoot, runID, "main.log"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		g.t.Fatal(err)
	}
	return err == nil
}

// Under the floor the runner deletes finished runs' logs, oldest finished
// first, and stops as soon as the floor is met. It never touches a run
// that is active or whose teardown is not done, and records each run whose
// logs it deleted.
func TestFloorDeletesOldestFinishedRunsLogsFirst(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	keep := g.floorByLogs()
	now := time.Now().UTC()
	middle := g.putRunWithLogs(Exited, now.Add(-2*time.Hour), false)
	oldest := g.putRunWithLogs(Stopped, now.Add(-3*time.Hour), false)
	newest := g.putRunWithLogs(Exited, now.Add(-time.Hour), false)
	running := g.putRunWithLogs(Running, time.Time{}, false)
	tearingDown := g.putRunWithLogs(Exited, now.Add(-4*time.Hour), true)

	keep.Store(4)
	before := time.Now().UTC()
	if n := g.r.freeLogsForFloor(); n != 1 {
		t.Errorf("freeLogsForFloor deleted %d runs' logs, want 1", n)
	}
	if g.logsThere(oldest) {
		t.Error("the oldest finished run's logs are still there")
	}
	if at := g.record(oldest).LogsRemoved; at.Before(before) || at.After(time.Now()) {
		t.Errorf("the oldest run's LogsRemoved = %v, want about now", at)
	}
	for _, id := range []string{middle, newest, running, tearingDown} {
		if !g.logsThere(id) {
			t.Errorf("run %s's logs went though the floor was met", id)
		}
	}
	g.waitLog("deleted finished runs' logs")

	// Above the floor nothing goes; under it, every finished run's logs.
	if n := g.r.freeLogsForFloor(); n != 0 {
		t.Errorf("above the floor freeLogsForFloor deleted %d", n)
	}
	keep.Store(-1)
	if n := g.r.freeLogsForFloor(); n != 2 {
		t.Errorf("under the floor with two finished runs' logs left, deleted %d, want 2", n)
	}
	if got, want := g.backend.removedLogs(), []string{oldest, middle, newest}; !slices.Equal(got, want) {
		t.Errorf("RemoveLogs calls %v, want oldest finished first %v", got, want)
	}
	for _, id := range []string{running, tearingDown} {
		if !g.logsThere(id) || !g.record(id).LogsRemoved.IsZero() {
			t.Errorf("run %s's logs went: it is active or still being torn down", id)
		}
	}
}

// A run whose logs the backend could not delete is not recorded as without
// them, and the next one is tried.
func TestFloorGoesOnPastLogsItCannotDelete(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	keep := g.floorByLogs()
	now := time.Now().UTC()
	stuck := g.putRunWithLogs(Exited, now.Add(-2*time.Hour), false)
	next := g.putRunWithLogs(Exited, now.Add(-time.Hour), false)
	g.backend.removeLogsErr = map[string]error{stuck: errors.New("warden: run still has pod sandbox p")}
	keep.Store(1)
	if n := g.r.freeLogsForFloor(); n != 1 {
		t.Errorf("freeLogsForFloor deleted %d, want 1", n)
	}
	if !g.record(stuck).LogsRemoved.IsZero() || !g.logsThere(stuck) {
		t.Error("the run whose logs could not be deleted is recorded without them")
	}
	if g.logsThere(next) {
		t.Error("the next run's logs were not deleted")
	}
	g.waitLog("delete the run's logs for disk space")
}

// Logs on another filesystem than the one the floor measures free nothing
// there, so the floor leaves them.
func TestFloorLeavesLogsOnAnotherFilesystem(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	keep := g.floorByLogs()
	id := g.putRunWithLogs(Exited, time.Now().Add(-time.Hour), false)
	keep.Store(-1)
	g.r.sameFilesystem = func(a, b string) bool { return false }
	if n := g.r.freeLogsForFloor(); n != 0 {
		t.Errorf("freeLogsForFloor deleted %d runs' logs from another filesystem", n)
	}
	if !g.logsThere(id) {
		t.Error("logs on another filesystem went")
	}
}

// A runner under its floor with no artifacts to delete, only finished
// runs' logs, used to refuse every run until someone cleaned up by hand.
// Deleting the logs gets it back above the floor, and the run goes
// through.
func TestSubmitDeletesLogsBeforeRefusing(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	keep := g.floorByLogs()
	old := g.putRunWithLogs(Exited, time.Now().Add(-time.Hour), false)
	keep.Store(0)
	req := submitRequest(g)
	if _, err := g.r.Submit(context.Background(), req); err != nil {
		t.Fatalf("Submit with logs to delete: %v", err)
	}
	if g.logsThere(old) {
		t.Error("the finished run's logs are still there")
	}
	// With nothing left to delete it refuses as before.
	keep.Store(-1)
	if _, err := g.r.Submit(context.Background(), req); err == nil || !strings.Contains(err.Error(), "the runner's disk is nearly full") {
		t.Errorf("Submit with nothing to delete: %v", err)
	}
}

// Attaching to a run whose logs were deleted for disk space sends no
// output but still the run's final line, saying the output was deleted,
// so the client keeps the job's exit status.
func TestAttachToARunWhoseOutputWasDeleted(t *testing.T) {
	t.Parallel()
	s := newSSHRig(t)
	keep := s.floorByLogs()
	id := s.putRunWithLogs(Exited, time.Now().Add(-time.Hour), false)
	keep.Store(-1)
	if n := s.r.freeLogsForFloor(); n != 1 {
		t.Fatalf("freeLogsForFloor deleted %d, want 1", n)
	}
	stdout, stderr, status := s.run("attach "+id, "")
	if status != 0 {
		t.Fatalf("attach: status %d, stderr %q", status, stderr)
	}
	var line finalLine
	if err := json.Unmarshal([]byte(stdout), &line); err != nil {
		t.Fatalf("attach sent %q, want only the final line: %v", stdout, err)
	}
	if !line.OutputRemoved || line.State != Exited || line.Reason != "Completed" {
		t.Errorf("final line %+v, want the run's end with OutputRemoved", line)
	}
}

// Whatever reads a run's logs is told before they go, while they are still
// there, so it can let go of them: a file held open keeps its space.
func TestFloorTellsReadersBeforeDeletingLogs(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	keep := g.floorByLogs()
	id := g.putRunWithLogs(Exited, time.Now().Add(-time.Hour), false)
	var told []string
	g.r.OnLogsRemoving(func(_ context.Context, runID string) {
		if !g.logsThere(runID) {
			t.Errorf("told of run %s's logs after they went", runID)
		}
		told = append(told, runID)
	})
	keep.Store(-1)
	if n := g.r.freeLogsForFloor(); n != 1 {
		t.Fatalf("freeLogsForFloor deleted %d, want 1", n)
	}
	if !slices.Equal(told, []string{id}) {
		t.Errorf("told of %v, want %s", told, id)
	}
}

// A backend that does not answer holds up a pass of the floor's relief,
// and with it the guard that stops runs filling the disk, for one budget
// in all, not one per run.
func TestFloorReliefHasOneBudgetPerPass(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	keep := g.floorByLogs()
	for range 5 {
		g.putRunWithLogs(Exited, time.Now().Add(-time.Hour), false)
	}
	g.backend.hangRemoveLogs = true
	g.r.removeLogsBudget = 50 * time.Millisecond
	keep.Store(-1)
	start := time.Now()
	if n := g.r.freeLogsForFloor(); n != 0 {
		t.Errorf("freeLogsForFloor deleted %d through a backend that never answers", n)
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Errorf("the pass took %v, want about one 50ms budget", took)
	}
	if calls := len(g.backend.removeLogsCalls); calls != 1 {
		t.Errorf("%d RemoveLogs calls, want the pass to stop once its budget ran out", calls)
	}
	g.waitLog("ran out of time deleting finished runs' logs")
}
