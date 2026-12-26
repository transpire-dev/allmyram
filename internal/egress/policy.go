// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

// Package egress is the forced-egress proxy every job's network traffic goes
// through: the public internet is reachable, the owner's networks are not.
package egress

import (
	"net"
	"net/netip"
)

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
// addrs, and the rule that decided. Every address must be globally routable
// and off the host's own networks, local: one refused address in the answer
// refuses the whole answer. The rule is "public", "no-address",
// "not-global:<addr>" or "local-network:<addr>", naming the first address
// refused.
func Decide(addrs []netip.Addr, local []netip.Prefix) (allowed bool, rule string) {
	if len(addrs) == 0 {
		return false, "no-address"
	}
	for _, a := range addrs {
		// An IPv4-mapped IPv6 address reaches the IPv4 host, so judge that form.
		a = a.Unmap().WithZone("")
		if !isGlobal(a) {
			return false, "not-global:" + a.String()
		}
		if onLocalNetwork(a, local) {
			return false, "local-network:" + a.String()
		}
	}
	return true, "public"
}

// embeddedIPv4 is the IPv4 address a gateway or the host stack delivers a to,
// if a is in one of the embedsIPv4 prefixes.
func embeddedIPv4(a netip.Addr) (netip.Addr, bool) {
	if a.Is6() {
		for _, p := range embedsIPv4 {
			if p.Contains(a) {
				b := a.As16()
				return netip.AddrFrom4([4]byte(b[12:])), true
			}
		}
	}
	return netip.Addr{}, false
}

func isGlobal(a netip.Addr) bool {
	if v4, ok := embeddedIPv4(a); ok && !isGlobal(v4) {
		return false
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

// carriesIPv4 reports whether p reaches into a prefix whose addresses carry
// an IPv4 address. Such a prefix on the host is a translator's, not a LAN:
// refusing it would refuse every IPv4 destination behind it, which Decide
// judges by the IPv4 instead.
func carriesIPv4(p netip.Prefix) bool {
	for _, e := range embedsIPv4 {
		if p.Overlaps(e) {
			return true
		}
	}
	return false
}

func onLocalNetwork(a netip.Addr, local []netip.Prefix) bool {
	v4, embeds := embeddedIPv4(a)
	for _, p := range local {
		if p.Contains(a) || (embeds && p.Contains(v4)) {
			return true
		}
	}
	return false
}

// Prefixes shorter than these are taken as the address alone. No LAN is that
// large, and refusing the whole prefix would cut a job off from a large part
// of the internet; such a mask comes from a routing set-up, such as an
// address given a /0, not from a network of neighbours.
const (
	minLocalBitsIPv4 = 8
	minLocalBitsIPv6 = 32
)

// localNetworks is the networks of a host whose interfaces have addrs: each
// address's on-link prefix, which holds the host and its neighbours. A
// point-to-point address (a tailnet's /32, say) is just itself.
func localNetworks(addrs []net.Addr) []netip.Prefix {
	var out []netip.Prefix
	for _, a := range addrs {
		var ip net.IP
		var mask net.IPMask
		switch a := a.(type) {
		case *net.IPNet:
			ip, mask = a.IP, a.Mask
		case *net.IPAddr:
			ip = a.IP
		default:
			continue
		}
		addr, ok := netip.AddrFromSlice(ip)
		if !ok {
			continue
		}
		addr = addr.Unmap()
		bits := addr.BitLen()
		if ones, size := mask.Size(); size != 0 {
			// An IPv4 address may come with a 16-byte mask.
			bits = ones - (size - addr.BitLen())
		}
		p := netip.PrefixFrom(addr, bits).Masked()
		if bits < 0 || (addr.Is4() && bits < minLocalBitsIPv4) || (addr.Is6() && bits < minLocalBitsIPv6) || carriesIPv4(p) {
			p = netip.PrefixFrom(addr, addr.BitLen())
		}
		out = append(out, p)
	}
	return out
}

// HostNetworks is the networks on this machine's interfaces and, on Linux,
// its on-link routes, read afresh: what a Proxy with no LocalNetworks
// refuses, and what a Mac runner hands the proxy in its VM. A Mac has no
// /proc route tables, so there it is the interface addresses' networks
// alone.
func HostNetworks() ([]netip.Prefix, error) {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return nil, err
	}
	routes, err := hostOnLinkRoutes()
	if err != nil {
		return nil, err
	}
	return append(localNetworks(addrs), routes...), nil
}
