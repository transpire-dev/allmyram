//go:build integration

package cgroup

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"allmyram/internal/job"
)

// delegatedRoot is created by spike/install_cgroup_parent.sh.
const delegatedRoot = "/sys/fs/cgroup/allmyram"

// newRunID returns a fresh run ID so tests never collide with each other or
// with a cgroup leaked by an earlier run.
func newRunID(t *testing.T) string {
	t.Helper()
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return "r-" + hex.EncodeToString(b)
}

func TestCreateOnCgroupfs(t *testing.T) {
	requireDelegatedRoot(t)
	path, err := Create(delegatedRoot, newRunID(t), job.Limits{MemoryBytes: 256 << 20, CPUMillis: 1500, Pids: 512})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(path) })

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
	if _, err := ReadUsage(path); err != nil {
		t.Errorf("ReadUsage: %v", err)
	}
	if err := Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("cgroup directory still present: %v", err)
	}
}

// A cgroup that still has a child cannot be removed: the kernel answers EBUSY,
// as it does for one that still holds a process. Making a child needs only
// ownership of the job cgroup, whereas moving a process in needs write access
// to the common ancestor's cgroup.procs. Remove must pass EBUSY through and
// succeed once the cgroup is empty.
func TestRemoveBusyCgroup(t *testing.T) {
	requireDelegatedRoot(t)
	path, err := Create(delegatedRoot, newRunID(t), job.Limits{MemoryBytes: 256 << 20, CPUMillis: 1000, Pids: 64})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(path) })
	child := filepath.Join(path, "child")
	if err := os.Mkdir(child, 0o755); err != nil {
		t.Fatal(err)
	}
	// Cleanups run last-first, so the child goes before its parent.
	t.Cleanup(func() { _ = os.Remove(child) })

	if err := Remove(path); !errors.Is(err, syscall.EBUSY) {
		t.Fatalf("Remove of a cgroup with a child = %v, want EBUSY", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Errorf("busy cgroup was removed anyway: %v", err)
	}

	if err := os.Remove(child); err != nil {
		t.Fatal(err)
	}
	if err := Remove(path); err != nil {
		t.Errorf("Remove of the emptied cgroup: %v", err)
	}
}

// requireDelegatedRoot fails with the set-up step when the delegated cgroup is
// missing, so no test can pass just because Create failed early.
func requireDelegatedRoot(t *testing.T) {
	t.Helper()
	if _, err := os.Stat(delegatedRoot); err != nil {
		t.Fatalf("%v: create it on the test host with sudo bash spike/install_cgroup_parent.sh (it does not survive a reboot)", err)
	}
}

// When a limit cannot be written, Create removes the half-made cgroup.
func TestCreateRemovesCgroupWhenLimitWriteFails(t *testing.T) {
	requireDelegatedRoot(t)
	id := newRunID(t)
	// memory.max does not accept a negative number.
	_, err := Create(delegatedRoot, id, job.Limits{MemoryBytes: -5, CPUMillis: 1000, Pids: 64})
	if err == nil {
		t.Fatal("Create accepted an invalid memory limit")
	}
	// Only a refused write exercises the cleanup this test is about; failing to
	// open memory.max means the memory controller is not enabled on the root.
	if !strings.Contains(err.Error(), "cgroup: write "+filepath.Join(delegatedRoot, id, "memory.max")) {
		t.Fatalf("Create did not fail on writing memory.max (is the memory controller enabled on %s?): %v", delegatedRoot, err)
	}
	if _, err := os.Stat(filepath.Join(delegatedRoot, id)); !os.IsNotExist(err) {
		t.Errorf("failed Create left its cgroup behind: %v", err)
	}
}
