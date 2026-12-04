// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

//go:build linux

package jobslice

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Usage is what a job cgroup has used.
type Usage struct {
	MemoryPeak    int64 // memory.peak, bytes
	MemoryCurrent int64 // memory.current, bytes
	CPUUsec       int64 // usage_usec in cpu.stat: CPU time, microseconds
}

// ReadUsage reads the cgroup's usage. A file the kernel does not provide
// (memory.peak before Linux 5.19) or that is already gone leaves its field 0;
// a file that is there but unparseable is an error.
func ReadUsage(path string) (Usage, error) {
	var u Usage
	for _, f := range []struct {
		name string
		dst  *int64
	}{{"memory.peak", &u.MemoryPeak}, {"memory.current", &u.MemoryCurrent}} {
		b, err := os.ReadFile(filepath.Join(path, f.name))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return Usage{}, fmt.Errorf("jobslice: read %s: %w", f.name, err)
		}
		n, err := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
		if err != nil {
			return Usage{}, fmt.Errorf("jobslice: parse %s: %w", f.name, err)
		}
		*f.dst = n
	}
	b, err := os.ReadFile(filepath.Join(path, "cpu.stat"))
	if errors.Is(err, fs.ErrNotExist) {
		return u, nil
	}
	if err != nil {
		return Usage{}, fmt.Errorf("jobslice: read cpu.stat: %w", err)
	}
	for _, line := range strings.Split(string(b), "\n") {
		value, ok := strings.CutPrefix(line, "usage_usec ")
		if !ok {
			continue
		}
		u.CPUUsec, err = strconv.ParseInt(strings.TrimSpace(value), 10, 64)
		if err != nil {
			return Usage{}, fmt.Errorf("jobslice: parse cpu.stat: %w", err)
		}
	}
	return u, nil
}
