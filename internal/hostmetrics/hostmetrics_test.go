package hostmetrics

import (
	"math"
	"testing"
	"time"
)

const gib = int64(1) << 30

func TestHoardableCountsUnreclaimableJobMemoryOnce(t *testing.T) {
	// 64 GiB host, 8 GiB reserve, a job holding 4 GiB of anon memory and
	// 24 GiB of clean page cache. MemAvailable already counts the cache, so
	// hoardable is 52 + 4 - 8 = 48 GiB, never 72.
	s := Sample{MemTotal: 64 * gib, MemAvailable: 52 * gib, JobsUnreclaimable: 4 * gib}
	if got := Hoardable(s, 8*gib, 0.5); got != 48*gib {
		t.Fatalf("Hoardable = %d GiB, want 48", got/gib)
	}
}

func TestHoardableARCAboveFloorOnly(t *testing.T) {
	s := Sample{MemTotal: 64 * gib, MemAvailable: 20 * gib, ARCSize: 10 * gib, ARCMin: 2 * gib}
	if got := Hoardable(s, 8*gib, 0.5); got != 16*gib {
		t.Fatalf("above floor: Hoardable = %d GiB, want 16 (20 + 4 - 8)", got/gib)
	}
	s.ARCSize = 1 * gib
	if got := Hoardable(s, 8*gib, 0.5); got != 12*gib {
		t.Fatalf("below floor: Hoardable = %d GiB, want 12 (20 - 8)", got/gib)
	}
}

func TestHoardableClampedToTotalMinusReserve(t *testing.T) {
	s := Sample{MemTotal: 64 * gib, MemAvailable: 60 * gib, ARCSize: 200 * gib, ARCMin: 1 * gib}
	if got := Hoardable(s, 8*gib, 0.5); got != 56*gib {
		t.Fatalf("Hoardable = %d GiB, want 56 (total - reserve)", got/gib)
	}
}

func TestHoardableNeverNegative(t *testing.T) {
	s := Sample{MemTotal: 64 * gib, MemAvailable: 6 * gib}
	if got := Hoardable(s, 8*gib, 0.5); got != 0 {
		t.Fatalf("Hoardable = %d, want 0", got)
	}
}

func TestIdleCores(t *testing.T) {
	// 8 cores, half the jiffies idle, jobs used 2 cores' worth of CPU time.
	prev := Sample{CPUIdle: 1000, CPUTotal: 2000, Cores: 8, JobsCPUUsec: 0}
	cur := Sample{CPUIdle: 1500, CPUTotal: 3000, Cores: 8, JobsCPUUsec: 20_000_000}
	if got := IdleCores(prev, cur, 10*time.Second); math.Abs(got-6) > 1e-9 {
		t.Fatalf("IdleCores = %v, want 6 (4 idle + 2 ours)", got)
	}
}

func TestIdleCoresZeroWhenNoJiffiesElapsed(t *testing.T) {
	s := Sample{CPUIdle: 1000, CPUTotal: 2000, Cores: 8}
	if got := IdleCores(s, s, 10*time.Second); got != 0 {
		t.Fatalf("IdleCores = %v, want 0", got)
	}
}
