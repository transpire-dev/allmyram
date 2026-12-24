// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package telemetry

import (
	"time"

	"allmyram.org/internal/hostmetrics"
)

const gibibyte = 1 << 30

// HeartbeatSource assembles heartbeats from host readings, the runs in
// progress and the shipper's state. Next is called by one goroutine.
type HeartbeatSource struct {
	Read    func() (hostmetrics.Sample, error)
	Runs    func() []RunGauge   // nil for none
	Shipper func() ShipperStats // nil for an empty shipper
	// Reserved is the sum of the memory limits of the runs in flight (see
	// hostmetrics.AvailableForJobs); nil for none.
	Reserved func() int64
	Reserve  int64     // the owner's memory reserve, in bytes
	ARCShare float64   // the share of the ZFS cache counted as hoardable
	Started  time.Time // when the runner started

	// monotonic reads a clock that only moves forward, and on Linux not
	// while suspended; nil means the process's monotonic clock. Tests set it.
	monotonic func() time.Duration

	prev     hostmetrics.Sample
	prevAt   time.Time // zero until the first heartbeat
	prevMono time.Duration
}

// processStart anchors monotonicNow: time.Since uses the monotonic clock.
var processStart = time.Now()

func monotonicNow() time.Duration { return time.Since(processStart) }

// Next reads the host and returns the heartbeat for now. The hoardable
// GiB-minutes integrate the previous sample's hoardable memory over the time
// since it, and the idle core-minutes the average idle cores over that time.
// The first heartbeat has neither, nor an idle-cores reading, and nor has one
// whose CPU ticks did not advance since the previous sample: hostmetrics.IdleCores
// would find no idle time in them and read every core as busy. Elapsed time is
// read from the monotonic clock, never from now, so a wall clock step doesn't
// count, and on Linux neither does time spent suspended. A failed read
// returns its error and leaves the previous sample in place.
func (h *HeartbeatSource) Next(now time.Time) (Heartbeat, error) {
	s, err := h.Read()
	if err != nil {
		return Heartbeat{}, err
	}
	clock := h.monotonic
	if clock == nil {
		clock = monotonicNow
	}
	mono := clock()
	var reserved int64
	if h.Reserved != nil {
		reserved = h.Reserved()
	}
	hb := Heartbeat{
		At:               now,
		PrevAt:           h.prevAt,
		Uptime:           now.Sub(h.Started),
		MemPressureSome:  s.MemPressure.SomeAvg10,
		MemPressureFull:  s.MemPressure.FullAvg10,
		CPUPressureSome:  s.CPUPressure.SomeAvg10,
		PressureLevel:    s.PressureLevel,
		Hoardable:        hostmetrics.Hoardable(s, h.Reserve, h.ARCShare),
		AvailableForJobs: hostmetrics.AvailableForJobs(s, h.Reserve, h.ARCShare, reserved),
		RunnerMemory:     s.SelfRSS,
		WardenMemory:     s.WardenMemory,
		NoIdleCores:      h.prevAt.IsZero() || s.CPUTotal <= h.prev.CPUTotal,
	}
	if !h.prevAt.IsZero() {
		elapsed := mono - h.prevMono
		if !hb.NoIdleCores {
			hb.IdleCores = hostmetrics.IdleCores(h.prev, s, elapsed)
		}
		if elapsed > 0 {
			prevHoardable := hostmetrics.Hoardable(h.prev, h.Reserve, h.ARCShare)
			hb.HoardableGiBMinutes = float64(prevHoardable) / gibibyte * elapsed.Minutes()
			hb.IdleCoreMinutes = hb.IdleCores * elapsed.Minutes()
		}
	}
	if h.Runs != nil {
		hb.Runs = h.Runs()
	}
	if h.Shipper != nil {
		hb.Shipper = h.Shipper()
	}
	h.prev, h.prevAt, h.prevMono = s, now, mono
	return hb, nil
}
