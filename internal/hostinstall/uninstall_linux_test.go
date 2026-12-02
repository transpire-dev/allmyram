// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

//go:build linux

package hostinstall

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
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
