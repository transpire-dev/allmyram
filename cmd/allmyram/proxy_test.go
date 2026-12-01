// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPodRunID(t *testing.T) {
	dir := t.TempDir()
	outside := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(outside, []byte("r-ffffffffffffffff\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "10.78.0.12"), []byte("r-0123456789abcdef\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "10.78.0.13")); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name, ip, want string
	}{
		{"file holding a run ID", "10.78.0.12", "r-0123456789abcdef"},
		{"no file", "10.78.0.14", ""},
		{"symlink out of the directory", "10.78.0.13", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := podRunID(dir, netip.MustParseAddr(tc.ip)); got != tc.want {
				t.Errorf("podRunID(%s) = %q, want %q", tc.ip, got, tc.want)
			}
		})
	}
	if got := podRunID(filepath.Join(dir, "missing-dir"), netip.MustParseAddr("10.78.0.12")); got != "" {
		t.Errorf("podRunID in a missing directory = %q, want empty", got)
	}
}

func TestProxyRefusesWildcard(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run([]string{"proxy", "--listen", "0.0.0.0:3128", "--pods", t.TempDir()}, strings.NewReader(""), &stdout, &stderr)
	if code != 2 {
		t.Fatalf("exit %d, want 2; stderr: %s", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "wildcard") {
		t.Errorf("stderr does not name the reason: %q", stderr.String())
	}
}

func TestProxyRequiresPodsDir(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := run([]string{"proxy", "--listen", "10.78.0.1:3128"}, strings.NewReader(""), &stdout, &stderr); code != 2 {
		t.Fatalf("exit %d, want 2; stderr: %s", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "--pods is required") {
		t.Errorf("stderr: %q", stderr.String())
	}
}
