// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package owner

import (
	"context"
	"errors"
	"net/netip"
	"os/exec"
	"strings"
	"testing"
)

// fakeTailnet replaces the CLI and the interface list for one test. cli nil
// means the tailscale CLI is not installed.
func fakeTailnet(t *testing.T, cli []byte, ifaces map[string][]string) {
	t.Helper()
	oldCLI, oldIfaces := tailscaleIP, interfaceAddrs
	t.Cleanup(func() { tailscaleIP, interfaceAddrs = oldCLI, oldIfaces })
	tailscaleIP = func(context.Context) ([]byte, error) {
		if cli == nil {
			return nil, exec.ErrNotFound
		}
		return cli, nil
	}
	interfaceAddrs = func() (map[string][]netip.Prefix, error) {
		m := map[string][]netip.Prefix{}
		for name, ps := range ifaces {
			for _, p := range ps {
				m[name] = append(m[name], netip.MustParsePrefix(p))
			}
		}
		return m, nil
	}
}

func wantDetected(t *testing.T, want string) {
	t.Helper()
	got, err := DetectTailnetIP(ctx)
	if err != nil {
		t.Fatalf("DetectTailnetIP = %v, want %s", err, want)
	}
	if got != netip.MustParseAddr(want) {
		t.Fatalf("DetectTailnetIP = %s, want %s", got, want)
	}
}

func TestDetectPrefersTailscaleCLI(t *testing.T) {
	fakeTailnet(t, []byte("100.101.1.2\n"), map[string][]string{
		"utun4": {"100.99.9.9/32"},
		"utun5": {"100.98.8.8/32"},
	})
	wantDetected(t, "100.101.1.2")
}

func TestDetectUtun32(t *testing.T) {
	fakeTailnet(t, nil, map[string][]string{
		"lo0":   {"127.0.0.1/8", "::1/128"},
		"en0":   {"192.168.1.20/24"},
		"utun4": {"100.101.1.2/32", "fd7a:115c:a1e0::1/128"},
	})
	wantDetected(t, "100.101.1.2")
}

func TestDetectTailscale0(t *testing.T) {
	fakeTailnet(t, nil, map[string][]string{
		"eth0":       {"10.0.0.5/24"},
		"tailscale0": {"100.101.1.2/32", "fd7a:115c:a1e0::1/128"},
	})
	wantDetected(t, "100.101.1.2")
}

func TestDetectIgnoresQuad100AndOthers(t *testing.T) {
	fakeTailnet(t, nil, map[string][]string{
		"utun3": {"100.100.100.100/32"},
		"en0":   {"100.70.0.5/24", "100.71.0.6/32"},
		"utun6": {"100.72.0.7/24"},    // not a /32
		"utun7": {"192.168.200.1/32"}, // not in 100.64.0.0/10
		"utun4": {"100.101.1.2/32"},
	})
	wantDetected(t, "100.101.1.2")

	// With the real one gone, nothing is left.
	fakeTailnet(t, nil, map[string][]string{
		"utun3": {"100.100.100.100/32"},
		"en0":   {"100.70.0.5/24"},
	})
	_, err := DetectTailnetIP(ctx)
	if err == nil || !strings.Contains(err.Error(), "--tailnet-peer") {
		t.Fatalf("DetectTailnetIP = %v, want an error pointing to --tailnet-peer", err)
	}
}

func TestDetectAmbiguous(t *testing.T) {
	fakeTailnet(t, nil, map[string][]string{
		"utun4": {"100.101.1.2/32"},
		"utun9": {"100.102.3.4/32"},
	})
	_, err := DetectTailnetIP(ctx)
	if err == nil || !strings.Contains(err.Error(), "--tailnet-peer") ||
		!strings.Contains(err.Error(), "100.101.1.2") || !strings.Contains(err.Error(), "100.102.3.4") {
		t.Fatalf("DetectTailnetIP = %v, want an error naming both and pointing to --tailnet-peer", err)
	}
}

func TestDetectFallsBackFromUnusableCLI(t *testing.T) {
	ifaces := map[string][]string{"utun4": {"100.101.1.2/32"}}
	// The CLI runs but its daemon is down: it prints nothing useful.
	fakeTailnet(t, []byte("\n"), ifaces)
	wantDetected(t, "100.101.1.2")
	fakeTailnet(t, []byte("not an address\n"), ifaces)
	wantDetected(t, "100.101.1.2")
	fakeTailnet(t, []byte("100.100.100.100\n"), ifaces)
	wantDetected(t, "100.101.1.2")
}

func TestDetectInterfaceError(t *testing.T) {
	fakeTailnet(t, nil, nil)
	interfaceAddrs = func() (map[string][]netip.Prefix, error) { return nil, errors.New("boom") }
	_, err := DetectTailnetIP(ctx)
	if err == nil || !strings.Contains(err.Error(), "boom") || !strings.Contains(err.Error(), "--tailnet-peer") {
		t.Fatalf("DetectTailnetIP = %v, want the interface error and --tailnet-peer", err)
	}
}
