// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

//go:build unix

package probe

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// writeFile makes a file of size non-zero bytes, creating parent directories.
func writeFile(t *testing.T, path string, size int) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Repeat("x", size)), 0o644); err != nil {
		t.Fatal(err)
	}
}

// allocatedOracle sums st_blocks*512 over everything under root with
// filepath.WalkDir, counting each multiply-linked inode once. It is the
// independent answer the walk is compared with.
func allocatedOracle(t *testing.T, root string) (bytes uint64, entries uint64) {
	t.Helper()
	seen := map[[2]uint64]bool{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			t.Fatal(err)
		}
		info, err := d.Info()
		if err != nil {
			t.Fatal(err)
		}
		st := info.Sys().(*syscall.Stat_t)
		entries++
		if !d.IsDir() && uint64(st.Nlink) > 1 {
			key := [2]uint64{uint64(st.Dev), uint64(st.Ino)}
			if seen[key] {
				return nil
			}
			seen[key] = true
		}
		bytes += uint64(st.Blocks) * 512
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return bytes, entries
}

func TestWalkSumsAllocatedBytes(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "a", "one"), 1<<20)
	writeFile(t, filepath.Join(root, "a", "b", "two"), 300_000)
	writeFile(t, filepath.Join(root, "small"), 10)
	if err := os.Symlink("a", filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}

	got, err := Walk(root, DefaultWalkOptions())
	if err != nil {
		t.Fatal(err)
	}
	wantBytes, wantEntries := allocatedOracle(t, root)
	if got.AllocatedBytes != wantBytes {
		t.Errorf("allocated = %d, want %d", got.AllocatedBytes, wantBytes)
	}
	if got.Entries != wantEntries {
		t.Errorf("entries = %d, want %d", got.Entries, wantEntries)
	}
	if got.Truncated || got.Errors != 0 {
		t.Errorf("truncated=%v errors=%d, want a clean complete walk", got.Truncated, got.Errors)
	}
	if got.AllocatedBytes < 1<<20+300_000 {
		t.Errorf("allocated = %d, less than the file data written", got.AllocatedBytes)
	}
}

func TestWalkCountsHardLinksOnce(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "d", "orig"), 1<<20)
	for _, name := range []string{"link1", "link2"} {
		if err := os.Link(filepath.Join(root, "d", "orig"), filepath.Join(root, "d", name)); err != nil {
			t.Fatal(err)
		}
	}
	// A link in another directory counts once too.
	if err := os.Mkdir(filepath.Join(root, "e"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(filepath.Join(root, "d", "orig"), filepath.Join(root, "e", "elsewhere")); err != nil {
		t.Fatal(err)
	}

	got, err := Walk(root, DefaultWalkOptions())
	if err != nil {
		t.Fatal(err)
	}
	want, _ := allocatedOracle(t, root)
	if got.AllocatedBytes != want {
		t.Errorf("allocated = %d, want %d", got.AllocatedBytes, want)
	}
	if got.AllocatedBytes >= 2<<20 {
		t.Errorf("allocated = %d: the 1 MiB file was counted more than once", got.AllocatedBytes)
	}
	if got.HardLinksIncomplete {
		t.Error("hard-link tracking reported incomplete for a handful of links")
	}
}

func TestWalkCountsUnreadableDirectoryAndGoesOn(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads every directory")
	}
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "open", "f"), 100_000)
	writeFile(t, filepath.Join(root, "locked", "hidden"), 100_000)
	if err := os.Chmod(filepath.Join(root, "locked"), 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(filepath.Join(root, "locked"), 0o755) })

	got, err := Walk(root, DefaultWalkOptions())
	if err != nil {
		t.Fatal(err)
	}
	if got.Errors != 1 {
		t.Errorf("errors = %d, want 1 (the locked directory)", got.Errors)
	}
	if got.Truncated {
		t.Error("an unreadable directory must not truncate the walk")
	}
	// root, open, open/f, locked: the hidden file is unseen.
	if got.Entries != 4 {
		t.Errorf("entries = %d, want 4", got.Entries)
	}
	if got.AllocatedBytes < 100_000 {
		t.Errorf("allocated = %d, lost the readable file", got.AllocatedBytes)
	}
}

func TestWalkDeepTree(t *testing.T) {
	root := t.TempDir()
	// 150 levels of 4 characters stays under PATH_MAX (1024 on macOS).
	path := root
	for i := 0; i < 150; i++ {
		path = filepath.Join(path, "ddd")
	}
	writeFile(t, filepath.Join(path, "leaf"), 50_000)

	got, err := Walk(root, DefaultWalkOptions())
	if err != nil {
		t.Fatal(err)
	}
	if got.Entries != 152 || got.Errors != 0 {
		t.Errorf("entries=%d errors=%d, want 152 and 0", got.Entries, got.Errors)
	}
	if got.AllocatedBytes < 50_000 {
		t.Errorf("allocated = %d, missed the leaf", got.AllocatedBytes)
	}
}

func TestWalkStopsAtEntryCap(t *testing.T) {
	root := t.TempDir()
	for i := 0; i < 50; i++ {
		writeFile(t, filepath.Join(root, "d", "f"+string(rune('a'+i%26))+string(rune('a'+i/26))), 1)
	}
	o := DefaultWalkOptions()
	o.MaxEntries = 20
	got, err := Walk(root, o)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Truncated || got.TruncatedBy != "entries" {
		t.Errorf("truncated=%v by %q, want true by entries", got.Truncated, got.TruncatedBy)
	}
	if got.Entries != 20 {
		t.Errorf("entries = %d, want exactly the cap, 20", got.Entries)
	}
}

func TestWalkWithExactlyCapEntriesIsComplete(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "a"), 1)
	writeFile(t, filepath.Join(root, "b"), 1)
	o := DefaultWalkOptions()
	o.MaxEntries = 3 // root, a, b
	got, err := Walk(root, o)
	if err != nil {
		t.Fatal(err)
	}
	if got.Truncated {
		t.Errorf("truncated by %q though the tree has exactly %d entries", got.TruncatedBy, o.MaxEntries)
	}
}

func TestWalkStopsAtTimeCap(t *testing.T) {
	root := t.TempDir()
	for i := 0; i < 500; i++ {
		writeFile(t, filepath.Join(root, "d", "f"+string(rune('a'+i%26))+string(rune('a'+i/26%26))+string(rune('a'+i/676))), 1)
	}
	o := DefaultWalkOptions()
	o.MaxTime = time.Nanosecond
	got, err := Walk(root, o)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Truncated || got.TruncatedBy != "time" {
		t.Errorf("truncated=%v by %q, want true by time", got.Truncated, got.TruncatedBy)
	}
	if got.Entries >= 502 {
		t.Errorf("entries = %d: the walk did not stop", got.Entries)
	}
}

func TestWalkRejectsMissingRootAndFile(t *testing.T) {
	root := t.TempDir()
	if _, err := Walk(filepath.Join(root, "nope"), DefaultWalkOptions()); err == nil {
		t.Error("a missing root must be an error")
	}
	writeFile(t, filepath.Join(root, "f"), 1)
	if _, err := Walk(filepath.Join(root, "f"), DefaultWalkOptions()); err == nil {
		t.Error("a file root must be an error")
	}
}
