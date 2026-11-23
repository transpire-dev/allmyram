//go:build integration

package cgroup

import (
	"os"
	"path/filepath"
	"testing"

	"allmyram/internal/job"
)

// delegatedRoot is created by spike/install_cgroup_parent.sh.
const delegatedRoot = "/sys/fs/cgroup/allmyram"

func TestCreateOnCgroupfs(t *testing.T) {
	path, err := Create(delegatedRoot, "r-feedfacecafe0001", job.Limits{MemoryBytes: 256 << 20, CPUMillis: 1500, Pids: 512})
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
	if _, err := Peak(path); err != nil {
		t.Errorf("Peak: %v", err)
	}
	if err := Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("cgroup directory still present: %v", err)
	}
}
