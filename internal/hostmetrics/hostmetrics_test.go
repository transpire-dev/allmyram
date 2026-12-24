// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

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

func TestAvailableForJobsFallsAsJobsUseMemory(t *testing.T) {
	// 64 GiB host, 4 GiB reserve, three 16 GiB jobs each using all of its
	// limit as anon memory: MemAvailable is down to 12 GiB. Hoardable, the
	// total the runner lends, stays at 56 GiB; what is left for new jobs is
	// 12 - 4 = 8 GiB, the jobs having nothing more to take.
	s := Sample{MemTotal: 64 * gib, MemAvailable: 12 * gib, JobsUnreclaimable: 48 * gib}
	if got := Hoardable(s, 4*gib, 0.5); got != 56*gib {
		t.Fatalf("Hoardable = %d GiB, want 56", got/gib)
	}
	if got := AvailableForJobs(s, 4*gib, 0.5, 48*gib); got != 8*gib {
		t.Fatalf("AvailableForJobs = %d GiB, want 8 (12 - 4)", got/gib)
	}
}

func TestAvailableForJobsReservesWhatJobsMayStillTake(t *testing.T) {
	// 64 GiB host, 8 GiB reserve, a 32 GiB job holding 4 GiB of anon memory
	// and 24 GiB of clean page cache: MemAvailable is 52 GiB, counting the
	// cache. The job may still take 32 - 4 = 28 GiB, its cache included,
	// so 52 - 8 - 28 = 16 GiB is left.
	s := Sample{MemTotal: 64 * gib, MemAvailable: 52 * gib, JobsUnreclaimable: 4 * gib}
	if got := AvailableForJobs(s, 8*gib, 0.5, 32*gib); got != 16*gib {
		t.Fatalf("AvailableForJobs = %d GiB, want 16", got/gib)
	}
}

func TestAvailableForJobsWithZFSCache(t *testing.T) {
	// 20 GiB available, 2 GiB of ZFS cache counted (half of 4 above its
	// floor), 4 GiB reserve, and a 6 GiB job that holds nothing yet:
	// 20 + 2 - 4 - 6 = 12 GiB.
	s := Sample{MemTotal: 64 * gib, MemAvailable: 20 * gib, ARCSize: 6 * gib, ARCMin: 2 * gib}
	if got := AvailableForJobs(s, 4*gib, 0.5, 6*gib); got != 12*gib {
		t.Fatalf("AvailableForJobs = %d GiB, want 12", got/gib)
	}
}

func TestAvailableForJobsClampedToTotalMinusReserve(t *testing.T) {
	// The ZFS cache can count for more than the host has: the cap applies
	// before the reservations, which come off what the host could lend.
	s := Sample{MemTotal: 64 * gib, MemAvailable: 60 * gib, ARCSize: 200 * gib, ARCMin: 1 * gib}
	if got := AvailableForJobs(s, 8*gib, 0.5, 10*gib); got != 46*gib {
		t.Fatalf("AvailableForJobs = %d GiB, want 46 (64 - 8 - 10)", got/gib)
	}
}

func TestAvailableForJobsNeverNegative(t *testing.T) {
	s := Sample{MemTotal: 64 * gib, MemAvailable: 10 * gib}
	if got := AvailableForJobs(s, 4*gib, 0.5, 16*gib); got != 0 {
		t.Fatalf("AvailableForJobs = %d, want 0", got)
	}
	// A reservation as large as an int64 holds, on a host already under its
	// reserve, comes to 0, not to a sum that wrapped.
	if got := AvailableForJobs(Sample{MemTotal: 64 * gib, MemAvailable: 2 * gib}, 4*gib, 0.5, math.MaxInt64); got != 0 {
		t.Fatalf("AvailableForJobs = %d, want 0", got)
	}
	// Jobs holding more than the runner's limits say, as jobs from before
	// a restart may, reserve nothing rather than add memory.
	s.JobsUnreclaimable = 20 * gib
	if got := AvailableForJobs(s, 4*gib, 0.5, 16*gib); got != 6*gib {
		t.Fatalf("AvailableForJobs = %d GiB, want 6 (10 - 4)", got/gib)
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

func TestIdleCoresNonPositiveElapsedIgnoresJobs(t *testing.T) {
	prev := Sample{CPUIdle: 1000, CPUTotal: 2000, Cores: 8}
	cur := Sample{CPUIdle: 1500, CPUTotal: 3000, Cores: 8, JobsCPUUsec: 20_000_000}
	for _, elapsed := range []time.Duration{0, -time.Second} {
		if got := IdleCores(prev, cur, elapsed); math.Abs(got-4) > 1e-9 {
			t.Fatalf("elapsed %v: IdleCores = %v, want 4 (idle only)", elapsed, got)
		}
	}
}

func TestIdleCoresCounterResets(t *testing.T) {
	prev := Sample{CPUIdle: 1000, CPUTotal: 2000, Cores: 8, JobsCPUUsec: 50_000_000}
	cases := map[string]Sample{
		"idle reset":  {CPUIdle: 10, CPUTotal: 3000, Cores: 8, JobsCPUUsec: 70_000_000},
		"total reset": {CPUIdle: 1500, CPUTotal: 10, Cores: 8, JobsCPUUsec: 70_000_000},
	}
	for name, cur := range cases {
		if got := IdleCores(prev, cur, 10*time.Second); math.Abs(got-2) > 1e-9 {
			t.Fatalf("%s: IdleCores = %v, want 2 (jobs only)", name, got)
		}
	}
	cur := Sample{CPUIdle: 1500, CPUTotal: 3000, Cores: 8, JobsCPUUsec: 10}
	if got := IdleCores(prev, cur, 10*time.Second); math.Abs(got-4) > 1e-9 {
		t.Fatalf("jobs reset: IdleCores = %v, want 4 (idle only)", got)
	}
}

func TestPressureLevelString(t *testing.T) {
	for level, want := range map[PressureLevel]string{
		PressureUnknown:  "",
		PressureNormal:   "normal",
		PressureWarn:     "warn",
		PressureCritical: "critical",
	} {
		if got := level.String(); got != want {
			t.Errorf("PressureLevel(%d).String() = %q, want %q", level, got, want)
		}
	}
}
