// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

//go:build linux

package hostinstall

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"allmyram.org/internal/hostrender"
)

func TestRemoveTreeRemovesDirectoryAndIgnoresMissing(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "root")
	if err := os.MkdirAll(filepath.Join(dir, "a", "b"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "a", "b", "f"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := removeTree(dir, &out); err != nil {
		t.Fatal(err)
	}
	if exists(dir) {
		t.Error("the tree is still there")
	}
	if err := removeTree(dir, &out); err != nil {
		t.Errorf("a missing tree is already removed: %v", err)
	}
}

func TestRemoveTreeLeavesWhatASymlinkPointsTo(t *testing.T) {
	outside := t.TempDir()
	keep := filepath.Join(outside, "keep")
	if err := os.WriteFile(keep, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	if err := removeTree(dir, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if !exists(keep) {
		t.Error("removing the tree followed a symlink out of it")
	}
}

// A dangling symlink given as the tree is itself removed: it exists, though
// nothing is at its target.
func TestRemoveTreeRemovesADanglingSymlink(t *testing.T) {
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(filepath.Join(t.TempDir(), "gone"), link); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := removeTree(link, &out); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(link); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the dangling symlink is still there (lstat: %v)", err)
	}
	if !strings.Contains(out.String(), "removed "+link) {
		t.Errorf("output %q does not say it removed %s", out.String(), link)
	}
}

// Without nft or ip on PATH there are no tables or bridge to remove, so
// removing egress succeeds and says nothing.
func TestRemoveEgressWithoutNftOrIP(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	var out bytes.Buffer
	if err := removeEgress(&out); err != nil {
		t.Fatalf("removeEgress without nft or ip: %v", err)
	}
	if out.Len() != 0 {
		t.Errorf("removeEgress printed %q, want nothing", out.String())
	}
}

// An nft that is present but fails is an error: the tables may still be there.
func TestRemoveEgressFailingNftIsAnError(t *testing.T) {
	dir := t.TempDir()
	nft := "#!/bin/sh\necho 'Operation not permitted' >&2\nexit 1\n"
	if err := os.WriteFile(filepath.Join(dir, "nft"), []byte(nft), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	err := removeEgress(&bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "Operation not permitted") {
		t.Fatalf("removeEgress with a failing nft: %v, want its error", err)
	}
}

func TestRunnerUninstallRemovesJobSliceAndRule(t *testing.T) {
	if !slices.Contains(runnerUnitFiles, "allmyram-jobs.slice") {
		t.Errorf("runnerUnitFiles %v lacks allmyram-jobs.slice", runnerUnitFiles)
	}
	if !slices.Contains(runnerRootFiles, polkitRule) {
		t.Errorf("runnerRootFiles %v lacks %s", runnerRootFiles, polkitRule)
	}
}

func TestRunnerUninstallRemovesCNICacheRule(t *testing.T) {
	if !slices.Contains(runnerRootFiles, tmpfilesRule) {
		t.Errorf("runnerRootFiles %v lacks %s", runnerRootFiles, tmpfilesRule)
	}
}

// Uninstall removes every unit drop-in install can render, whatever the
// data directory.
func TestRunnerUninstallRemovesEveryDropIn(t *testing.T) {
	for _, dataDir := range []string{"", "/tank/allmyram"} {
		files, err := hostrender.Runner(hostrender.RunnerValues{BinDir: "/var/lib/allmyram/bin/x", Name: "r", DataDir: dataDir})
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range files {
			if strings.HasPrefix(f.Path, unitDir) && strings.HasSuffix(filepath.Dir(f.Path), ".d") && !slices.Contains(runnerDropIns, f.Path) {
				t.Errorf("data dir %q: uninstall leaves the drop-in %s (runnerDropIns %v)", dataDir, f.Path, runnerDropIns)
			}
		}
	}
}
