// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package transport

import (
	"bytes"
	"net/netip"
	"testing"

	"tailscale.com/types/key"
)

func TestNodeAddr(t *testing.T) {
	k := key.NewNode().Public()
	a := NodeAddr(k)
	if !a.Is6() {
		t.Fatalf("NodeAddr = %v, want an IPv6 address", a)
	}
	if prefix := netip.MustParsePrefix("fd7a:115c:a1e0::/48"); !prefix.Contains(a) {
		t.Errorf("NodeAddr %v is outside %v", a, prefix)
	}
	raw := k.Raw32()
	b := a.As16()
	if !bytes.Equal(b[6:], raw[:10]) {
		t.Errorf("address bytes 6..15 = %x, want the key's first 10 bytes %x", b[6:], raw[:10])
	}
}
