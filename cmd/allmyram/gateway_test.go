// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

//go:build darwin

package main

import (
	"net/netip"
	"testing"
)

// routeGetDefault is `route -n get default` on a Mac on a home LAN.
const routeGetDefault = `   route to: default
destination: default
       mask: default
    gateway: 192.168.1.1
  interface: en7
      flags: <UP,GATEWAY,DONE,STATIC,PRCLONING,GLOBAL>
 recvpipe  sendpipe  ssthresh  rtt,msec    rttvar  hopcount      mtu     expire
       0         0         0         0         0         0      1500         0
`

func TestParseRouteGetDefault(t *testing.T) {
	t.Parallel()
	gw, err := parseRouteGetDefault([]byte(routeGetDefault))
	if err != nil || gw != netip.MustParseAddr("192.168.1.1") {
		t.Errorf("gateway %v, err %v", gw, err)
	}
	// A Mac with no network has a default route with no gateway.
	noGateway := "   route to: default\ndestination: default\n       mask: default\n  interface: utun3\n"
	if gw, err := parseRouteGetDefault([]byte(noGateway)); err == nil {
		t.Errorf("no gateway line: got %v", gw)
	}
	if gw, err := parseRouteGetDefault([]byte("    gateway: fe80::1%en0\n")); err == nil {
		t.Errorf("IPv6 gateway: got %v", gw)
	}
}
