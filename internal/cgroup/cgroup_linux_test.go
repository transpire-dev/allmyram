// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package cgroup

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"allmyram.org/job"
)

const runID = "r-0123456789abcdef"

// allowPlainDir lets a test use a t.TempDir() as the cgroup root.
func allowPlainDir(t *testing.T) {
	t.Helper()
	AllowPlainDirForTests = true
	t.Cleanup(func() { AllowPlainDirForTests = false })
}

func readTrim(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(b))
}

func TestCreateWritesLimits(t *testing.T) {
	allowPlainDir(t)
	root := t.TempDir()
	path, err := Create(root, "r-1234567890abcdef", job.Limits{MemoryBytes: 256 << 20, CPUMillis: 1500, Pids: 512})
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(root, "r-1234567890abcdef"); path != want {
		t.Errorf("path = %q, want %q", path, want)
	}
	want := map[string]string{
		"memory.max":      "268435456",
		"memory.swap.max": "0",
		"cpu.max":         "150000 100000",
		"pids.max":        "512",
		"cpu.idle":        "1",
	}
	for file, v := range want {
		if got := readTrim(t, filepath.Join(path, file)); got != v {
			t.Errorf("%s = %q, want %q", file, got, v)
		}
	}
}

func TestCreateRejectsEscapingRunID(t *testing.T) {
	allowPlainDir(t)
	root := t.TempDir()
	for _, id := range []string{"", "../x", "r-1", "r-0123456789ABCDEF", "r-0123456789abcdef/..", "r-0123456789abcdef\n", "x-0123456789abcdef", "/etc"} {
		if _, err := Create(root, id, job.Limits{MemoryBytes: 1, CPUMillis: 1, Pids: 1}); err == nil {
			t.Errorf("Create accepted run ID %q", id)
		}
	}
	entries, _ := os.ReadDir(root)
	if len(entries) != 0 {
		t.Errorf("rejected IDs created %d entries", len(entries))
	}
}

func TestCreateFailsWhenCgroupExists(t *testing.T) {
	allowPlainDir(t)
	root := t.TempDir()
	l := job.Limits{MemoryBytes: 1, CPUMillis: 1, Pids: 1}
	if _, err := Create(root, runID, l); err != nil {
		t.Fatal(err)
	}
	if _, err := Create(root, runID, l); err == nil {
		t.Error("second Create of the same run ID succeeded")
	}
}

func TestRemoveDeletesDirectory(t *testing.T) {
	allowPlainDir(t)
	root := t.TempDir()
	path, err := Create(root, runID, job.Limits{MemoryBytes: 1, CPUMillis: 1, Pids: 1})
	if err != nil {
		t.Fatal(err)
	}
	if err := Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("cgroup still present: %v", err)
	}
}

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

func TestCreateRefusesNonCgroupRoot(t *testing.T) {
	root := t.TempDir()
	_, err := Create(root, runID, job.Limits{MemoryBytes: 1, CPUMillis: 1, Pids: 1})
	if err == nil || !strings.Contains(err.Error(), root) || !strings.Contains(err.Error(), "not on a cgroup v2 filesystem") {
		t.Fatalf("err = %v, want one naming %s and saying it is not cgroup v2", err, root)
	}
	if entries, _ := os.ReadDir(root); len(entries) != 0 {
		t.Errorf("Create left %d entries behind", len(entries))
	}
}

func TestRemoveRefusesNonCgroupPath(t *testing.T) {
	dir := filepath.Join(t.TempDir(), runID)
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := Remove(dir); err == nil || !strings.Contains(err.Error(), "not on a cgroup v2 filesystem") {
		t.Errorf("err = %v", err)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Errorf("Remove deleted a non-cgroup directory: %v", err)
	}
}

func TestRemoveRefusesPathThatIsNotARunID(t *testing.T) {
	allowPlainDir(t)
	dir := filepath.Join(t.TempDir(), "precious")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := Remove(dir); err == nil || !strings.Contains(err.Error(), "not a job cgroup") {
		t.Errorf("err = %v", err)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Errorf("Remove deleted %s: %v", dir, err)
	}
}
