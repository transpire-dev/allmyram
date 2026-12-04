// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

//go:build linux

package jobslice

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeFile(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestReadUsage(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "memory.peak", "1000\n")
	writeFile(t, dir, "memory.current", "500\n")
	writeFile(t, dir, "cpu.stat", "usage_usec 1234\nuser_usec 1000\nsystem_usec 234\n")
	u, err := ReadUsage(dir)
	if err != nil || u != (Usage{MemoryPeak: 1000, MemoryCurrent: 500, CPUUsec: 1234}) {
		t.Fatalf("ReadUsage = %+v, %v", u, err)
	}
}

// memory.peak is missing on kernels before 5.19 and a job cgroup can already
// be gone; what is there is still reported.
func TestReadUsageMissingFiles(t *testing.T) {
	u, err := ReadUsage(t.TempDir())
	if err != nil || u != (Usage{}) {
		t.Fatalf("ReadUsage of an empty directory = %+v, %v; want zero and no error", u, err)
	}
	dir := t.TempDir()
	writeFile(t, dir, "memory.current", "500\n")
	u, err = ReadUsage(dir)
	if err != nil || u != (Usage{MemoryCurrent: 500}) {
		t.Fatalf("ReadUsage with only memory.current = %+v, %v", u, err)
	}
}

func TestReadUsageRejectsMalformedFiles(t *testing.T) {
	for name, files := range map[string]map[string]string{
		"memory.peak":    {"memory.peak": "lots\n"},
		"memory.current": {"memory.current": "\n"},
		"cpu.stat":       {"cpu.stat": "usage_usec many\n"},
	} {
		dir := t.TempDir()
		for f, c := range files {
			writeFile(t, dir, f, c)
		}
		if _, err := ReadUsage(dir); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("malformed %s: err = %v, want one naming it", name, err)
		}
	}
}

func TestReadUsageCPUStatWithoutUsageLine(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "cpu.stat", "user_usec 1000\n")
	u, err := ReadUsage(dir)
	if err != nil || u.CPUUsec != 0 {
		t.Fatalf("ReadUsage = %+v, %v; want zero CPU and no error", u, err)
	}
}
