// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package egress

import (
	"net/netip"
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
		if ok, rule := Decide([]netip.Addr{netip.MustParseAddr(s)}); ok || rule != "not-global:"+s {
			t.Errorf("%s: got %v %q", s, ok, rule)
		}
	}
	allow := []string{"1.1.1.1", "2606:4700:4700::1111", "104.20.23.154", "93.184.216.34",
		"64:ff9b::808:808", "2001:4860::1", "::ffff:8.8.8.8"}
	for _, s := range allow {
		if ok, rule := Decide([]netip.Addr{netip.MustParseAddr(s)}); !ok || rule != "public" {
			t.Errorf("%s denied: %q", s, rule)
		}
	}
	if ok, rule := Decide([]netip.Addr{netip.MustParseAddr("1.1.1.1"), netip.MustParseAddr("10.0.0.1")}); ok || rule != "not-global:10.0.0.1" {
		t.Errorf("mixed answer: %v %q", ok, rule)
	}
	if ok, rule := Decide(nil); ok || rule != "no-address" {
		t.Errorf("empty: %v %q", ok, rule)
	}
}

// An IPv4-mapped IPv6 address reaches the IPv4 host, so it is judged as its
// IPv4 form; the rule names the address that was judged.
func TestDecideJudgesMappedAddressesAsIPv4(t *testing.T) {
	for _, s := range []string{"::ffff:192.168.1.1", "::ffff:127.0.0.1", "::ffff:100.97.207.72", "::ffff:10.0.0.1"} {
		a := netip.MustParseAddr(s)
		if ok, rule := Decide([]netip.Addr{a}); ok || rule != "not-global:"+a.Unmap().String() {
			t.Errorf("%s: got %v %q", s, ok, rule)
		}
	}
}

func TestDecideRefusesZonedLinkLocal(t *testing.T) {
	a := netip.MustParseAddr("fe80::1%eth0")
	if ok, _ := Decide([]netip.Addr{a}); ok {
		t.Error("zoned link-local allowed")
	}
}
