// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"io"
	"net/netip"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"allmyram.org/internal/egress"
	"allmyram.org/internal/hostrender"
	"allmyram.org/internal/limavm"
)

func TestPodRunID(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
	var stdout, stderr bytes.Buffer
	code := run([]string{"proxy", "--listen", "0.0.0.0:3128", "--pods", t.TempDir(), "--host-networks", filepath.Join(t.TempDir(), limavm.HostNetworksFile)}, strings.NewReader(""), &stdout, &stderr)
	if code != 2 {
		t.Fatalf("exit %d, want 2; stderr: %s", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "wildcard") {
		t.Errorf("stderr does not name the reason: %q", stderr.String())
	}
}

func TestProxyRequiresPodsDir(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	if code := run([]string{"proxy", "--listen", "10.78.0.1:3128"}, strings.NewReader(""), &stdout, &stderr); code != 2 {
		t.Fatalf("exit %d, want 2; stderr: %s", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "--pods is required") {
		t.Errorf("stderr: %q", stderr.String())
	}
}

func TestProxyRequiresHostNetworks(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	code := run([]string{"proxy", "--listen", "10.78.0.1:3128", "--pods", t.TempDir()}, strings.NewReader(""), &stdout, &stderr)
	if code != 2 {
		t.Fatalf("exit %d, want 2; stderr: %s", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "--host-networks is required") {
		t.Errorf("stderr: %q", stderr.String())
	}
}

// The VM's proxy refuses the networks the runner lists in the share as well
// as the VM's own, and refuses everything while that file can't be read.
func TestVMProxyRefusesHostNetworksFile(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), limavm.HostNetworksFile)
	p := newVMProxy(netip.MustParseAddrPort("10.78.0.1:3128"), t.TempDir(), file, io.Discard)
	if _, err := p.LocalNetworks(); err == nil {
		t.Error("no file: LocalNetworks gave no error")
	}
	neighbours := netip.MustParsePrefix("2601:645:500:a660::/64")
	if err := egress.WriteNetworksFile(file, []netip.Prefix{neighbours}); err != nil {
		t.Fatal(err)
	}
	nets, err := p.LocalNetworks()
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(nets, neighbours) {
		t.Errorf("LocalNetworks %v lacks the file's %v", nets, neighbours)
	}
	if !slices.ContainsFunc(nets, func(p netip.Prefix) bool { return p.Contains(netip.MustParseAddr("127.0.0.1")) }) {
		t.Errorf("LocalNetworks %v lacks this machine's own", nets)
	}
}

// The runner writes the file where the image's proxy unit reads it.
func TestHostNetworksFileIsWhereTheVMProxyReadsIt(t *testing.T) {
	t.Parallel()
	files, err := hostrender.MacImage(hostrender.Images["mac"])
	if err != nil {
		t.Fatal(err)
	}
	want := "--host-networks " + path.Join(limavm.GuestShare, limavm.HostNetworksFile) + "\n"
	for _, f := range files {
		if path.Base(f.Path) == "allmyram-proxy.service" {
			if !strings.Contains(string(f.Content), want) {
				t.Errorf("the VM's proxy unit lacks %q:\n%s", want, f.Content)
			}
			return
		}
	}
	t.Fatal("the VM image has no proxy unit")
}
