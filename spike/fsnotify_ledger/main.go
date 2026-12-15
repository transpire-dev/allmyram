// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

// Command fsnotify_ledger is a throwaway spike for experiment 40 (see
// docs/experiments/40-ledger-watch-and-quiet-stream.md). It adds one fsnotify
// watch on DIR and logs every event while it writes to week files there the
// way the ledger does: appends, a new week, a compression, a chmod, and ten
// idle seconds. Before and after each case it prints len(WatchList()) and the
// process's open descriptors, to see what a single directory watch costs.
//
//	go run ./spike/fsnotify_ledger DIR
//
// On Linux it runs as a test (main_test.go) through `just test-linux-unit`,
// so no file is copied to the host by hand.
package main

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"allmyram.org/internal/filelock"
	"github.com/fsnotify/fsnotify"
	"github.com/google/renameio/v2"
	"github.com/klauspost/compress/zstd"
	"golang.org/x/sys/unix"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: fsnotify_ledger DIR (an empty directory)")
		os.Exit(2)
	}
	if err := run(os.Args[1], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "fsnotify_ledger:", err)
		os.Exit(1)
	}
}

// settle is how long a case waits after its last write for events to arrive.
const settle = time.Second

// line is one 200-byte ledger line, newline included.
var line = []byte(strings.Repeat("x", 199) + "\n")

// openFDs counts the process's open descriptors.
func openFDs() int { return len(fdSet()) }

// fdSet is the process's open descriptor numbers. Reading /dev/fd takes a
// descriptor of its own, and on macOS a second one, so the listing is checked
// again after the directory is closed and only those still open are kept;
// otherwise a number the reading happens to take would show as opened.
func fdSet() map[string]bool {
	d, err := os.Open("/dev/fd")
	if err != nil {
		return nil
	}
	names, _ := d.Readdirnames(-1)
	d.Close()
	set := map[string]bool{}
	for _, n := range names {
		fd, err := strconv.Atoi(n)
		if err != nil {
			continue
		}
		if _, err := unix.FcntlInt(uintptr(fd), unix.F_GETFD, 0); err == nil {
			set[n] = true
		}
	}
	return set
}

// fdChange lists the descriptors opened and closed between two sets.
func fdChange(before, after map[string]bool) (opened, closed []string) {
	for fd := range after {
		if !before[fd] {
			opened = append(opened, fd)
		}
	}
	for fd := range before {
		if !after[fd] {
			closed = append(closed, fd)
		}
	}
	sort.Strings(opened)
	sort.Strings(closed)
	return opened, closed
}

// describeFDs prints what the descriptors fds are, or all of them when fds is
// nil: the /dev/fd link on Linux, lsof's lines on macOS, where /dev/fd entries
// are not links. A descriptor ReadDir used and closed shows as missing.
func describeFDs(out io.Writer, fds []string) {
	if fds == nil {
		for fd := range fdSet() {
			fds = append(fds, fd)
		}
		sort.Strings(fds)
	}
	if _, err := os.Readlink("/dev/fd/0"); err == nil {
		for _, fd := range fds {
			target, err := os.Readlink("/dev/fd/" + fd)
			if err != nil {
				target = "(closed)"
			}
			fmt.Fprintf(out, "    fd %s -> %s\n", fd, target)
		}
		return
	}
	b, err := exec.Command("lsof", "-n", "-P", "-a", "-p", strconv.Itoa(os.Getpid()), "-d", strings.Join(fds, ",")).Output()
	if err != nil && len(b) == 0 {
		fmt.Fprintln(out, "    lsof:", err)
		return
	}
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		fmt.Fprintln(out, "    "+l)
	}
}

// appendLine opens path for append, writes one line and closes it, as
// ledger.Append does for a week file that exists. With create it makes the
// file the way Append starts a new week.
func appendLine(path string, create bool) error {
	flags := os.O_WRONLY | os.O_APPEND
	if create {
		flags |= os.O_CREATE | os.O_EXCL
	}
	f, err := os.OpenFile(path, flags, 0o600)
	if err != nil {
		return err
	}
	_, werr := f.Write(line)
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	return werr
}

// compress does what ledger.compressWeek does to week w, under the lock
// CompressFinished takes: a renameio pending file for the .zst, the plain
// lines as a zstd frame, CloseAtomicallyReplace, and the plain file removed.
func compress(dir, w string) error {
	unlock, err := filelock.Lock(filepath.Join(dir, "compress.lock"))
	if err != nil {
		return err
	}
	defer unlock()
	plain := filepath.Join(dir, w+".jsonl")
	src, err := os.Open(plain)
	if err != nil {
		return err
	}
	defer src.Close()
	out, err := renameio.NewPendingFile(filepath.Join(dir, w+".jsonl.zst"), renameio.WithPermissions(0o600))
	if err != nil {
		return err
	}
	defer out.Cleanup()
	zw, err := zstd.NewWriter(out)
	if err != nil {
		return err
	}
	if _, err := io.Copy(zw, src); err != nil {
		zw.Close()
		return err
	}
	if err := zw.Close(); err != nil {
		return err
	}
	if err := out.CloseAtomicallyReplace(); err != nil {
		return err
	}
	return os.Remove(plain)
}

type spikeCase struct {
	name string
	do   func() error
	wait time.Duration // after do, before the case's events are read
}

func run(dir string, out io.Writer) error {
	week := func(n int) string { return filepath.Join(dir, fmt.Sprintf("2026-W%02d.jsonl", n)) }
	// The appended-to files exist before the watch, as last week's and this
	// week's would when watch starts. Each case has its own.
	for _, n := range []int{1, 2, 4, 5} {
		if err := appendLine(week(n), true); err != nil {
			return err
		}
	}
	var u unix.Utsname
	unix.Uname(&u)
	fmt.Fprintf(out, "%s %s, kernel %s, %s\n", runtime.GOOS, runtime.GOARCH, unix.ByteSliceToString(u.Release[:]), runtime.Version())
	fmt.Fprintf(out, "dir %s, %d files in it, open descriptors before the watcher: %d\n", dir, 4, openFDs())

	w, err := fsnotify.NewWatcher()
	if err != nil {
		return err
	}
	defer w.Close() // for an error return; the end closes it to count what Close gives back
	fmt.Fprintf(out, "after NewWatcher: watches %d, descriptors %d\n", len(w.WatchList()), openFDs())
	if err := w.Add(dir); err != nil {
		return err
	}
	fmt.Fprintf(out, "after Add(dir): watches %d, descriptors %d\n", len(w.WatchList()), openFDs())

	type seen struct {
		at time.Time
		ev fsnotify.Event
	}
	events := make(chan seen, 4096)
	go func() {
		for {
			select {
			case ev, ok := <-w.Events:
				if !ok {
					return
				}
				events <- seen{time.Now(), ev}
			case err, ok := <-w.Errors:
				if !ok {
					return
				}
				fmt.Fprintln(out, "watcher error:", err)
			}
		}
	}()

	cases := []spikeCase{
		{"one 200-byte append to an existing file", func() error { return appendLine(week(1), false) }, settle},
		{"100 appends in a loop", func() error {
			for i := 0; i < 100; i++ {
				if err := appendLine(week(2), false); err != nil {
					return err
				}
			}
			return nil
		}, settle},
		{"new file, O_CREATE|O_EXCL, written", func() error { return appendLine(week(3), true) }, settle},
		{"compression as compressWeek does it", func() error { return compress(dir, "2026-W04") }, settle},
		{"chmod 0200, then 300 ms later an append", func() error {
			if err := os.Chmod(week(5), 0o200); err != nil {
				return err
			}
			time.Sleep(300 * time.Millisecond)
			return appendLine(week(5), false)
		}, settle},
		{"ten idle seconds", func() error { return nil }, 10 * time.Second},
	}
	for _, c := range cases {
		beforeSet, watchesBefore := fdSet(), len(w.WatchList())
		start := time.Now()
		if err := c.do(); err != nil {
			return fmt.Errorf("%s: %w", c.name, err)
		}
		time.Sleep(c.wait)
		var got []seen
		for drained := false; !drained; {
			select {
			case s := <-events:
				got = append(got, s)
			default:
				drained = true
			}
		}
		afterSet := fdSet()
		opened, closed := fdChange(beforeSet, afterSet)
		fmt.Fprintf(out, "\n== %s: %d events, descriptors %d -> %d (opened %v, closed %v), watches %d -> %d\n", c.name, len(got), len(beforeSet), len(afterSet), opened, closed, watchesBefore, len(w.WatchList()))
		if len(opened) > 0 {
			describeFDs(out, opened)
		}
		counts := map[string]int{}
		for _, s := range got {
			counts[s.ev.Op.String()]++
			fmt.Fprintf(out, "  +%-12v %-14s %s\n", s.at.Sub(start).Round(time.Microsecond), s.ev.Op, filepath.Base(s.ev.Name))
		}
		ops := make([]string, 0, len(counts))
		for op, n := range counts {
			ops = append(ops, fmt.Sprintf("%s x%d", op, n))
		}
		sort.Strings(ops)
		fmt.Fprintf(out, "  ops: %s\n", strings.Join(ops, ", "))
	}

	names, _ := os.ReadDir(dir)
	var files []string
	for _, e := range names {
		files = append(files, e.Name())
	}
	fmt.Fprintf(out, "\nat the end: files %v, watches %d, descriptors %d\n", files, len(w.WatchList()), openFDs())
	describeFDs(out, nil)
	if err := w.Close(); err != nil {
		return err
	}
	fmt.Fprintf(out, "after Close: descriptors %d\n", openFDs())
	return nil
}
