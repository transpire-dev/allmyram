// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

//go:build integration

package runner

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"allmyram.org/internal/devhost"
	"allmyram.org/job"
)

// The development host's data directory supports block cloning (a ZFS
// dataset), and a pad published there and cloned out through the store
// comes out whole. Whether the clone shares blocks is not checked.
func TestPadStoreRoundTripOnTheDevHost(t *testing.T) {
	if _, err := os.Stat(devhost.Root); err != nil {
		t.Fatalf("%v: run %s", err, devhost.Setup)
	}
	dir, err := os.MkdirTemp(devhost.Root, "pads-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := removeTree(dir); err != nil {
			t.Error(err)
		}
	})
	if !canReflink(dir) {
		t.Fatalf("%s (%s) does not clone files; pads there would be plain copies", dir, fsTypeName(dir))
	}

	var logs bytes.Buffer
	p, err := newPadStore(filepath.Join(dir, "pads"), slog.New(slog.NewTextHandler(&logs, nil)), 0)
	if err != nil {
		t.Fatal(err)
	}
	clone := filepath.Join(dir, "clone")
	big := bytes.Repeat([]byte{0x5a}, 1<<20)
	for name, body := range map[string][]byte{"a": []byte("hello"), "sub/big": big} {
		path := filepath.Join(clone, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, body, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	ref := padRef{Scope: job.PadRepo, Repo: "r", Name: "target", Branch: "main"}
	if _, _, err := p.publish(ref, clone, 0); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "out")
	if err := p.cloneOut(context.Background(), ref, false, out); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(out, "a")); err != nil || string(b) != "hello" {
		t.Errorf("a = %q, %v", b, err)
	}
	if b, err := os.ReadFile(filepath.Join(out, "sub", "big")); err != nil || !bytes.Equal(b, big) {
		t.Errorf("sub/big: %d bytes, %v; want the 1 MiB published", len(b), err)
	}
	if logs.Len() != 0 {
		t.Errorf("store logged:\n%s", logs.String())
	}
}
