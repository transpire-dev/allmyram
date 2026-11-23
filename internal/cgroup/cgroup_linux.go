// Package cgroup gives each job its own cgroup v2 carrying the job's limits.
// gVisor only honours resource limits that sit on the sandbox's cgroup, so
// every job's cgroup is created under a delegated parent before the sandbox is.
package cgroup

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"

	"allmyram/internal/job"
)

// cpuPeriodMicros is the CFS period; cpu.max's quota is a share of it.
const cpuPeriodMicros = 100000

var runIDPattern = regexp.MustCompile(`^r-[0-9a-f]{16}$`)

// allowPlainDirForTests lets Create and Remove work on an ordinary directory
// standing in for the delegated cgroup root. Only _test.go files set it: a
// "cgroup" on a plain directory carries no limits.
var allowPlainDirForTests bool

// requireCgroup2 reports whether dir is on cgroup v2, and errors if it is
// not and the test-only escape hatch is off.
func requireCgroup2(dir string) (bool, error) {
	onCgroupfs, err := isCgroupfs(dir)
	if err != nil {
		return false, err
	}
	if !onCgroupfs && !allowPlainDirForTests {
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
	return os.RemoveAll(path) // test-only: reached only with allowPlainDirForTests
}

// Peak returns the cgroup's high-water memory use in bytes (memory.peak).
func Peak(path string) (int64, error) {
	b, err := os.ReadFile(filepath.Join(path, "memory.peak"))
	if err != nil {
		return 0, fmt.Errorf("cgroup: read memory.peak: %w", err)
	}
	n, err := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("cgroup: parse memory.peak: %w", err)
	}
	return n, nil
}

func isCgroupfs(dir string) (bool, error) {
	var st unix.Statfs_t
	if err := unix.Statfs(dir, &st); err != nil {
		return false, fmt.Errorf("cgroup: statfs %s: %w", dir, err)
	}
	return int64(st.Type) == unix.CGROUP2_SUPER_MAGIC, nil
}
