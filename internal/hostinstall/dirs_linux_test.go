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
	for _, d := range runnerDirs() {
		parent := filepath.Dir(d.path)
		inTable := false
		for _, o := range runnerDirs() {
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
		libDir + "/warden/logs":        0o711,
		libDir + "/containerd":         0o711,
		libDir + "/cni":                0o700,
		libDir + "/fetch":              0o700,
		libDir + "/runner/state/drain": 0o700,
		"/etc/allmyram/containerd":     0o755,
	}
	for _, d := range runnerDirs() {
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
