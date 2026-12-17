// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package tartvm

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"allmyram.org/internal/warden"
)

func TestDisabledAndMissingBase(t *testing.T) {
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
