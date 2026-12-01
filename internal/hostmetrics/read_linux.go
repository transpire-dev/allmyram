// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package hostmetrics

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Read takes one Sample of the host.
func Read(p Paths) (Sample, error) {
	proc := p.Proc
	if proc == "" {
		proc = "/proc"
	}
	var s Sample
	var err error

	meminfo, err := readKeyed(filepath.Join(proc, "meminfo"), ':')
	if err != nil {
		return s, err
	}
	s.MemTotal = meminfo["MemTotal"] * 1024
	s.MemAvailable = meminfo["MemAvailable"] * 1024

	// No arcstats means the host has no ZFS.
	arc, err := readKeyed(filepath.Join(proc, "spl/kstat/zfs/arcstats"), 0)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return s, err
	}
	s.ARCSize, s.ARCMin = arc["size"], arc["c_min"]

	if s.MemPressure, err = readPressure(filepath.Join(proc, "pressure/memory")); err != nil {
		return s, err
	}
	if s.CPUPressure, err = readPressure(filepath.Join(proc, "pressure/cpu")); err != nil {
		return s, err
	}
	if err = readStat(filepath.Join(proc, "stat"), &s); err != nil {
		return s, err
	}

	status, err := readKeyed(filepath.Join(proc, "self/status"), ':')
	if err != nil {
		return s, err
	}
	s.SelfRSS = status["VmRSS"] * 1024

	if p.JobsCgroup != "" {
		mem, err := readKeyed(filepath.Join(p.JobsCgroup, "memory.stat"), 0)
		if err != nil {
			return s, err
		}
		s.JobsUnreclaimable = mem["anon"] + mem["shmem"] + mem["kernel"] + mem["sock"]
		cpu, err := readKeyed(filepath.Join(p.JobsCgroup, "cpu.stat"), 0)
		if err != nil {
			return s, err
		}
		s.JobsCPUUsec = cpu["usage_usec"]
	}
	if p.WardenCgroup != "" {
		b, err := os.ReadFile(filepath.Join(p.WardenCgroup, "memory.current"))
		if err != nil {
			return s, err
		}
		if s.WardenMemory, err = strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64); err != nil {
			return s, fmt.Errorf("%s: %w", p.WardenCgroup, err)
		}
	}
	return s, nil
}

// readKeyed parses "key<sep> value [unit]" lines into the integer value.
// A zero sep splits on whitespace instead and uses the last field of the line
// (arcstats has "name type data"; cgroup files have "name value"). Lines that
// do not parse are skipped.
func readKeyed(path string, sep byte) (map[string]int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	out := map[string]int64{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if sep != 0 {
			key, rest, ok := strings.Cut(line, string(sep))
			if !ok {
				continue
			}
			fields := strings.Fields(rest)
			if len(fields) == 0 {
				continue
			}
			if v, err := strconv.ParseInt(fields[0], 10, 64); err == nil {
				out[key] = v
			}
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		if v, err := strconv.ParseInt(fields[len(fields)-1], 10, 64); err == nil {
			out[fields[0]] = v
		}
	}
	return out, sc.Err()
}

// readPressure parses the "some" and "full" avg10 values of a PSI file.
func readPressure(path string) (Pressure, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return Pressure{}, err
	}
	var p Pressure
	for _, line := range strings.Split(string(b), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		for _, f := range fields[1:] {
			v, ok := strings.CutPrefix(f, "avg10=")
			if !ok {
				continue
			}
			x, err := strconv.ParseFloat(v, 64)
			if err != nil {
				return p, fmt.Errorf("%s: %w", path, err)
			}
			switch fields[0] {
			case "some":
				p.SomeAvg10 = x
			case "full":
				p.FullAvg10 = x
			}
		}
	}
	return p, nil
}

// readStat fills the CPU jiffy counters and core count from /proc/stat.
func readStat(path string, s *Sample) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	sawTotal := false
	for _, line := range bytes.Split(b, []byte("\n")) {
		fields := strings.Fields(string(line))
		if len(fields) == 0 || !strings.HasPrefix(fields[0], "cpu") {
			continue
		}
		if fields[0] != "cpu" {
			s.Cores++
			continue
		}
		// user nice system idle iowait irq softirq steal guest guest_nice
		// Guest time is already inside user and nice, so the total stops at steal.
		var v [8]uint64
		if len(fields) < 1+len(v) {
			return fmt.Errorf("%s: short cpu line", path)
		}
		for i := range v {
			if v[i], err = strconv.ParseUint(fields[1+i], 10, 64); err != nil {
				return fmt.Errorf("%s: %w", path, err)
			}
		}
		for _, x := range v {
			s.CPUTotal += x
		}
		s.CPUIdle = v[3] + v[4]
		sawTotal = true
	}
	if !sawTotal {
		return fmt.Errorf("%s: no aggregate cpu line", path)
	}
	return nil
}
