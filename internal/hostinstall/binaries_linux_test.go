// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

//go:build linux

package hostinstall

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// Under root's usual 022 or a hardened 027, the installed binary must still be
// 0755 or allmyram-fetch cannot run it.
func TestCopyExecutableIgnoresUmask(t *testing.T) {
	old := syscall.Umask(0o027)
	t.Cleanup(func() { syscall.Umask(old) })
	dir := t.TempDir()
	src := filepath.Join(dir, "src")
	if err := os.WriteFile(src, []byte("binary"), 0o700); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(dir, "dst")
	if err := os.WriteFile(dst, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := copyExecutable(src, dst); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(dst)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o755 {
		t.Fatalf("mode = %v, want 0755", st.Mode().Perm())
	}
	if b, _ := os.ReadFile(dst); string(b) != "binary" {
		t.Fatalf("dst = %q", b)
	}
}

// Install run from /usr/local/bin copies each binary onto itself; it must
// still leave the mode allmyram-fetch needs.
func TestCopyExecutableOntoItselfFixesMode(t *testing.T) {
	p := filepath.Join(t.TempDir(), "allmyram")
	if err := os.WriteFile(p, []byte("binary"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := copyExecutable(p, p); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(p); err != nil || st.Mode().Perm() != 0o755 {
		t.Fatalf("mode = %v (err %v), want 0755", st.Mode().Perm(), err)
	}
	if b, _ := os.ReadFile(p); string(b) != "binary" {
		t.Fatalf("content = %q", b)
	}
}

// The same bytes again leave the installed file alone, mtime included:
// install restarts a unit whose binary is newer than its start.
func TestCopyExecutableKeepsAnIdenticalFile(t *testing.T) {
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "src"), filepath.Join(dir, "dst")
	for _, p := range []string{src, dst} {
		if err := os.WriteFile(p, []byte("binary"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	old := time.Now().Add(-time.Hour).Truncate(time.Second)
	if err := os.Chtimes(dst, old, old); err != nil {
		t.Fatal(err)
	}
	if err := copyExecutable(src, dst); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(dst)
	if err != nil {
		t.Fatal(err)
	}
	if !st.ModTime().Equal(old) {
		t.Errorf("an identical file was rewritten (mtime %v, was %v)", st.ModTime(), old)
	}
	if st.Mode().Perm() != 0o755 {
		t.Errorf("mode = %v, want 0755", st.Mode().Perm())
	}

	// Different bytes of the same length are copied.
	if err := os.WriteFile(src, []byte("BINARY"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := copyExecutable(src, dst); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(dst); string(b) != "BINARY" {
		t.Errorf("dst = %q, want the new bytes", b)
	}
}

// An installed binary that is a symlink, even to the same bytes, becomes a
// file of its own, so removing what it pointed at cannot break it.
func TestCopyExecutableReplacesASymlink(t *testing.T) {
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "src"), filepath.Join(dir, "dst")
	if err := os.WriteFile(src, []byte("binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(src, dst); err != nil {
		t.Fatal(err)
	}
	if err := copyExecutable(src, dst); err != nil {
		t.Fatal(err)
	}
	st, err := os.Lstat(dst)
	if err != nil {
		t.Fatal(err)
	}
	if !st.Mode().IsRegular() {
		t.Fatalf("dst is still %v, want a regular file", st.Mode().Type())
	}
}

func TestCopyDownloadRefusesFIFO(t *testing.T) {
	dir := t.TempDir()
	fifo := filepath.Join(dir, "fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := copyDownload(fifo, filepath.Join(dir, "out")); err == nil {
		t.Fatal("copyDownload accepted a FIFO")
	}
}
