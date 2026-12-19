// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package egress

import (
	"bufio"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/netip"
	"os"
	"runtime"
	"strconv"
	"strings"
)

// Route flags. RTF_GATEWAY: the route goes through a router; a route
// without it is directly connected, on-link. RTF_LOCAL: the route is to an
// address of the host's own.
const (
	rtfGateway = 0x2
	rtfLocal   = 0x80000000
)

// onLinkRoutes is the directly connected networks in the kernel's routing
// tables, and the routers they lead through, from the contents of
// /proc/net/route and /proc/net/ipv6_route. A host can be on a LAN prefix
// that none of its addresses is in: a router may announce several on-link
// prefixes, and DHCPv6 gives a host a /128 while the /64 arrives as a
// route. Every next hop is a neighbour, the default route's included,
// though the default route's destination is not local. Prefixes too short
// to be a LAN are left out, and so are routes into the prefixes that carry
// an IPv4 address (a NAT64 translator on the host), whose IPv4 is judged
// instead, unless the route is to an address of the host's own.
func onLinkRoutes(route, ipv6Route io.Reader) ([]netip.Prefix, error) {
	var out []netip.Prefix
	sc := bufio.NewScanner(route)
	sc.Scan() // header
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) < 8 {
			return nil, fmt.Errorf("/proc/net/route: %q: too few fields", sc.Text())
		}
		flags, err1 := strconv.ParseUint(f[3], 16, 32)
		dst, err2 := strconv.ParseUint(f[1], 16, 32)
		gw, err3 := strconv.ParseUint(f[2], 16, 32)
		mask, err4 := strconv.ParseUint(f[7], 16, 32)
		if err := errors.Join(err1, err2, err3, err4); err != nil {
			return nil, fmt.Errorf("/proc/net/route: %q: %w", sc.Text(), err)
		}
		// The kernel prints each address's network-order bytes as one
		// host-order integer; writing it back in host order restores them.
		var d, g, m [4]byte
		binary.NativeEndian.PutUint32(d[:], uint32(dst))
		binary.NativeEndian.PutUint32(g[:], uint32(gw))
		binary.NativeEndian.PutUint32(m[:], uint32(mask))
		if flags&rtfGateway != 0 {
			out = append(out, netip.PrefixFrom(netip.AddrFrom4(g), 32))
			continue
		}
		bits, size := net.IPMask(m[:]).Size()
		if size == 0 {
			return nil, fmt.Errorf("/proc/net/route: %q: mask is not a prefix", sc.Text())
		}
		if bits >= minLocalBitsIPv4 {
			out = append(out, netip.PrefixFrom(netip.AddrFrom4(d), bits).Masked())
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	sc = bufio.NewScanner(ipv6Route)
	for sc.Scan() {
		// dest dest_len src src_len next_hop metric refcnt use flags iface
		f := strings.Fields(sc.Text())
		if len(f) < 9 {
			return nil, fmt.Errorf("/proc/net/ipv6_route: %q: too few fields", sc.Text())
		}
		d, err1 := hex.DecodeString(f[0])
		bits, err2 := strconv.ParseUint(f[1], 16, 8)
		g, err3 := hex.DecodeString(f[4])
		flags, err4 := strconv.ParseUint(f[8], 16, 32)
		if err := errors.Join(err1, err2, err3, err4); err != nil || len(d) != 16 || len(g) != 16 || bits > 128 {
			return nil, fmt.Errorf("/proc/net/ipv6_route: %q: unreadable", sc.Text())
		}
		if flags&rtfGateway != 0 {
			// A link-local router is refused anyway, as every link-local is.
			if hop := netip.AddrFrom16([16]byte(g)); !hop.IsLinkLocalUnicast() {
				out = append(out, netip.PrefixFrom(hop, 128))
			}
			continue
		}
		p := netip.PrefixFrom(netip.AddrFrom16([16]byte(d)), int(bits)).Masked()
		// An address of the host's own stays, even inside those prefixes.
		if bits >= minLocalBitsIPv6 && (flags&rtfLocal != 0 || !carriesIPv4(p)) {
			out = append(out, p)
		}
	}
	return out, sc.Err()
}

// hostOnLinkRoutes is onLinkRoutes for this machine. Only Linux has the
// tables there; the proxy runs only on Linux, a Mac runner's in its VM.
func hostOnLinkRoutes() ([]netip.Prefix, error) {
	if runtime.GOOS != "linux" {
		return nil, nil
	}
	route, err := os.Open("/proc/net/route")
	if err != nil {
		return nil, err
	}
	defer route.Close()
	var ipv6 io.Reader = strings.NewReader("")
	// A kernel with IPv6 turned off has no IPv6 table, and no IPv6 neighbours.
	if f, err := os.Open("/proc/net/ipv6_route"); err == nil {
		defer f.Close()
		ipv6 = f
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	return onLinkRoutes(route, ipv6)
}
