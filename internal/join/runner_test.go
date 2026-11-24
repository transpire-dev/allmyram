package join

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"errors"
	"fmt"
	"strings"
	"testing"

	"allmyram/internal/trust"
	"allmyram/internal/trust/trusttest"

	"golang.org/x/crypto/ssh"
)

// revocationOf has owner revoke a fresh key and returns the revocation.
func revocationOf(t *testing.T, owner ssh.Signer) trust.Revocation {
	t.Helper()
	rev, err := trust.SignRevocation(owner, trusttest.Ed25519Signer(t).PublicKey())
	if err != nil {
		t.Fatal(err)
	}
	return rev
}

func setOf(t *testing.T, owner ssh.PublicKey, revs ...trust.Revocation) *trust.Revocations {
	t.Helper()
	s := trust.NewRevocations(owner)
	if _, err := s.Merge(revs); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestRevealMismatch(t *testing.T) {
	r := newRig(t)
	o := r.run(func(dir string, i int, f []byte) []byte {
		if dir != "laptop->runner" || i != 1 {
			return f
		}
		var m revealMsg
		unmarshalT(t, f, &m)
		m.Nonce[0] ^= 1
		return marshalT(t, m)
	})
	if o.runnerErr == nil || !strings.Contains(o.runnerErr.Error(), "commitment") {
		t.Fatalf("runner: %v, want a commitment error", o.runnerErr)
	}
	if len(r.shown) != 0 {
		t.Fatal("ShowFingerprint called")
	}
	r.noWrites()
}

func TestInviteSignKeyMismatch(t *testing.T) {
	r := newRig(t)
	other, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	r.runnerInv = Invite{Addr: r.inv.Addr, SignKey: other}
	o := r.run(nil)
	if o.runnerErr == nil || !strings.Contains(o.runnerErr.Error(), "invite") {
		t.Fatalf("runner: %v, want an invite error", o.runnerErr)
	}
	if errors.Is(o.runnerErr, ErrRefused) {
		t.Fatal("runner reported a refusal")
	}
	if len(r.shown) != 0 {
		t.Fatal("ShowFingerprint called")
	}
	r.noWrites()
}

func TestRevocationsUnioned(t *testing.T) {
	for _, omit := range []bool{false, true} {
		t.Run(fmt.Sprintf("laptop omits runner's: %v", omit), func(t *testing.T) {
			r := newRig(t)
			r.finishOmitsRunnerRevs = omit
			runnerRev := revocationOf(t, r.owner)
			laptopRev := revocationOf(t, r.owner)
			if _, err := r.laptopRevs.Merge([]trust.Revocation{laptopRev}); err != nil {
				t.Fatal(err)
			}
			r.params.Owner = r.owner.PublicKey()
			r.params.Revocations = setOf(t, r.owner.PublicKey(), runnerRev)

			o := r.run(nil)
			if o.laptopErr != nil || o.runnerErr != nil {
				t.Fatalf("laptop: %v; runner: %v", o.laptopErr, o.runnerErr)
			}
			if len(r.finished) != 1 || len(r.finished[0]) != 1 || !keysEqual(r.finished[0][0].Key, runnerRev.Key) {
				t.Fatalf("Finish got runner revocations %v, want the runner's one", r.finished)
			}
			got := o.result.Revocations
			if got.Len() != 2 || !got.Has(runnerRev.Key) || !got.Has(laptopRev.Key) {
				t.Fatalf("runner ended with %d revocations, want both sides' 2", got.Len())
			}
		})
	}
}

func TestNewOwnerReplacesRevocations(t *testing.T) {
	r := newRig(t)
	oldOwner := trusttest.Ed25519Signer(t)
	oldRev := revocationOf(t, oldOwner)
	laptopRev := revocationOf(t, r.owner)
	if _, err := r.laptopRevs.Merge([]trust.Revocation{laptopRev}); err != nil {
		t.Fatal(err)
	}
	r.params.Owner = oldOwner.PublicKey()
	r.params.Revocations = setOf(t, oldOwner.PublicKey(), oldRev)

	o := r.run(nil)
	if o.laptopErr != nil || o.runnerErr != nil {
		t.Fatalf("laptop: %v; runner: %v", o.laptopErr, o.runnerErr)
	}
	if len(r.finished) != 1 || len(r.finished[0]) != 0 {
		t.Fatalf("Finish got runner revocations %v under another owner", r.finished)
	}
	got := o.result.Revocations
	if !keysEqual(got.Owner(), r.owner.PublicKey()) || !keysEqual(o.result.Owner, r.owner.PublicKey()) {
		t.Fatal("runner kept the old owner")
	}
	if got.Len() != 1 || !got.Has(laptopRev.Key) {
		t.Fatalf("runner ended with %d revocations, want only the laptop's", got.Len())
	}
}

func TestReplacementShown(t *testing.T) {
	r := newRig(t)
	r.approve = false
	r.replacement = true
	r.run(nil)
	if len(r.approved) != 1 || !r.approved[0].Replacement {
		t.Fatalf("laptop asked about %+v, want a replacement", r.approved)
	}
	if len(r.replacementAsked) != 1 || r.replacementAsked[0].Name != "smaug" ||
		r.replacementAsked[0].Address != r.params.Address ||
		!keysEqual(r.replacementAsked[0].HostKey, r.params.HostKey.PublicKey()) {
		t.Fatalf("IsReplacement got %+v", r.replacementAsked)
	}
}

// TestFullRevocationSetFits joins with both sides holding the largest set
// allowed under a P-256 owner, whose signatures are the longest supported.
func TestFullRevocationSetFits(t *testing.T) {
	r := newRig(t)
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	r.useOwner(t, priv)
	revs := make([]trust.Revocation, trust.MaxRevocations)
	for i := range revs {
		revs[i] = revocationOf(t, r.owner)
	}
	if _, err := r.laptopRevs.Merge(revs); err != nil {
		t.Fatal(err)
	}
	r.params.Owner = r.owner.PublicKey()
	r.params.Revocations = setOf(t, r.owner.PublicKey(), revs...)

	o := r.run(nil)
	if o.laptopErr != nil || o.runnerErr != nil {
		t.Fatalf("laptop: %v; runner: %v", o.laptopErr, o.runnerErr)
	}
	if o.result.Revocations.Len() != trust.MaxRevocations {
		t.Fatalf("runner ended with %d revocations", o.result.Revocations.Len())
	}
}
