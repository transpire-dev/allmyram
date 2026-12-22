// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package tartvm

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"allmyram.org/internal/runner"
	"allmyram.org/internal/warden"
)

var _ runner.LogRemover = (*Backend)(nil)

func TestDisabledAndMissingBase(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	ctx := t.Context()
	if b, err := New(ctx, "", root); err != nil || b != nil {
		t.Fatalf("disabled: %v %v", b, err)
	}
	if _, err := New(ctx, "tart", root); err == nil {
		t.Fatal("relative tool path accepted")
	}
	dir := filepath.Join(root, "tart", "vms", "r-0123456789abcdef")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := New(ctx, "", root); err == nil {
		t.Fatal("ignored orphan")
	}
	if _, err := New(ctx, "/missing/tart", root); err == nil {
		t.Fatal("missing executable")
	}
}

func TestRejectUnsafeVMOperations(t *testing.T) {
	t.Parallel()
	b := &Backend{}
	ctx := context.Background()
	for _, id := range []string{"", "base", "../r-0123456789abcdef", "-h"} {
		if _, err := b.Stop(ctx, id); err == nil {
			t.Fatalf("stop %q", id)
		}
	}
	id := "r-0123456789abcdef"
	if _, err := b.Create(ctx, warden.CreateRequest{RunID: id}); err == nil {
		t.Fatal("accepted non-native job")
	}
	st, err := b.Status(ctx, id)
	if err != nil || st.State != warden.StateUnknown {
		t.Fatalf("status %+v %v", st, err)
	}
	if _, err := b.Stop(ctx, id); err != nil {
		t.Fatal(err)
	}
}

func TestGuestState(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		exit  int
		err   error
		state string
	}{{0, nil, warden.StateExited}, {1, nil, warden.StateExited}, {-1, context.Canceled, warden.StateUnknown}} {
		st := guestState(tt.exit, tt.err, "run.log")
		if st.State != tt.state || st.ExitCode != tt.exit || st.LogPath != "run.log" {
			t.Fatal(st)
		}
	}
}

func TestRejectHostShare(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"AppleVirtIOFS", "virtiofs", "apfs"} {
		t.Run(kind, func(t *testing.T) {
			cmd := exec.Command("/bin/bash", "-ec", "mounts=$1; "+checkGuestMounts, "mount-check", "/dev/disk0 on /Volumes/My Shared Files ("+kind+", local, nodev)")
			output, err := cmd.CombinedOutput()
			if kind == "apfs" {
				if err != nil || len(output) != 0 {
					t.Fatalf("%v: %s", err, output)
				}
			} else if err == nil || string(output) != "unexpected guest share\n" {
				t.Fatalf("wanted share refusal, got %v: %q", err, output)
			}
		})
	}
}

// RemoveLogs deletes a finished native run's log and no other file, and
// refuses the run whose guest is current and a run ID that is not one.
func TestRemoveLogs(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	b := &Backend{root: root}
	ctx := context.Background()
	dir := filepath.Join(root, "macos-logs")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	done, live, other := "r-0000000000000001", "r-0000000000000002", "r-0000000000000003"
	for _, id := range []string{done, live, other} {
		if err := os.WriteFile(filepath.Join(dir, id+".log"), []byte("x\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	b.setCurrent(&run{id: live})
	// Create holds mu while a guest boots, for minutes; RemoveLogs of
	// another run must not wait for it.
	b.mu.Lock()
	removed := make(chan error, 1)
	go func() { removed <- b.RemoveLogs(ctx, done) }()
	select {
	case err := <-removed:
		b.mu.Unlock()
		if err != nil {
			t.Fatalf("RemoveLogs: %v", err)
		}
	case <-time.After(5 * time.Second):
		b.mu.Unlock()
		t.Fatal("RemoveLogs waited for the lock a booting guest's Create holds")
	}
	if _, err := os.Lstat(filepath.Join(dir, done+".log")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the finished run's log is still there (lstat err %v)", err)
	}
	if err := b.RemoveLogs(ctx, done); err != nil {
		t.Errorf("RemoveLogs of a log already gone: %v", err)
	}
	if err := b.RemoveLogs(ctx, live); err == nil {
		t.Error("RemoveLogs of the current guest's run succeeded")
	}
	for _, id := range []string{live, other} {
		if _, err := os.Stat(filepath.Join(dir, id+".log")); err != nil {
			t.Errorf("run %s's log went: %v", id, err)
		}
	}
	for _, id := range []string{"", "../x", "base"} {
		if err := b.RemoveLogs(ctx, id); err == nil {
			t.Errorf("RemoveLogs(%q) succeeded", id)
		}
	}
}
