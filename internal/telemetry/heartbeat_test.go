// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package telemetry

import (
	"errors"
	"slices"
	"testing"
	"time"

	"allmyram.org/internal/hostmetrics"
)

const gib = 1 << 30

// hostWithHoardable is a host sample with h bytes hoardable under a 4 GiB
// reserve and no ZFS.
func hostWithHoardable(h int64) hostmetrics.Sample {
	return hostmetrics.Sample{MemTotal: 64 * gib, MemAvailable: h + 4*gib}
}

// samples returns a Read that hands out ss in turn.
func samples(ss ...hostmetrics.Sample) func() (hostmetrics.Sample, error) {
	return func() (hostmetrics.Sample, error) {
		s := ss[0]
		ss = ss[1:]
		return s, nil
	}
}

// monotonicReadings returns a monotonic clock that reads rs in turn.
func monotonicReadings(rs ...time.Duration) func() time.Duration {
	return func() time.Duration {
		r := rs[0]
		rs = rs[1:]
		return r
	}
}

func TestHeartbeatIntegratesPreviousSample(t *testing.T) {
	first := hostWithHoardable(10 * gib)
	first.Cores, first.CPUIdle, first.CPUTotal = 4, 1000, 4000
	second := hostWithHoardable(2 * gib) // only the previous sample's 10 GiB counts
	second.Cores, second.CPUIdle, second.CPUTotal = 4, 1600, 4800
	second.JobsCPUUsec = 30e6 // one core's worth of our jobs over 30 s
	second.SelfRSS, second.WardenMemory = 50<<20, 20<<20
	second.MemPressure = hostmetrics.Pressure{SomeAvg10: 1.5, FullAvg10: 0.5}
	second.CPUPressure = hostmetrics.Pressure{SomeAvg10: 2.5}
	second.JobsUnreclaimable = gib // counted in Hoardable, not in what is left for jobs
	runs := []RunGauge{{RunID: "r-0000000000000001", Memory: gib, CPU: time.Second}}
	shipper := ShipperStats{RAMBytes: 100, Dropped: 2}
	started := time.Now()
	h := &HeartbeatSource{
		Read:     samples(first, second),
		Runs:     func() []RunGauge { return runs },
		Shipper:  func() ShipperStats { return shipper },
		Reserved: func() int64 { return 3 * gib / 2 },
		Reserve:  4 * gib,
		ARCShare: 0.5,
		Started:  started,

		monotonic: monotonicReadings(time.Minute, 90*time.Second),
	}
	t1 := started.Add(time.Minute)
	if _, err := h.Next(t1); err != nil {
		t.Fatal(err)
	}
	t2 := t1.Add(30 * time.Second)
	hb, err := h.Next(t2)
	if err != nil {
		t.Fatal(err)
	}
	if hb.HoardableGiBMinutes != 5 {
		t.Errorf("hoardable GiB-minutes %v, want 5 (10 GiB for half a minute)", hb.HoardableGiBMinutes)
	}
	// 600 idle jiffies of 800 on 4 cores is 3 idle cores, plus the one our jobs used.
	if hb.IdleCores != 4 || hb.IdleCoreMinutes != 2 || hb.NoIdleCores {
		t.Errorf("idle cores %v, idle core-minutes %v, no reading %v; want 4, 2 and a reading", hb.IdleCores, hb.IdleCoreMinutes, hb.NoIdleCores)
	}
	if !hb.At.Equal(t2) || !hb.PrevAt.Equal(t1) || hb.Uptime != 90*time.Second {
		t.Errorf("at %v, prev %v, uptime %v", hb.At, hb.PrevAt, hb.Uptime)
	}
	// 2 GiB is free beyond the reserve; the job's 1 GiB of anon memory
	// counts toward the total lent, and the 512 MiB more its 1.5 GiB limit
	// lets it take comes off what is left.
	if hb.Hoardable != 3*gib || hb.AvailableForJobs != 2*gib-512<<20 {
		t.Errorf("hoardable %d, available for jobs %d, want 3 GiB and 1.5 GiB", hb.Hoardable, hb.AvailableForJobs)
	}
	if hb.RunnerMemory != 50<<20 || hb.WardenMemory != 20<<20 {
		t.Errorf("heartbeat %+v", hb)
	}
	if hb.MemPressureSome != 1.5 || hb.MemPressureFull != 0.5 || hb.CPUPressureSome != 2.5 {
		t.Errorf("pressure %v %v %v", hb.MemPressureSome, hb.MemPressureFull, hb.CPUPressureSome)
	}
	if hb.Shipper != shipper || !slices.Equal(hb.Runs, runs) {
		t.Errorf("shipper %+v, runs %+v", hb.Shipper, hb.Runs)
	}
}

func TestFirstHeartbeatHasNoMinutes(t *testing.T) {
	s := hostWithHoardable(10 * gib)
	s.Cores, s.CPUIdle, s.CPUTotal = 4, 1000, 4000
	started := time.Now()
	h := &HeartbeatSource{Read: samples(s), Reserve: 4 * gib, Started: started, monotonic: monotonicReadings(time.Minute)}
	hb, err := h.Next(started.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if hb.HoardableGiBMinutes != 0 || hb.IdleCoreMinutes != 0 || !hb.PrevAt.IsZero() {
		t.Errorf("first heartbeat %+v, want no minutes and no previous heartbeat", hb)
	}
	if !hb.NoIdleCores {
		t.Errorf("first heartbeat %+v, want it marked as having no idle-cores reading", hb)
	}
	// No Reserved: nothing is reserved, so all of it is left for jobs.
	if hb.Hoardable != 10*gib || hb.AvailableForJobs != 10*gib {
		t.Errorf("hoardable %d, available for jobs %d, want 10 GiB each", hb.Hoardable, hb.AvailableForJobs)
	}
}

// macOS can hand two reads less than about a second apart the same CPU
// ticks. A heartbeat whose ticks did not advance has no idle-cores reading
// and adds no idle core-minutes, rather than reading every core as busy,
// and the CPU baseline stays where it was: the next heartbeat whose ticks
// advanced reads idle cores and idle core-minutes over the whole span since
// it. Hoardable GiB-minutes count each heartbeat's own interval.
func TestHeartbeatTicksThatDidNotAdvance(t *testing.T) {
	a := hostWithHoardable(10 * gib)
	a.Cores, a.CPUIdle, a.CPUTotal = 4, 1000, 4000
	b := hostWithHoardable(6 * gib)
	b.Cores, b.CPUIdle, b.CPUTotal = 4, 1000, 4000
	b.JobsCPUUsec = 30e6 // read anyway, a core of our jobs over 30 s would give idle core-minutes
	c := hostWithHoardable(2 * gib)
	c.Cores, c.CPUIdle, c.CPUTotal = 4, 1600, 4800
	c.JobsCPUUsec = 90e6
	started := time.Now()
	h := &HeartbeatSource{Read: samples(a, b, c), Reserve: 4 * gib, Started: started,
		monotonic: monotonicReadings(0, 30*time.Second, 60*time.Second)}
	if _, err := h.Next(started); err != nil {
		t.Fatal(err)
	}
	hb, err := h.Next(started.Add(30 * time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if !hb.NoIdleCores || hb.IdleCores != 0 || hb.IdleCoreMinutes != 0 {
		t.Errorf("B: no reading %v, idle cores %v, idle core-minutes %v; want no reading and 0", hb.NoIdleCores, hb.IdleCores, hb.IdleCoreMinutes)
	}
	if hb.HoardableGiBMinutes != 5 {
		t.Errorf("B: hoardable GiB-minutes %v, want 5 (A's 10 GiB for half a minute)", hb.HoardableGiBMinutes)
	}
	hb, err = h.Next(started.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	// From A: 600 idle ticks of 800 on 4 cores is 3 idle cores, plus 1.5
	// cores of our jobs over the minute.
	if hb.NoIdleCores || hb.IdleCores != 4.5 || hb.IdleCoreMinutes != 4.5 {
		t.Errorf("C: no reading %v, idle cores %v, idle core-minutes %v; want 4.5 and 4.5 from A", hb.NoIdleCores, hb.IdleCores, hb.IdleCoreMinutes)
	}
	if hb.HoardableGiBMinutes != 3 {
		t.Errorf("C: hoardable GiB-minutes %v, want 3 (B's 6 GiB for half a minute)", hb.HoardableGiBMinutes)
	}
}

// A tick counter that went backwards, as macOS's 32-bit counters do when
// they wrap, gives no idle-cores reading, and the CPU baseline moves to the
// new sample: the one before can never be compared with again.
func TestHeartbeatTicksThatWentBackwards(t *testing.T) {
	a := hostWithHoardable(10 * gib)
	a.Cores, a.CPUIdle, a.CPUTotal = 4, 1000, 4000
	b := a
	b.CPUIdle, b.CPUTotal = 50, 100
	c := a
	c.CPUIdle, c.CPUTotal = 650, 900
	started := time.Now()
	h := &HeartbeatSource{Read: samples(a, b, c), Reserve: 4 * gib, Started: started,
		monotonic: monotonicReadings(0, 30*time.Second, 60*time.Second)}
	if _, err := h.Next(started); err != nil {
		t.Fatal(err)
	}
	hb, err := h.Next(started.Add(30 * time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if !hb.NoIdleCores || hb.IdleCoreMinutes != 0 {
		t.Errorf("B: no reading %v, idle core-minutes %v; want no reading and 0", hb.NoIdleCores, hb.IdleCoreMinutes)
	}
	hb, err = h.Next(started.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	// From B: 600 idle ticks of 800 on 4 cores, for half a minute.
	if hb.NoIdleCores || hb.IdleCores != 3 || hb.IdleCoreMinutes != 1.5 {
		t.Errorf("C: no reading %v, idle cores %v, idle core-minutes %v; want 3 and 1.5 from B", hb.NoIdleCores, hb.IdleCores, hb.IdleCoreMinutes)
	}
}

func TestHeartbeatCopiesPressureLevel(t *testing.T) {
	s := hostWithHoardable(10 * gib)
	s.PressureLevel = hostmetrics.PressureWarn
	started := time.Now()
	h := &HeartbeatSource{Read: samples(s), Reserve: 4 * gib, Started: started, monotonic: monotonicReadings(0)}
	hb, err := h.Next(started)
	if err != nil {
		t.Fatal(err)
	}
	if hb.PressureLevel != hostmetrics.PressureWarn {
		t.Errorf("pressure level %v, want warn", hb.PressureLevel)
	}
}

// A heartbeat whose host reading fails returns the error and leaves the
// previous sample in place, so the next one integrates over the whole gap.
func TestHeartbeatReadFailure(t *testing.T) {
	readErr := errors.New("read /proc/meminfo: permission denied")
	reads := []func() (hostmetrics.Sample, error){
		func() (hostmetrics.Sample, error) { return hostWithHoardable(10 * gib), nil },
		func() (hostmetrics.Sample, error) { return hostmetrics.Sample{}, readErr },
		func() (hostmetrics.Sample, error) { return hostWithHoardable(10 * gib), nil },
	}
	started := time.Now()
	h := &HeartbeatSource{Reserve: 4 * gib, Started: started, Read: func() (hostmetrics.Sample, error) {
		r := reads[0]
		reads = reads[1:]
		return r()
	}, monotonic: monotonicReadings(0, time.Minute)} // the failed read reads no clock
	if _, err := h.Next(started); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Next(started.Add(30 * time.Second)); !errors.Is(err, readErr) {
		t.Fatalf("Next = %v, want the read error", err)
	}
	hb, err := h.Next(started.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if hb.HoardableGiBMinutes != 10 || !hb.PrevAt.Equal(started) {
		t.Errorf("hoardable GiB-minutes %v since %v, want 10 since the last good heartbeat", hb.HoardableGiBMinutes, hb.PrevAt)
	}
}

// A wall clock that jumps an hour between two heartbeats 30 s apart on the
// monotonic clock counts 30 s.
func TestHeartbeatUsesMonotonicElapsed(t *testing.T) {
	started := time.Now()
	h := &HeartbeatSource{Read: samples(hostWithHoardable(10*gib), hostWithHoardable(10*gib)), Reserve: 4 * gib, Started: started,
		monotonic: monotonicReadings(0, 30*time.Second)}
	if _, err := h.Next(started); err != nil {
		t.Fatal(err)
	}
	hb, err := h.Next(started.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if hb.HoardableGiBMinutes != 5 {
		t.Errorf("hoardable GiB-minutes %v, want 5: 30 s counted, not the hour the wall clock jumped", hb.HoardableGiBMinutes)
	}
}

// The default clock is the process's monotonic clock.
func TestHeartbeatDefaultClock(t *testing.T) {
	h := &HeartbeatSource{Read: samples(hostWithHoardable(10*gib), hostWithHoardable(10*gib)), Reserve: 4 * gib, Started: time.Now()}
	if _, err := h.Next(time.Now()); err != nil {
		t.Fatal(err)
	}
	time.Sleep(60 * time.Millisecond)
	// The wall clock passed in jumps a day; only the real 60-odd ms count.
	hb, err := h.Next(time.Now().Add(24 * time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	lo, hi := 10*(60*time.Millisecond).Minutes(), 10*(5*time.Second).Minutes()
	if hb.HoardableGiBMinutes < lo || hb.HoardableGiBMinutes > hi {
		t.Errorf("hoardable GiB-minutes %v, want between %v and %v", hb.HoardableGiBMinutes, lo, hi)
	}
}
