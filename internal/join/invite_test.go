// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package join

import (
	"crypto/ed25519"
	"crypto/rand"
	"strings"
	"testing"

	"github.com/tailscale/tailcat"
	"tailscale.com/types/key"
)

// testAddr makes a well-formed tailcat address without starting a server.
func testAddr(t *testing.T) tailcat.Addr {
	t.Helper()
	ci := &tailcat.ConnInfo{
		ServerPublic:      tailcat.NodePublic{NodePublic: key.NewNode().Public()},
		ServerDiscoPublic: tailcat.DiscoPublic{DiscoPublic: key.NewDisco().Public()},
		PresharedKey:      tailcat.NewPresharedKey(),
		RegionID:          1,
	}
	return ci.Addr()
}

func testInvite(t *testing.T) (Invite, ed25519.PrivateKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return Invite{Addr: testAddr(t), SignKey: pub}, priv
}

func TestParseInvite(t *testing.T) {
	inv, _ := testInvite(t)
	s := inv.String()
	if !strings.HasPrefix(s, "allmyram-invite-v1:") {
		t.Fatalf("invite %q lacks the prefix", s)
	}
	body := strings.TrimPrefix(s, "allmyram-invite-v1:")
	if strings.ContainsAny(body, "=+/") {
		t.Fatalf("invite body %q is not unpadded base64url", body)
	}

	check := func(name, in string) {
		t.Helper()
		got, err := ParseInvite(in)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got.Addr != inv.Addr || !got.SignKey.Equal(inv.SignKey) {
			t.Fatalf("%s: got %+v, want %+v", name, got, inv)
		}
	}
	check("round trip", s)
	mid := len(s) / 2
	check("spaces and a line break", "  "+s[:mid]+"\n"+s[mid:]+" \r\n")

	bad := map[string]string{
		"last 10 characters cut": s[:len(s)-10],
		"wrong prefix":           "allmyram-invite-v2:" + body,
		"empty":                  "",
	}
	for name, in := range bad {
		_, err := ParseInvite(in)
		if err == nil {
			t.Errorf("%s: parsed", name)
			continue
		}
		// The invite is a bearer secret: errors must not repeat it.
		if strings.Contains(err.Error(), body[:16]) {
			t.Errorf("%s: error %q repeats the invite", name, err)
		}
	}
}
