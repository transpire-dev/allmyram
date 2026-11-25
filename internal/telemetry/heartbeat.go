package telemetry

import (
	"time"

	"allmyram/internal/hostmetrics"
)

const gibibyte = 1 << 30

// HeartbeatSource assembles heartbeats from host readings, the runs in
// progress and the shipper's state. Next is called by one goroutine.
type HeartbeatSource struct {
	Read     func() (hostmetrics.Sample, error)
	Runs     func() []RunGauge   // nil for none
	Shipper  func() ShipperStats // nil for an empty shipper
	Reserve  int64               // the owner's memory reserve, in bytes
	ARCShare float64             // the share of the ZFS cache counted as hoardable
	Started  time.Time           // when the runner started

	prev   hostmetrics.Sample
	prevAt time.Time // zero until the first heartbeat
}

// Next reads the host and returns the heartbeat for now. The hoardable
// GiB-minutes integrate the previous sample's hoardable memory over the time
// since it, and the idle core-minutes the average idle cores over that time;
// the first heartbeat has neither, nor an IdleCores reading. Elapsed time is
// taken from now's monotonic clock reading when it and the previous one have
// one, so a wall clock step doesn't count, and on Linux neither does time
// spent suspended. A failed read returns its error and leaves the previous
// sample in place.
func (h *HeartbeatSource) Next(now time.Time) (Heartbeat, error) {
	s, err := h.Read()
	if err != nil {
		return Heartbeat{}, err
	}
	hb := Heartbeat{
		At:              now,
		PrevAt:          h.prevAt,
		Uptime:          now.Sub(h.Started),
		MemPressureSome: s.MemPressure.SomeAvg10,
		MemPressureFull: s.MemPressure.FullAvg10,
		CPUPressureSome: s.CPUPressure.SomeAvg10,
		Hoardable:       hostmetrics.Hoardable(s, h.Reserve, h.ARCShare),
		RunnerMemory:    s.SelfRSS,
		WardenMemory:    s.WardenMemory,
	}
	if !h.prevAt.IsZero() {
		elapsed := now.Sub(h.prevAt)
		hb.IdleCores = hostmetrics.IdleCores(h.prev, s, elapsed)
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
	h.prev, h.prevAt = s, now
	return hb, nil
}
