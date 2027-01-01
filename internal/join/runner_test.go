// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package join

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"allmyram.org/internal/runner"
	"allmyram.org/internal/trust"
	"allmyram.org/internal/trust/trusttest"

	"golang.org/x/crypto/ssh"
	"tailscale.com/types/key"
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

// Both sides send a full revocation set, including the base64 overhead.
func TestFullRevocationSetFits(t *testing.T) {
	for _, curve := range []elliptic.Curve{elliptic.P256(), elliptic.P384()} {
		t.Run(curve.Params().Name, func(t *testing.T) {
			priv, err := ecdsa.GenerateKey(curve, rand.Reader)
			if err != nil {
				t.Fatal(err)
			}
			fullRevocationJoin(t, priv)
		})
	}
}

func TestHybridFullRevocationJoin(t *testing.T) {
	priv, err := ssh.GenerateCompositeKey(ssh.KeyAlgoMLDSA87P384)
	if err != nil {
		t.Fatal(err)
	}
	fullRevocationJoin(t, priv)
}

func TestOpenSSHHybridFullRevocationJoin(t *testing.T) {
	path := filepath.Join(t.TempDir(), "owner")
	trusttest.GenerateHybridOwner(t, path)
	pem, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	priv, err := ssh.ParseRawPrivateKey(pem)
	if err != nil {
		t.Fatal(err)
	}
	fullRevocationJoin(t, priv)
}

func fullRevocationJoin(t *testing.T, priv any) {
	r := newRig(t)
	r.useOwner(t, priv)
	if r.owner.PublicKey().Type() == ssh.KeyAlgoMLDSA87P384 {
		r.hello.ClientKey = trusttest.HybridSigner(t).PublicKey()
		r.params.HostKey = trusttest.HybridSigner(t)
	}
	revs := make([]trust.Revocation, trust.MaxRevocations)
	for i := range revs {
		if r.owner.PublicKey().Type() == ssh.KeyAlgoMLDSA87P384 {
			rev, err := trust.SignRevocation(r.owner, trusttest.HybridSigner(t).PublicKey())
			if err != nil {
				t.Fatal(err)
			}
			revs[i] = rev
		} else {
			revs[i] = revocationOf(t, r.owner)
		}
	}
	if _, err := r.laptopRevs.Merge(revs); err != nil {
		t.Fatal(err)
	}
	r.params.Owner = r.owner.PublicKey()
	r.params.Revocations = setOf(t, r.owner.PublicKey(), revs...)
	if n := len(r.laptopRevs.Marshal()); n > trust.MaxRevocationBytes {
		t.Fatalf("trust-sync needs %d bytes, limit %d", n, trust.MaxRevocationBytes)
	}

	// Both sides already hold every revocation, so a merge alone would
	// conceal any records omitted in transit.
	var hello laptopHelloBody
	var finish finishMsg
	// Under -race each peer verifies hundreds of signatures across several
	// exchanges. Keep the production deadline on each individual step.
	o := r.runWithin(time.Minute, func(dir string, i int, frame []byte) []byte {
		if dir == "laptop->runner" && i == 1 {
			var reveal revealMsg
			unmarshalT(t, frame, &reveal)
			unmarshalT(t, reveal.Body, &hello)
		}
		if dir == "laptop->runner" && i == 2 {
			unmarshalT(t, frame, &finish)
		}
		return frame
	})
	if o.laptopErr != nil || o.runnerErr != nil {
		t.Fatalf("laptop: %v; runner: %v", o.laptopErr, o.runnerErr)
	}
	if len(r.finished) != 1 || len(r.finished[0]) != trust.MaxRevocations {
		t.Fatal("laptop did not receive the full runner revocation set")
	}
	if !bytes.Equal(hello.Revocations, r.laptopRevs.Marshal()) {
		t.Fatal("laptop hello omitted revocations")
	}
	if !bytes.Equal(finish.Revocations, r.laptopRevs.Marshal()) {
		t.Fatal("runner did not receive the full laptop revocation set")
	}
	if o.result.Revocations.Len() != trust.MaxRevocations {
		t.Fatalf("runner ended with %d revocations", o.result.Revocations.Len())
	}
}

// TestFinishChecks rewrites the laptop's step-5 message in transit. The
// runner must refuse each change before saving anything.
func TestFinishChecks(t *testing.T) {
	// Each case prepares its values in the test goroutine and returns the
	// change the relay applies.
	cases := []struct {
		name, want string
		prepare    func(t *testing.T, r *rig) func(*finishMsg)
	}{
		{"cert for another name", "host certificate", func(t *testing.T, r *rig) func(*finishMsg) {
			line := hostCertLine(t, r.day, r.params.HostKey.PublicKey(), "bilbo", time.Now())
			return func(f *finishMsg) { f.HostCert = line }
		}},
		{"cert for another key", "host certificate", func(t *testing.T, r *rig) func(*finishMsg) {
			line := hostCertLine(t, r.day, trusttest.Ed25519Signer(t).PublicKey(), "smaug", time.Now())
			return func(f *finishMsg) { f.HostCert = line }
		}},
		{"expired cert", "host certificate", func(t *testing.T, r *rig) func(*finishMsg) {
			then := time.Now().Add(-40 * 24 * time.Hour)
			line := hostCertLine(t, dayKeyAt(t, r.owner, then), r.params.HostKey.PublicKey(), "smaug", then)
			return func(f *finishMsg) { f.HostCert = line }
		}},
		{"expired day key", "day key", func(t *testing.T, r *rig) func(*finishMsg) {
			// The host certificate itself is still valid; only its day key
			// has expired, which CheckHostCert allows and the join must not.
			then := time.Now().Add(-2 * 24 * time.Hour)
			line := hostCertLine(t, dayKeyAt(t, r.owner, then), r.params.HostKey.PublicKey(), "smaug", then)
			return func(f *finishMsg) { f.HostCert = line }
		}},
		{"plain key for the cert", "plain key", func(t *testing.T, r *rig) func(*finishMsg) {
			line := authorizedLine(r.params.HostKey.PublicKey())
			return func(f *finishMsg) { f.HostCert = line }
		}},
		{"revocations from another owner", "revocations", func(t *testing.T, r *rig) func(*finishMsg) {
			other := trusttest.Ed25519Signer(t)
			revs := setOf(t, other.PublicKey(), revocationOf(t, other)).Marshal()
			return func(f *finishMsg) { f.Revocations = revs }
		}},
		{"bundle naming another owner", "another owner", func(t *testing.T, r *rig) func(*finishMsg) {
			b := r.bundle(t, func(b *TrustBundle) {
				b.Trust.OwnerPublicKey = authorizedLine(trusttest.Ed25519Signer(t).PublicKey())
			})
			return func(f *finishMsg) { f.Bundle = b }
		}},
		{"bundle owner line with two keys", "bundle's owner key", func(t *testing.T, r *rig) func(*finishMsg) {
			b := r.bundle(t, func(b *TrustBundle) {
				b.Trust.OwnerPublicKey += "\n" + authorizedLine(trusttest.Ed25519Signer(t).PublicKey())
			})
			return func(f *finishMsg) { f.Bundle = b }
		}},
		{"bundle allowing another node key", "allowed", func(t *testing.T, r *rig) func(*finishMsg) {
			b := r.bundle(t, func(b *TrustBundle) { b.Trust.Allowed = []string{key.NewNode().Public().String()} })
			return func(f *finishMsg) { f.Bundle = b }
		}},
		{"bundle allowing an extra node key", "allowed", func(t *testing.T, r *rig) func(*finishMsg) {
			b := r.bundle(t, func(b *TrustBundle) {
				b.Trust.Allowed = append(b.Trust.Allowed, key.NewNode().Public().String())
			})
			return func(f *finishMsg) { f.Bundle = b }
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t)
			change := c.prepare(t, r)
			o := r.run(func(dir string, i int, f []byte) []byte {
				if dir != "laptop->runner" || i != 2 {
					return f
				}
				var m finishMsg
				unmarshalT(t, f, &m)
				change(&m)
				return marshalT(t, m)
			})
			if o.runnerErr == nil || !strings.Contains(o.runnerErr.Error(), c.want) {
				t.Fatalf("runner: %v, want an error mentioning %q", o.runnerErr, c.want)
			}
			if o.laptopErr == nil {
				t.Fatal("laptop finished")
			}
			r.noWrites()
		})
	}
}

func hostCertLine(t *testing.T, day trust.DayKey, host ssh.PublicKey, name string, now time.Time) string {
	t.Helper()
	cert, err := day.SignHost(host, name, trust.RoleRunner, now)
	if err != nil {
		t.Fatal(err)
	}
	return authorizedLine(cert)
}

func dayKeyAt(t *testing.T, owner ssh.Signer, now time.Time) trust.DayKey {
	t.Helper()
	day, _, err := trust.NewDayKey(owner, now)
	if err != nil {
		t.Fatal(err)
	}
	return day
}

// bundle signs, with the invite's key, the bundle the laptop would send,
// after change.
func (r *rig) bundle(t *testing.T, change func(*TrustBundle)) []byte {
	t.Helper()
	b := TrustBundle{
		Role:    trust.RoleRunner,
		Name:    r.params.Name,
		HostKey: authorizedLine(r.params.HostKey.PublicKey()),
		Trust: runner.TrustFile{
			OwnerPublicKey: authorizedLine(r.owner.PublicKey()),
			Allowed:        []string{r.hello.NodeKey.String()},
		},
	}
	change(&b)
	data, err := SignBundle(r.signPriv, b)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// revealTo plays a laptop that commits to body and reveals it honestly, so
// only the runner's checks on the values decide. It then refuses, so a
// runner that accepted the reveal returns ErrRefused.
func revealTo(t *testing.T, r *rig, body laptopHelloBody) error {
	t.Helper()
	b, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	var nonce [32]byte
	rand.Read(nonce[:])

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	laptopConn, runnerConn := net.Pipe()
	defer laptopConn.Close()
	done := make(chan error, 1)
	go func() {
		_, err := RunRunner(ctx, runnerConn, r.runnerInv, r.params, r.save)
		runnerConn.Close()
		done <- err
	}()

	send := func(v any) {
		f, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		writeFrame(laptopConn, f) // fails only once the runner has stopped
	}
	send(commitMsg{Commitment: commitment(nonce, b)})
	if _, err := readFrame(laptopConn); err != nil {
		t.Fatalf("read the runner's hello: %v", err)
	}
	send(revealMsg{Nonce: nonce[:], Body: b})
	send(finishMsg{Refused: refusedByOwner})
	return <-done
}

func TestRevealChecks(t *testing.T) {
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	rsaPub, err := ssh.NewPublicKey(&rsaKey.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name, want string
		prepare    func(t *testing.T, r *rig) func(*laptopHelloBody)
	}{
		{"RSA owner", "laptop's owner key", func(t *testing.T, r *rig) func(*laptopHelloBody) {
			return func(b *laptopHelloBody) { b.Owner = authorizedLine(rsaPub) }
		}},
		{"certificate owner", "laptop's owner key", func(t *testing.T, r *rig) func(*laptopHelloBody) {
			line := hostCertLine(t, r.day, r.owner.PublicKey(), "owner", time.Now())
			return func(b *laptopHelloBody) { b.Owner = line }
		}},
		{"certificate client key", "client key", func(t *testing.T, r *rig) func(*laptopHelloBody) {
			line := hostCertLine(t, r.day, r.hello.ClientKey, "client", time.Now())
			return func(b *laptopHelloBody) { b.ClientKey = line }
		}},
		{"forged revocation", "revocations", func(t *testing.T, r *rig) func(*laptopHelloBody) {
			other := trusttest.Ed25519Signer(t)
			revs := setOf(t, other.PublicKey(), revocationOf(t, other)).Marshal()
			return func(b *laptopHelloBody) { b.Revocations = revs }
		}},
		{"bad node key", "node key", func(t *testing.T, r *rig) func(*laptopHelloBody) {
			return func(b *laptopHelloBody) { b.NodeKey = "nodekey:00" }
		}},
	}

	honest := func(r *rig) laptopHelloBody {
		return laptopHelloBody{
			Owner:         authorizedLine(r.owner.PublicKey()),
			ClientKey:     authorizedLine(r.hello.ClientKey),
			Revocations:   r.laptopRevs.Marshal(),
			NodeKey:       r.hello.NodeKey.String(),
			InviteSignKey: r.inv.SignKey,
		}
	}

	t.Run("honest reveal", func(t *testing.T) {
		r := newRig(t)
		if err := revealTo(t, r, honest(r)); !errors.Is(err, ErrRefused) {
			t.Fatalf("runner: %v, want ErrRefused after accepting the reveal", err)
		}
		if len(r.shown) != 1 {
			t.Fatalf("shown %d fingerprints, want 1", len(r.shown))
		}
	})
	t.Run("sink takes a reveal", func(t *testing.T) {
		r := newRig(t)
		r.asSink()
		body := honest(r)
		if err := revealTo(t, r, body); !errors.Is(err, ErrRefused) {
			t.Fatalf("sink: %v, want ErrRefused after accepting the reveal", err)
		}
		if len(r.shown) != 1 {
			t.Fatalf("shown %d fingerprints, want 1", len(r.shown))
		}
	})
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t)
			body := honest(r)
			c.prepare(t, r)(&body)
			err := revealTo(t, r, body)
			if err == nil || errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("runner: %v, want an error mentioning %q", err, c.want)
			}
			if len(r.shown) != 0 {
				t.Fatal("ShowFingerprint called")
			}
			r.noWrites()
		})
	}
}

func TestCheckLaptopHelloNamesTheVersion(t *testing.T) {
	_, err := checkLaptopHello([]byte(`{"unknown":1}`))
	if err == nil || !strings.Contains(err.Error(), "can't read the laptop's hello") {
		t.Fatalf("checkLaptopHello with an unknown field = %v, want an error containing %q", err, "can't read the laptop's hello")
	}
}
