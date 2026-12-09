// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package hostmetrics

import (
	"os"
	"path/filepath"
	"testing"
)

// Formats copied from a real host (smaug).
const meminfoFixture = `MemTotal:       28627920 kB
MemFree:         2045228 kB
MemAvailable:    5156388 kB
Buffers:           60872 kB
Cached:          2448476 kB
`

const arcstatsFixture = `22 1 0x01 148 40256 7833188845 4333876256966742
name                            type data
hits                            4    3330650937
c_min                           4    916093440
size                            4    12539545968
`

const memPressureFixture = `some avg10=1.50 avg60=0.00 avg300=0.00 total=242861287
full avg10=0.25 avg60=0.00 avg300=0.00 total=234361895
`

const cpuPressureFixture = `some avg10=0.06 avg60=0.31 avg300=0.30 total=10954491369
full avg10=0.00 avg60=0.00 avg300=0.00 total=0
`

const statFixture = `cpu  100 20 300 4000 500 0 60 0 70 8
cpu0 50 10 150 2000 250 0 30 0 35 4
cpu1 50 10 150 2000 250 0 30 0 35 4
intr 12345
ctxt 678
`

const selfStatusFixture = `Name:	test
VmPeak:	  100000 kB
VmRSS:	    2048 kB
Threads:	4
`

const jobsMemoryStatFixture = `anon 1000
file 99999
kernel 200
kernel_stack 50
shmem 30
sock 4
slab 7
`

const jobsCPUStatFixture = `usage_usec 123456
user_usec 100000
system_usec 23456
`

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func writeProc(t *testing.T, withARC bool) Paths {
	t.Helper()
	root := t.TempDir()
	proc := filepath.Join(root, "proc")
	jobs := filepath.Join(root, "jobs")
	warden := filepath.Join(root, "warden")
	writeFile(t, filepath.Join(proc, "meminfo"), meminfoFixture)
	if withARC {
		writeFile(t, filepath.Join(proc, "spl/kstat/zfs/arcstats"), arcstatsFixture)
	}
	writeFile(t, filepath.Join(proc, "pressure/memory"), memPressureFixture)
	writeFile(t, filepath.Join(proc, "pressure/cpu"), cpuPressureFixture)
	writeFile(t, filepath.Join(proc, "stat"), statFixture)
	writeFile(t, filepath.Join(proc, "self/status"), selfStatusFixture)
	writeFile(t, filepath.Join(jobs, "memory.stat"), jobsMemoryStatFixture)
	writeFile(t, filepath.Join(jobs, "cpu.stat"), jobsCPUStatFixture)
	writeFile(t, filepath.Join(warden, "memory.current"), "7654321\n")
	return Paths{Proc: proc, JobsCgroup: jobs, WardenCgroup: warden}
}

func TestReadFixture(t *testing.T) {
	got, err := Read(writeProc(t, true))
	if err != nil {
		t.Fatal(err)
	}
	want := Sample{
		MemTotal:          28627920 * 1024,
		MemAvailable:      5156388 * 1024,
		ARCSize:           12539545968,
		ARCMin:            916093440,
		JobsUnreclaimable: 1000 + 30 + 200 + 4,
		JobsCPUUsec:       123456,
		WardenMemory:      7654321,
		SelfRSS:           2048 * 1024,
		MemPressure:       Pressure{SomeAvg10: 1.5, FullAvg10: 0.25},
		CPUPressure:       Pressure{SomeAvg10: 0.06, FullAvg10: 0},
		CPUIdle:           4000 + 500,
		// guest and guest_nice (70, 8) are already in user and nice.
		CPUTotal: 100 + 20 + 300 + 4000 + 500 + 0 + 60 + 0,
		Cores:    2,
	}
	if got != want {
		t.Fatalf("Read =\n%+v\nwant\n%+v", got, want)
	}
}

func TestReadWithoutZFS(t *testing.T) {
	got, err := Read(writeProc(t, false))
	if err != nil {
		t.Fatal(err)
	}
	if got.ARCSize != 0 || got.ARCMin != 0 {
		t.Fatalf("ARC = %d/%d, want 0/0", got.ARCSize, got.ARCMin)
	}
	if got.MemTotal == 0 {
		t.Fatal("MemTotal not read")
	}
}

func TestReadEmptyCgroupPathsLeaveReadingsZero(t *testing.T) {
	p := writeProc(t, true)
	p.JobsCgroup, p.WardenCgroup = "", ""
	got, err := Read(p)
	if err != nil {
		t.Fatal(err)
	}
	if got.JobsUnreclaimable != 0 || got.JobsCPUUsec != 0 || got.WardenMemory != 0 {
		t.Fatalf("cgroup readings = %+v, want zeros", got)
	}
}

func TestReadMissingMeminfoFails(t *testing.T) {
	p := writeProc(t, true)
	if err := os.Remove(filepath.Join(p.Proc, "meminfo")); err != nil {
		t.Fatal(err)
	}
	if _, err := Read(p); err == nil {
		t.Fatal("Read succeeded without meminfo")
	}
}

func TestReadDefaultsProcToSystemProc(t *testing.T) {
	// Read needs the pressure files; a gVisor sandbox's /proc has none. This
	// checks only that they can be opened, so a Read that fails on a host
	// that has them still fails the test.
	for _, name := range []string{"/proc/pressure/memory", "/proc/pressure/cpu"} {
		f, err := os.Open(name)
		if err != nil {
			t.Skipf("the host has no readable %s (pressure stall information), as in a gVisor sandbox: %v", name, err)
		}
		f.Close()
	}
	got, err := Read(Paths{})
	if err != nil {
		t.Fatal(err)
	}
	if got.MemTotal <= 0 || got.Cores <= 0 || got.SelfRSS <= 0 {
		t.Fatalf("real /proc read gave %+v", got)
	}
}
