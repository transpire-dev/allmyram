// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package trust

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
	"tailscale.com/types/key"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func p256Signer(t *testing.T) ssh.Signer {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	must(t, err)
	s, err := ssh.NewSignerFromKey(k)
	must(t, err)
	return s
}

func ed25519Pub(t *testing.T) ssh.PublicKey {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	must(t, err)
	k, err := ssh.NewPublicKey(pub)
	must(t, err)
	return k
}

// misattributedSigner claims to be pub but signs with another key, like a
// misbehaving agent.
type misattributedSigner struct {
	pub   ssh.PublicKey
	other ssh.Signer
}

func (m misattributedSigner) PublicKey() ssh.PublicKey { return m.pub }
func (m misattributedSigner) Sign(r io.Reader, data []byte) (*ssh.Signature, error) {
	return m.other.Sign(r, data)
}

func TestApprovalRoundTrip(t *testing.T) {
	owner, client := p256Signer(t), ed25519Pub(t)
	a, err := SignApproval(owner, client)
	must(t, err)
	b, err := ParseApproval(a.Marshal())
	must(t, err)
	must(t, b.Verify(owner.PublicKey()))
	if !bytes.Equal(b.Key.Marshal(), client.Marshal()) {
		t.Fatal("key changed")
	}
}

func TestApprovalWrongOwner(t *testing.T) {
	owner, client := p256Signer(t), ed25519Pub(t)
	a, err := SignApproval(owner, client)
	must(t, err)
	if err := a.Verify(p256Signer(t).PublicKey()); err == nil {
		t.Fatal("verified under another owner")
	}
}

func TestApprovalIsNotARevocation(t *testing.T) {
	owner, client := p256Signer(t), ed25519Pub(t)
	a, err := SignApproval(owner, client)
	must(t, err)
	if err := (Revocation{Key: a.Key, Sig: a.Sig}).Verify(owner.PublicKey()); err == nil {
		t.Fatal("approval verified as a revocation")
	}
}

func TestSignVerifiesAgentReply(t *testing.T) {
	owner := p256Signer(t)
	bad := misattributedSigner{pub: owner.PublicKey(), other: p256Signer(t)}
	for name, sign := range map[string]func() error{
		"approval":   func() error { _, err := SignApproval(bad, ed25519Pub(t)); return err },
		"revocation": func() error { _, err := SignRevocation(bad, ed25519Pub(t)); return err },
	} {
		err := sign()
		if err == nil || !strings.Contains(err.Error(), "owner.pub") {
			t.Fatalf("%s: err = %v, want one mentioning owner.pub", name, err)
		}
	}
}

func TestOwnerKeyTypes(t *testing.T) {
	_, edPriv, err := ed25519.GenerateKey(rand.Reader)
	must(t, err)
	ed, err := ssh.NewSignerFromKey(edPriv)
	must(t, err)
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	must(t, err)
	rsaSigner, err := ssh.NewSignerFromKey(rsaKey)
	must(t, err)
	p384Key, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	must(t, err)
	p384Signer, err := ssh.NewSignerFromKey(p384Key)
	must(t, err)

	must(t, CheckOwnerKeyType(p256Signer(t).PublicKey()))
	must(t, CheckOwnerKeyType(ed.PublicKey()))
	if CheckOwnerKeyType(rsaSigner.PublicKey()) == nil {
		t.Error("RSA accepted")
	}
	must(t, CheckOwnerKeyType(p384Signer.PublicKey()))
	p521Key, err := ecdsa.GenerateKey(elliptic.P521(), rand.Reader)
	must(t, err)
	p521, err := ssh.NewPublicKey(&p521Key.PublicKey)
	must(t, err)
	if CheckOwnerKeyType(p521) == nil {
		t.Error("P-521 accepted")
	}
}

func TestHybridAgentKeyMustParse(t *testing.T) {
	for _, blob := range [][]byte{nil, ed25519Pub(t).Marshal()} {
		k := &agent.Key{Format: "ssh-mldsa87-p384", Blob: blob}
		if CheckOwnerKeyType(k) == nil {
			t.Fatal("accepted invalid hybrid owner from agent")
		}
	}
}

func TestOnlyEd25519ClientKeysRevocable(t *testing.T) {
	owner := p256Signer(t)
	rev, err := SignRevocation(owner, p256Signer(t).PublicKey())
	must(t, err)
	r := NewRevocations(owner.PublicKey())
	if _, err := r.Merge([]Revocation{rev}); err == nil {
		t.Fatal("revocation of a P-256 key accepted")
	}
	if r.Len() != 0 {
		t.Fatal("set changed")
	}
}

func signRev(t *testing.T, owner ssh.Signer, k ssh.PublicKey) Revocation {
	t.Helper()
	r, err := SignRevocation(owner, k)
	must(t, err)
	return r
}

func TestMergeIsUnion(t *testing.T) {
	owner := p256Signer(t)
	a, b, c := ed25519Pub(t), ed25519Pub(t), ed25519Pub(t)
	r := NewRevocations(owner.PublicKey())
	_, err := r.Merge([]Revocation{signRev(t, owner, b), signRev(t, owner, c)})
	must(t, err)

	added, err := r.Merge([]Revocation{signRev(t, owner, a), signRev(t, owner, b)})
	must(t, err)
	if len(added) != 1 || !bytes.Equal(added[0].Key.Marshal(), a.Marshal()) {
		t.Fatalf("added = %v, want [A]", added)
	}
	if r.Len() != 3 || !r.Has(a) || !r.Has(b) || !r.Has(c) {
		t.Fatal("not the union")
	}
	if r.Has(ed25519Pub(t)) {
		t.Fatal("Has true for an unrevoked key")
	}
	added, err = r.Merge([]Revocation{signRev(t, owner, a)})
	must(t, err)
	if len(added) != 0 || r.Len() != 3 {
		t.Fatal("second merge added something")
	}
}

func TestMergeRejectsForgedWholly(t *testing.T) {
	owner := p256Signer(t)
	r := NewRevocations(owner.PublicKey())
	forged := signRev(t, p256Signer(t), ed25519Pub(t))
	_, err := r.Merge([]Revocation{signRev(t, owner, ed25519Pub(t)), forged, signRev(t, owner, ed25519Pub(t))})
	if err == nil {
		t.Fatal("forged revocation accepted")
	}
	if r.Len() != 0 {
		t.Fatalf("Len = %d after a rejected merge", r.Len())
	}
}

func revocations(t *testing.T, owner ssh.Signer, n int) []Revocation {
	t.Helper()
	var rs []Revocation
	for range n {
		rs = append(rs, signRev(t, owner, ed25519Pub(t)))
	}
	return rs
}

func TestRevocationsCap(t *testing.T) {
	owner := p256Signer(t)
	r := NewRevocations(owner.PublicKey())
	_, err := r.Merge(revocations(t, owner, MaxRevocations))
	must(t, err)
	_, err = r.Merge(revocations(t, owner, 1))
	if !errors.Is(err, ErrTooManyRevocations) {
		t.Fatalf("err = %v, want ErrTooManyRevocations", err)
	}
	if r.Len() != MaxRevocations {
		t.Fatalf("Len = %d, want %d", r.Len(), MaxRevocations)
	}
}

func TestFullSetFitsInMessage(t *testing.T) {
	for _, curve := range []elliptic.Curve{elliptic.P256(), elliptic.P384()} {
		t.Run(curve.Params().Name, func(t *testing.T) {
			priv, err := ecdsa.GenerateKey(curve, rand.Reader)
			must(t, err)
			owner, err := ssh.NewSignerFromKey(priv)
			must(t, err)
			r := NewRevocations(owner.PublicKey())
			_, err = r.Merge(revocations(t, owner, MaxRevocations))
			must(t, err)
			if n := len(r.Marshal()); n >= 64<<10 {
				t.Fatalf("full set is %d bytes", n)
			}
		})
	}
}

func TestParseRevocationsLimitsRecordsBeforeVerification(t *testing.T) {
	owner := p256Signer(t)
	rev := signRev(t, owner, ed25519Pub(t))
	item := ssh.Marshal(struct{ Item []byte }{rev.Marshal()})
	// A repeated record consumes verification work even if the merge would
	// ultimately store only one key.
	wire := ssh.Marshal(struct{ Items []byte }{bytes.Repeat(item, MaxRevocations+1)})
	for _, pub := range []ssh.PublicKey{owner.PublicKey(), p256Signer(t).PublicKey()} {
		if _, err := ParseRevocations(pub, wire); !errors.Is(err, ErrTooManyRevocations) {
			t.Fatalf("oversized set: got %v, want ErrTooManyRevocations", err)
		}
	}
}

func TestParseRevocationsRoundTrip(t *testing.T) {
	owner := p256Signer(t)
	r := NewRevocations(owner.PublicKey())
	_, err := r.Merge(revocations(t, owner, 5))
	must(t, err)
	p, err := ParseRevocations(owner.PublicKey(), r.Marshal())
	must(t, err)
	want, got := r.List(), p.List()
	if len(got) != len(want) {
		t.Fatalf("len = %d, want %d", len(got), len(want))
	}
	for i := range want {
		if !bytes.Equal(got[i].Key.Marshal(), want[i].Key.Marshal()) {
			t.Fatalf("key %d differs", i)
		}
	}
	if !bytes.Equal(p.Owner().Marshal(), owner.PublicKey().Marshal()) {
		t.Fatal("owner differs")
	}
}

func TestParseRevocationsRejectsBadInput(t *testing.T) {
	owner := p256Signer(t)
	r := NewRevocations(owner.PublicKey())
	_, err := r.Merge(revocations(t, owner, 2))
	must(t, err)
	good := r.Marshal()

	if _, err := ParseRevocations(p256Signer(t).PublicKey(), good); !errors.Is(err, ErrBadSignature) {
		t.Errorf("set parsed under another owner: %v, want ErrBadSignature", err)
	}
	if _, err := ParseRevocations(owner.PublicKey(), append(append([]byte{}, good...), 0)); err == nil || errors.Is(err, ErrBadSignature) {
		t.Errorf("trailing bytes: %v, want a parse error", err)
	}
	if _, err := ParseRevocations(owner.PublicKey(), good[:len(good)-3]); err == nil || errors.Is(err, ErrBadSignature) {
		t.Errorf("truncated set: %v, want a parse error", err)
	}
	if _, err := ParseApproval([]byte("junk")); err == nil {
		t.Error("junk approval parsed")
	}
}

func TestSinkRecordRoundTrip(t *testing.T) {
	owner := p256Signer(t)
	k := key.NewNode().Public()
	r, err := SignSinkRecord(owner, time.Unix(1764000000, 0), k)
	must(t, err)
	p, err := ParseSinkRecord(r.Marshal())
	must(t, err)
	must(t, p.Verify(owner.PublicKey()))
	if p.NodeKey != k || !p.Signed.Equal(time.Unix(1764000000, 0)) {
		t.Fatalf("round trip changed the record: %+v", p)
	}
}

func TestNoSinkRecordRoundTrip(t *testing.T) {
	owner := p256Signer(t)
	r, err := SignSinkRecord(owner, time.Unix(1764000000, 0), key.NodePublic{})
	must(t, err)
	p, err := ParseSinkRecord(r.Marshal())
	must(t, err)
	must(t, p.Verify(owner.PublicKey()))
	if !p.NodeKey.IsZero() {
		t.Fatalf("no-sink record gained a key: %v", p.NodeKey)
	}
}

func TestSinkRecordWrongOwner(t *testing.T) {
	r, err := SignSinkRecord(p256Signer(t), time.Unix(1764000000, 0), key.NewNode().Public())
	must(t, err)
	if err := r.Verify(p256Signer(t).PublicKey()); !errors.Is(err, ErrBadSignature) {
		t.Fatalf("err = %v, want ErrBadSignature", err)
	}
}

func TestSinkRecordTamperedTime(t *testing.T) {
	owner := p256Signer(t)
	r, err := SignSinkRecord(owner, time.Unix(1764000000, 0), key.NewNode().Public())
	must(t, err)
	r.Signed = r.Signed.Add(time.Second)
	if err := r.Verify(owner.PublicKey()); !errors.Is(err, ErrBadSignature) {
		t.Fatalf("err = %v, want ErrBadSignature", err)
	}
}

func TestSinkRecordTamperedKey(t *testing.T) {
	owner := p256Signer(t)
	r, err := SignSinkRecord(owner, time.Unix(1764000000, 0), key.NewNode().Public())
	must(t, err)
	r.NodeKey = key.NewNode().Public()
	if err := r.Verify(owner.PublicKey()); !errors.Is(err, ErrBadSignature) {
		t.Fatalf("err = %v, want ErrBadSignature", err)
	}
	r.NodeKey = key.NodePublic{}
	if err := r.Verify(owner.PublicKey()); !errors.Is(err, ErrBadSignature) {
		t.Fatalf("clearing the key: err = %v, want ErrBadSignature", err)
	}
}

func TestSinkRecordNewerThan(t *testing.T) {
	owner := p256Signer(t)
	older, err := SignSinkRecord(owner, time.Unix(1764000000, 0), key.NewNode().Public())
	must(t, err)
	newer, err := SignSinkRecord(owner, time.Unix(1764000001, 0), key.NodePublic{})
	must(t, err)
	if !newer.NewerThan(older) || older.NewerThan(newer) || older.NewerThan(older) {
		t.Fatal("NewerThan must be strict and follow the signing time")
	}
}

func TestSinkRecordRejectsBadInput(t *testing.T) {
	owner := p256Signer(t)
	r, err := SignSinkRecord(owner, time.Unix(1764000000, 0), key.NewNode().Public())
	must(t, err)
	if _, err := ParseSinkRecord(r.Marshal()[:10]); err == nil {
		t.Error("truncated record parsed")
	}
	short := ssh.Marshal(struct {
		Signed  uint64
		NodeKey []byte
		Sig     []byte
	}{1, make([]byte, 5), ssh.Marshal(*r.Sig)})
	if _, err := ParseSinkRecord(short); err == nil {
		t.Error("5-byte node key parsed")
	}
}
