// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

//go:build darwin

package hostmetrics

import (
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"
)

func TestAvailableBytesCountsFreeSpeculativeAndFileBacked(t *testing.T) {
	if got := availableBytes(4574, 324, 295927, 16384); got != (4574+324+295927)*16384 {
		t.Fatalf("availableBytes = %d", got)
	}
}

func TestPressureLevelMapsTheKernelsValues(t *testing.T) {
	for raw, want := range map[uint32]PressureLevel{1: PressureNormal, 2: PressureWarn, 4: PressureCritical} {
		if got, err := pressureLevel(raw); err != nil || got != want {
			t.Errorf("pressureLevel(%d) = %v, %v", raw, got, err)
		}
	}
	for _, raw := range []uint32{0, 3, 8} {
		if _, err := pressureLevel(raw); err == nil || !strings.Contains(err.Error(), strconv.Itoa(int(raw))) {
			t.Errorf("pressureLevel(%d) error = %v, want one naming the value", raw, err)
		}
	}
}

func TestRusageInfoMatchesTheSDKLayout(t *testing.T) {
	// struct rusage_info_v2 in <sys/resource.h>: 16-byte uuid, then eighteen
	// uint64 fields, ri_phys_footprint the eighth.
	var ru rusageInfo
	if off, size := unsafe.Offsetof(ru.PhysFootprint), unsafe.Sizeof(ru); off != 72 || size != 160 {
		t.Fatalf("rusageInfo: PhysFootprint at %d, size %d; want 72 and 160", off, size)
	}
}

func TestReadGivesPlausibleNumbersOnThisMac(t *testing.T) {
	s, err := Read(Paths{})
	if err != nil {
		t.Fatal(err)
	}
	if s.MemTotal < 1<<30 || s.MemAvailable <= 0 || s.MemAvailable > s.MemTotal {
		t.Errorf("memory: total %d available %d", s.MemTotal, s.MemAvailable)
	}
	if s.Cores != runtime.NumCPU() {
		t.Errorf("Cores = %d, want %d", s.Cores, runtime.NumCPU())
	}
	if s.CPUTotal == 0 || s.CPUIdle > s.CPUTotal {
		t.Errorf("cpu: idle %d total %d", s.CPUIdle, s.CPUTotal)
	}
	if s.SelfRSS < 1<<20 {
		t.Errorf("SelfRSS = %d", s.SelfRSS)
	}
	if s.PressureLevel.String() == "" {
		t.Errorf("PressureLevel = %d", s.PressureLevel)
	}
	t.Logf("MemTotal %d MemAvailable %d Cores %d CPUIdle %d CPUTotal %d SelfRSS %d PressureLevel %s",
		s.MemTotal, s.MemAvailable, s.Cores, s.CPUIdle, s.CPUTotal, s.SelfRSS, s.PressureLevel)
}

func TestReadKeepsOneHostPort(t *testing.T) {
	// 1,000 reads must not fail: a port right leaked per read would not
	// show here, so also compare hostPort() across calls.
	first := hostPort()
	for range 1000 {
		if _, err := Read(Paths{}); err != nil {
			t.Fatal(err)
		}
	}
	if hostPort() != first {
		t.Fatal("mach_host_self was called again")
	}
}

func TestIdleCoresMovesWithLoad(t *testing.T) {
	// Two reads 300 ms apart with every core spinning between them give
	// fewer idle cores than two reads 300 ms apart at rest would allow:
	// under half the core count.
	prev, err := Read(Paths{})
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	stop := make(chan struct{})
	var spinning sync.WaitGroup
	for range runtime.NumCPU() {
		spinning.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
			}
		})
	}
	time.Sleep(300 * time.Millisecond)
	cur, err := Read(Paths{})
	elapsed := time.Since(start)
	close(stop)
	spinning.Wait()
	if err != nil {
		t.Fatal(err)
	}
	if idle := IdleCores(prev, cur, elapsed); idle >= float64(cur.Cores)/2 {
		t.Fatalf("IdleCores under load = %.2f of %d cores, want under half", idle, cur.Cores)
	}
}
