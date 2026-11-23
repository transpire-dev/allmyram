package ca

import (
	"crypto/ed25519"
	"crypto/rand"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

func newPub(t *testing.T) ssh.PublicKey {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	p, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestCertLifetimes(t *testing.T) {
	signer, _, err := NewCA()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1_800_000_000, 0)

	cc, err := SignClient(signer, newPub(t), "me", now)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := cc.ValidBefore-cc.ValidAfter, uint64((24*time.Hour+5*time.Minute)/time.Second); got != want {
		t.Errorf("client lifetime = %ds, want %ds", got, want)
	}
	if cc.ValidBefore != uint64(now.Add(24*time.Hour).Unix()) {
		t.Errorf("client ValidBefore = %d", cc.ValidBefore)
	}
	if cc.CertType != ssh.UserCert || cc.KeyId != "me" || len(cc.ValidPrincipals) != 1 || cc.ValidPrincipals[0] != "client" {
		t.Errorf("client cert = %+v", cc)
	}

	hc, err := SignHost(signer, newPub(t), "smaug", now)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := hc.ValidBefore-hc.ValidAfter, uint64((30*24*time.Hour+5*time.Minute)/time.Second); got != want {
		t.Errorf("host lifetime = %ds, want %ds", got, want)
	}
	if hc.CertType != ssh.HostCert || len(hc.ValidPrincipals) != 1 || hc.ValidPrincipals[0] != "smaug" {
		t.Errorf("host cert = %+v", hc)
	}
}

func TestNewCAPEMRoundTrips(t *testing.T) {
	signer, pemBytes, err := NewCA()
	if err != nil {
		t.Fatal(err)
	}
	back, err := ssh.ParsePrivateKey(pemBytes)
	if err != nil {
		t.Fatal(err)
	}
	if string(back.PublicKey().Marshal()) != string(signer.PublicKey().Marshal()) {
		t.Error("PEM does not round-trip to the same key")
	}
}
