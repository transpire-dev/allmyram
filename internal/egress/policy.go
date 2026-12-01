// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

// Package egress is the forced-egress proxy every job's network traffic goes
// through: the public internet is reachable, the owner's networks are not.
package egress

import "net/netip"

// reserved lists address space that is neither covered by the netip.Addr
// predicates nor routable on the public internet. Together with those
// predicates it refuses everything Python's ipaddress.is_global refuses.
var reserved = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"), // carrier-grade NAT, which includes the tailnet
	netip.MustParsePrefix("192.0.0.0/24"),  // IETF protocol assignments
	netip.MustParsePrefix("192.0.2.0/24"),  // documentation
	netip.MustParsePrefix("198.18.0.0/15"), // benchmarking
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"), // reserved, including 255.255.255.255
	netip.MustParsePrefix("fc00::/7"),
	netip.MustParsePrefix("100::/64"),       // discard-only
	netip.MustParsePrefix("2001::/23"),      // IETF protocol assignments, including Teredo
	netip.MustParsePrefix("2001:db8::/32"),  // documentation
	netip.MustParsePrefix("2002::/16"),      // 6to4
	netip.MustParsePrefix("3fff::/20"),      // documentation
	netip.MustParsePrefix("64:ff9b:1::/48"), // local-use NAT64
}

// embedsIPv4 lists IPv6 prefixes whose last 32 bits are an IPv4 address that a
// gateway or the host stack may deliver to. NAT64 (64:ff9b::/96) carries a
// private IPv4 as readily as a public one, so these are judged by the IPv4
// they hold.
var embedsIPv4 = []netip.Prefix{
	netip.MustParsePrefix("64:ff9b::/96"),    // NAT64
	netip.MustParsePrefix("::/96"),           // IPv4-compatible
	netip.MustParsePrefix("::ffff:0:0:0/96"), // SIIT
}

// Decide reports whether a connection may go to a host that resolved to
// addrs, and the rule that decided. Every address must be globally routable:
// one private address in the answer refuses the whole answer. The rule is
// "public", "no-address", or "not-global:<addr>" naming the first address
// refused.
func Decide(addrs []netip.Addr) (allowed bool, rule string) {
	if len(addrs) == 0 {
		return false, "no-address"
	}
	for _, a := range addrs {
		// An IPv4-mapped IPv6 address reaches the IPv4 host, so judge that form.
		a = a.Unmap().WithZone("")
		if !isGlobal(a) {
			return false, "not-global:" + a.String()
		}
	}
	return true, "public"
}

func isGlobal(a netip.Addr) bool {
	if a.Is6() {
		for _, p := range embedsIPv4 {
			if p.Contains(a) {
				b := a.As16()
				if !isGlobal(netip.AddrFrom4([4]byte(b[12:]))) {
					return false
				}
			}
		}
	}
	if !a.IsValid() || a.IsPrivate() || a.IsLoopback() || a.IsLinkLocalUnicast() ||
		a.IsLinkLocalMulticast() || a.IsMulticast() || a.IsUnspecified() {
		return false
	}
	for _, p := range reserved {
		if p.Contains(a) {
			return false
		}
	}
	return true
}
