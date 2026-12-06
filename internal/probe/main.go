// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

//go:build unix

package probe

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"syscall"
	"time"
)

const usage = `allmyram-probe measures what is on a job's discarded filesystem, from inside its container.

usage:
  allmyram-probe walk [flags] [ROOT...]   statfs and walk each ROOT (default: / and /tmp)
  allmyram-probe help                     print this text

Output is one JSON object on stdout. Errors and usage mistakes go to stderr.
Exit status: 0 when every root was measured, even if a walk was cut short by a
cap or skipped entries it could not read; 1 when a root could not be measured at
all (the JSON still reports the others); 2 for a usage mistake.
`

const walkUsage = `usage: allmyram-probe walk [flags] [ROOT...]

For each ROOT (default / and /tmp): the filesystem's totals from statfs, and a walk
of the directory tree that stays on the ROOT's own filesystem, so a workspace, pad or
/proc mounted below it is skipped and named under mounts_skipped_paths. Sizes are
allocated bytes (st_blocks), each hard-linked file counted once. Entries the job's
user cannot read are counted under errors, not fatal.

"largest" cuts the tree into pieces and lists the biggest. With -depth 1 (the
default) each piece is a directory directly under the ROOT with everything below it:
on /tmp, /tmp/.rustup. With -depth 2 a directory above the cut counts only the files
directly in it and the pieces below name the rest (/tmp/.rustup/toolchains), so the
pieces never overlap. Files directly in the ROOT belong to no piece.

When -max-time or -max-entries stops a walk early, "truncated" is true,
"truncated_by" says which cap, and every figure for that root is a lower bound.
Flags go before the ROOTs.

flags:
`

// Report is allmyram-probe's output.
type Report struct {
	Roots []RootReport `json:"roots"`
	// PeakRSSBytes is the probe's own resident memory at the end, its
	// high-water mark where /proc/self/status gives one; absent when
	// there is no /proc.
	PeakRSSBytes uint64 `json:"probe_peak_rss_bytes,omitempty"`
}

// RootReport is what was measured at one root.
type RootReport struct {
	Path       string      `json:"path"`
	Filesystem *FSInfo     `json:"filesystem,omitempty"`
	Walk       *WalkResult `json:"walk,omitempty"`
	// Error says why the root could not be measured; Filesystem or Walk may
	// still be set for the part that could.
	Error string `json:"error,omitempty"`
}

// FSInfo is statfs's view of the filesystem holding a root.
type FSInfo struct {
	TotalBytes uint64 `json:"total_bytes"`
	UsedBytes  uint64 `json:"used_bytes"`
	FreeBytes  uint64 `json:"free_bytes"`
	// AvailableBytes is what a non-root user may still write.
	AvailableBytes uint64 `json:"available_bytes"`
}

// Statfs reports the totals of the filesystem holding path.
func Statfs(path string) (*FSInfo, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return nil, fmt.Errorf("statfs %s: %w", path, err)
	}
	bs := uint64(st.Bsize)
	total, free := uint64(st.Blocks)*bs, uint64(st.Bfree)*bs
	return &FSInfo{TotalBytes: total, UsedBytes: total - free, FreeBytes: free, AvailableBytes: uint64(st.Bavail) * bs}, nil
}

// Main runs allmyram-probe with args (without the program name) and returns
// its exit status.
func Main(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, "allmyram-probe: no command\n\n", usage)
		return 2
	}
	switch args[0] {
	case "-h", "-help", "--help", "help":
		fmt.Fprint(stdout, usage)
		return 0
	case "walk":
		return walkCommand(args[1:], stdout, stderr)
	}
	fmt.Fprintf(stderr, "allmyram-probe: unknown command %q\n\n%s", args[0], usage)
	return 2
}

func walkCommand(args []string, stdout, stderr io.Writer) int {
	o := DefaultWalkOptions()
	fs := flag.NewFlagSet("allmyram-probe walk", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Usage = func() {}
	fs.DurationVar(&o.MaxTime, "max-time", o.MaxTime, "stop walking each root after this long (0 for no limit)")
	fs.Uint64Var(&o.MaxEntries, "max-entries", o.MaxEntries, "stop walking each root after this many entries (0 for no limit)")
	fs.IntVar(&o.Top, "top", o.Top, "how many of the largest directories to name for each root")
	fs.IntVar(&o.Depth, "depth", o.Depth, "cut the tree into pieces down to this many levels below each root (at least 1); see \"largest\" above")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(stdout, walkUsage)
			fs.SetOutput(stdout)
			fs.PrintDefaults()
			return 0
		}
		fmt.Fprintf(stderr, "allmyram-probe walk: %v (allmyram-probe walk -h lists the flags)\n", err)
		return 2
	}
	switch {
	case o.Depth < 1:
		fmt.Fprintln(stderr, "allmyram-probe walk: -depth must be at least 1")
		return 2
	case o.Top < 0:
		fmt.Fprintln(stderr, "allmyram-probe walk: -top must not be negative")
		return 2
	case o.MaxTime < 0:
		fmt.Fprintln(stderr, "allmyram-probe walk: -max-time must not be negative")
		return 2
	}
	roots := fs.Args()
	if len(roots) == 0 {
		roots = []string{"/", "/tmp"}
	}

	var report Report
	failed := false
	for _, root := range roots {
		rr := RootReport{Path: root}
		var errs []string
		if info, err := Statfs(root); err != nil {
			errs = append(errs, err.Error())
		} else {
			rr.Filesystem = info
		}
		start := time.Now()
		if w, err := Walk(root, o); err != nil {
			errs = append(errs, err.Error())
		} else {
			w.ElapsedMS = float64(time.Since(start).Microseconds()) / 1000
			rr.Walk = w
		}
		if len(errs) > 0 {
			rr.Error = strings.Join(errs, "; ")
			fmt.Fprintf(stderr, "allmyram-probe: %s\n", rr.Error)
			failed = true
		}
		report.Roots = append(report.Roots, rr)
	}
	report.PeakRSSBytes = peakRSSBytes()
	if err := json.NewEncoder(stdout).Encode(report); err != nil {
		fmt.Fprintf(stderr, "allmyram-probe: write report: %v\n", err)
		return 1
	}
	if failed {
		return 1
	}
	return 0
}

// peakRSSBytes is the process's resident memory, or 0 where /proc/self/status
// has none.
func peakRSSBytes() uint64 {
	b, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return 0
	}
	return rssFromStatus(string(b))
}

// rssFromStatus reads the high-water mark (VmHWM) from the text of
// /proc/self/status. gVisor's has none, so it falls back to VmRSS, the
// current size; a Go program keeps its heap, so that is close to its peak.
func rssFromStatus(status string) uint64 {
	var hwm, rss uint64
	for _, line := range strings.Split(status, "\n") {
		if rest, ok := strings.CutPrefix(line, "VmHWM:"); ok {
			fmt.Sscanf(strings.TrimSpace(rest), "%d kB", &hwm)
		} else if rest, ok := strings.CutPrefix(line, "VmRSS:"); ok {
			fmt.Sscanf(strings.TrimSpace(rest), "%d kB", &rss)
		}
	}
	if hwm > 0 {
		return hwm * 1024
	}
	return rss * 1024
}
