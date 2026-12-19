// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package egress

import (
	"runtime"
	"slices"
	"strings"
	"testing"
)

// A host can be on a LAN prefix that none of its addresses is in: a router
// announces several on-link prefixes, or DHCPv6 gives the host a /128 and
// the /64 arrives as a route. Those routes, the ones with no gateway, are
// local networks too; routes through a gateway, the default among them, are
// not.
func TestOnLinkRoutes(t *testing.T) {
	// /proc/net/route prints each address as one host-order integer; these
	// are little-endian, as on amd64 and arm64.
	route := "Iface\tDestination\tGateway \tFlags\tRefCnt\tUse\tMetric\tMask\t\tMTU\tWindow\tIRTT\n" +
		"eth0\t00000000\t0121212D\t0003\t0\t0\t100\t00000000\t0\t0\t0\n" + // default via 45.33.33.1, a public gateway
		"eth0\t0021212D\t00000000\t0001\t0\t0\t0\t00FFFFFF\t0\t0\t0\n" + // 45.33.33.0/24, on-link
		"eth0\t00000080\t0101A8C0\t0003\t0\t0\t0\t00000080\t0\t0\t0\n" + // 128.0.0.0/1 via a gateway
		"wg0\t00000000\t00000000\t0001\t0\t0\t0\t00000000\t0\t0\t0\n" // default dev wg0: too short
	ipv6 := "" +
		// 2a01:4f8:1:2::/64 on-link from a router advertisement
		"2a0104f8000100020000000000000000 40 00000000000000000000000000000000 00 00000000000000000000000000000000 00000064 00000001 00000000 00000001 eth0\n" +
		// 2a01:4f8:1:9::/64 through a router on the LAN
		"2a0104f8000100090000000000000000 40 00000000000000000000000000000000 00 fe800000000000000000000000000001 00000069 00000001 00000000 00000003 eth0\n" +
		// default through the router
		"00000000000000000000000000000000 00 00000000000000000000000000000000 00 fe800000000000000000000000000001 00000064 00000001 00000000 00000003 eth0\n" +
		// ff00::/8 multicast, too short to count
		"ff000000000000000000000000000000 08 00000000000000000000000000000000 00 00000000000000000000000000000000 00000100 00000001 00000000 00000001 eth0\n" +
		// 64:ff9b::/96 to a NAT64 translator on this host: public IPv4
		// through it must stay reachable
		"0064ff9b000000000000000000000000 60 00000000000000000000000000000000 00 00000000000000000000000000000000 00000400 00000001 00000000 00000001 nat64\n" +
		// 2a01:4f8:1:b::/64 through a router with a global address
		"2a0104f80001000b0000000000000000 40 00000000000000000000000000000000 00 2a0104f8000100020000000000000001 00000064 00000001 00000000 00000003 eth0\n" +
		// 64:ff9b::808:808/128 to the translator: 8.8.8.8, not the host
		"0064ff9b000000000000000008080808 80 00000000000000000000000000000000 00 00000000000000000000000000000000 00000400 00000001 00000000 00000001 nat64\n" +
		// a /128 the host holds inside the NAT64 prefix (RTF_LOCAL): itself
		"0064ff9b000000000000000000000007 80 00000000000000000000000000000000 00 00000000000000000000000000000000 00000000 00000001 00000000 80200001 lo\n" +
		// a /128 the host holds
		"2a0104f80001000a0000000000000005 80 00000000000000000000000000000000 00 00000000000000000000000000000000 00000000 00000001 00000000 80200001 eth0\n"
	got, err := onLinkRoutes(strings.NewReader(route), strings.NewReader(ipv6))
	if err != nil {
		t.Fatal(err)
	}
	var s []string
	for _, p := range got {
		s = append(s, p.String())
	}
	// Every next hop is a neighbour, whatever it routes to; the default
	// route's destination is not.
	want := []string{"45.33.33.1/32", "45.33.33.0/24", "192.168.1.1/32", "2a01:4f8:1:2::/64", "2a01:4f8:1:2::1/128", "64:ff9b::7/128", "2a01:4f8:1:a::5/128"}
	if !slices.Equal(s, want) {
		t.Errorf("got  %q\nwant %q", s, want)
	}
}

func TestOnLinkRoutesRejectsGarbledTables(t *testing.T) {
	header := "Iface\tDestination\tGateway \tFlags\tRefCnt\tUse\tMetric\tMask\t\tMTU\tWindow\tIRTT\n"
	for name, c := range map[string]struct{ route, ipv6 string }{
		"bad IPv4 destination": {header + "eth0\tZZ\t00000000\t0001\t0\t0\t0\t00FFFFFF\t0\t0\t0\n", ""},
		"bad IPv4 mask":        {header + "eth0\t0021212D\t00000000\t0001\t0\t0\t0\tFF00FF00\t0\t0\t0\n", ""},
		"bad IPv6 prefix":      {header, "2a0104f8000100020000000000000000 zz 00000000000000000000000000000000 00 00000000000000000000000000000000 00000064 00000001 00000000 00000001 eth0\n"},
		"short IPv6 line":      {header, "2a0104f8000100020000000000000000 40\n"},
		"short IPv4 line":      {header + "eth0\t0021212D\n", ""},
	} {
		if _, err := onLinkRoutes(strings.NewReader(c.route), strings.NewReader(c.ipv6)); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

// This machine's own tables parse, so a format the parser doesn't expect
// shows here, not as every request refused.
func TestHostOnLinkRoutesReadThisMachinesTables(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the routing tables are read only on Linux")
	}
	routes, err := hostOnLinkRoutes()
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%d on-link routes", len(routes))
}
