// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

//go:build darwin

package hostmetrics

import (
	"fmt"
	"os"
	"sync"
	"syscall"
	"unsafe"

	"github.com/ebitengine/purego"
	"golang.org/x/sys/unix"
)

// Values from the macOS SDK headers.
const (
	// hostCPULoadInfo is HOST_CPU_LOAD_INFO, <mach/host_info.h>.
	hostCPULoadInfo = 3
	// cpuStateIdle is CPU_STATE_IDLE, <mach/machine.h>: the counters are
	// user, system, idle, nice, CPU_STATE_MAX (4) in all.
	cpuStateIdle = 2
	cpuStateMax  = 4
	// rusageInfoV2 is RUSAGE_INFO_V2, <sys/resource.h>.
	rusageInfoV2 = 2
)

// rusageInfo is struct rusage_info_v2 from <sys/resource.h>: a 16-byte UUID
// then eighteen uint64 fields, 160 bytes, with ri_phys_footprint at byte 72.
// Only PhysFootprint is read; the rest are there so proc_pid_rusage has the
// whole struct to write into.
type rusageInfo struct {
	UUID          [16]byte
	_             [7]uint64 // user_time ... resident_size
	PhysFootprint uint64
	_             [10]uint64 // proc_start_abstime ... diskio_byteswritten
}

// libSystem holds the libSystem calls Read makes, bound without cgo.
// proc_pid_rusage stays a bare symbol called through purego.SyscallN, which
// on darwin also returns the errno the call left.
type libSystem struct {
	machHostSelf   func() uint32
	hostStatistics func(host uint32, flavor int32, info *[cpuStateMax]uint32, count *uint32) int32
	procPIDRusage  uintptr
}

const libSystemPath = "/usr/lib/libSystem.B.dylib"

var loadLibSystem = sync.OnceValues(func() (*libSystem, error) {
	h, err := purego.Dlopen(libSystemPath, purego.RTLD_NOW|purego.RTLD_GLOBAL)
	if err != nil {
		return nil, fmt.Errorf("hostmetrics: load libSystem: %w", err)
	}
	var l libSystem
	for name, fptr := range map[string]any{
		"mach_host_self":  &l.machHostSelf,
		"host_statistics": &l.hostStatistics,
	} {
		sym, err := purego.Dlsym(h, name)
		if err != nil {
			return nil, fmt.Errorf("hostmetrics: find %s: %w", name, err)
		}
		purego.RegisterFunc(fptr, sym)
	}
	if l.procPIDRusage, err = purego.Dlsym(h, "proc_pid_rusage"); err != nil {
		return nil, fmt.Errorf("hostmetrics: find proc_pid_rusage: %w", err)
	}
	return &l, nil
})

// hostPort is the process's Mach host port, fetched once: each call to
// mach_host_self hands out another send right, which a runner reading the
// host every heartbeat would pile up. It is 0 when libSystem did not load.
var hostPort = sync.OnceValue(func() uint32 {
	l, err := loadLibSystem()
	if err != nil {
		return 0
	}
	return l.machHostSelf()
})

// Read takes one Sample of this Mac. Paths is ignored: the readings come
// from sysctls and libSystem, not files. Fields with no meaning on a Mac
// (ZFS, the jobs and warden cgroups, pressure-stall percentages) stay 0.
func Read(Paths) (Sample, error) {
	var s Sample
	memsize, err := sysctlUint64("hw.memsize")
	if err != nil {
		return s, err
	}
	s.MemTotal = int64(memsize)

	pageSize, err := sysctlUint64("hw.pagesize")
	if err != nil {
		return s, err
	}
	var pages [3]uint64
	for i, name := range []string{"vm.page_free_count", "vm.page_speculative_count", "vm.page_pageable_external_count"} {
		n, err := sysctlUint32(name)
		if err != nil {
			return s, err
		}
		pages[i] = uint64(n)
	}
	s.MemAvailable = availableBytes(pages[0], pages[1], pages[2], pageSize)

	ncpu, err := sysctlUint32("hw.ncpu")
	if err != nil {
		return s, err
	}
	s.Cores = int(ncpu)

	raw, err := sysctlUint32("kern.memorystatus_vm_pressure_level")
	if err != nil {
		return s, err
	}
	if s.PressureLevel, err = pressureLevel(raw); err != nil {
		return s, err
	}

	l, err := loadLibSystem()
	if err != nil {
		return s, err
	}
	port := hostPort()
	if port == 0 {
		return s, fmt.Errorf("hostmetrics: mach_host_self gave no port")
	}
	var ticks [cpuStateMax]uint32
	count := uint32(cpuStateMax) // HOST_CPU_LOAD_INFO_COUNT, in integer_t units
	if kr := l.hostStatistics(port, hostCPULoadInfo, &ticks, &count); kr != 0 {
		return s, fmt.Errorf("hostmetrics: host_statistics(HOST_CPU_LOAD_INFO): kern_return_t %d", kr)
	}
	// The counters are 32-bit and wrap; widening without sign extension keeps
	// a wrap a counter going backwards, which IdleCores drops.
	for i, t := range ticks {
		s.CPUTotal += uint64(t)
		if i == cpuStateIdle {
			s.CPUIdle = uint64(t)
		}
	}

	var ru rusageInfo
	rc, _, errno := purego.SyscallN(l.procPIDRusage, uintptr(os.Getpid()), rusageInfoV2, uintptr(unsafe.Pointer(&ru)))
	if int32(rc) != 0 {
		return s, fmt.Errorf("hostmetrics: proc_pid_rusage(RUSAGE_INFO_V2): returned %d: %w", int32(rc), syscall.Errno(errno))
	}
	s.SelfRSS = int64(ru.PhysFootprint)
	return s, nil
}

// availableBytes is the memory macOS can hand over without compressing or
// swapping anything: free, speculative and file-backed pages. It is the
// nearest thing to Linux's MemAvailable, and reads low on a Mac under
// pressure, as the owner's machine coming first asks.
func availableBytes(free, speculative, external, pageSize uint64) int64 {
	return int64((free + speculative + external) * pageSize)
}

// pressureLevel maps kern.memorystatus_vm_pressure_level to a PressureLevel.
// A value the kernel is not known to give is an error, never a guess.
func pressureLevel(raw uint32) (PressureLevel, error) {
	switch raw {
	case 1:
		return PressureNormal, nil
	case 2:
		return PressureWarn, nil
	case 4:
		return PressureCritical, nil
	}
	return PressureUnknown, fmt.Errorf("hostmetrics: kern.memorystatus_vm_pressure_level is %d, not 1, 2 or 4", raw)
}

func sysctlUint64(name string) (uint64, error) {
	v, err := unix.SysctlUint64(name)
	if err != nil {
		return 0, fmt.Errorf("hostmetrics: sysctl %s: %w", name, err)
	}
	return v, nil
}

func sysctlUint32(name string) (uint32, error) {
	v, err := unix.SysctlUint32(name)
	if err != nil {
		return 0, fmt.Errorf("hostmetrics: sysctl %s: %w", name, err)
	}
	return v, nil
}
