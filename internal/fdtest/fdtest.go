// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

// Package fdtest looks at a test process's open file descriptors: it counts
// them, for tests that prove a watch leaves none behind, waits for fsnotify
// watchers closed earlier to finish closing theirs first, and says whether
// a TCP port has a listener of the process's own. Only tests import it.
package fdtest

import (
	"os"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// open lists the process's open descriptors. Reading /dev/fd takes a
// descriptor of its own (two on macOS), so only the numbers still open after
// the listing is closed are kept.
func open(t *testing.T) []int {
	t.Helper()
	d, err := os.Open("/dev/fd")
	if err != nil {
		t.Fatal(err)
	}
	names, err := d.Readdirnames(-1)
	d.Close()
	if err != nil {
		t.Fatal(err)
	}
	var fds []int
	for _, name := range names {
		fd, err := strconv.Atoi(name)
		if err != nil {
			continue
		}
		if _, err := unix.FcntlInt(uintptr(fd), unix.F_GETFD, 0); err == nil {
			fds = append(fds, fd)
		}
	}
	return fds
}

// Open counts the process's open descriptors.
func Open(t *testing.T) int {
	t.Helper()
	return len(open(t))
}

// Listening says whether the process has a TCP socket listening on port,
// on any address. It asks the process's own descriptors, so another
// process's listener on the port does not count, and neither does what
// the kernel does with a connection to the port.
func Listening(t *testing.T, port int) bool {
	t.Helper()
	for _, fd := range open(t) {
		var p int
		switch sa := sockname(fd).(type) {
		case *unix.SockaddrInet4:
			p = sa.Port
		case *unix.SockaddrInet6:
			p = sa.Port
		default:
			continue
		}
		if p != port {
			continue
		}
		if isListener(fd) {
			return true
		}
	}
	return false
}

// sockname is fd's local address, or nil if fd is not a socket.
func sockname(fd int) unix.Sockaddr {
	sa, err := unix.Getsockname(fd)
	if err != nil {
		return nil
	}
	return sa
}

// Reach waits up to two seconds for Open to give want, and returns the last
// count: fsnotify's own goroutine opens and closes descriptors after the
// event that causes it has been handed over, and after Close returns.
func Reach(t *testing.T, want int) int {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		got := Open(t)
		if got == want || time.Now().After(deadline) {
			return got
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// fsnotifyReader is the line of a goroutine dump that marks fsnotify's
// reading goroutine, one per watcher, on macOS (kqueue) and Linux
// (inotify): newBackend starts it and no other goroutine. The line is there
// whatever the goroutine is doing, before it has first run (when the dump
// shows only the go statement's wrapper) and while its deferred cleanup
// runs.
const fsnotifyReader = "created by github.com/fsnotify/fsnotify.newBackend in goroutine "

// FsnotifyReaders counts the fsnotify watchers whose reading goroutine is
// still alive.
func FsnotifyReaders() int {
	buf := make([]byte, 1<<20)
	for {
		n := runtime.Stack(buf, true)
		if n < len(buf) {
			buf = buf[:n]
			break
		}
		buf = make([]byte, 2*len(buf))
	}
	count := 0
	for _, g := range strings.Split(string(buf), "\n\n") {
		if strings.Contains(g, fsnotifyReader) {
			count++
		}
	}
	return count
}

// Baseline counts the open descriptors once exactly watchers fsnotify
// watchers are alive: those the test itself has running. On macOS a closed
// watcher's kqueue and the read end of its wake-up pipe are closed by its
// reading goroutine when it gets to run, after Close has returned, and
// fsnotify closes its Events channel before them, so there is nothing to
// wait on but the goroutine's end. An earlier test's watcher, or a test's
// probe, still closing those two would make a baseline taken at once two
// too high. Waits up to two seconds; a dump that never shows the test's own
// watchers means fsnotifyReader no longer marks fsnotify's goroutine.
func Baseline(t *testing.T, watchers int) int {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		n := FsnotifyReaders()
		if n == watchers {
			return Open(t)
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d fsnotify reading goroutines alive after 2s, want %d", n, watchers)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
