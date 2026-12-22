// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package runner

import (
	"context"
	"errors"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"allmyram.org/internal/warden"
)

func TestConfigDataFreeFloor(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	trustPath := writeTrustFile(t, dir, validTrustFile(t))
	full := `{"name":"smaug","state_dir":"/s","repo_dir":"/r","staging_root":"/st","workspace_root":"/ws","warden_socket":"/h.sock",
		"trust_file":"` + trustPath + `","host_key":"/hk"`
	load := func(body string) (Config, error) {
		p := filepath.Join(dir, "runner.json")
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return LoadConfig(p)
	}
	cfg, err := load(full + `}`)
	if err != nil || cfg.DataFreeFloorBytes != 0 {
		t.Errorf("unset: %+v %v", cfg, err)
	}
	cfg, err = load(full + `,"data_free_floor_bytes":1000}`)
	if err != nil || cfg.DataFreeFloorBytes != 1000 {
		t.Errorf("set: %+v %v", cfg, err)
	}
	if _, err := load(full + `,"data_free_floor_bytes":-1}`); err == nil {
		t.Error("a negative data_free_floor_bytes was accepted")
	}
	// It survives a write and a read, so install's runner.json keeps it.
	out := filepath.Join(dir, "written.json")
	if err := WriteConfig(out, cfg); err != nil {
		t.Fatal(err)
	}
	cfg, err = LoadConfig(out)
	if err != nil || cfg.DataFreeFloorBytes != 1000 {
		t.Errorf("after a write: %+v %v", cfg, err)
	}
}

// aboveFilesystem is a floor no filesystem can meet: the real statfs reading
// of any directory is under it.
const aboveFilesystem = math.MaxInt64

func submitRequest(g *testRig) SubmitRequest {
	repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
	return SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap}
}

func TestSubmitRefusedBelowTheFloor(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	req := submitRequest(g)
	g.r.dataFloor = func() (uint64, error) { return aboveFilesystem, nil }
	id, err := g.r.Submit(context.Background(), req)
	if err == nil || !strings.Contains(err.Error(), "the runner's disk is nearly full") ||
		!strings.Contains(err.Error(), "try again when space has been freed") {
		t.Fatalf("Submit under the floor: id %q err %v", id, err)
	}
	if strings.Contains(err.Error(), g.cfg.StagingRoot) {
		t.Errorf("the refusal names a host path: %v", err)
	}
	if n := g.backend.createCount(); n != 0 {
		t.Errorf("Create called %d times", n)
	}
	if recs, err := g.r.store.List(); err != nil || len(recs) != 0 {
		t.Errorf("a refused submit left records %v (%v)", recs, err)
	}
}

func TestSubmitAboveTheFloorIsAccepted(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	req := submitRequest(g)
	g.r.dataFloor = func() (uint64, error) { return 1, nil }
	if _, err := g.r.Submit(context.Background(), req); err != nil {
		t.Fatal(err)
	}
}

// A client that lost the answer to its submit asks again with the same key;
// it must get its run, not a refusal, even when the disk has since filled.
func TestRepeatedKeyedSubmitFindsItsRunBelowTheFloor(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	req := submitRequest(g)
	req.IdempotencyKey = "k-1"
	var low atomic.Bool
	g.r.dataFloor = func() (uint64, error) {
		if low.Load() {
			return aboveFilesystem, nil
		}
		return 1, nil
	}
	first, err := g.r.Submit(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	// Ended before the guard stops it, so only the repeat is under test.
	g.backend.mu.Lock()
	g.backend.status = map[string]warden.StatusResponse{first: {State: warden.StateExited, ExitCode: 0, Reason: "Completed"}}
	g.backend.mu.Unlock()
	g.waitFor(first, finished)
	low.Store(true)
	again, err := g.r.Submit(context.Background(), req)
	if err != nil || again != first {
		t.Errorf("repeat under the floor: %q %v, want %q", again, err, first)
	}
}

// A reading that fails is the runner's own trouble: it says so and lets the
// run through, as it does for a probe it can't take.
func TestSubmitGoesThroughWhenTheFloorCannotBeRead(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	req := submitRequest(g)
	g.r.dataFloor = func() (uint64, error) { return 0, errors.New("statfs: no such file") }
	if _, err := g.r.Submit(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	g.waitLog("free-space floor")
}

// The real thing: statfs of the staging root against a floor from the
// config, no stand-ins for the reading.
func TestFloorIsReadFromTheStagingFilesystem(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		floor int64
		want  bool
	}{
		{"floor of one byte", 1, false},
		{"floor above any filesystem", aboveFilesystem, true},
	} {
		g := newTestRig(t)
		cfg := g.cfg
		cfg.DataFreeFloorBytes = tc.floor
		r := New(cfg, g.backend)
		r.log = g.r.log
		t.Cleanup(r.Close)
		err := r.checkDiskFloor()
		if (err != nil) != tc.want {
			t.Errorf("%s: checkDiskFloor = %v, want refusal %v", tc.name, err, tc.want)
		}
	}
}

func TestRefusalNamesSmallSizesInMiB(t *testing.T) {
	t.Parallel()
	err := diskNearlyFullError(20<<20, 32<<20)
	if !strings.Contains(err.Error(), "20 MiB free") || !strings.Contains(err.Error(), "keeps 32 MiB free") {
		t.Errorf("refusal %q", err)
	}
	err = diskNearlyFullError(12<<30+1<<29, 40<<30)
	if !strings.Contains(err.Error(), "12.5 GiB free") || !strings.Contains(err.Error(), "keeps 40.0 GiB free") {
		t.Errorf("refusal %q", err)
	}
}

func TestRunIsStoppedWhenFreeSpaceFallsUnderTheFloor(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	req := submitRequest(g)
	var low atomic.Bool
	g.r.dataFloor = func() (uint64, error) {
		if low.Load() {
			return aboveFilesystem, nil
		}
		return 1, nil
	}
	id, err := g.r.Submit(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if rec := g.record(id); rec.State != Running {
		t.Fatalf("state %q before the disk fills", rec.State)
	}
	low.Store(true)
	rec := g.waitFor(id, finished)
	if rec.State != Stopped || rec.Reason != "DiskFull" || rec.ExitCode != -1 {
		t.Errorf("record %q %q %d, want Stopped, DiskFull, -1", rec.State, rec.Reason, rec.ExitCode)
	}
	g.waitStops(1)
	g.waitLog("disk is nearly full")
}

func TestEveryActiveRunIsStoppedBelowTheFloor(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	req := submitRequest(g)
	var low atomic.Bool
	g.r.dataFloor = func() (uint64, error) {
		if low.Load() {
			return aboveFilesystem, nil
		}
		return 1, nil
	}
	a, err := g.r.Submit(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	b, err := g.r.Submit(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	low.Store(true)
	for _, id := range []string{a, b} {
		if rec := g.waitFor(id, finished); rec.Reason != "DiskFull" {
			t.Errorf("run %s ended %q", id, rec.Reason)
		}
	}
}

func TestADiskFullRunPublishesNoPads(t *testing.T) {
	t.Parallel()
	if publishingReasons["DiskFull"] {
		t.Error("a run stopped for a full disk would publish pads, which need the disk it ran out of")
	}
}

// A run that finishes on its own while the disk is above the floor is not
// touched by the check.
func TestRunBelowNothingEndsNormally(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	req := submitRequest(g)
	g.r.dataFloor = func() (uint64, error) { return 1, nil }
	id, err := g.r.Submit(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	g.backend.mu.Lock()
	g.backend.status = map[string]warden.StatusResponse{id: {State: warden.StateExited, ExitCode: 0, Reason: "Completed"}}
	g.backend.mu.Unlock()
	rec := g.waitFor(id, finished)
	if rec.Reason != "Completed" {
		t.Errorf("reason %q", rec.Reason)
	}
}

// A service that fills the disk while the job's container waits on it is
// stopped too: the run never reaches watch.
func TestRunWaitingForServicesIsStoppedBelowTheFloor(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	var low atomic.Bool
	g.r.dataFloor = func() (uint64, error) {
		if low.Load() {
			return aboveFilesystem, nil
		}
		return 1, nil
	}
	hc := fastCheck()
	hc.StartPeriod = time.Hour // failures don't count, so the run keeps waiting
	g.backend.healthcheck = alwaysUnhealthy("no response")
	id := g.mustSubmit(waitingJob(hc))
	if rec := g.record(id); rec.State != WaitingForServices {
		t.Fatalf("state %q, want WaitingForServices", rec.State)
	}
	low.Store(true)
	rec := g.waitFor(id, finished)
	if rec.State != Stopped || rec.Reason != "DiskFull" {
		t.Errorf("record %q %q, want Stopped, DiskFull", rec.State, rec.Reason)
	}
}

// The runner says at start which floor it keeps, so an owner can read it
// without reading runner.json.
func TestReconcileLogsTheEffectiveFloor(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		set  int64
		want string
	}{{12345, "floor_bytes=12345 configured=true"}, {0, "configured=false"}} {
		g := newTestRig(t)
		cfg := g.cfg
		cfg.DataFreeFloorBytes = tc.set
		r := New(cfg, g.backend)
		t.Cleanup(r.Close)
		logs := &logBuffer{}
		r.SetLog(slog.New(slog.NewTextHandler(logs, nil)))
		if err := r.Reconcile(context.Background()); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(logs.String(), "free-space floor") || !strings.Contains(logs.String(), tc.want) {
			t.Errorf("floor %d: log lacks %q:\n%s", tc.set, tc.want, logs)
		}
	}
}

// floorByArchives replaces the floor's reading before any run starts the
// guard that reads it: the data filesystem reads as under its floor while
// the artifacts store holds more archives than the returned value, which
// starts as no limit (never low); -1 makes it always low.
func (g *testRig) floorByArchives() *atomic.Int64 {
	g.t.Helper()
	root := g.r.cfg.ArtifactsRoot
	var keep atomic.Int64
	keep.Store(math.MaxInt64)
	g.r.dataFloor = func() (uint64, error) {
		entries, err := os.ReadDir(root)
		if err != nil {
			return 0, err
		}
		if int64(len(entries)) > keep.Load() {
			return aboveFilesystem, nil
		}
		return 1, nil
	}
	return &keep
}

func TestFloorDeletesNearestExpiryFirst(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	keep := g.floorByArchives()
	pub, _ := testClientKey(t)
	now := time.Now().UTC()
	var ids []string
	for i, in := range []time.Duration{2 * time.Hour, time.Hour, 3 * time.Hour} {
		id, _ := g.artifactsRun(pub, map[string]string{"out.txt": strconv.Itoa(i)}, exitedOK)
		g.setExpires(id, now.Add(in))
		ids = append(ids, id)
	}
	keep.Store(2)
	before := time.Now().UTC()
	if n := g.r.freeArtifactsForFloor(); n != 1 {
		t.Errorf("freeArtifactsForFloor deleted %d, want 1", n)
	}
	if a := g.record(ids[1]).Artifacts; a == nil || a.Gone != GoneDisk || a.GoneAt.Before(before) || a.GoneAt.After(time.Now()) {
		t.Errorf("nearest expiry's artifacts %+v, want gone disk at about now", a)
	}
	g.assertArchiveKept(ids[0])
	g.assertArchiveKept(ids[2])
	g.waitLog("data disk")

	// Above the floor nothing goes; under it, whatever it takes.
	if n := g.r.freeArtifactsForFloor(); n != 0 {
		t.Errorf("above the floor freeArtifactsForFloor deleted %d", n)
	}
	keep.Store(-1)
	if n := g.r.freeArtifactsForFloor(); n != 2 {
		t.Errorf("under the floor with two archives left, deleted %d, want 2", n)
	}
}

func TestGuardFreesArchivesBeforeStoppingRuns(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	keep := g.floorByArchives()
	pub, _ := testClientKey(t)
	kept, _ := g.artifactsRun(pub, map[string]string{"out.txt": "x"}, exitedOK)
	id, err := g.r.Submit(context.Background(), submitRequest(g))
	if err != nil {
		t.Fatal(err)
	}
	keep.Store(0)
	deadline := time.Now().Add(5 * time.Second)
	for g.record(kept).Artifacts.Available() {
		if time.Now().After(deadline) {
			t.Fatal("the guard never freed the archive")
		}
		time.Sleep(5 * time.Millisecond)
	}
	// Several of the guard's readings later, the run still runs.
	time.Sleep(10 * g.r.poll)
	if rec := g.record(id); rec.State != Running {
		t.Errorf("run %s %q %q, want still Running: deleting the archive freed enough", id, rec.State, rec.Reason)
	}
	if a := g.record(kept).Artifacts; a.Gone != GoneDisk {
		t.Errorf("artifacts %+v, want gone disk", a)
	}
}

func TestSubmitFreesArchivesBeforeRefusing(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	keep := g.floorByArchives()
	pub, _ := testClientKey(t)
	kept, _ := g.artifactsRun(pub, map[string]string{"out.txt": "x"}, exitedOK)
	req := submitRequest(g)
	keep.Store(0)
	if _, err := g.r.Submit(context.Background(), req); err != nil {
		t.Fatalf("Submit with an archive to free: %v", err)
	}
	if a := g.record(kept).Artifacts; a == nil || a.Gone != GoneDisk {
		t.Errorf("artifacts %+v, want gone disk", a)
	}
	// With nothing left to free it refuses as before.
	keep.Store(-1)
	if _, err := g.r.Submit(context.Background(), req); err == nil || !strings.Contains(err.Error(), "the runner's disk is nearly full") {
		t.Errorf("Submit with nothing to free: %v", err)
	}
}

// Archives on another filesystem than the one the floor measures free
// nothing there, so the floor leaves them.
func TestFloorLeavesArchivesOnAnotherFilesystem(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	keep := g.floorByArchives()
	pub, _ := testClientKey(t)
	id, _ := g.artifactsRun(pub, map[string]string{"out.txt": "x"}, exitedOK)
	keep.Store(-1)
	g.r.sameFilesystem = func(a, b string) bool { return false }
	if n := g.r.freeArtifactsForFloor(); n != 0 {
		t.Errorf("freeArtifactsForFloor deleted %d archives from another filesystem", n)
	}
	g.assertArchiveKept(id)
}

// The guard and a Submit that both find the disk low free it one at a
// time, and each decides from the reading after: a Submit that finds the
// guard has already freed enough goes through.
func TestFloorDecisionsUseTheReadingAfterFreeing(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	var low atomic.Bool
	g.r.dataFloor = func() (uint64, error) {
		if low.Load() {
			return aboveFilesystem, nil
		}
		return 1, nil
	}
	req := submitRequest(g)
	// The first reading is low; by the time this caller frees, another
	// has freed enough.
	low.Store(true)
	g.r.testHookFreeing = func() { low.Store(false) }
	if _, err := g.r.Submit(context.Background(), req); err != nil {
		t.Errorf("Submit refused on a reading taken before space was freed: %v", err)
	}
}

func TestOnSameFilesystem(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if !onSameFilesystem(dir, t.TempDir()) {
		t.Error("two temporary directories are on different filesystems")
	}
	if onSameFilesystem(dir, "/dev") {
		t.Error("a temporary directory is on /dev's filesystem")
	}
	// One it can't read is taken to be the same, so the floor still tries.
	if !onSameFilesystem(dir, filepath.Join(dir, "missing")) {
		t.Error("a missing directory is taken to be elsewhere")
	}
}
