// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package join

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"allmyram.org/internal/runner"
	"allmyram.org/internal/trust"
	"allmyram.org/internal/trust/trusttest"

	"golang.org/x/crypto/ssh"
	"tailscale.com/types/key"
)

func testBundle(t *testing.T) (TrustBundle, ssh.PublicKey) {
	t.Helper()
	host := trusttest.Ed25519Signer(t).PublicKey()
	owner := trusttest.Ed25519Signer(t).PublicKey()
	return TrustBundle{
		Role:    trust.RoleRunner,
		Name:    "smaug",
		HostKey: authorizedLine(host),
		Trust: runner.TrustFile{
			OwnerPublicKey:         authorizedLine(owner),
			Allowed:                []string{key.NewNode().Public().String()},
			EgressCheckTailnetPeer: "100.64.1.2",
		},
	}, host
}

func TestBundleRoundTrip(t *testing.T) {
	inv, priv := testInvite(t)
	b, host := testBundle(t)
	data, err := SignBundle(priv, b)
	if err != nil {
		t.Fatal(err)
	}
	got, err := VerifyBundle(inv, data, "smaug", host, trust.RoleRunner)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, b.Trust) {
		t.Fatalf("got %+v, want %+v", got, b.Trust)
	}
}

func TestBundleTamper(t *testing.T) {
	inv, priv := testInvite(t)
	b, host := testBundle(t)
	data, err := SignBundle(priv, b)
	if err != nil {
		t.Fatal(err)
	}

	// Rewrite the allowed list inside the signed body, keeping the signature.
	var sb signedBundle
	if err := json.Unmarshal(data, &sb); err != nil {
		t.Fatal(err)
	}
	var inner TrustBundle
	if err := json.Unmarshal(sb.Body, &inner); err != nil {
		t.Fatal(err)
	}
	inner.Trust.Allowed = append(inner.Trust.Allowed, key.NewNode().Public().String())
	if sb.Body, err = json.Marshal(inner); err != nil {
		t.Fatal(err)
	}
	changed, err := json.Marshal(sb)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyBundle(inv, changed, "smaug", host, trust.RoleRunner); err == nil {
		t.Error("accepted a changed allowed list")
	}

	if _, err := VerifyBundle(inv, data, "bilbo", host, trust.RoleRunner); err == nil {
		t.Error("accepted another name")
	}
	if _, err := VerifyBundle(inv, data, "smaug", trusttest.Ed25519Signer(t).PublicKey(), trust.RoleRunner); err == nil {
		t.Error("accepted another host key")
	}
	otherPub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyBundle(Invite{Addr: inv.Addr, SignKey: otherPub}, data, "smaug", host, trust.RoleRunner); err == nil {
		t.Error("accepted a bundle signed by another invite's key")
	}
}

func TestSignBundleRefusesInvalidTrust(t *testing.T) {
	_, priv := testInvite(t)
	b, _ := testBundle(t)
	b.Trust.Allowed = nil
	if _, err := SignBundle(priv, b); err == nil || !strings.Contains(err.Error(), "allowed") {
		t.Fatalf("got %v, want an error about the allowed list", err)
	}
}
