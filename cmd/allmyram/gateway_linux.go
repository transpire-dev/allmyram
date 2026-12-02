// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"net/netip"
	"os"

	"allmyram.org/internal/selfcheck"
)

// lanGateway is the host's IPv4 default gateway, read from the route table.
func lanGateway() (netip.Addr, error) {
	f, err := os.Open("/proc/net/route")
	if err != nil {
		return netip.Addr{}, fmt.Errorf("find the LAN gateway: %w", err)
	}
	defer f.Close()
	return selfcheck.DefaultGateway(f)
}
