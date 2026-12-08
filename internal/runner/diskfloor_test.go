// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package runner

import (
	"context"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"allmyram.org/internal/warden"
)

func TestConfigDataFreeFloor(t *testing.T) {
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
	if publishingReasons["DiskFull"] {
		t.Error("a run stopped for a full disk would publish pads, which need the disk it ran out of")
	}
}

// A run that finishes on its own while the disk is above the floor is not
// touched by the check.
func TestRunBelowNothingEndsNormally(t *testing.T) {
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

// A job that finished between two polls, on a disk another run then filled,
// keeps its own exit status and its pads' fate.
func TestDiskFullDoesNotHideAnExit(t *testing.T) {
	g := newTestRig(t)
	req := submitRequest(g)
	id, err := g.r.Submit(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	g.backend.mu.Lock()
	g.backend.status = map[string]warden.StatusResponse{id: {State: warden.StateExited, ExitCode: 3, Reason: "Error", LogPath: "/logs/main.log"}}
	g.backend.mu.Unlock()
	o := g.r.diskFullOutcome(id)
	if o.state != Exited || o.reason != "Error" || o.exitCode != 3 || o.logPath != "/logs/main.log" {
		t.Errorf("outcome %+v, want the job's own exit", *o)
	}

	g.backend.mu.Lock()
	g.backend.status = map[string]warden.StatusResponse{id: {State: warden.StateRunning}}
	g.backend.mu.Unlock()
	if o := g.r.diskFullOutcome(id); o.reason != "DiskFull" {
		t.Errorf("outcome %+v for a job still running, want DiskFull", *o)
	}

	g.backend.mu.Lock()
	g.backend.hangStatus = true
	g.backend.mu.Unlock()
	g.r.logPathWait = 50 * time.Millisecond
	if o := g.r.diskFullOutcome(id); o.reason != "DiskFull" {
		t.Errorf("outcome %+v with no answer from the warden, want DiskFull", *o)
	}
}
