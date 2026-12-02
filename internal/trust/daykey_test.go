// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package trust_test

import (
	"allmyram.org/internal/trust"
	"bytes"
	"testing"
	"time"

	"allmyram.org/internal/trust/trusttest"

	"golang.org/x/crypto/ssh"
)

// ownerAndDayKey makes a P-256 owner in an agent and a day key it certified
// at t0.
func ownerAndDayKey(t *testing.T) (ssh.PublicKey, ssh.Signer, trust.DayKey, []byte) {
	t.Helper()
	ag := trusttest.StartAgent(t)
	pub := ag.AddP256Owner(t)
	o, err := trust.ConnectOwner(ag.Socket, pub)
	must(t, err)
	t.Cleanup(func() { o.Close() })
	day, pem, err := trust.NewDayKey(o.Signer(), t0)
	must(t, err)
	return pub, o.Signer(), day, pem
}

func TestDayKeyLifetime(t *testing.T) {
	_, _, day, _ := ownerAndDayKey(t)
	c := day.Cert
	if got, want := time.Duration(c.ValidBefore-c.ValidAfter)*time.Second, 24*time.Hour+5*time.Minute; got != want {
		t.Errorf("span = %v, want %v", got, want)
	}
	if c.ValidAfter != unix(t0.Add(-5*time.Minute)) {
		t.Errorf("ValidAfter = %d, want now-5m", c.ValidAfter)
	}
	if len(c.ValidPrincipals) != 1 || c.ValidPrincipals[0] != "allmyram-day-key" {
		t.Errorf("principals = %v", c.ValidPrincipals)
	}
	if c.KeyId != "allmyram day key" {
		t.Errorf("KeyId = %q", c.KeyId)
	}
}

func TestDayKeySignsPassingCerts(t *testing.T) {
	owner, ownerSigner, day, _ := ownerAndDayKey(t)

	client := trusttest.Ed25519Signer(t).PublicKey()
	approval, err := trust.SignApproval(ownerSigner, client)
	must(t, err)
	cert, err := day.SignClient(client, approval, t0)
	must(t, err)
	expires, err := trust.CheckClientCert(owner, cert, t0, nil)
	must(t, err)
	if !expires.Equal(time.Unix(int64(day.Cert.ValidBefore), 0)) {
		t.Errorf("client cert expires %v, want the day key's end", expires)
	}

	host := trusttest.Ed25519Signer(t).PublicKey()
	hc, err := day.SignHost(host, "runner-1", trust.RoleRunner, t0)
	must(t, err)
	must(t, trust.CheckHostCert(owner, hc, t0, trust.HostCheck{Name: "runner-1", HostKey: host, Role: trust.RoleRunner}))
	if got := hc.Extensions[trust.ExtRole]; got != "runner" {
		t.Errorf("host role extension = %q, want %q", got, "runner")
	}
	if got, want := time.Duration(hc.ValidBefore-hc.ValidAfter)*time.Second, 30*24*time.Hour+5*time.Minute; got != want {
		t.Errorf("host span = %v, want %v", got, want)
	}
	if hc.KeyId != "runner-1" {
		t.Errorf("host KeyId = %q", hc.KeyId)
	}
}

func TestSignHostNeedsARole(t *testing.T) {
	_, _, day, _ := ownerAndDayKey(t)
	if _, err := day.SignHost(trusttest.Ed25519Signer(t).PublicKey(), "runner-1", "", t0); err == nil {
		t.Error("signed a host certificate with no role")
	}
}

func TestClientCertKeyID(t *testing.T) {
	_, ownerSigner, day, _ := ownerAndDayKey(t)
	client := trusttest.Ed25519Signer(t).PublicKey()
	approval, err := trust.SignApproval(ownerSigner, client)
	must(t, err)
	cert, err := day.SignClient(client, approval, t0)
	must(t, err)
	if cert.KeyId != ssh.FingerprintSHA256(client) {
		t.Errorf("KeyId = %q, want %q", cert.KeyId, ssh.FingerprintSHA256(client))
	}
}

func TestLoadDayKeyRoundTrip(t *testing.T) {
	owner, _, day, pem := ownerAndDayKey(t)
	text := ssh.MarshalAuthorizedKey(day.Cert)
	loaded, err := trust.LoadDayKey(pem, text)
	must(t, err)
	if !bytes.Equal(loaded.Cert.Marshal(), day.Cert.Marshal()) {
		t.Error("certificate changed in the round trip")
	}
	must(t, trust.CheckDayCert(owner, loaded.Cert, t0))
	host := trusttest.Ed25519Signer(t).PublicKey()
	hc, err := loaded.SignHost(host, "r", trust.RoleRunner, t0)
	must(t, err)
	must(t, trust.CheckHostCert(owner, hc, t0, trust.HostCheck{Name: "r", HostKey: host, Role: trust.RoleRunner}))
}

func TestLoadDayKeyRejectsMismatch(t *testing.T) {
	_, _, day, pem := ownerAndDayKey(t)
	_, _, other, _ := ownerAndDayKey(t)
	if _, err := trust.LoadDayKey(pem, ssh.MarshalAuthorizedKey(other.Cert)); err == nil {
		t.Error("accepted a certificate for another key")
	}
	if _, err := trust.LoadDayKey(pem, ssh.MarshalAuthorizedKey(day.Cert.Key)); err == nil {
		t.Error("accepted a plain key as certificate")
	}
	if _, err := trust.LoadDayKey([]byte("junk"), ssh.MarshalAuthorizedKey(day.Cert)); err == nil {
		t.Error("accepted junk key PEM")
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

var t0 = time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)

func unix(t time.Time) uint64 { return uint64(t.Unix()) }

func TestSinkCertNotARunner(t *testing.T) {
	owner, _, day, _ := ownerAndDayKey(t)
	host := trusttest.Ed25519Signer(t).PublicKey()
	check := func(role trust.Role) trust.HostCheck {
		return trust.HostCheck{Name: "m", HostKey: host, Role: role}
	}

	sinkCert, err := day.SignHost(host, "m", trust.RoleSink, t0)
	must(t, err)
	must(t, trust.CheckHostCert(owner, sinkCert, t0, check(trust.RoleSink)))
	if err := trust.CheckHostCert(owner, sinkCert, t0, check(trust.RoleRunner)); err == nil {
		t.Error("a sink certificate passed as a runner")
	}

	runnerCert, err := day.SignHost(host, "m", trust.RoleRunner, t0)
	must(t, err)
	if err := trust.CheckHostCert(owner, runnerCert, t0, check(trust.RoleSink)); err == nil {
		t.Error("a runner certificate passed as a sink")
	}
}
