// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package runner

import (
	"context"
	"encoding/json"
	"reflect"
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
	t.Parallel()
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
	waitForNames(t, g, id)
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
	t.Parallel()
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

// waitForNames waits until the run's usage holds names from a walk.
func waitForNames(t *testing.T, g *testRig, id string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		if u := g.r.usage.report(id); u != nil && u.Discarded != nil && len(u.Discarded.Largest) > 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("no walk's names kept within 2s")
		}
		time.Sleep(time.Millisecond)
	}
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
	t.Parallel()
	g := newTestRig(t)
	id := g.discardedRun(func(ctx context.Context, r warden.ProbeRequest) (warden.ProbeResponse, error) {
		return warden.ProbeResponse{OverlayBytes: 2 * NotableDiscardBytes, Largest: walkNames(r)}, nil
	})
	waitForWalks(t, g, 1)
	g.endRun(id)
}

// A run's probes never overlap, however slow one is.
func TestProbesNeverOverlap(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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

// A walk that failed leaves the baseline where it was, so a stable big cache
// is walked again, after walkEvery, rather than never named.
func TestAFailedWalkIsTriedAgain(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	var walks atomic.Int32
	id := g.discardedRun(func(ctx context.Context, r warden.ProbeRequest) (warden.ProbeResponse, error) {
		if r.Walk && walks.Add(1) == 1 {
			return warden.ProbeResponse{}, &warden.Error{Message: "the walk failed"}
		}
		return warden.ProbeResponse{TmpBytes: 2 * NotableDiscardBytes, Largest: walkNames(r)}, nil
	})
	waitForWalks(t, g, 2)
	waitForNames(t, g, id)
	g.endRun(id)
}

// A small filesystem growing must not walk a big one that has stopped.
func TestSmallGrowthDoesNotWalkABigFilesystemThatStopped(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	var tmp, overlay atomic.Int64
	tmp.Store(500 * mib)
	id := g.discardedRun(func(ctx context.Context, r warden.ProbeRequest) (warden.ProbeResponse, error) {
		return warden.ProbeResponse{TmpBytes: tmp.Load(), OverlayBytes: overlay.Load(), Largest: walkNames(r)}, nil
	})
	waitForWalks(t, g, 1)
	waitForNames(t, g, id)
	tmp.Store(400 * mib)
	overlay.Store(mib)
	before := len(g.backend.probeCalls())
	waitForProbes(t, g, before+4)
	time.Sleep(3 * g.r.walkEvery)
	if got := countWalks(g); got != 1 {
		t.Errorf("%d walks, want the one: /tmp shrank and the overlay is small", got)
	}
	g.endRun(id)
}

// The usage reaches the client through status and attach's final line as
// the record holds it.
func TestStatusAndAttachCarryTheUsage(t *testing.T) {
	t.Parallel()
	s := newSSHRig(t)
	s.r.poll = 2 * time.Millisecond
	s.r.probeEvery = 5 * time.Millisecond
	s.backend.mu.Lock()
	s.backend.probe = func(ctx context.Context, r warden.ProbeRequest) (warden.ProbeResponse, error) {
		return warden.ProbeResponse{TmpBytes: 300 * mib, Largest: []warden.ProbeDir{{Path: "/tmp/.cache", Bytes: 290 * mib, Memory: true}}}, nil
	}
	s.backend.mu.Unlock()
	repo, snap := s.seed(map[string]string{"a.txt": "a\n"})
	id, err := s.r.Submit(context.Background(), SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap})
	if err != nil {
		t.Fatal(err)
	}
	waitForProbes(t, s.testRig, 2)
	waitForNames(t, s.testRig, id)
	s.backend.setStatus(id, warden.StatusResponse{State: warden.StateExited, Reason: "Completed", Usage: warden.Usage{MemoryPeak: gibibyte, CPUUsec: 5e6}})
	s.waitFor(id, func(r Record) bool { return finished(r) && !r.TeardownPending })

	want := RunUsage{MemoryPeakBytes: gibibyte, CPUSeconds: 5, Discarded: &Discarded{TmpPeakBytes: 300 * mib,
		Largest: []DirUsage{{Path: "/tmp/.cache", Bytes: 290 * mib, Memory: true}}}}
	out, _, _ := s.run("status "+id, "")
	var st statusLine
	if err := json.Unmarshal([]byte(out), &st); err != nil || !reflect.DeepEqual(st.Usage, &want) {
		t.Errorf("status %q: usage %+v (%v), want %+v", out, st.Usage, err, want)
	}
	out, _, _ = s.run("attach "+id, "")
	lines := strings.Split(strings.TrimSpace(out), "\n")
	var final finalLine
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &final); err != nil || !reflect.DeepEqual(final.Usage, &want) {
		t.Errorf("attach output %q: usage %+v (%v), want %+v", out, final.Usage, err, want)
	}
	for _, field := range []string{`"memory_peak_bytes":1073741824`, `"cpu_seconds":5`, `"tmp_peak_bytes":314572800`, `"path":"/tmp/.cache"`, `"memory":true`} {
		if !strings.Contains(out, field) {
			t.Errorf("attach output %q lacks %s", out, field)
		}
	}
}

// Each filesystem's peak keeps its own names: a later peak of the other one,
// after the first was cleaned up, must not replace them.
func TestEachPeakKeepsItsNames(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	var tmp, overlay atomic.Int64
	tmp.Store(600 * mib)
	id := g.discardedRun(func(ctx context.Context, r warden.ProbeRequest) (warden.ProbeResponse, error) {
		resp := warden.ProbeResponse{TmpBytes: tmp.Load(), OverlayBytes: overlay.Load()}
		if r.Walk {
			if resp.TmpBytes > 0 {
				resp.Largest = append(resp.Largest, warden.ProbeDir{Path: "/tmp/cache", Bytes: resp.TmpBytes, Memory: true})
			}
			if resp.OverlayBytes > 0 {
				resp.Largest = append(resp.Largest, warden.ProbeDir{Path: "/var/big", Bytes: resp.OverlayBytes})
			}
		}
		return resp, nil
	})
	waitForWalks(t, g, 1)
	waitForNames(t, g, id)
	tmp.Store(0) // the job cleaned up /tmp, then filled the disk
	overlay.Store(900 * mib)
	waitForWalks(t, g, 2)
	for deadline := time.Now().Add(2 * time.Second); len(g.r.usage.report(id).Discarded.Largest) != 2; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("names %+v within 2s, want both", g.r.usage.report(id).Discarded.Largest)
		}
	}
	rec := g.endRun(id)
	want := []DirUsage{{Path: "/var/big", Bytes: 900 * mib}, {Path: "/tmp/cache", Bytes: 600 * mib, Memory: true}}
	if got := rec.Usage.Discarded.Largest; !reflect.DeepEqual(got, want) {
		t.Errorf("largest = %+v, want %+v", got, want)
	}
}

// A run that is still going shows the figures so far: the latest samples and
// the peaks, not nothing until it ends.
func TestStatusOfARunningRunCarriesTheFiguresSoFar(t *testing.T) {
	t.Parallel()
	s := newSSHRig(t)
	s.r.poll = 2 * time.Millisecond
	s.r.probeEvery = 5 * time.Millisecond
	s.backend.mu.Lock()
	s.backend.probe = func(ctx context.Context, r warden.ProbeRequest) (warden.ProbeResponse, error) {
		return warden.ProbeResponse{TmpBytes: 300 * mib}, nil
	}
	s.backend.mu.Unlock()
	repo, snap := s.seed(map[string]string{"a.txt": "a\n"})
	id, err := s.r.Submit(context.Background(), SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap})
	if err != nil {
		t.Fatal(err)
	}
	s.backend.setStatus(id, warden.StatusResponse{State: warden.StateRunning, Usage: warden.Usage{MemoryPeak: gibibyte, CPUUsec: 5e6}})
	waitForProbes(t, s.testRig, 2)

	want := RunUsage{MemoryPeakBytes: gibibyte, CPUSeconds: 5, Discarded: &Discarded{TmpPeakBytes: 300 * mib}}
	deadline := time.Now().Add(2 * time.Second)
	for {
		out, _, _ := s.run("status "+id, "")
		var st statusLine
		if err := json.Unmarshal([]byte(out), &st); err != nil {
			t.Fatalf("status %q: %v", out, err)
		}
		if st.State != Running {
			t.Fatalf("status %q: state %s, want Running", out, st.State)
		}
		if reflect.DeepEqual(st.Usage, &want) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("status %q: usage %+v within 2s, want %+v", out, st.Usage, want)
		}
		time.Sleep(5 * time.Millisecond)
	}
}
