// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package runner

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"allmyram.org/internal/telemetry"
	"allmyram.org/internal/warden"
)

// discardedRun runs one job against a fake warden whose probe answers with
// probe (nil: the warden has none), polling fast, and returns the run's ID.
// The test ends the run with endRun.
func (g *testRig) discardedRun(probe func(ctx context.Context, r warden.ProbeRequest) (warden.ProbeResponse, error)) string {
	g.t.Helper()
	g.r.poll = 2 * time.Millisecond
	g.r.probeEvery = 5 * time.Millisecond
	g.r.walkEvery = 20 * time.Millisecond
	g.backend.mu.Lock()
	g.backend.probe = probe
	g.backend.mu.Unlock()
	repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
	id, err := g.r.Submit(context.Background(), SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap})
	if err != nil {
		g.t.Fatal(err)
	}
	return id
}

// endRun makes the run's job exit, with the usage its cgroup shows.
func (g *testRig) endRun(id string) Record {
	g.t.Helper()
	g.backend.setStatus(id, warden.StatusResponse{State: warden.StateExited, Reason: "Completed",
		Usage: warden.Usage{MemoryPeak: 2 * gibibyte, CPUUsec: 90e6}})
	return g.waitFor(id, func(r Record) bool { return finished(r) && !r.TeardownPending })
}

func waitForProbes(t *testing.T, g *testRig, n int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for len(g.backend.probeCalls()) < n {
		if time.Now().After(deadline) {
			t.Fatalf("%d probe calls within 2s, want %d", len(g.backend.probeCalls()), n)
		}
		time.Sleep(time.Millisecond)
	}
}

const mib = 1 << 20

// What a run's record and its telemetry say are the peaks of what the probe
// measured, not the last figures, and the directories from the walk nearest
// the peak.
func TestDiscardedPeaksAndNamesAreKept(t *testing.T) {
	g := newTestRig(t)
	ends := g.collectRunEnds()
	var tmp, overlay atomic.Int64
	tmp.Store(100 * mib)
	overlay.Store(10 * mib)
	id := g.discardedRun(func(ctx context.Context, r warden.ProbeRequest) (warden.ProbeResponse, error) {
		resp := warden.ProbeResponse{TmpBytes: tmp.Load(), OverlayBytes: overlay.Load()}
		if r.Walk {
			resp.Largest = []warden.ProbeDir{{Path: "/tmp/.rustup", Bytes: resp.TmpBytes - 5*mib}, {Path: "/var/tmp/x", Bytes: 3 * mib}}
		}
		return resp, nil
	})
	waitForProbes(t, g, 2)
	tmp.Store(1300 * mib)
	overlay.Store(40 * mib)
	waitForWalks(t, g, 1)
	// The job deletes most of it, and the probes see that.
	tmp.Store(200 * mib)
	overlay.Store(20 * mib)
	waitForProbes(t, g, len(g.backend.probeCalls())+3)
	rec := g.endRun(id)
	u := rec.Usage
	if u == nil || u.MemoryPeakBytes != 2*gibibyte || u.CPUSeconds != 90 {
		t.Fatalf("usage = %+v, want the cgroup's 2 GiB peak and 90 s of CPU", u)
	}
	d := u.Discarded
	if d == nil || d.TmpPeakBytes != 1300*mib || d.OverlayPeakBytes != 40*mib {
		t.Fatalf("discarded = %+v, want peaks of 1300 MiB in /tmp and 40 MiB on the overlay", d)
	}
	if len(d.Largest) != 2 || d.Largest[0] != (DirUsage{Path: "/tmp/.rustup", Bytes: 1295 * mib}) {
		t.Errorf("largest = %+v, want the walk taken at the peak, /tmp/.rustup first", d.Largest)
	}
	e := nextRunEnd(t, ends)
	if e.Discarded == nil || *e.Discarded != (telemetry.DiscardedPeaks{Tmp: 1300 * mib, Overlay: 40 * mib}) {
		t.Errorf("run end discarded = %+v, want the peaks only", e.Discarded)
	}
}

// A walk happens only above the threshold, once it has grown, and not more
// often than walkEvery; the totals are read all the while.
func TestWalkOnlyWhenBigAndGrownAndNotTooOften(t *testing.T) {
	g := newTestRig(t)
	var size atomic.Int64
	size.Store(NotableDiscardBytes) // at the threshold, not over it
	id := g.discardedRun(func(ctx context.Context, r warden.ProbeRequest) (warden.ProbeResponse, error) {
		return warden.ProbeResponse{TmpBytes: size.Load(), Largest: walkNames(r)}, nil
	})
	waitForProbes(t, g, 6)
	for _, c := range g.backend.probeCalls() {
		if c.Walk {
			t.Fatalf("walked while holding no more than the threshold: %+v", g.backend.probeCalls())
		}
	}
	size.Store(NotableDiscardBytes + 1)
	waitForWalks(t, g, 1)
	// Unchanged since that walk: no more, however long we wait.
	time.Sleep(3 * g.r.walkEvery)
	if got := countWalks(g); got != 1 {
		t.Errorf("%d walks of an unchanged tmp, want 1", got)
	}
	size.Store(NotableDiscardBytes + 50*mib)
	waitForWalks(t, g, 2)
	g.endRun(id)
}

func walkNames(r warden.ProbeRequest) []warden.ProbeDir {
	if !r.Walk {
		return nil
	}
	return []warden.ProbeDir{{Path: "/tmp/big", Bytes: 1}}
}

func countWalks(g *testRig) int {
	n := 0
	for _, c := range g.backend.probeCalls() {
		if c.Walk {
			n++
		}
	}
	return n
}

func waitForWalks(t *testing.T, g *testRig, n int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for countWalks(g) < n {
		if time.Now().After(deadline) {
			t.Fatalf("%d walks within 2s, want %d", countWalks(g), n)
		}
		time.Sleep(time.Millisecond)
	}
}

// The overlay counts toward the threshold as /tmp does.
func TestWalkWhenOnlyTheOverlayIsBig(t *testing.T) {
	g := newTestRig(t)
	id := g.discardedRun(func(ctx context.Context, r warden.ProbeRequest) (warden.ProbeResponse, error) {
		return warden.ProbeResponse{OverlayBytes: 2 * NotableDiscardBytes, Largest: walkNames(r)}, nil
	})
	waitForWalks(t, g, 1)
	g.endRun(id)
}

// A run's probes never overlap, however slow one is.
func TestProbesNeverOverlap(t *testing.T) {
	g := newTestRig(t)
	var inFlight, most atomic.Int32
	var mu sync.Mutex
	id := g.discardedRun(func(ctx context.Context, r warden.ProbeRequest) (warden.ProbeResponse, error) {
		now := inFlight.Add(1)
		mu.Lock()
		most.Store(max(most.Load(), now))
		mu.Unlock()
		defer inFlight.Add(-1)
		time.Sleep(15 * time.Millisecond) // three probeEvery intervals
		return warden.ProbeResponse{TmpBytes: 2 * NotableDiscardBytes, Largest: walkNames(r)}, nil
	})
	waitForProbes(t, g, 4)
	g.endRun(id)
	if got := most.Load(); got != 1 {
		t.Errorf("%d probes at once, want 1", got)
	}
}

// A probe that fails, for any reason, costs the run nothing and the client
// no figures: the run's usage has the cgroup's numbers and no discarded part.
func TestFailedProbesLeaveNoDiscardedFiguresAndWarnOnce(t *testing.T) {
	g := newTestRig(t)
	id := g.discardedRun(nil) // the fake warden has no probe: every call is refused
	waitForProbes(t, g, 4)
	rec := g.endRun(id)
	if rec.Usage == nil || rec.Usage.Discarded != nil || rec.Usage.MemoryPeakBytes != 2*gibibyte {
		t.Errorf("usage = %+v, want the cgroup's figures and nothing discarded", rec.Usage)
	}
	if rec.State != Exited || rec.Reason != "Completed" {
		t.Errorf("run = %s %s, want it unaffected", rec.State, rec.Reason)
	}
	if got := strings.Count(g.logs.String(), "usage probe unavailable"); got != 1 {
		t.Errorf("logged the unavailable probe %d times, want once:\n%s", got, g.logs.String())
	}
}

// A run with no figures at all, as one finished by a restarted runner,
// records no usage: the client says nothing rather than zeros.
func TestNoUsageWhenNothingWasMeasured(t *testing.T) {
	g := newTestRig(t)
	repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
	id, err := g.r.Submit(context.Background(), SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap})
	if err != nil {
		t.Fatal(err)
	}
	if err := g.r.Cancel(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	rec := g.waitFor(id, func(r Record) bool { return finished(r) && !r.TeardownPending })
	if rec.Usage != nil {
		t.Errorf("usage = %+v, want none", rec.Usage)
	}
}

// What attach and status show is written when the outcome is, before the
// sandbox is stopped: the final line must not wait for the teardown.
func TestUsageIsRecordedBeforeTheSandboxStops(t *testing.T) {
	g := newTestRig(t)
	g.backend.mu.Lock()
	g.backend.hangStop = true
	g.backend.mu.Unlock()
	g.r.stopTimeout = 50 * time.Millisecond
	id := g.discardedRun(func(ctx context.Context, r warden.ProbeRequest) (warden.ProbeResponse, error) {
		return warden.ProbeResponse{TmpBytes: 7 * mib}, nil
	})
	waitForProbes(t, g, 1)
	g.backend.setStatus(id, warden.StatusResponse{State: warden.StateExited, Reason: "Completed",
		Usage: warden.Usage{MemoryPeak: gibibyte, CPUUsec: 3e6}})
	rec := g.waitFor(id, func(r Record) bool { return r.State == Exited && r.Usage != nil })
	if !rec.TeardownPending || rec.Usage.Discarded == nil || rec.Usage.Discarded.TmpPeakBytes != 7*mib || rec.Usage.MemoryPeakBytes != gibibyte {
		t.Errorf("record %+v: want the usage written while the teardown is pending", rec)
	}
}
