// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package trust_test

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"flag"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"allmyram.org/internal/trust"

	"go4.org/mem"
	"golang.org/x/crypto/ssh"
	"tailscale.com/types/key"
)

var updateSigningFixtures = flag.Bool("update", false,
	"rewrite the signing fixtures Hoard's tests read (testdata/hoard-signing)")

const signingFixtureDir = "testdata/hoard-signing"

// recordingSigner is an owner signer that keeps the bytes it was asked to
// sign, so a fixture is exactly what Hoard's owner key is handed.
type recordingSigner struct {
	ssh.Signer
	signed [][]byte
}

func (r *recordingSigner) Sign(rand io.Reader, data []byte) (*ssh.Signature, error) {
	r.signed = append(r.signed, bytes.Clone(data))
	return r.Signer.Sign(rand, data)
}

// only is the one message a signer recorded.
func (r *recordingSigner) only(t *testing.T) []byte {
	t.Helper()
	if len(r.signed) != 1 {
		t.Fatalf("the owner signer was asked to sign %d messages, want 1", len(r.signed))
	}
	return r.signed[0]
}

// fixtureOwner is a P-256 owner key from a fixed scalar, so the bytes that
// name it in a message never change.
func fixtureOwner(t *testing.T) *recordingSigner {
	t.Helper()
	raw := bytes.Repeat([]byte{0x11}, 32)
	priv, err := ecdsa.ParseRawPrivateKey(elliptic.P256(), raw)
	must(t, err)
	s, err := ssh.NewSignerFromKey(priv)
	must(t, err)
	return &recordingSigner{Signer: s}
}

func fixtureClientKey(t *testing.T) ssh.PublicKey {
	t.Helper()
	pub, err := ssh.NewPublicKey(ed25519.NewKeyFromSeed(bytes.Repeat([]byte{0x22}, 32)).Public())
	must(t, err)
	return pub
}

func fixtureNodeKey() key.NodePublic {
	var raw [32]byte
	for i := range raw {
		raw[i] = byte(0x40 + i)
	}
	return key.NodePublicFromRaw32(mem.B(raw[:]))
}

// checkSigningFixture writes the file with -update and otherwise requires it
// to hold want.
func checkSigningFixture(t *testing.T, name string, want []byte) {
	t.Helper()
	path := filepath.Join(signingFixtureDir, name)
	if *updateSigningFixtures {
		must(t, os.MkdirAll(signingFixtureDir, 0o755))
		must(t, os.WriteFile(path, want, 0o644))
		return
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run go test ./internal/trust -run SigningFixtures -update)", err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("%s is out of date (run go test ./internal/trust -run SigningFixtures -update)", name)
	}
}

func fingerprintText(k ssh.PublicKey) []byte { return []byte(ssh.FingerprintSHA256(k) + "\n") }

func TestSigningFixtures(t *testing.T) {
	client := fixtureClientKey(t)
	nodeKey := fixtureNodeKey()
	signedAt := time.Date(2026, 12, 21, 22, 0, 0, 0, time.UTC)

	t.Run("approval", func(t *testing.T) {
		o := fixtureOwner(t)
		_, err := trust.SignApproval(o, client)
		must(t, err)
		checkSigningFixture(t, "approval.bin", o.only(t))
		checkSigningFixture(t, "approval.txt", fingerprintText(client))
	})
	t.Run("revocation", func(t *testing.T) {
		o := fixtureOwner(t)
		_, err := trust.SignRevocation(o, client)
		must(t, err)
		checkSigningFixture(t, "revocation.bin", o.only(t))
		checkSigningFixture(t, "revocation.txt", fingerprintText(client))
	})
	t.Run("sink record", func(t *testing.T) {
		o := fixtureOwner(t)
		_, err := trust.SignSinkRecord(o, signedAt, nodeKey)
		must(t, err)
		checkSigningFixture(t, "sink-record.bin", o.only(t))
	})
	t.Run("sink record clearing the sink", func(t *testing.T) {
		o := fixtureOwner(t)
		_, err := trust.SignSinkRecord(o, signedAt, key.NodePublic{})
		must(t, err)
		checkSigningFixture(t, "sink-record-clear.bin", o.only(t))
	})
	// NewDayKey makes a random day key and certificate nonce, so the bytes
	// differ on every run. The check compares every field of the payload with
	// the saved fixture except those two.
	t.Run("day key certificate", func(t *testing.T) {
		now := time.Date(2026, 12, 21, 22, 5, 0, 0, time.UTC)
		o := fixtureOwner(t)
		_, _, err := trust.NewDayKey(o, now)
		must(t, err)
		data := o.only(t)
		if *updateSigningFixtures {
			checkSigningFixture(t, "daykey-cert.bin", data)
			return
		}
		saved, err := os.ReadFile(filepath.Join(signingFixtureDir, "daykey-cert.bin"))
		must(t, err)
		if got, want := withoutRandomFields(t, data), withoutRandomFields(t, saved); !reflect.DeepEqual(got, want) {
			t.Errorf("daykey-cert.bin is out of date (run go test ./internal/trust -run SigningFixtures -update)\nnow   %+v\nsaved %+v", got, want)
		}
	})
	// Certificates the owner key could be asked to sign by any process that
	// reaches its agent. Whether one is a day key is what the verifier says:
	// a user certificate whose only principal is DayKeyPrincipal, whatever
	// its key ID. Their nonces and keys are fixed, so the bytes never change.
	dayKeyLike := func(name, keyID string, certType uint32, principals ...string) {
		t.Run(name, func(t *testing.T) {
			o := fixtureOwner(t)
			cert := &ssh.Certificate{
				Key:             fixtureClientKey(t),
				CertType:        certType,
				KeyId:           keyID,
				ValidPrincipals: principals,
				ValidAfter:      uint64(signedAt.Unix()),
				ValidBefore:     uint64(signedAt.Add(trust.DayKeyLifetime).Unix()),
			}
			must(t, cert.SignCert(bytes.NewReader(make([]byte, 32)), o))
			checkSigningFixture(t, name, o.only(t))
		})
	}
	dayKeyLike("daykey-other-key-id.bin", "Xcode license check", ssh.UserCert, trust.DayKeyPrincipal)
	dayKeyLike("daykey-id-other-principals.bin", "allmyram day key", ssh.UserCert, trust.DayKeyPrincipal, "root")
	dayKeyLike("host-cert-day-key-principal.bin", "allmyram day key", ssh.HostCert, trust.DayKeyPrincipal)
	dayKeyLike("long-key-id.bin", "deploy\nrenew allmyram's day key "+strings.Repeat("x", 200), ssh.UserCert, "deploy", "root")
}

// certPayload is a certificate as SignCert hands it to the signer, field by
// field.
type certPayload struct {
	Type            string
	Nonce           []byte
	PublicKey       []byte
	Serial          uint64
	CertType        uint32
	KeyID           string
	Principals      []byte
	ValidAfter      uint64
	ValidBefore     uint64
	CriticalOptions []byte
	Extensions      []byte
	Reserved        []byte
	SignatureKey    []byte
}

// withoutRandomFields parses a certificate payload, which must hold exactly
// these fields, and blanks the nonce and the subject key.
func withoutRandomFields(t *testing.T, data []byte) certPayload {
	t.Helper()
	var c certPayload
	must(t, ssh.Unmarshal(data, &c))
	c.Nonce, c.PublicKey = nil, nil
	return c
}
