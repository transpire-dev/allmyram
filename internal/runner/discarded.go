// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package runner

import (
	"cmp"
	"context"
	"slices"
	"sync"
	"time"

	"allmyram.org/internal/telemetry"
	"allmyram.org/internal/warden"
)

// A job's own files, everything outside its workspace and pads, are lost
// when it ends: /tmp is memory and the rest of its root filesystem is disk.
// Neither is visible once the container exits, so the runner measures both
// through the warden's probe while the job runs and keeps the peaks.

const (
	// NotableDiscardBytes is how much a job must hold in /tmp or have written
	// to its root filesystem before the runner walks the tree to name the
	// largest directories, and before the client says anything about it.
	NotableDiscardBytes = 256 << 20

	// defaultProbeEvery is how often a run's totals are read. They are
	// statfs calls: about 40 ms of process start-up in the job's container.
	defaultProbeEvery = 10 * time.Second
	// defaultWalkEvery is the least time between a run's walks, which can
	// take seconds of the job's own CPU.
	defaultWalkEvery = time.Minute
	// probeWait bounds one Probe call, above the warden's own limit on the
	// probe, so a stuck warden cannot hold a run's probing up for long.
	probeWait = 30 * time.Second
)

// RunUsage is what a run used, as the client is shown it.
type RunUsage struct {
	// MemoryPeakBytes is the most memory the job's cgroup held, /tmp
	// included.
	MemoryPeakBytes int64 `json:"memory_peak_bytes"`
	// CPUSeconds is the CPU time the job's cgroup used.
	CPUSeconds float64 `json:"cpu_seconds"`
	// Discarded says what the job held that was lost when it ended. It is
	// absent when no probe measured it.
	Discarded *Discarded `json:"discarded,omitempty"`
}

// Discarded is the most a job held in /tmp and wrote to its root filesystem,
// sampled while it ran.
type Discarded struct {
	// TmpPeakBytes is the most /tmp held: memory, which counts against the
	// job's memory limit.
	TmpPeakBytes int64 `json:"tmp_peak_bytes"`
	// OverlayPeakBytes is the most the job wrote to the rest of its root
	// filesystem: disk.
	OverlayPeakBytes int64 `json:"overlay_peak_bytes"`
	// Largest names the directories the job wrote the most in, biggest
	// first, from the walk nearest the peak. It is empty when the run never
	// held more than NotableDiscardBytes.
	Largest []DirUsage `json:"largest,omitempty"`
	// LargestTruncated says a walk stopped at a cap or could not keep every
	// directory, so a larger one may be missing and the sizes are lower
	// bounds.
	LargestTruncated bool `json:"largest_truncated,omitempty"`
}

// DirUsage is a directory and what a job wrote in it.
type DirUsage struct {
	Path  string `json:"path"`
	Bytes int64  `json:"bytes"`
	// Memory says the directory is in /tmp, which is memory, not disk.
	Memory bool `json:"memory,omitempty"`
}

// discardedSamples is what a run's probes have found so far.
type discardedSamples struct {
	probed               bool // at least one probe measured
	tmpPeak, overlayPeak int64
	// tmpNames and overlayNames are the directories in /tmp and on disk from
	// the walks taken when each held the most, tmpNamesAt and overlayNamesAt:
	// one filesystem's peak must keep its names when the other peaks later.
	// namesTruncated is true if either walk was partial.
	tmpNames, overlayNames               []warden.ProbeDir
	tmpNamesAt, overlayNamesAt           int64
	tmpNamesPartial, overlayNamesPartial bool

	inFlight            bool
	lastProbe, lastWalk time.Time
	// walkedTmp and walkedOverlay are the totals the last walk that worked
	// was started at; walking, those of the walk in progress.
	walkedTmp, walkedOverlay, walkingTmp, walkingOverlay int64
	warned                                               bool
}

// beginProbe says whether to probe the run now, and if so marks one in
// flight: never two at once, and none within every of the last.
func (b *usageBook) beginProbe(runID string, every time.Duration, now time.Time) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	d := &b.entry(runID).discarded
	if d.inFlight || (!d.lastProbe.IsZero() && now.Sub(d.lastProbe) < every) {
		return false
	}
	d.inFlight, d.lastProbe = true, now
	return true
}

func (b *usageBook) endProbe(runID string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.entry(runID).discarded.inFlight = false
}

// sampled adds a probe's answer, from a walk if walked, and says whether to
// walk now: when /tmp or the overlay holds more than NotableDiscardBytes, has
// grown since the last walk began, and the last walk began at least every ago.
func (b *usageBook) sampled(runID string, resp warden.ProbeResponse, walked bool, every time.Duration, now time.Time) (walk bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	d := &b.entry(runID).discarded
	d.probed = true
	d.tmpPeak = max(d.tmpPeak, resp.TmpBytes)
	d.overlayPeak = max(d.overlayPeak, resp.OverlayBytes)
	if walked {
		var inTmp, onDisk []warden.ProbeDir
		for _, dir := range resp.Largest {
			if dir.Memory {
				inTmp = append(inTmp, dir)
			} else {
				onDisk = append(onDisk, dir)
			}
		}
		if resp.TmpBytes >= d.tmpNamesAt {
			d.tmpNames, d.tmpNamesAt, d.tmpNamesPartial = inTmp, resp.TmpBytes, resp.Truncated
		}
		if resp.OverlayBytes >= d.overlayNamesAt {
			d.overlayNames, d.overlayNamesAt, d.overlayNamesPartial = onDisk, resp.OverlayBytes, resp.Truncated
		}
	}
	if walked {
		// The baseline moves only once a walk has worked, so one that failed
		// is tried again.
		d.walkedTmp, d.walkedOverlay = d.walkingTmp, d.walkingOverlay
		return false
	}
	// The same filesystem must be big and have grown, so a small one growing
	// does not set off a walk of a big one that has not.
	notable := func(now, walkedAt int64) bool { return now > NotableDiscardBytes && now > walkedAt }
	if !(notable(resp.TmpBytes, d.walkedTmp) || notable(resp.OverlayBytes, d.walkedOverlay)) ||
		(!d.lastWalk.IsZero() && now.Sub(d.lastWalk) < every) {
		return false
	}
	d.lastWalk, d.walkingTmp, d.walkingOverlay = now, resp.TmpBytes, resp.OverlayBytes
	return true
}

// firstFailure reports whether this is the run's first failed probe, so the
// runner logs it once.
func (b *usageBook) firstFailure(runID string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	d := &b.entry(runID).discarded
	first := !d.warned
	d.warned = true
	return first
}

// report is what the run has used so far, or nil if nothing was measured:
// no figures, as for a run a restarted runner finished, is not zero use.
func (b *usageBook) report(runID string) *RunUsage {
	b.mu.Lock()
	defer b.mu.Unlock()
	u := b.runs[runID]
	if u == nil || (u.peak == 0 && u.cpuUsec == 0 && !u.discarded.probed) {
		return nil
	}
	ru := &RunUsage{MemoryPeakBytes: u.peak, CPUSeconds: float64(u.cpuUsec) / 1e6}
	if d := u.discarded; d.probed {
		ru.Discarded = &Discarded{TmpPeakBytes: d.tmpPeak, OverlayPeakBytes: d.overlayPeak,
			LargestTruncated: d.tmpNamesPartial || d.overlayNamesPartial}
		for _, dir := range append(slices.Clone(d.tmpNames), d.overlayNames...) {
			ru.Discarded.Largest = append(ru.Discarded.Largest, DirUsage{Path: dir.Path, Bytes: dir.Bytes, Memory: dir.Memory})
		}
		slices.SortStableFunc(ru.Discarded.Largest, func(a, b DirUsage) int { return cmp.Compare(b.Bytes, a.Bytes) })
	}
	return ru
}

// peaks is the part of a run's usage telemetry carries: peaks, never names.
func (u *RunUsage) peaks() *telemetry.DiscardedPeaks {
	if u == nil || u.Discarded == nil {
		return nil
	}
	return &telemetry.DiscardedPeaks{Tmp: u.Discarded.TmpPeakBytes, Overlay: u.Discarded.OverlayPeakBytes}
}

// sampleDiscarded starts a probe of the run's job unless one is under way or
// the last was recent. It runs in the background, counted by wg, so a slow
// walk never holds up the status poll; ctx ends it with the run.
func (r *Runner) sampleDiscarded(ctx context.Context, wg *sync.WaitGroup, runID string) {
	if !r.usage.beginProbe(runID, r.probeEvery, time.Now()) {
		return
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer r.usage.endProbe(runID)
		walk := r.probe(ctx, runID, false)
		for walk {
			walk = false
			r.probe(ctx, runID, true)
		}
	}()
}

// probe makes one Probe call and records its answer. It reports whether to
// walk next. A probe that fails is a missing sample, not a failure of the
// run: it is logged once per run.
func (r *Runner) probe(runCtx context.Context, runID string, walk bool) (walkNext bool) {
	ctx, cancel := context.WithTimeout(runCtx, probeWait)
	defer cancel()
	resp, err := r.backend.Probe(ctx, warden.ProbeRequest{RunID: runID, Walk: walk})
	if err != nil {
		// Not when the run has ended: its Stop cancels the probe in flight.
		if runCtx.Err() == nil && r.usage.firstFailure(runID) {
			r.log.Warn("usage probe unavailable; the run will report nothing for what its job left behind", "run_id", runID, "err", err)
		}
		return false
	}
	return r.usage.sampled(runID, resp, walk, r.walkEvery, time.Now())
}
