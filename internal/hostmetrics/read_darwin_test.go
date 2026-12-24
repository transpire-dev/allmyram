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

	"github.com/ebitengine/purego"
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
	// Each mach_host_self call adds a user reference to this task's send
	// right for the host port, so a Read that called it again would raise
	// the count by one per read.
	if _, err := Read(Paths{}); err != nil {
		t.Fatal(err)
	}
	before := hostPortSendRefs(t)
	for range 1000 {
		if _, err := Read(Paths{}); err != nil {
			t.Fatal(err)
		}
	}
	if after := hostPortSendRefs(t); after != before {
		t.Fatalf("host port send-right references went from %d to %d over 1000 reads", before, after)
	}
}

// hostPortSendRefs is the user reference count of this task's send right
// for hostPort(), from mach_port_get_refs.
func hostPortSendRefs(t *testing.T) uint32 {
	t.Helper()
	const machPortRightSend = 0 // MACH_PORT_RIGHT_SEND, <mach/port.h>
	h, err := purego.Dlopen(libSystemPath, purego.RTLD_NOW|purego.RTLD_GLOBAL)
	if err != nil {
		t.Fatal(err)
	}
	// mach_task_self() is a macro reading the variable mach_task_self_
	// (<mach/mach_init.h>), so the symbol is the variable's address.
	taskSym, err := purego.Dlsym(h, "mach_task_self_")
	if err != nil {
		t.Fatal(err)
	}
	task := **(**uint32)(unsafe.Pointer(&taskSym))
	var getRefs func(task, name, right uint32, refs *uint32) int32
	purego.RegisterLibFunc(&getRefs, h, "mach_port_get_refs")
	var refs uint32
	if kr := getRefs(task, hostPort(), machPortRightSend, &refs); kr != 0 {
		t.Fatalf("mach_port_get_refs: kern_return_t %d", kr)
	}
	return refs
}

func TestIdleCoresMovesWithLoad(t *testing.T) {
	// Spinning one goroutine per core only loads every core when Go may run
	// them all at once.
	if runtime.GOMAXPROCS(0) < runtime.NumCPU() {
		t.Skipf("GOMAXPROCS %d is under the %d cores, so spinning goroutines cannot load every core", runtime.GOMAXPROCS(0), runtime.NumCPU())
	}
	prev, cur, elapsed := readAcross(t, 300*time.Millisecond, false)
	// A reader whose counters never moved would give 0 idle cores at rest
	// and under load alike, which the busy-at-rest skip below would hide.
	if cur.CPUTotal <= prev.CPUTotal {
		t.Fatalf("CPUTotal did not advance over %v at rest: %d then %d", elapsed, prev.CPUTotal, cur.CPUTotal)
	}
	rest, cores := IdleCores(prev, cur, elapsed), cur.Cores
	margin := float64(cores) / 4
	if rest < margin {
		t.Skipf("this Mac is too busy at rest to tell load apart: %.2f of %d cores idle", rest, cores)
	}
	prev, cur, elapsed = readAcross(t, 300*time.Millisecond, true)
	// Repeated counters would read 0 idle cores, a pass that observed nothing.
	if cur.CPUTotal <= prev.CPUTotal {
		t.Fatalf("CPUTotal did not advance over %v under load: %d then %d", elapsed, prev.CPUTotal, cur.CPUTotal)
	}
	loaded := IdleCores(prev, cur, elapsed)
	t.Logf("idle cores of %d: %.2f at rest, %.2f with every core spinning", cores, rest, loaded)
	if loaded > rest-margin {
		t.Fatalf("IdleCores at rest %.2f, with every core spinning %.2f: want at least %.2f lower", rest, loaded, margin)
	}
}

// readAcross is two Reads d apart, with every core spinning between them
// when spin is set, and the time between them.
func readAcross(t *testing.T, d time.Duration, spin bool) (prev, cur Sample, elapsed time.Duration) {
	t.Helper()
	// host_statistics repeats its last answer when called many times in about
	// a second (seen on macOS 27: 9 of 15 reads 50 ms apart repeated, none of
	// 15 a second apart), so a quiet second first gives fresh counters.
	time.Sleep(time.Second)
	prev, err := Read(Paths{})
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	stop := make(chan struct{})
	var spinning sync.WaitGroup
	if spin {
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
	}
	time.Sleep(d)
	cur, err = Read(Paths{})
	elapsed = time.Since(start)
	close(stop)
	spinning.Wait()
	if err != nil {
		t.Fatal(err)
	}
	return prev, cur, elapsed
}
