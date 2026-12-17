// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

//go:build linux

package hostinstall

import (
	"os"
	"path/filepath"
	"testing"
)

// A directory is made after its parent, or the parent would be made with
// MkdirAll's root-owned 0755 and then reset: harmless, but the table's modes
// for the parent would be skipped.
func TestRunnerDirsParentsComeFirst(t *testing.T) {
	seen := map[string]bool{}
	for _, d := range runnerDirs(libDir) {
		parent := filepath.Dir(d.path)
		inTable := false
		for _, o := range runnerDirs(libDir) {
			if o.path == parent {
				inTable = true
			}
		}
		if inTable && !seen[parent] {
			t.Errorf("%s is listed before its parent %s", d.path, parent)
		}
		seen[d.path] = true
	}
}

func TestRunnerDirsModes(t *testing.T) {
	want := map[string]os.FileMode{
		libDir + "/staging":            0o770 | os.ModeSetgid,
		libDir + "/runner/pads":        0o700,
		libDir + "/runner/artifacts":   0o700,
		libDir + "/warden/overlay":     0o700,
		libDir + "/warden/logs":        0o711,
		libDir + "/containerd":         0o711,
		libDir + "/cni":                0o700,
		libDir + "/fetch":              0o700,
		libDir + "/runner/state/drain": 0o700,
		"/etc/allmyram/containerd":     0o755,
	}
	for _, d := range runnerDirs(libDir) {
		if m, ok := want[d.path]; ok {
			if d.mode != m {
				t.Errorf("%s mode = %v, want %v", d.path, d.mode, m)
			}
			delete(want, d.path)
		}
	}
	for p := range want {
		t.Errorf("%s is not in the table", p)
	}
}

// The sink writes install.json into /etc/allmyram, which a host that was never
// a runner does not have, so the sink makes it, root-owned 0755, like the
// runner does.
func TestSinkDirsMakeEtc(t *testing.T) {
	dirs := sinkDirs()
	want := dirSpec{etcDir, "root", "root", 0o755}
	for _, d := range dirs {
		if d.path != etcDir {
			continue
		}
		if d != want {
			t.Fatalf("%s = %+v, want %+v", etcDir, d, want)
		}
		if filepath.Dir(RecordPath) != etcDir {
			t.Fatalf("install.json is in %s, not %s", filepath.Dir(RecordPath), etcDir)
		}
		return
	}
	t.Fatalf("sink directories %+v lack %s, where install.json goes", dirs, etcDir)
}

// With a data directory elsewhere, what the floor protects moves with it and
// what must survive a full disk stays: the runner's records and repos.
func TestRunnerDirsWithADataDir(t *testing.T) {
	const data = "/tank/allmyram"
	want := map[string]os.FileMode{
		data + "/staging":              0o770 | os.ModeSetgid,
		data + "/runner":               0o700,
		data + "/runner/pads":          0o700,
		data + "/runner/artifacts":     0o700,
		data + "/warden":               0o755,
		data + "/warden/workspaces":    0o711,
		data + "/warden/logs":          0o711,
		data + "/warden/overlay":       0o700,
		libDir + "/runner/state":       0o700,
		libDir + "/runner/repos":       0o700,
		libDir + "/containerd":         0o711,
		libDir + "/runner/state/drain": 0o700,
	}
	dirs := runnerDirs(data)
	got := map[string]dirSpec{}
	for _, d := range dirs {
		got[d.path] = d
	}
	for p, m := range want {
		d, ok := got[p]
		if !ok || d.mode != m {
			t.Errorf("%s: %+v, want mode %v", p, d, m)
		}
	}
	for _, p := range []string{libDir + "/staging", libDir + "/warden", libDir + "/warden/logs", libDir + "/runner/pads", libDir + "/runner/artifacts"} {
		if _, ok := got[p]; ok {
			t.Errorf("%s is still made with the data directory elsewhere", p)
		}
	}
	// The data directory's own root is not in the table: install never
	// chowns or chmods a directory it did not make.
	if _, ok := got[data]; ok {
		t.Errorf("%s itself is in the table, so install would change its owner and mode", data)
	}
	if o := got[data+"/warden/overlay"]; o.owner != "root" {
		t.Errorf("the overlay directory is owned by %q, want root: runsc creates its files there", o.owner)
	}
	seen := map[string]bool{}
	for _, d := range dirs {
		if parent := filepath.Dir(d.path); got[parent].path != "" && !seen[parent] {
			t.Errorf("%s is listed before its parent %s", d.path, parent)
		}
		seen[d.path] = true
	}
}
