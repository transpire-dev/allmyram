// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package egress

import (
	"net"
	"net/netip"
	"slices"
	"testing"
)

func TestDecide(t *testing.T) {
	deny := []string{"10.1.2.3", "172.16.0.1", "192.168.1.1", "127.0.0.1", "::1",
		"169.254.1.1", "fe80::1", "100.64.0.1", "100.97.207.72", "fd7a:115c:a1e0::53",
		"224.0.0.1", "0.0.0.0", "::", "240.0.0.1", "10.78.0.1",
		// Reserved and documentation space that Python's is_global also refuses.
		"192.0.0.1", "192.0.2.1", "198.18.0.1", "198.51.100.1", "203.0.113.1",
		"255.255.255.255", "2001:db8::1", "2002::1", "64:ff9b:1::1", "100::1", "2001::1",
		"3fff::1", "ff02::1",
		// Embedded private IPv4: NAT64, IPv4-compatible, SIIT.
		"64:ff9b::a00:1", "64:ff9b::c0a8:105", "::a00:1", "::c0a8:105", "::ffff:0:a00:1", "::ffff:0:c0a8:105"}
	for _, s := range deny {
		if ok, rule := Decide([]netip.Addr{netip.MustParseAddr(s)}, nil); ok || rule != "not-global:"+s {
			t.Errorf("%s: got %v %q", s, ok, rule)
		}
	}
	allow := []string{"1.1.1.1", "2606:4700:4700::1111", "104.20.23.154", "93.184.216.34",
		"64:ff9b::808:808", "2001:4860::1", "::ffff:8.8.8.8"}
	for _, s := range allow {
		if ok, rule := Decide([]netip.Addr{netip.MustParseAddr(s)}, nil); !ok || rule != "public" {
			t.Errorf("%s denied: %q", s, rule)
		}
	}
	if ok, rule := Decide([]netip.Addr{netip.MustParseAddr("1.1.1.1"), netip.MustParseAddr("10.0.0.1")}, nil); ok || rule != "not-global:10.0.0.1" {
		t.Errorf("mixed answer: %v %q", ok, rule)
	}
	if ok, rule := Decide(nil, nil); ok || rule != "no-address" {
		t.Errorf("empty: %v %q", ok, rule)
	}
}

// An IPv4-mapped IPv6 address reaches the IPv4 host, so it is judged as its
// IPv4 form; the rule names the address that was judged.
func TestDecideJudgesMappedAddressesAsIPv4(t *testing.T) {
	for _, s := range []string{"::ffff:192.168.1.1", "::ffff:127.0.0.1", "::ffff:100.97.207.72", "::ffff:10.0.0.1"} {
		a := netip.MustParseAddr(s)
		if ok, rule := Decide([]netip.Addr{a}, nil); ok || rule != "not-global:"+a.Unmap().String() {
			t.Errorf("%s: got %v %q", s, ok, rule)
		}
	}
}

// A host on a dual-stack network with an ISP's IPv6 prefix, or on a VPS's
// public IPv4 subnet, holds global addresses that are still the host and its
// neighbours: the local networks refuse them as surely as private space.
func TestDecideRefusesLocalNetworks(t *testing.T) {
	local := []netip.Prefix{
		netip.MustParsePrefix("2a01:4f8:1:2::/64"),
		netip.MustParsePrefix("45.33.32.0/24"),
		netip.MustParsePrefix("10.78.0.0/24"),
	}
	for _, c := range []struct{ addr, judged string }{
		{"2a01:4f8:1:2::1", "2a01:4f8:1:2::1"},                   // the router
		{"2a01:4f8:1:2:aa:bb:cc:dd", "2a01:4f8:1:2:aa:bb:cc:dd"}, // a neighbour, or the host's own temporary address
		{"45.33.32.7", "45.33.32.7"},                             // a neighbour on the VPS's subnet
		{"::ffff:45.33.32.7", "45.33.32.7"},                      // the same, IPv4-mapped
		{"64:ff9b::2d21:2007", "64:ff9b::2d21:2007"},             // the same through NAT64
	} {
		want := "local-network:" + c.judged
		if ok, rule := Decide([]netip.Addr{netip.MustParseAddr(c.addr)}, local); ok || rule != want {
			t.Errorf("%s: got %v %q, want refused %q", c.addr, ok, rule, want)
		}
	}
	for _, s := range []string{"2a01:4f8:1:3::1", "45.33.33.1", "1.1.1.1", "2606:4700:4700::1111"} {
		if ok, rule := Decide([]netip.Addr{netip.MustParseAddr(s)}, local); !ok || rule != "public" {
			t.Errorf("%s is off the local networks, want public: %v %q", s, ok, rule)
		}
	}
	// One local address in an answer refuses the whole answer.
	if ok, rule := Decide([]netip.Addr{netip.MustParseAddr("1.1.1.1"), netip.MustParseAddr("2a01:4f8:1:2::9")}, local); ok || rule != "local-network:2a01:4f8:1:2::9" {
		t.Errorf("mixed answer: %v %q", ok, rule)
	}
}

func ipNet(s string) *net.IPNet {
	p := netip.MustParsePrefix(s)
	return &net.IPNet{IP: net.IP(p.Addr().AsSlice()), Mask: net.CIDRMask(p.Bits(), p.Addr().BitLen())}
}

// localNetworks turns interface addresses into the networks a job must not
// reach: each address's on-link prefix, or only the address where the prefix
// is so short that it would take a slice of the internet with it.
func TestLocalNetworks(t *testing.T) {
	in := []net.Addr{
		ipNet("2a01:4f8:1:2::5/64"),
		ipNet("45.33.32.7/24"),
		// net.InterfaceAddrs gives IPv4 in its 16-byte form on Linux.
		&net.IPNet{IP: net.ParseIP("203.0.113.9"), Mask: net.CIDRMask(28, 32)},
		ipNet("100.97.1.2/32"),         // a tailnet address on a point-to-point link
		ipNet("fd7a:115c:a1e0::5/128"), // its IPv6 twin
		ipNet("8.8.4.4/4"),             // too short to be a LAN: only the address
		ipNet("2600::1/16"),            // likewise
		ipNet("192.0.2.1/0"),           // a default-route-like mask
		&net.IPAddr{IP: net.ParseIP("2a01:4f8:9::1")},
		ipNet("10.78.0.1/24"),
		ipNet("64:ff9b::1/96"), // a NAT64 translator's own address: only itself
	}
	var got []string
	for _, p := range localNetworks(in) {
		got = append(got, p.String())
	}
	want := []string{
		"2a01:4f8:1:2::/64", "45.33.32.0/24", "203.0.113.0/28", "100.97.1.2/32",
		"fd7a:115c:a1e0::5/128", "8.8.4.4/32", "2600::1/128", "192.0.2.1/32",
		"2a01:4f8:9::1/128", "10.78.0.0/24", "64:ff9b::1/128",
	}
	if !slices.Equal(got, want) {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}

// The default source is this machine's own interfaces: every address on
// them falls in a network it returns.
func TestHostNetworksCoverEveryInterfaceAddress(t *testing.T) {
	nets, err := HostNetworks()
	if err != nil {
		t.Fatal(err)
	}
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatal(err)
	}
	if len(addrs) == 0 {
		t.Fatal("this machine reports no interface addresses")
	}
	for _, a := range addrs {
		ipn, ok := a.(*net.IPNet)
		if !ok {
			continue
		}
		ip, _ := netip.AddrFromSlice(ipn.IP)
		ip = ip.Unmap()
		if !slices.ContainsFunc(nets, func(p netip.Prefix) bool { return p.Contains(ip) }) {
			t.Errorf("%s is on an interface but in none of %v", ip, nets)
		}
	}
}
