// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package hostinstall

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"allmyram.org/internal/components"
	"allmyram.org/internal/version"
)

func TestBinDirNamedForComponents(t *testing.T) {
	if got, want := BinDir(), "/var/lib/allmyram/bin/"+components.ID(); got != want {
		t.Fatalf("BinDir() = %q, want %q", got, want)
	}
}

func TestStaleBinDirsKeepsOnlyCurrent(t *testing.T) {
	root := t.TempDir()
	for _, d := range []string{"aaaa", "bbbb", ".gvisor-123"} {
		if err := os.Mkdir(filepath.Join(root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	got, err := staleBinDirs(root, filepath.Join(root, "bbbb"))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{filepath.Join(root, ".gvisor-123"), filepath.Join(root, "aaaa")}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	got, err = staleBinDirs(filepath.Join(root, "missing"), "x")
	if err != nil || len(got) != 0 {
		t.Fatalf("missing root: %v, %v", got, err)
	}
}

func TestBinDirsInUse(t *testing.T) {
	old, older := binRoot+"/aaaaaaaaaaaa", binRoot+"/bbbbbbbbbbbb"
	stale := []string{old, older}
	exes := []string{
		"/usr/bin/bash",
		old + "/containerd-shim-runsc-v1 (deleted)",     // a shim from a pruned-then-replaced file
		binRoot + "/aaaaaaaaaaaa-other/runsc",           // a prefix of the name, not the directory
		"/var/lib/allmyram/bin/cccccccccccc/containerd", // the current version
	}
	busy := binDirsInUse(stale, exes)
	if !busy[old] {
		t.Errorf("%s is used by a shim but not kept", old)
	}
	if busy[older] {
		t.Errorf("%s is used by nothing but kept", older)
	}
	if len(busy) != 1 {
		t.Errorf("busy = %v, want only %s", busy, old)
	}
}

func TestInstalledVersionLine(t *testing.T) {
	if got, want := InstalledVersionLine(), "allmyram "+version.Version(); got != want {
		t.Fatalf("InstalledVersionLine() = %q, want %q", got, want)
	}
}
