// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package owner

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os/exec"
	"slices"
	"strings"
	"time"
)

// cgnat is 100.64.0.0/10, where Tailscale gives out IPv4 addresses. Carriers,
// VMs and other VPNs use it too, so an address in it alone proves nothing.
var cgnat = netip.MustParsePrefix("100.64.0.0/10")

// quad100 is Tailscale's own service address, which every node shows.
var quad100 = netip.MustParseAddr("100.100.100.100")

// tailscaleCLITimeout bounds `tailscale ip -4`, which waits on the daemon.
const tailscaleCLITimeout = 5 * time.Second

// tailscaleIP runs `tailscale ip -4` and returns what it prints. Tests
// replace it.
var tailscaleIP = func(ctx context.Context) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, tailscaleCLITimeout)
	defer cancel()
	return exec.CommandContext(ctx, "tailscale", "ip", "-4").Output()
}

// interfaceAddrs lists each network interface's addresses. Tests replace it.
var interfaceAddrs = func() (map[string][]netip.Prefix, error) {
	ifs, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	m := map[string][]netip.Prefix{}
	for _, ifc := range ifs {
		addrs, err := ifc.Addrs()
		if err != nil {
			return nil, fmt.Errorf("%s: %w", ifc.Name, err)
		}
		for _, a := range addrs {
			ipn, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			ip, ok := netip.AddrFromSlice(ipn.IP)
			if !ok {
				continue
			}
			ones, bits := ipn.Mask.Size()
			if ip.Is4In6() && bits == 128 {
				ones -= 96
			}
			m[ifc.Name] = append(m[ifc.Name], netip.PrefixFrom(ip.Unmap(), ones))
		}
	}
	return m, nil
}

// DetectTailnetIP finds this laptop's Tailscale IPv4 address, which a runner's
// egress self-check proves a job cannot reach. It asks `tailscale ip -4`
// first. Without a usable answer it looks at the Tailscale interface itself:
// `tailscale0` on Linux, or a `utun` interface with a /32 in 100.64.0.0/10 on
// macOS, never 100.100.100.100. No candidate, or more than one, is an error
// that asks for --tailnet-peer.
func DetectTailnetIP(ctx context.Context) (netip.Addr, error) {
	if out, err := tailscaleIP(ctx); err == nil {
		if a, ok := parseCLIAddr(out); ok {
			return a, nil
		}
	}
	ifaces, err := interfaceAddrs()
	if err != nil {
		return netip.Addr{}, fmt.Errorf("could not list the network interfaces to find this laptop's tailnet IP: %w; pass it with --tailnet-peer", err)
	}
	var found []netip.Addr
	for name, prefixes := range ifaces {
		for _, p := range prefixes {
			if tailnetCandidate(name, p) && !slices.Contains(found, p.Addr()) {
				found = append(found, p.Addr())
			}
		}
	}
	switch len(found) {
	case 0:
		return netip.Addr{}, errors.New("could not find this laptop's tailnet IP (no `tailscale ip -4`, and no Tailscale interface with an address in 100.64.0.0/10); pass it with --tailnet-peer")
	case 1:
		return found[0], nil
	}
	slices.SortFunc(found, netip.Addr.Compare)
	names := make([]string, len(found))
	for i, a := range found {
		names[i] = a.String()
	}
	return netip.Addr{}, fmt.Errorf("found more than one address that could be this laptop's tailnet IP (%s); pass the right one with --tailnet-peer", strings.Join(names, ", "))
}

// parseCLIAddr reads the one tailnet IPv4 address `tailscale ip -4` prints.
func parseCLIAddr(out []byte) (netip.Addr, bool) {
	fields := strings.Fields(string(out))
	if len(fields) != 1 {
		return netip.Addr{}, false
	}
	a, err := netip.ParseAddr(fields[0])
	if err != nil || !a.Is4() || !cgnat.Contains(a) || a == quad100 {
		return netip.Addr{}, false
	}
	return a, true
}

// tailnetCandidate reports whether p, on the interface called name, looks
// like this node's own Tailscale IPv4 address.
func tailnetCandidate(name string, p netip.Prefix) bool {
	a := p.Addr()
	if !a.Is4() || !cgnat.Contains(a) || a == quad100 {
		return false
	}
	switch {
	case name == "tailscale0":
		return true
	case strings.HasPrefix(name, "utun"):
		return p.Bits() == 32
	}
	return false
}
