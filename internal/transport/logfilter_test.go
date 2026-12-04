// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package transport

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"
)

func TestFilterTailcatLog(t *testing.T) {
	const addr = "tcomFwWCabcdefghijklmnopqrstuvwxyz0123456789_-ABCDEFGHIJKLMNOP"
	const nodeKey = "nodekey:87bf5ca6c1d2e3f4a5b6c7d8e9f0a1b2c3d4e5f60718293a4b5c6d7e8f901234"
	const discoKey = "discokey:2420aabbccddeeff00112233445566778899aabbccddeeff0011223344556677"
	const psk = "psk:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

	tests := []struct {
		name    string
		line    string
		dropped bool
		want    string // exact output when kept
	}{
		{
			name:    "NetworkMap dump",
			line:    `NetworkMap: {"Cached":false,"SelfNode":{"Key":"` + nodeKey + `","DiscoKey":"` + discoKey + `"},"NodeKey":"` + nodeKey + `"}`,
			dropped: true,
		},
		{
			name:    "v2 netstack line",
			line:    "[v2] netstack: registered IP fd7a:115c:a1e0:ab12:4843:cd96:6200:1/128",
			dropped: true,
		},
		{
			name: "v1 magicsock line",
			// Format from tailscale.com wgengine/magicsock/derp.go: the marker
			// leads the line.
			line:    "[v1] magicsock: derp route for [Ab12c] set to derp-9 (home)",
			dropped: true,
		},
		{
			name: "v1 line after a component prefix",
			// magicsock hands netcheck logger.WithPrefix(c.logf, "netcheck: "),
			// and net/netcheck/netcheck.go logs "[v1] measureAllICMPLatency: %v".
			line:    "netcheck: [v1] measureAllICMPLatency: operation not permitted",
			dropped: true,
		},
		{
			name: "UDP buffer warning without CAP_NET_ADMIN",
			// tailscale.com wgengine/magicsock/magicsock.go logs this once per
			// socket and direction when the process may not raise the buffers;
			// allmyram's services run without CAP_NET_ADMIN on purpose.
			line:    "magicsock: [warning] failed to force-set UDP write buffer size to 7340032: operation not permitted; using kernel default values (impacts throughput only)",
			dropped: true,
		},
		{
			name:    "UDP read buffer warning",
			line:    "magicsock: [warning] failed to force-set UDP read buffer size to 7340032: operation not permitted; using kernel default values (impacts throughput only)",
			dropped: true,
		},
		{
			name: "other magicsock warning",
			line: "magicsock: [warning] something else went wrong",
			want: "magicsock: [warning] something else went wrong",
		},
		{
			name: "disco public key line",
			line: "disco pub key: " + discoKey,
			want: "disco pub key: discokey:2420…",
		},
		{
			name: "node key",
			line: "self " + nodeKey + " up",
			want: "self nodekey:87bf… up",
		},
		{
			name: "pre-shared key",
			line: "using " + psk,
			want: "using psk:0123…",
		},
		{
			name: "full address",
			line: "dialing " + addr + " now",
			want: "dialing tcomFwWCabcd… now",
		},
		{
			name: "ordinary warning",
			// Format from tailscale.com wgengine/magicsock/derp.go.
			line: "magicsock: derp-9 connected; connGen=1",
			want: "magicsock: derp-9 connected; connGen=1",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, keep := filterTailcatLog(tt.line, addr)
			if tt.dropped {
				if keep {
					t.Fatalf("kept %q", got)
				}
				return
			}
			if !keep {
				t.Fatal("dropped a line that should be kept")
			}
			if got != tt.want {
				t.Errorf("got  %q\nwant %q", got, tt.want)
			}
			for _, secret := range []string{addr, nodeKey, discoKey, psk} {
				if strings.Contains(got, secret) {
					t.Errorf("output still contains %q", secret)
				}
			}
		})
	}
}

func TestListenAndDialRefuseDebugAddr(t *testing.T) {
	t.Setenv("TS_DEBUG_ADDR", "1")
	dir := t.TempDir()
	if _, err := Listen(context.Background(), filepath.Join(dir, "k"), someone(), nil); err == nil || !strings.Contains(err.Error(), "TS_DEBUG_ADDR") {
		t.Errorf("Listen err = %v", err)
	}
	if _, err := DialPort(context.Background(), "tcomFwWC", SSHPort, filepath.Join(dir, "c"), nil); err == nil || !strings.Contains(err.Error(), "TS_DEBUG_ADDR") {
		t.Errorf("Dial err = %v", err)
	}
}

func TestFilterTailcatLogWithoutKnownAddress(t *testing.T) {
	got, keep := filterTailcatLog("peer nodekey:87bf5ca6c1d2 up", "")
	if !keep || got != "peer nodekey:87bf… up" {
		t.Errorf("got %q, %v", got, keep)
	}
}

func TestClientLogf(t *testing.T) {
	const addr = "tcomFwWCabcdefghijklmnopqrstuvwxyz0123456789_-ABCDEFGHIJKLMNOP"
	lines := func(logf func(string, ...any)) {
		logf("dns: using dns.noopManager")
		logf("[v1] magicsock: derp route for [Ab12c] set to derp-9 (home)")
		logf("dialing %s now", addr)
		logf("self nodekey:87bf5ca6c1d2e3f4 up\n")
	}

	t.Run("quiet when no writer", func(t *testing.T) {
		lines(clientLogf(addr, nil)) // discards; must not panic
	})
	t.Run("filtered lines when a writer is given", func(t *testing.T) {
		var out bytes.Buffer
		lines(clientLogf(addr, &out))
		want := "dns: using dns.noopManager\ndialing tcomFwWCabcd… now\nself nodekey:87bf… up\n"
		if out.String() != want {
			t.Errorf("got %q\nwant %q", out.String(), want)
		}
	})
}
