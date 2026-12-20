// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package runner

import (
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"allmyram.org/internal/telemetry"
	"allmyram.org/internal/warden"
)

const gibibyte = 1 << 30

// runUsage is what one run has used, from its status polls and its Stop.
type runUsage struct {
	memory         int64     // memory.current at the latest poll
	polledAt       time.Time // when the latest poll was answered
	peak           int64
	cpuUsec        int64
	usedGiBMinutes float64
	discarded      discardedSamples
}

// usageBook keeps the usage of the runs this process watches, from their
// first poll until their end is reported.
type usageBook struct {
	mu   sync.Mutex
	runs map[string]*runUsage
}

func (b *usageBook) entry(runID string) *runUsage {
	if b.runs == nil {
		b.runs = map[string]*runUsage{}
	}
	u := b.runs[runID]
	if u == nil {
		u = &runUsage{}
		b.runs[runID] = u
	}
	return u
}

// polled adds a status poll answered at at: the memory the previous poll saw
// counts for the time since it.
func (b *usageBook) polled(runID string, use warden.Usage, at time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	u := b.entry(runID)
	if !u.polledAt.IsZero() {
		u.usedGiBMinutes += float64(u.memory) / gibibyte * at.Sub(u.polledAt).Minutes()
	}
	u.memory, u.polledAt = use.MemoryCurrent, at
	u.peak = max(u.peak, use.MemoryPeak)
	u.cpuUsec = use.CPUUsec
}

// stopped merges the final usage a Stop read. A Stop that failed may have
// read nothing, so this keeps the larger figures.
func (b *usageBook) stopped(runID string, use warden.Usage) {
	b.mu.Lock()
	defer b.mu.Unlock()
	u := b.entry(runID)
	u.peak = max(u.peak, use.MemoryPeak)
	u.cpuUsec = max(u.cpuUsec, use.CPUUsec)
}

// take returns the run's usage and forgets it.
func (b *usageBook) take(runID string) runUsage {
	b.mu.Lock()
	defer b.mu.Unlock()
	var u runUsage
	if p := b.runs[runID]; p != nil {
		u = *p
	}
	delete(b.runs, runID)
	return u
}

// gauges returns each polled run's latest memory and CPU time, by run ID.
func (b *usageBook) gauges() []telemetry.RunGauge {
	b.mu.Lock()
	defer b.mu.Unlock()
	var gs []telemetry.RunGauge
	for id, u := range b.runs {
		if u.polledAt.IsZero() {
			continue // known only from its Stop: it is ending
		}
		gs = append(gs, telemetry.RunGauge{RunID: id, Memory: u.memory, CPU: time.Duration(u.cpuUsec) * time.Microsecond})
	}
	slices.SortFunc(gs, func(a, b telemetry.RunGauge) int { return strings.Compare(a.RunID, b.RunID) })
	return gs
}

// runEnd describes an ended run from its record and its usage.
func runEnd(rec Record, u runUsage) telemetry.RunEnd {
	limit := rec.Job.Limits.MemoryBytes
	var kept *telemetry.ArtifactCounts
	if a := rec.Artifacts; a != nil && a.Files > 0 && a.NotKept == "" {
		kept = &telemetry.ArtifactCounts{Files: int64(a.Files), Bytes: a.Bytes}
	}
	return telemetry.RunEnd{
		RunID:              rec.RunID,
		Reason:             rec.Reason,
		ExitCode:           rec.ExitCode,
		Created:            rec.Created,
		Finished:           rec.Finished,
		MemoryPeak:         u.peak,
		MemoryLimit:        limit,
		UsedGiBMinutes:     u.usedGiBMinutes,
		ReservedGiBMinutes: float64(limit) / gibibyte * rec.Finished.Sub(rec.Created).Minutes(),
		CoreMinutes:        float64(u.cpuUsec) / 60e6,
		Discarded:          rec.Usage.peaks(),
		Artifacts:          kept,
	}
}

// RunGauges returns the memory and CPU time of each run in progress, as of
// its latest status poll.
func (r *Runner) RunGauges() []telemetry.RunGauge { return r.usage.gauges() }

// ReservedMemory is the sum of the memory limits of the runs this process
// owns whose sandboxes may still exist: memory they may yet take, which
// hostmetrics.AvailableForJobs keeps from new jobs less what they already
// hold. A run reserves its limit from the moment Submit records it, under
// submitMu, before its sandbox exists or the host's free memory has moved,
// so two Submits in quick succession never count the same headroom twice.
// It gives the reservation up once its sandbox is stopped, or when the
// runner lets go of it, on every way a run ends. A native macOS job has no
// memory limit and reserves nothing.
func (r *Runner) ReservedMemory() int64 {
	r.ctlMu.Lock()
	defer r.ctlMu.Unlock()
	var sum int64
	for _, c := range r.ctls {
		// Limits are any positive int64: a sum past the largest stays
		// there rather than wrap to a negative.
		sum += min(c.reserved.Load(), math.MaxInt64-sum)
	}
	return sum
}

// OnRunEnd sets f to be called once for each run that ends, after its end
// and teardown are recorded; never for egress probes or for runs whose
// record can't be read. f runs on the goroutine ending the run, so it must
// not block. Set it before Reconcile.
func (r *Runner) OnRunEnd(f func(telemetry.RunEnd)) { r.onRunEnd = f }

// OnLogPath sets f to be called the first time a run's log path is
// recorded. f runs on the run's monitor, so it must not block. Set it
// before Reconcile.
func (r *Runner) OnLogPath(f func(runID, logPath string)) { r.onLogPath = f }
