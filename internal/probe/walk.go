// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

//go:build linux || darwin

// Package probe measures a filesystem from inside a job's container: what
// is on it, and where. It is the code behind allmyram-probe, a static
// program the warden runs in the sandbox because gVisor reports only totals
// from outside.
package probe

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"syscall"
	"time"
)

// WalkOptions bound what a walk may spend.
type WalkOptions struct {
	// MaxHardLinks is how many multiply-linked inodes the walk remembers
	// to count each once. Past it, further links are counted again.
	MaxHardLinks int
	// MaxEntries stops the walk after this many entries; 0 means no cap.
	MaxEntries uint64
	// MaxTime stops the walk after this long; 0 means no cap. The clock is
	// read every few entries, so the walk can run a little over.
	MaxTime time.Duration
	// Since, when set, leaves out of the byte counts every entry whose inode
	// last changed before it. Under gVisor a root filesystem's image files
	// have the ctime of their unpacking, so with Since at the container's
	// start the walk counts what the job wrote and not what the image
	// holds. ctime, because mtime is whatever tar or touch set. Entries
	// are still walked and counted against MaxEntries.
	Since time.Time
	// MaxSkippedPaths is how many skipped mount points the result names.
	MaxSkippedPaths int
	// Depth cuts the tree into pieces for Largest. Each directory up to
	// Depth levels below the root is a piece: with 1, the root's immediate
	// subdirectories, each holding everything below it. With a larger
	// Depth, a directory above the cut holds only the files directly in it,
	// and the pieces below hold the rest, so they never overlap. Must be at
	// least 1 to name any.
	Depth int
	// Top is how many directories Largest holds.
	Top int
	// MaxGroups bounds the directories up to Depth the walk keeps totals for,
	// and so its memory. Directories past it count in the walk's totals
	// but cannot be named.
	MaxGroups int

	clock func() time.Time // for tests; nil means time.Now
}

// DefaultWalkOptions returns the options allmyram-probe uses without flags.
func DefaultWalkOptions() WalkOptions {
	return WalkOptions{MaxTime: 5 * time.Second, MaxEntries: 2_000_000, MaxHardLinks: 1 << 20, MaxSkippedPaths: 32, Depth: 1, Top: 10, MaxGroups: 50_000}
}

// WalkResult is what one walk found. When Truncated is set the figures are
// lower bounds, except that AllocatedBytes may count hard-linked data twice
// if HardLinksIncomplete is also set.
//
// A file hard-linked into two directories named in Largest counts toward
// the first the walk reached, as du does; AllocatedBytes counts it once.
type WalkResult struct {
	// AllocatedBytes is the sum of st_blocks*512: what the files occupy,
	// not their apparent size.
	AllocatedBytes uint64 `json:"allocated_bytes"`
	// Entries counts every file, directory and link seen, the root included,
	// and the names it could not stat.
	Entries uint64 `json:"entries"`
	// Errors counts entries and directories the walk could not read.
	Errors uint64 `json:"errors"`
	// Truncated is true when a cap stopped the walk before it finished.
	Truncated bool `json:"truncated"`
	// TruncatedBy names the cap that stopped it: "time" or "entries".
	TruncatedBy string `json:"truncated_by,omitempty"`
	// MountsSkipped counts directories on another filesystem than the
	// root's, which the walk leaves out; SkippedPaths names the first few.
	MountsSkipped uint64   `json:"mounts_skipped"`
	SkippedPaths  []string `json:"mounts_skipped_paths,omitempty"`
	// Largest holds the Top biggest pieces, biggest first.
	Largest []Dir `json:"largest"`
	// LargestIncomplete is true when more directories sat within Depth than
	// MaxGroups, so a large one may be missing from Largest.
	LargestIncomplete bool `json:"largest_incomplete,omitempty"`
	// ElapsedMS is how long the walk took, in milliseconds.
	ElapsedMS float64 `json:"elapsed_ms"`
	// HardLinksIncomplete is true when the walk ran out of room to track
	// links, so some hard-linked data is counted more than once.
	HardLinksIncomplete bool `json:"hard_links_incomplete,omitempty"`
}

// Dir is one piece of the tree: a directory and what WalkOptions.Depth
// assigns to it. A directory at the cut holds everything below it; one above
// the cut holds only what is directly in it, the directories below having
// pieces of their own.
type Dir struct {
	Path           string `json:"path"`
	AllocatedBytes uint64 `json:"allocated_bytes"`
	// Entries counts the directory itself and the entries in its piece.
	Entries uint64 `json:"entries"`
}

type inodeKey struct{ dev, ino uint64 }

// Walk adds up the allocated bytes under root.
func Walk(root string, o WalkOptions) (*WalkResult, error) {
	var st syscall.Stat_t
	if err := syscall.Stat(root, &st); err != nil {
		return nil, fmt.Errorf("walk %s: %w", root, err)
	}
	if st.Mode&syscall.S_IFMT != syscall.S_IFDIR {
		return nil, fmt.Errorf("walk %s: not a directory", root)
	}
	res := &WalkResult{}
	links := map[inodeKey]struct{}{}
	var groups []*Dir
	// count adds one entry to the totals and to g, the named directory it
	// lies under (nil when it lies under none).
	count := func(st *syscall.Stat_t, g *Dir) {
		res.Entries++
		if g != nil {
			g.Entries++
		}
		if !o.Since.IsZero() && changeTime(st).Before(o.Since) {
			return
		}
		if st.Mode&syscall.S_IFMT != syscall.S_IFDIR && uint64(st.Nlink) > 1 {
			key := inodeKey{uint64(st.Dev), uint64(st.Ino)}
			if _, dup := links[key]; dup {
				return
			}
			if len(links) < o.MaxHardLinks {
				links[key] = struct{}{}
			} else {
				res.HardLinksIncomplete = true
			}
		}
		res.AllocatedBytes += uint64(st.Blocks) * 512
		if g != nil {
			g.AllocatedBytes += uint64(st.Blocks) * 512
		}
	}
	rootDev := uint64(st.Dev)
	count(&st, nil)
	now := o.clock
	if now == nil {
		now = time.Now
	}
	start := now()
	timeUp := func() bool {
		if res.Truncated {
			return true // keep the cap that stopped the walk first
		}
		if o.MaxTime > 0 && now().Sub(start) > o.MaxTime {
			res.Truncated, res.TruncatedBy = true, "time"
		}
		return res.Truncated
	}
	// stop is asked before each entry is looked at: has a cap been reached
	// with more to see? It records which cap.
	stop := func() bool {
		if o.MaxEntries > 0 && res.Entries >= o.MaxEntries {
			res.Truncated, res.TruncatedBy = true, "entries"
			return true
		}
		return timeUp()
	}
	type pending struct {
		path  string
		depth int // below the root
		group *Dir
	}
	stack := []pending{{path: root}}
	for len(stack) > 0 && !timeUp() {
		dir := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		f, err := os.Open(dir.path)
		if err != nil {
			res.Errors++
			continue
		}
		for {
			names, err := f.Readdirnames(1024)
			for _, name := range names {
				if stop() {
					break
				}
				path := filepath.Join(dir.path, name)
				var cst syscall.Stat_t
				if err := syscall.Lstat(path, &cst); err != nil {
					// Seen but unreadable: it still counts toward the cap.
					res.Entries++
					res.Errors++
					if dir.group != nil {
						dir.group.Entries++
					}
					continue
				}
				// A directory on another device is a mount point: what is
				// under it belongs to that filesystem, not the root's. Only
				// directories are compared: under gVisor a file from the
				// image's read-only layer reports another device than the
				// directories of the same overlay.
				if cst.Mode&syscall.S_IFMT == syscall.S_IFDIR && uint64(cst.Dev) != rootDev {
					res.MountsSkipped++
					if len(res.SkippedPaths) < o.MaxSkippedPaths {
						res.SkippedPaths = append(res.SkippedPaths, path)
					}
					continue
				}
				g := dir.group
				isDir := cst.Mode&syscall.S_IFMT == syscall.S_IFDIR
				if isDir && dir.depth+1 <= o.Depth {
					if len(groups) < o.MaxGroups {
						g = &Dir{Path: path}
						groups = append(groups, g)
					} else {
						g = nil // not the parent's piece: that must not swallow this subtree
						res.LargestIncomplete = true
					}
				}
				count(&cst, g)
				if isDir {
					stack = append(stack, pending{path, dir.depth + 1, g})
				}
			}
			if res.Truncated {
				break
			}
			if err != nil {
				if !errors.Is(err, io.EOF) {
					res.Errors++
				}
				break
			}
		}
		f.Close()
	}
	sort.Slice(groups, func(i, j int) bool {
		if groups[i].AllocatedBytes != groups[j].AllocatedBytes {
			return groups[i].AllocatedBytes > groups[j].AllocatedBytes
		}
		return groups[i].Path < groups[j].Path
	})
	for _, g := range groups {
		if len(res.Largest) == max(o.Top, 0) {
			break
		}
		// With Since, a piece with no bytes holds nothing the job wrote
		// (its bytes are all older), so it is not worth naming.
		if g.AllocatedBytes == 0 && !o.Since.IsZero() {
			continue
		}
		res.Largest = append(res.Largest, *g)
	}
	return res, nil
}
