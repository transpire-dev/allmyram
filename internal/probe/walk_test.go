// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

//go:build linux || darwin

package probe

import (
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// randomBytes returns n bytes a compressing filesystem cannot shrink.
func randomBytes(n int) []byte {
	b := make([]byte, n)
	rand.NewChaCha8([32]byte{1}).Read(b)
	return b
}

// writeFile makes a file of size random bytes, creating parent directories.
func writeFile(t *testing.T, path string, size int) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, randomBytes(size), 0o644); err != nil {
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

func skipUnlessDevIsAMount(t *testing.T) {
	t.Helper()
	var rootSt, devSt syscall.Stat_t
	if err := syscall.Stat("/", &rootSt); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Stat("/dev", &devSt); err != nil {
		t.Fatal(err)
	}
	if rootSt.Dev == devSt.Dev {
		t.Skip("/dev is on the root filesystem here")
	}
}

// A directory on another filesystem is not part of the root's own: the
// workspace, pads, /proc, /sys and /dev must not be counted under "/". Every
// Linux and macOS root has /dev on a filesystem of its own, and the root's
// listing is read before the cap can cut in.
func TestWalkDoesNotCrossIntoAnotherFilesystem(t *testing.T) {
	skipUnlessDevIsAMount(t)
	o := DefaultWalkOptions()
	o.MaxEntries = 500
	got, err := Walk("/", o)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, m := range got.SkippedPaths {
		if m == "/dev" {
			found = true
		}
	}
	if !found {
		t.Errorf("skipped paths = %v, want /dev among them", got.SkippedPaths)
	}
	for _, m := range got.SkippedPaths {
		if strings.HasPrefix(m, "/dev/") {
			t.Errorf("walked into %s, below the skipped /dev", m)
		}
	}
}

func TestWalkMountListIsBounded(t *testing.T) {
	// There is no way to make mounts in a unit test, so the bound is
	// exercised through the option that sets it: 0 names, only the count.
	skipUnlessDevIsAMount(t)
	o := DefaultWalkOptions()
	o.MaxEntries = 500
	o.MaxSkippedPaths = 0
	got, err := Walk("/", o)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.SkippedPaths) != 0 {
		t.Errorf("named %v with MaxSkippedPaths 0", got.SkippedPaths)
	}
	if got.MountsSkipped == 0 {
		t.Error("mounts skipped is 0 though / has other filesystems under it")
	}
}

// The report must name /tmp/.rustup (a directory one level below the root)
// and not the root itself or the leaf directory deep inside it.
func TestLargestNamesDirectoriesOneLevelBelowTheRoot(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, ".rustup", "toolchains", "stable", "lib", "big"), 2<<20)
	writeFile(t, filepath.Join(root, ".rustup", "toolchains", "stable", "bin", "tool"), 1<<20)
	writeFile(t, filepath.Join(root, "build", "out"), 500_000)
	writeFile(t, filepath.Join(root, "tiny"), 10)
	o := DefaultWalkOptions()
	o.Depth = 1
	o.Top = 10

	got, err := Walk(root, o)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Largest) != 2 {
		t.Fatalf("largest = %+v, want .rustup and build (the loose file is no directory)", got.Largest)
	}
	if got.Largest[0].Path != filepath.Join(root, ".rustup") || got.Largest[1].Path != filepath.Join(root, "build") {
		t.Errorf("largest paths = %q, %q", got.Largest[0].Path, got.Largest[1].Path)
	}
	if got.Largest[0].AllocatedBytes < 3<<20 {
		t.Errorf(".rustup = %d, want its whole subtree, at least 3 MiB", got.Largest[0].AllocatedBytes)
	}
	// .rustup, toolchains, stable, lib, big, bin, tool.
	if got.Largest[0].Entries != 7 {
		t.Errorf(".rustup entries = %d, want 7 (itself and everything below)", got.Largest[0].Entries)
	}
}

func TestLargestDepthTwoSplitsTheSubtree(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "a", "x", "f"), 2<<20)
	writeFile(t, filepath.Join(root, "a", "y", "f"), 1<<20)
	writeFile(t, filepath.Join(root, "b", "z", "f"), 3<<20)
	o := DefaultWalkOptions()
	o.Depth = 2
	o.Top = 3

	got, err := Walk(root, o)
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, d := range got.Largest {
		paths = append(paths, d.Path)
	}
	want := []string{filepath.Join(root, "b", "z"), filepath.Join(root, "a", "x"), filepath.Join(root, "a", "y")}
	if strings.Join(paths, "\n") != strings.Join(want, "\n") {
		t.Errorf("largest = %q, want %q", paths, want)
	}
}

func TestLargestKeepsOnlyTop(t *testing.T) {
	root := t.TempDir()
	for _, n := range []string{"a", "b", "c", "d"} {
		writeFile(t, filepath.Join(root, n, "f"), 100_000)
	}
	o := DefaultWalkOptions()
	o.Top = 2
	got, err := Walk(root, o)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Largest) != 2 {
		t.Errorf("len(largest) = %d, want 2", len(got.Largest))
	}
	o.Top = 0
	got, err = Walk(root, o)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Largest) != 0 {
		t.Errorf("Top 0 still named %v", got.Largest)
	}
}

// Directories past the group limit still count toward the totals; the walk
// says its list of largest is incomplete instead of growing without bound.
func TestLargestGroupLimitKeepsTotalsAndSaysIncomplete(t *testing.T) {
	root := t.TempDir()
	for _, n := range []string{"a", "b", "c", "d", "e"} {
		writeFile(t, filepath.Join(root, n, "f"), 100_000)
	}
	o := DefaultWalkOptions()
	o.MaxGroups = 2
	got, err := Walk(root, o)
	if err != nil {
		t.Fatal(err)
	}
	want, _ := allocatedOracle(t, root)
	if got.AllocatedBytes != want {
		t.Errorf("allocated = %d, want %d: the group limit must not change totals", got.AllocatedBytes, want)
	}
	if !got.LargestIncomplete {
		t.Error("largest_incomplete not set")
	}
	if len(got.Largest) > 2 {
		t.Errorf("named %d directories with MaxGroups 2", len(got.Largest))
	}
}

// A directory the user may list but not search gives its names and refuses
// every stat. Those names still count against the entry cap, or the cap would
// not bound the walk's work.
func TestWalkCountsNamesItCannotStat(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root stats everything")
	}
	root := t.TempDir()
	for _, n := range []string{"a", "b", "c", "d"} {
		writeFile(t, filepath.Join(root, "listable", n), 10)
	}
	if err := os.Chmod(filepath.Join(root, "listable"), 0o444); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(filepath.Join(root, "listable"), 0o755) })

	got, err := Walk(root, DefaultWalkOptions())
	if err != nil {
		t.Fatal(err)
	}
	if got.Entries != 6 || got.Errors != 4 || got.Truncated {
		t.Errorf("entries=%d errors=%d truncated=%v, want 6, 4, false", got.Entries, got.Errors, got.Truncated)
	}
	if len(got.Largest) != 1 || got.Largest[0].Entries != 5 {
		t.Errorf("largest = %+v, want the directory with itself and its 4 unstattable names", got.Largest)
	}
	o := DefaultWalkOptions()
	o.MaxEntries = 4
	got, err = Walk(root, o)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Truncated || got.TruncatedBy != "entries" || got.Entries != 4 {
		t.Errorf("entries=%d truncated=%v by %q, want the cap to stop it at 4", got.Entries, got.Truncated, got.TruncatedBy)
	}
}

// The clock is read between directories as well as between names, or a long
// run of empty directories outlasts the time cap. The test clock moves 1 ms
// at each reading so the outcome does not depend on this machine's speed.
func TestWalkChecksTheTimeCapBeforeEachDirectory(t *testing.T) {
	root := t.TempDir()
	for i := 0; i < 100; i++ {
		if err := os.Mkdir(filepath.Join(root, "e"+string(rune('a'+i%26))+string(rune('a'+i/26))), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	var now time.Time
	o := DefaultWalkOptions()
	o.MaxTime = 150 * time.Millisecond
	o.clock = func() time.Time { now = now.Add(time.Millisecond); return now }

	got, err := Walk(root, o)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Truncated || got.TruncatedBy != "time" {
		t.Errorf("truncated=%v by %q, want true by time", got.Truncated, got.TruncatedBy)
	}
}

// Empty directories that make the entry count reach the cap are not
// unfinished work.
func TestWalkCapReachedByEmptyDirectoriesIsComplete(t *testing.T) {
	root := t.TempDir()
	for _, n := range []string{"a", "b"} {
		if err := os.Mkdir(filepath.Join(root, n), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	o := DefaultWalkOptions()
	o.MaxEntries = 3
	got, err := Walk(root, o)
	if err != nil {
		t.Fatal(err)
	}
	if got.Truncated {
		t.Errorf("truncated by %q though everything was seen", got.TruncatedBy)
	}
}

// Below -depth the tree is cut into pieces, each named by its directory. A
// directory shallower than the cut that holds files itself is a piece too, or
// a directory of 100,000 files with no subdirectories would go unnamed.
func TestLargestNamesShallowDirectoriesHoldingFilesDirectly(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "flat", "f1"), 2<<20)
	writeFile(t, filepath.Join(root, "flat", "f2"), 1<<20)
	writeFile(t, filepath.Join(root, "deep", "mid", "leaf", "f"), 500_000)
	o := DefaultWalkOptions()
	o.Depth = 3

	got, err := Walk(root, o)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Largest) == 0 || got.Largest[0].Path != filepath.Join(root, "flat") {
		t.Fatalf("largest = %+v, want %s first", got.Largest, filepath.Join(root, "flat"))
	}
	if got.Largest[0].AllocatedBytes < 3<<20 {
		t.Errorf("flat = %d, want its files, at least 3 MiB", got.Largest[0].AllocatedBytes)
	}
	// The pieces do not overlap, and with the root's own loose entries
	// (none here but the root directory itself) they cover the tree.
	var sum, entries uint64
	for _, d := range got.Largest {
		sum += d.AllocatedBytes
		entries += d.Entries
	}
	rootBytes, _ := allocatedOracle(t, root)
	rootDirBlocks := rootBytes - sum
	if sum > rootBytes || rootDirBlocks > 64<<10 {
		t.Errorf("pieces sum to %d of %d: they should cover everything but the root directory itself", sum, rootBytes)
	}
	if entries != got.Entries-1 {
		t.Errorf("pieces hold %d entries, the walk saw %d besides the root", entries, got.Entries-1)
	}
}

// The cap that stopped the walk is the one reported, even if the other has
// passed by the time the walk notices it has stopped. The test clock moves
// 1 ms at each reading: the 3 ms time cap expires only after the entry cap has bitten.
func TestWalkReportsTheCapThatStoppedItFirst(t *testing.T) {
	root := t.TempDir()
	for _, n := range []string{"a", "b", "c", "d", "e"} {
		if err := os.Mkdir(filepath.Join(root, n), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	var now time.Time
	o := DefaultWalkOptions()
	o.MaxEntries = 3
	o.MaxTime = 3 * time.Millisecond
	o.clock = func() time.Time { now = now.Add(time.Millisecond); return now }

	got, err := Walk(root, o)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Truncated || got.TruncatedBy != "entries" {
		t.Errorf("truncated=%v by %q, want true by entries", got.Truncated, got.TruncatedBy)
	}
}

// A directory within Depth that cannot get a piece of its own (the group
// limit) must not pass its parent's piece on to its children, or the parent's
// figures would swallow its subtree.
func TestLargestGroupLimitDoesNotFoldChildrenIntoTheParentPiece(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "a", "b", "big"), 2<<20)
	o := DefaultWalkOptions()
	o.Depth = 2
	o.MaxGroups = 1

	got, err := Walk(root, o)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Largest) != 1 || got.Largest[0].Path != filepath.Join(root, "a") {
		t.Fatalf("largest = %+v, want only %s", got.Largest, filepath.Join(root, "a"))
	}
	if got.Largest[0].AllocatedBytes >= 1<<20 || got.Largest[0].Entries != 1 {
		t.Errorf("a = %+v: it holds b's file though b has no piece", got.Largest[0])
	}
	if !got.LargestIncomplete {
		t.Error("largest_incomplete not set")
	}
}

// Files that were there before Since (an image's own files, under gVisor) are
// walked but not counted: they were not written by the job. ctime is the
// test because a file's own mtime can be set to anything, as tar does.
func TestWalkSinceCountsOnlyWhatChangedAfterIt(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "old", "big"), 1<<20)
	time.Sleep(20 * time.Millisecond)
	since := time.Now()
	time.Sleep(20 * time.Millisecond)
	writeFile(t, filepath.Join(root, "new", "big"), 300_000)

	o := DefaultWalkOptions()
	o.Since = since
	got, err := Walk(root, o)
	if err != nil {
		t.Fatal(err)
	}
	if got.AllocatedBytes < 300_000 || got.AllocatedBytes >= 1<<20 {
		t.Errorf("allocated = %d, want only the new 300 KB file's blocks (and its directories')", got.AllocatedBytes)
	}
	if len(got.Largest) == 0 || got.Largest[0].Path != filepath.Join(root, "new") {
		t.Errorf("largest = %+v, want %s first", got.Largest, filepath.Join(root, "new"))
	}
	// A directory the job never wrote to holds nothing of the job's to name.
	for _, d := range got.Largest {
		if d.Path == filepath.Join(root, "old") {
			t.Errorf("old, written before Since, is named: %+v", d)
		}
	}
	// Entries still count everything seen: the caps bound the work, not the bytes.
	if got.Entries != 5 {
		t.Errorf("entries = %d, want 5 (the root, old, old/big, new and new/big)", got.Entries)
	}
}

func TestWalkSinceAfterEverythingCountsNothing(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "a", "f"), 1<<20)
	o := DefaultWalkOptions()
	o.Since = time.Now().Add(time.Hour)
	got, err := Walk(root, o)
	if err != nil {
		t.Fatal(err)
	}
	if got.AllocatedBytes != 0 {
		t.Errorf("allocated = %d, want 0", got.AllocatedBytes)
	}
	if len(got.Largest) != 0 {
		t.Errorf("largest = %+v, want none", got.Largest)
	}
}
