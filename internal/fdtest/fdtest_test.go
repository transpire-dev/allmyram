// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package fdtest

import (
	"net"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/fsnotify/fsnotify"
)

func TestOpenCountsAFileWhileItIsOpen(t *testing.T) {
	base := Open(t)
	f, err := os.Create(filepath.Join(t.TempDir(), "f"))
	if err != nil {
		t.Fatal(err)
	}
	if got := Open(t); got != base+1 {
		t.Errorf("%d open with the file, want %d", got, base+1)
	}
	f.Close()
	if got := Open(t); got != base {
		t.Errorf("%d open after closing the file, want %d", got, base)
	}
}

// A watcher's reading goroutine is counted while it runs, and Baseline
// waits for it to be gone after Close, by which time all the watcher's
// descriptors are closed.
func TestBaselineWaitsForAClosedWatcher(t *testing.T) {
	before := Baseline(t, 0)
	w, err := fsnotify.NewWatcher()
	if err != nil {
		t.Fatal(err)
	}
	// Closed even if the test stops early, so no later test waits on it;
	// closing twice is harmless.
	t.Cleanup(func() { w.Close() })
	if n := FsnotifyReaders(); n != 1 {
		t.Fatalf("%d fsnotify readers with one watcher, want 1", n)
	}
	if err := w.Add(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if got := Baseline(t, 1); got <= before {
		t.Errorf("%d open with a watcher, want more than %d", got, before)
	}
	w.Close()
	if got := Baseline(t, 0); got != before {
		t.Errorf("%d open once the watcher has closed, want %d", got, before)
	}
}

// Only a listening socket counts: a connection accepted on the port keeps
// the port as its local one, but it is not listening.
func TestListeningFindsOnlyAListener(t *testing.T) {
	for _, ip := range []net.IP{net.IPv6unspecified, net.IPv4(127, 0, 0, 1)} {
		ln, err := net.ListenTCP("tcp", &net.TCPAddr{IP: ip})
		if err != nil {
			t.Fatal(err)
		}
		port := ln.Addr().(*net.TCPAddr).Port
		if !Listening(t, port) {
			t.Errorf("%v: no listener found on port %d while it listens", ip, port)
		}
		c, err := net.Dial("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
		if err != nil {
			t.Fatal(err)
		}
		accepted, err := ln.Accept()
		if err != nil {
			t.Fatal(err)
		}
		ln.Close()
		if Listening(t, port) {
			t.Errorf("%v: a listener found on port %d after Close, with only an accepted connection on it", ip, port)
		}
		accepted.Close()
		c.Close()
	}
}
