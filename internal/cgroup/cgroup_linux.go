// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

// Package cgroup gives each job its own cgroup v2 carrying the job's limits.
// gVisor only honours resource limits that sit on the sandbox's cgroup, so
// every job's cgroup is created under a delegated parent before the sandbox is.
package cgroup

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"

	"allmyram.org/job"
)

// cpuPeriodMicros is the CFS period; cpu.max's quota is a share of it.
const cpuPeriodMicros = 100000

var runIDPattern = regexp.MustCompile(`^r-[0-9a-f]{16}$`)

// AllowPlainDirForTests lets Create and Remove work on an ordinary directory
// standing in for the delegated cgroup root. It must never be set outside
// tests (this package's and the warden's): a "cgroup" on a plain directory
// carries no limits.
var AllowPlainDirForTests bool

// requireCgroup2 reports whether dir is on cgroup v2, and errors if it is
// not and the test-only escape hatch is off.
func requireCgroup2(dir string) (bool, error) {
	onCgroupfs, err := isCgroupfs(dir)
	if err != nil {
		return false, err
	}
	if !onCgroupfs && !AllowPlainDirForTests {
		return false, fmt.Errorf("cgroup: %s is not on a cgroup v2 filesystem", dir)
	}
	return onCgroupfs, nil
}

// Create makes root/runID and writes l's limits into it. root is the
// delegated parent cgroup. It returns the new cgroup's path.
func Create(root, runID string, l job.Limits) (string, error) {
	if !runIDPattern.MatchString(runID) {
		return "", fmt.Errorf("cgroup: run ID %q is not of the form r-<16 hex digits>", runID)
	}
	onCgroupfs, err := requireCgroup2(root)
	if err != nil {
		return "", err
	}
	path := filepath.Join(root, runID)
	if err := os.Mkdir(path, 0o755); err != nil {
		return "", fmt.Errorf("cgroup: create %s: %w", path, err)
	}
	files := []struct{ name, value string }{
		{"memory.max", strconv.FormatInt(l.MemoryBytes, 10)},
		{"memory.swap.max", "0"},
		{"cpu.max", fmt.Sprintf("%d %d", l.CPUMillis*cpuPeriodMicros/1000, cpuPeriodMicros)},
		{"pids.max", strconv.FormatInt(l.Pids, 10)},
		{"cpu.idle", "1"},
	}
	for _, f := range files {
		if err := writeLimit(filepath.Join(path, f.name), f.value, onCgroupfs); err != nil {
			// Report a failed cleanup too: a leaked cgroup is otherwise invisible.
			return "", errors.Join(err, Remove(path))
		}
	}
	return path, nil
}

// writeLimit writes a control file. cgroupfs provides the file already, so
// there it is opened without O_CREATE; elsewhere (a test's temp dir) it is
// created.
func writeLimit(path, value string, onCgroupfs bool) error {
	flags := os.O_WRONLY
	if !onCgroupfs {
		flags |= os.O_CREATE | os.O_TRUNC
	}
	f, err := os.OpenFile(path, flags, 0o644)
	if err != nil {
		return fmt.Errorf("cgroup: open %s: %w", path, err)
	}
	if _, err := f.WriteString(value); err != nil {
		f.Close()
		return fmt.Errorf("cgroup: write %s: %w", path, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("cgroup: write %s: %w", path, err)
	}
	return nil
}

// Remove deletes a cgroup made by Create. The cgroup must have no processes.
func Remove(path string) error {
	if !runIDPattern.MatchString(filepath.Base(path)) {
		return fmt.Errorf("cgroup: %s is not a job cgroup (base name is not a run ID)", path)
	}
	onCgroupfs, err := requireCgroup2(filepath.Dir(path))
	if err != nil {
		return err
	}
	if onCgroupfs {
		// rmdir is the only way to remove a cgroup; its control files go with it.
		return os.Remove(path)
	}
	return os.RemoveAll(path) // test-only: reached only with AllowPlainDirForTests
}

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
			return Usage{}, fmt.Errorf("cgroup: read %s: %w", f.name, err)
		}
		n, err := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
		if err != nil {
			return Usage{}, fmt.Errorf("cgroup: parse %s: %w", f.name, err)
		}
		*f.dst = n
	}
	b, err := os.ReadFile(filepath.Join(path, "cpu.stat"))
	if errors.Is(err, fs.ErrNotExist) {
		return u, nil
	}
	if err != nil {
		return Usage{}, fmt.Errorf("cgroup: read cpu.stat: %w", err)
	}
	for _, line := range strings.Split(string(b), "\n") {
		value, ok := strings.CutPrefix(line, "usage_usec ")
		if !ok {
			continue
		}
		u.CPUUsec, err = strconv.ParseInt(strings.TrimSpace(value), 10, 64)
		if err != nil {
			return Usage{}, fmt.Errorf("cgroup: parse cpu.stat: %w", err)
		}
	}
	return u, nil
}

func isCgroupfs(dir string) (bool, error) {
	var st unix.Statfs_t
	if err := unix.Statfs(dir, &st); err != nil {
		return false, fmt.Errorf("cgroup: statfs %s: %w", dir, err)
	}
	return int64(st.Type) == unix.CGROUP2_SUPER_MAGIC, nil
}
