// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"allmyram.org/internal/egress"
	"allmyram.org/internal/limavm"
)

// waitUntil polls cond every few milliseconds for up to 5 seconds.
func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting until %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// networksSource hands out a list the test can change, or an error.
type networksSource struct {
	mu   sync.Mutex
	nets []netip.Prefix
	err  error
}

func (s *networksSource) set(nets []netip.Prefix, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.nets, s.err = nets, err
}

func (s *networksSource) read() ([]netip.Prefix, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.nets), s.err
}

func fileHolds(path string, want []netip.Prefix) bool {
	got, err := egress.ReadNetworksFile(path)
	return err == nil && slices.Equal(got, want)
}

// The runner lists the Mac's networks in the share before the VM can start,
// keeps the list current as they change, and removes it when it can't read
// them, so that the VM's proxy refuses every request rather than miss a new
// neighbour.
func TestKeepHostNetworks(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), limavm.HostNetworksFile)
	home := []netip.Prefix{netip.MustParsePrefix("192.168.1.0/24"), netip.MustParsePrefix("2601:645:500:a660::/64")}
	src := &networksSource{nets: home}
	var logBuf bytes.Buffer
	var logMu sync.Mutex
	log := slog.New(slog.NewTextHandler(&lockedWriter{w: &logBuf, mu: &logMu}, nil))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stopped, err := keepHostNetworks(ctx, path, time.Millisecond, src.read, log)
	if err != nil {
		t.Fatal(err)
	}
	// Written before it returns: the VM may start straight after.
	if !fileHolds(path, home) {
		t.Fatal("the file does not list the networks when keepHostNetworks returns")
	}

	cafe := []netip.Prefix{netip.MustParsePrefix("203.0.113.0/24")}
	src.set(cafe, nil)
	waitUntil(t, "the file lists the new networks", func() bool { return fileHolds(path, cafe) })

	os.Remove(path)
	waitUntil(t, "a removed file is put back", func() bool { return fileHolds(path, cafe) })

	src.set(nil, errors.New("getifaddrs: no buffer space"))
	waitUntil(t, "the file is removed", func() bool {
		_, err := os.Stat(path)
		return errors.Is(err, fs.ErrNotExist)
	})

	src.set(home, nil)
	waitUntil(t, "the file is back once the networks can be read", func() bool { return fileHolds(path, home) })

	cancel()
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("keepHostNetworks did not stop with its context")
	}
	logMu.Lock()
	defer logMu.Unlock()
	for _, want := range []string{"level=ERROR msg=\"list the Mac's networks for the VM's proxy", "no buffer space"} {
		if !strings.Contains(logBuf.String(), want) {
			t.Errorf("log lacks %q:\n%s", want, logBuf.String())
		}
	}
}

// A runner that can't list the Mac's networks at start-up doesn't start the
// VM: the proxy in it would refuse every request.
func TestKeepHostNetworksFailsWhenFirstReadFails(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), limavm.HostNetworksFile)
	read := func() ([]netip.Prefix, error) { return nil, errors.New("getifaddrs failed") }
	if _, err := keepHostNetworks(context.Background(), path, time.Hour, read, slog.New(slog.DiscardHandler)); err == nil || !strings.Contains(err.Error(), "getifaddrs failed") {
		t.Errorf("err %v, want the read's", err)
	}
}

type lockedWriter struct {
	w  *bytes.Buffer
	mu *sync.Mutex
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

// When the old list can be neither replaced nor removed, the runner says the
// proxy may still use it, once, not at every interval, and says so again
// when it lists the networks once more.
func TestKeepHostNetworksLogsAStaleListOnce(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), limavm.HostNetworksFile)
	src := &networksSource{nets: []netip.Prefix{netip.MustParsePrefix("192.168.1.0/24")}}
	var logBuf bytes.Buffer
	var logMu sync.Mutex
	log := slog.New(slog.NewTextHandler(&lockedWriter{w: &logBuf, mu: &logMu}, nil))
	logged := func(s string) int {
		logMu.Lock()
		defer logMu.Unlock()
		return strings.Count(logBuf.String(), s)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// The first read lists the networks; the rest wait until the file's
	// path is blocked, so no refresh can write it back first.
	release := make(chan struct{})
	var reads atomic.Int32
	read := func() ([]netip.Prefix, error) {
		if reads.Add(1) > 1 {
			<-release
		}
		return src.read()
	}
	stopped, err := keepHostNetworks(ctx, path, time.Millisecond, read, log)
	if err != nil {
		t.Fatal(err)
	}
	// A directory that is not empty can't be renamed over or removed.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(path, "in-the-way"), 0o700); err != nil {
		t.Fatal(err)
	}
	close(release)
	const staleMsg = "the proxy may still use it"
	waitUntil(t, "the stale list is logged", func() bool { return logged(staleMsg) > 0 })
	time.Sleep(50 * time.Millisecond) // dozens of intervals
	if n := logged(staleMsg); n != 1 {
		t.Errorf("stale list logged %d times, want once", n)
	}
	// Only what is in the way goes. The refresh then removes the empty
	// directory itself and writes the list, so removing the directory here
	// too would race it.
	if err := os.Remove(filepath.Join(path, "in-the-way")); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the list is written again", func() bool { return logged("listed the Mac's networks for the VM's proxy again") == 1 })
	cancel()
	<-stopped
}
