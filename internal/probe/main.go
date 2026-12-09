// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

//go:build linux || darwin

package probe

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"syscall"
	"time"
)

const usage = `allmyram-probe measures what is on a job's discarded filesystem, from inside its container.

usage:
  allmyram-probe statfs [ROOT...]         the filesystem totals of each ROOT (default: / and /tmp); cheap
  allmyram-probe walk [flags] [ROOT...]   the same, and a walk of each ROOT naming its largest directories
  allmyram-probe accounts                 the container's /etc/passwd and /etc/group, as JSON; the warden reads them to add the job's user
  allmyram-probe help                     print this text

Output is one JSON object on stdout. Errors and usage mistakes go to stderr, except
that accounts reports a file it cannot use as "passwd_error" or "group_error" in its
JSON and still exits 0.
Exit status: 0 when every root was measured, even if a walk was cut short by a
cap or skipped entries it could not read; 1 when a root could not be measured at
all (the JSON still reports the others); 2 for a usage mistake.
`

const walkUsage = `usage: allmyram-probe walk [flags] [ROOT...]

For each ROOT (default / and /tmp): the filesystem's totals from statfs, and a walk
of the directory tree that stays on the ROOT's own filesystem, so a workspace, pad or
/proc mounted below it is skipped and named under mounts_skipped_paths. Sizes are
allocated bytes (st_blocks), each hard-linked file counted once. Entries the job's
user cannot read are counted under errors, not fatal. With -since, an entry whose
inode last changed before that time is walked but its bytes are not counted: under
gVisor that leaves out the image's own files.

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
}

// RootReport is what was measured at one root.
type RootReport struct {
	Path string `json:"path"`
	// Device is the root's st_dev: two roots with one device are one
	// filesystem, and what is under the one is counted under the other.
	Device     uint64      `json:"device,omitempty"`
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
	// Type is statfs's f_type, the filesystem's magic number, such as
	// TMPFS_MAGIC on Linux.
	Type uint64 `json:"type"`
}

// Statfs reports the totals of the filesystem holding path.
func Statfs(path string) (*FSInfo, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return nil, fmt.Errorf("statfs %s: %w", path, err)
	}
	bs := uint64(st.Bsize)
	total, free := uint64(st.Blocks)*bs, uint64(st.Bfree)*bs
	return &FSInfo{TotalBytes: total, UsedBytes: total - free, FreeBytes: free, AvailableBytes: uint64(st.Bavail) * bs, Type: uint64(st.Type)}, nil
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
	case "statfs":
		if len(args) > 1 && strings.HasPrefix(args[1], "-") {
			if args[1] == "-h" || args[1] == "-help" || args[1] == "--help" {
				fmt.Fprint(stdout, usage)
				return 0
			}
			fmt.Fprintf(stderr, "allmyram-probe statfs: takes no flags, got %q\n", args[1])
			return 2
		}
		return measure(args[1:], nil, stdout, stderr)
	case "walk":
		return walkCommand(args[1:], stdout, stderr)
	case "accounts":
		if len(args) > 1 {
			fmt.Fprintf(stderr, "allmyram-probe accounts: takes no arguments, got %q\n", args[1])
			return 2
		}
		if err := json.NewEncoder(stdout).Encode(ReadAccounts()); err != nil {
			fmt.Fprintf(stderr, "allmyram-probe accounts: write: %v\n", err)
			return 1
		}
		return 0
	}
	fmt.Fprintf(stderr, "allmyram-probe: unknown command %q\n\n%s", args[0], usage)
	return 2
}

func walkCommand(args []string, stdout, stderr io.Writer) int {
	o := DefaultWalkOptions()
	var since string
	fs := flag.NewFlagSet("allmyram-probe walk", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Usage = func() {}
	fs.DurationVar(&o.MaxTime, "max-time", o.MaxTime, "stop walking each root after this long (0 for no limit)")
	fs.Uint64Var(&o.MaxEntries, "max-entries", o.MaxEntries, "stop walking each root after this many entries (0 for no limit)")
	fs.IntVar(&o.Top, "top", o.Top, "how many of the largest directories to name for each root")
	fs.IntVar(&o.Depth, "depth", o.Depth, "cut the tree into pieces down to this many levels below each root (at least 1); see \"largest\" above")
	fs.StringVar(&since, "since", "", "count only entries changed at or after this time (RFC 3339); see \"-since\" above")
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
	if since != "" {
		t, err := time.Parse(time.RFC3339Nano, since)
		if err != nil {
			fmt.Fprintf(stderr, "allmyram-probe walk: -since: %v\n", err)
			return 2
		}
		o.Since = t
	}
	return measure(fs.Args(), &o, stdout, stderr)
}

// measure reports each root's totals, and its walk when o is not nil. With no
// roots it measures / and /tmp.
func measure(roots []string, o *WalkOptions, stdout, stderr io.Writer) int {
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
		var st syscall.Stat_t
		if err := syscall.Stat(root, &st); err == nil {
			rr.Device = uint64(st.Dev)
		}
		if o != nil {
			start := time.Now()
			if w, err := Walk(root, *o); err != nil {
				errs = append(errs, err.Error())
			} else {
				w.ElapsedMS = float64(time.Since(start).Microseconds()) / 1000
				rr.Walk = w
			}
		}
		if len(errs) > 0 {
			rr.Error = strings.Join(errs, "; ")
			fmt.Fprintf(stderr, "allmyram-probe: %s\n", rr.Error)
			failed = true
		}
		report.Roots = append(report.Roots, rr)
	}
	if err := json.NewEncoder(stdout).Encode(report); err != nil {
		fmt.Fprintf(stderr, "allmyram-probe: write report: %v\n", err)
		return 1
	}
	if failed {
		return 1
	}
	return 0
}
