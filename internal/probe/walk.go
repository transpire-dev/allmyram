// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

//go:build unix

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
}

// DefaultWalkOptions returns the options allmyram-probe uses without flags.
func DefaultWalkOptions() WalkOptions {
	return WalkOptions{MaxHardLinks: 1 << 20}
}

// WalkResult is what one walk found. When Truncated is set every figure is
// a lower bound.
type WalkResult struct {
	// AllocatedBytes is the sum of st_blocks*512: what the files occupy,
	// not their apparent size.
	AllocatedBytes uint64 `json:"allocated_bytes"`
	// Entries counts every file, directory and link seen, the root included.
	Entries uint64 `json:"entries"`
	// Errors counts entries and directories the walk could not read.
	Errors uint64 `json:"errors"`
	// Truncated is true when a cap stopped the walk before it finished.
	Truncated bool `json:"truncated"`
	// TruncatedBy names the cap that stopped it: "time" or "entries".
	TruncatedBy string `json:"truncated_by,omitempty"`
	// HardLinksIncomplete is true when the walk ran out of room to track
	// links, so some hard-linked data is counted more than once.
	HardLinksIncomplete bool `json:"hard_links_incomplete,omitempty"`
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
	count := func(st *syscall.Stat_t) {
		res.Entries++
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
	}
	count(&st)
	start := time.Now()
	// stop reports whether a cap says to end the walk, and records which.
	stop := func() bool {
		if o.MaxEntries > 0 && res.Entries >= o.MaxEntries {
			res.Truncated, res.TruncatedBy = true, "entries"
		} else if o.MaxTime > 0 && time.Since(start) > o.MaxTime {
			res.Truncated, res.TruncatedBy = true, "time"
		}
		return res.Truncated
	}
	stack := []string{root}
	for len(stack) > 0 && !res.Truncated {
		dir := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		f, err := os.Open(dir)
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
				path := filepath.Join(dir, name)
				var cst syscall.Stat_t
				if err := syscall.Lstat(path, &cst); err != nil {
					res.Errors++
					continue
				}
				count(&cst)
				if cst.Mode&syscall.S_IFMT == syscall.S_IFDIR {
					stack = append(stack, path)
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
	return res, nil
}
