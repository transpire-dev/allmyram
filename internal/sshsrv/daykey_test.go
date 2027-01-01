// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package sshsrv

import (
	"bytes"
	"crypto/rand"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"allmyram.org/internal/trust"
	"allmyram.org/internal/trust/trusttest"
)

// Keep the owner hybrid in both chains to isolate the cost of delegation.
func hybridOwnerDays(t testing.TB) (ssh.Signer, trust.DayKey, trust.DayKey) {
	t.Helper()
	priv, err := ssh.GenerateCompositeKey(ssh.KeyAlgoMLDSA87P384)
	if err != nil {
		t.Fatal(err)
	}
	owner, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	classic := newDayKey(t, trusttest.Ed25519Signer(t), now)
	if err := classic.Cert.SignCert(rand.Reader, owner); err != nil {
		t.Fatal(err)
	}
	hybrid := newDayKey(t, owner, now)
	if classic.Cert.Key.Type() != ssh.KeyAlgoED25519 || hybrid.Cert.Key.Type() != ssh.KeyAlgoMLDSA87P384 {
		t.Fatal("expected Ed25519 and hybrid day keys")
	}
	return owner, classic, hybrid
}

// A host issued under the previous day key must still accept a new client
// certificate, then present the renewed host certificate on the next dial.
func TestHybridDayKeyTransition(t *testing.T) {
	owner, classic, hybrid := hybridOwnerDays(t)
	for _, role := range []trust.Role{trust.RoleRunner, trust.RoleSink} {
		t.Run(string(role), func(t *testing.T) {
			r := newRigForDay(t, owner, classic, role, nil, nil)
			auth, _ := r.clientCert(hybrid, time.Now(), nil, nil)
			c := r.mustConnect(auth)
			host, err := hybrid.SignHost(r.hostKey.PublicKey(), runnerName, role, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			line := ssh.MarshalAuthorizedKey(host)
			if len(line) > maxHostCertBytes {
				t.Fatalf("host certificate needs %d bytes, limit %d", len(line), maxHostCertBytes)
			}
			if out, stderr, status := runIn(t, c, cmdRenewHostCert, line); status != 0 || out != "" || stderr != "" {
				t.Fatalf("renewal status %d, stdout %q, stderr %q", status, out, stderr)
			}
			var seen *ssh.Certificate
			next, err := r.dial(runnerName, trust.ClientPrincipal, auth, &seen)
			if err != nil {
				t.Fatal(err)
			}
			defer next.Close()
			if !bytes.Equal(seen.Marshal(), host.Marshal()) {
				t.Fatal("server did not present the renewed host certificate")
			}
			revoked := trust.NewRevocations(owner.PublicKey()).Marshal()
			if out, stderr, status := runIn(t, next, cmdTrustSync, revoked); status != 0 || !bytes.Equal([]byte(out), revoked) || stderr != "" {
				t.Fatalf("trust sync status %d, stdout %q, stderr %q", status, out, stderr)
			}
		})
	}
}

func BenchmarkDayKey(b *testing.B) {
	owner, classic, hybrid := hybridOwnerDays(b)
	client := trusttest.Ed25519Signer(b)
	approval, err := trust.SignApproval(owner, client.PublicKey())
	if err != nil {
		b.Fatal(err)
	}
	now := time.Now()
	for _, day := range []trust.DayKey{classic, hybrid} {
		b.Run(day.Cert.Key.Type(), func(b *testing.B) {
			r := newRigForDay(b, owner, day, trust.RoleRunner, nil, nil)
			cert, err := day.SignClient(client.PublicKey(), approval, now)
			if err != nil {
				b.Fatal(err)
			}
			auth := certSigner(b, client, cert)
			b.Run("SignClient", func(b *testing.B) {
				for b.Loop() {
					if _, err := day.SignClient(client.PublicKey(), approval, now); err != nil {
						b.Fatal(err)
					}
				}
			})
			b.Run("SignHost", func(b *testing.B) {
				for b.Loop() {
					if _, err := day.SignHost(r.hostKey.PublicKey(), runnerName, trust.RoleRunner, now); err != nil {
						b.Fatal(err)
					}
				}
			})
			b.Run("LoopbackSSH", func(b *testing.B) {
				for b.Loop() {
					c, err := r.connect(trust.ClientPrincipal, auth)
					if err != nil {
						b.Fatal(err)
					}
					c.Close()
				}
				b.ReportMetric(float64(len(day.Cert.Marshal())), "day-bytes")
				b.ReportMetric(float64(len(cert.Marshal())), "client-bytes")
				b.ReportMetric(float64(len(r.srv.hostCert.Marshal())), "host-bytes")
			})
		})
	}
}
