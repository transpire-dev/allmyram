// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

// Command padclone clones a directory tree the way a runner would clone a
// scratch pad, with a pool of workers, and reports how long it took. Spike
// code for experiment 26: it measures whether a parallel clone beats
// `cp -a --reflink=always`, which clones one file at a time.
//
//	padclone [-workers N] SRC DST
//
// It uses github.com/otiai10/copy with NumOfWorkers and PreserveTimes. Its
// file copy goes through Go's io.Copy into an *os.File, which on Linux uses
// copy_file_range, which XFS, btrfs and ZFS (2.2+ with block cloning) turn
// into a clone. Modes and modification times are kept (cargo decides what
// to rebuild by mtimes); symlinks are copied as links; hard links become
// separate files that share blocks. DST must not exist. Prints one JSON
// line.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/otiai10/copy"
)

func main() {
	workers := flag.Int("workers", 16, "files cloned at once")
	flag.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: padclone [-workers N] SRC DST")
		flag.PrintDefaults()
	}
	flag.Parse()
	if flag.NArg() != 2 || *workers < 1 {
		flag.Usage()
		os.Exit(2)
	}
	src, dst := flag.Arg(0), flag.Arg(1)
	start := time.Now()
	err := copy.Copy(src, dst, copy.Options{NumOfWorkers: int64(*workers), PreserveTimes: true})
	if err != nil {
		fmt.Fprintf(os.Stderr, "padclone: %v\n", err)
		os.Exit(1)
	}
	json.NewEncoder(os.Stdout).Encode(map[string]any{
		"src": src, "workers": *workers,
		"seconds": time.Since(start).Seconds(),
	})
}
