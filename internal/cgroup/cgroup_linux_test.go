package cgroup

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"allmyram/internal/job"
)

const runID = "r-0123456789abcdef"

// allowPlainDir lets a test use a t.TempDir() as the cgroup root.
func allowPlainDir(t *testing.T) {
	t.Helper()
	allowPlainDirForTests = true
	t.Cleanup(func() { allowPlainDirForTests = false })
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

func TestPeakReadsMemoryPeak(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "memory.peak"), []byte("4096\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := Peak(dir)
	if err != nil || got != 4096 {
		t.Errorf("Peak = %d, %v; want 4096", got, err)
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
