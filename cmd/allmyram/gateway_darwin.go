// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/netip"
	"os/exec"
	"strings"
	"time"
)

// lanGateway is the Mac's IPv4 default gateway, as `route -n get default`
// reports it.
func lanGateway() (netip.Addr, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	// By absolute path: the runner never depends on PATH for what it runs.
	out, err := exec.CommandContext(ctx, "/sbin/route", "-n", "get", "default").Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return netip.Addr{}, fmt.Errorf("find the LAN gateway: route -n get default: %w: %s", err, strings.TrimSpace(string(ee.Stderr)))
		}
		return netip.Addr{}, fmt.Errorf("find the LAN gateway: route -n get default: %w", err)
	}
	return parseRouteGetDefault(out)
}

// parseRouteGetDefault reads the "gateway:" line of `route -n get default`.
func parseRouteGetDefault(out []byte) (netip.Addr, error) {
	sc := bufio.NewScanner(bytes.NewReader(out))
	for sc.Scan() {
		name, value, ok := strings.Cut(strings.TrimSpace(sc.Text()), ":")
		if !ok || name != "gateway" {
			continue
		}
		value = strings.TrimSpace(value)
		addr, err := netip.ParseAddr(value)
		if err != nil || !addr.Is4() {
			return netip.Addr{}, fmt.Errorf("the default route's gateway %q is not an IPv4 address", value)
		}
		return addr, nil
	}
	return netip.Addr{}, errors.New("the default route has no gateway")
}
