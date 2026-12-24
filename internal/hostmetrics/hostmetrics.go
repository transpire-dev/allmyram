// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

// Package hostmetrics reads a Linux or macOS host's memory, pressure and CPU,
// and works out how much memory the host could lend to jobs.
package hostmetrics

import "time"

// Paths says where to read from. An empty cgroup path leaves its readings 0.
type Paths struct {
	Proc         string // defaults to /proc
	JobsCgroup   string // cgroup directory holding every job
	WardenCgroup string // cgroup directory of the warden
}

// Pressure is a pressure-stall-information line pair, as percentages over 10 s.
type Pressure struct {
	SomeAvg10, FullAvg10 float64
}

// PressureLevel is macOS's memory pressure level, as
// kern.memorystatus_vm_pressure_level gives it. Linux has no level and
// leaves it PressureUnknown.
type PressureLevel int

const (
	PressureUnknown  PressureLevel = 0
	PressureNormal   PressureLevel = 1
	PressureWarn     PressureLevel = 2
	PressureCritical PressureLevel = 4
)

// String is the level's name, or "" for PressureUnknown or a value that is
// no level.
func (l PressureLevel) String() string {
	switch l {
	case PressureNormal:
		return "normal"
	case PressureWarn:
		return "warn"
	case PressureCritical:
		return "critical"
	}
	return ""
}

// Sample is one reading of the host. Memory is in bytes. CPUIdle and CPUTotal
// are cumulative ticks (jiffies on Linux, Mach ticks on macOS); JobsCPUUsec
// is cumulative microseconds.
type Sample struct {
	MemTotal, MemAvailable int64
	ARCSize, ARCMin        int64
	// JobsUnreclaimable is job memory that cannot be reclaimed under pressure:
	// anon + shmem + kernel + sock.
	JobsUnreclaimable int64
	JobsCPUUsec       int64
	WardenMemory      int64
	SelfRSS           int64
	MemPressure       Pressure
	CPUPressure       Pressure
	CPUIdle, CPUTotal uint64
	Cores             int
	PressureLevel     PressureLevel
}

// Hoardable is the memory the runner lends to jobs in all, counting what
// they hold now: what the kernel can free (MemAvailable, which already counts
// clean page cache), plus arcShare of the ZFS cache above its floor, plus
// memory jobs hold that cannot be reclaimed, less the owner's reserve. It
// stays level as jobs take memory, so it is the measure of utilisation, not
// of what is left: see AvailableForJobs. It never exceeds MemTotal-reserve
// and is never negative.
func Hoardable(s Sample, reserve int64, arcShare float64) int64 {
	h := min(s.MemAvailable+arcCounted(s, arcShare)+s.JobsUnreclaimable-reserve, s.MemTotal-reserve)
	return max(0, h)
}

// AvailableForJobs is the memory left for new jobs: what the kernel can free
// plus arcShare of the ZFS cache above its floor, less the owner's reserve,
// capped at MemTotal-reserve, less what running jobs may still take.
// reservedLimits is the sum of those jobs' memory limits; they may still
// take all of it but the memory they hold that cannot be reclaimed
// (JobsUnreclaimable), which MemAvailable already leaves out. Their page
// cache counts as free in MemAvailable, so it is not credited: a job can
// trade it for anonymous memory as it grows. With no jobs cgroup to read,
// JobsUnreclaimable is 0 and the whole of every limit is reserved. It is
// never negative.
func AvailableForJobs(s Sample, reserve int64, arcShare float64, reservedLimits int64) int64 {
	mayTake := max(0, reservedLimits-s.JobsUnreclaimable)
	// Clamped before the reservations come off, so a huge one can't wrap.
	free := max(0, min(s.MemAvailable+arcCounted(s, arcShare)-reserve, s.MemTotal-reserve))
	return max(0, free-mayTake)
}

// arcCounted is the share of the ZFS cache above its floor counted as free.
func arcCounted(s Sample, arcShare float64) int64 {
	return int64(arcShare * float64(max(0, s.ARCSize-s.ARCMin)))
}

// IdleCores is the average number of idle cores between two samples, counting
// the cores our own jobs were using as idle.
func IdleCores(prev, cur Sample, elapsed time.Duration) float64 {
	// A counter that went backwards was reset (reboot, cgroup recreated), so
	// its term is dropped rather than computed from a wrapped difference.
	var idle, ours float64
	if cur.CPUTotal > prev.CPUTotal && cur.CPUIdle >= prev.CPUIdle {
		idle = float64(cur.Cores) * float64(cur.CPUIdle-prev.CPUIdle) / float64(cur.CPUTotal-prev.CPUTotal)
	}
	if elapsed > 0 && cur.JobsCPUUsec >= prev.JobsCPUUsec {
		ours = float64(cur.JobsCPUUsec-prev.JobsCPUUsec) / 1e6 / elapsed.Seconds()
	}
	return idle + ours
}
