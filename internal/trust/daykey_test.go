package trust

import (
	"bytes"
	"testing"
	"time"

	"allmyram/internal/trust/trusttest"

	"golang.org/x/crypto/ssh"
)

// ownerAndDayKey makes a P-256 owner in an agent and a day key it certified
// at t0.
func ownerAndDayKey(t *testing.T) (ssh.PublicKey, ssh.Signer, DayKey, []byte) {
	t.Helper()
	ag := trusttest.StartAgent(t)
	pub := ag.AddP256Owner(t)
	o, err := ConnectOwner(ag.Socket, pub)
	must(t, err)
	t.Cleanup(func() { o.Close() })
	day, pem, err := NewDayKey(o.Signer(), t0)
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
	approval, err := SignApproval(ownerSigner, client)
	must(t, err)
	cert, err := day.SignClient(client, approval, t0)
	must(t, err)
	expires, err := CheckClientCert(owner, cert, t0, nil)
	must(t, err)
	if !expires.Equal(time.Unix(int64(day.Cert.ValidBefore), 0)) {
		t.Errorf("client cert expires %v, want the day key's end", expires)
	}

	host := trusttest.Ed25519Signer(t).PublicKey()
	hc, err := day.SignHost(host, "runner-1", t0)
	must(t, err)
	must(t, CheckHostCert(owner, hc, t0, HostCheck{Name: "runner-1", HostKey: host}))
	if got, want := time.Duration(hc.ValidBefore-hc.ValidAfter)*time.Second, 30*24*time.Hour+5*time.Minute; got != want {
		t.Errorf("host span = %v, want %v", got, want)
	}
	if hc.KeyId != "runner-1" {
		t.Errorf("host KeyId = %q", hc.KeyId)
	}
}

func TestClientCertKeyID(t *testing.T) {
	_, ownerSigner, day, _ := ownerAndDayKey(t)
	client := trusttest.Ed25519Signer(t).PublicKey()
	approval, err := SignApproval(ownerSigner, client)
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
	loaded, err := LoadDayKey(pem, text)
	must(t, err)
	if !bytes.Equal(loaded.Cert.Marshal(), day.Cert.Marshal()) {
		t.Error("certificate changed in the round trip")
	}
	must(t, CheckDayCert(owner, loaded.Cert, t0))
	host := trusttest.Ed25519Signer(t).PublicKey()
	hc, err := loaded.SignHost(host, "r", t0)
	must(t, err)
	must(t, CheckHostCert(owner, hc, t0, HostCheck{Name: "r", HostKey: host}))
}

func TestLoadDayKeyRejectsMismatch(t *testing.T) {
	_, _, day, pem := ownerAndDayKey(t)
	_, _, other, _ := ownerAndDayKey(t)
	if _, err := LoadDayKey(pem, ssh.MarshalAuthorizedKey(other.Cert)); err == nil {
		t.Error("accepted a certificate for another key")
	}
	if _, err := LoadDayKey(pem, ssh.MarshalAuthorizedKey(day.Cert.Key)); err == nil {
		t.Error("accepted a plain key as certificate")
	}
	if _, err := LoadDayKey([]byte("junk"), ssh.MarshalAuthorizedKey(day.Cert)); err == nil {
		t.Error("accepted junk key PEM")
	}
}
