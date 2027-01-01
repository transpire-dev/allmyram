// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

// Package trusttest gives tests an in-process ssh-agent on a unix socket and
// small key helpers. Only tests import it.
package trusttest

import (
	"allmyram.org/internal/trust"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"errors"
	"net"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

// HybridSigner makes a disposable ML-DSA-87 and P-384 signer.
func HybridSigner(tb testing.TB) ssh.Signer {
	tb.Helper()
	priv, err := ssh.GenerateCompositeKey(ssh.KeyAlgoMLDSA87P384)
	if err != nil {
		tb.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		tb.Fatal(err)
	}
	return signer
}

// GenerateHybridKey writes a disposable OpenSSH hybrid key and its public key.
// These interoperability tests require both implementations of the algorithm.
func GenerateHybridKey(t *testing.T, path string) {
	t.Helper()
	keys, err := exec.CommandContext(t.Context(), "ssh", "-Q", "key").Output()
	if errors.Is(err, exec.ErrNotFound) || err == nil && !strings.Contains(string(keys), "ssh-mldsa87-p384\n") {
		t.Skip("requires OpenSSH with ssh-mldsa87-p384")
	}
	if err != nil {
		t.Fatal(err)
	}
	if out, err := exec.CommandContext(t.Context(), "ssh-keygen", "-q", "-t", "mldsa87-p384", "-N", "", "-f", path).CombinedOutput(); err != nil {
		t.Fatalf("ssh-keygen: %v: %s", err, out)
	}
}

// Agent is a real ssh-agent (agent.NewKeyring) served on a unix socket that
// counts the signing requests it receives.
type Agent struct {
	// Socket is the unix socket path to give to code under test.
	Socket string

	keyring agent.ExtendedAgent
	listed  []*agent.Key
	signs   atomic.Int64
	// refuseFrom, when positive, numbers the first signing request (counting
	// from 1) that the agent refuses, along with every later one.
	refuseFrom atomic.Int64
	// refuseLists makes the agent answer every request for its keys with a
	// failure.
	refuseLists atomic.Bool
}

// StartAgent serves a new keyring until the test ends. Optional public
// identities let it advertise keys the local SSH parser cannot load.
func StartAgent(tb testing.TB, listed ...*agent.Key) *Agent {
	tb.Helper()
	// macOS limits unix socket paths to about 104 bytes, which t.TempDir
	// often exceeds, so use a short directory.
	dir, err := os.MkdirTemp("", "agent")
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() { os.RemoveAll(dir) })
	a := &Agent{Socket: dir + "/s", keyring: agent.NewKeyring().(agent.ExtendedAgent), listed: listed}
	l, err := net.Listen("unix", a.Socket)
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				agent.ServeAgent(a, c)
			}()
		}
	}()
	return a
}

// Signs reports how many Sign and SignWithFlags requests the agent has served.
func (a *Agent) Signs() int { return int(a.signs.Load()) }

// AddKey adds a private key (such as *ecdsa.PrivateKey or ed25519.PrivateKey)
// to the agent and returns its public key.
func (a *Agent) AddKey(tb testing.TB, priv any) ssh.PublicKey {
	tb.Helper()
	if err := a.keyring.Add(agent.AddedKey{PrivateKey: priv}); err != nil {
		tb.Fatal(err)
	}
	s, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		tb.Fatal(err)
	}
	return s.PublicKey()
}

// AddP256Owner adds a fresh P-256 key to the agent and returns its public key.
func (a *Agent) AddP256Owner(tb testing.TB) ssh.PublicKey {
	tb.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		tb.Fatal(err)
	}
	return a.AddKey(tb, k)
}

// AddEd25519Owner adds a fresh ed25519 key to the agent and returns its
// public key.
func (a *Agent) AddEd25519Owner(tb testing.TB) ssh.PublicKey {
	tb.Helper()
	_, k, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		tb.Fatal(err)
	}
	return a.AddKey(tb, k)
}

// Ed25519Signer returns a fresh ed25519 key's signer.
func Ed25519Signer(tb testing.TB) ssh.Signer {
	tb.Helper()
	_, k, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		tb.Fatal(err)
	}
	s, err := ssh.NewSignerFromKey(k)
	if err != nil {
		tb.Fatal(err)
	}
	return s
}

func (a *Agent) List() ([]*agent.Key, error) {
	if a.refuseLists.Load() {
		return nil, errors.New("trusttest: listing refused")
	}
	keys, err := a.keyring.List()
	return append(keys, a.listed...), err
}

// RefuseLists makes the agent answer each request for its keys with a
// failure, as Hoard's does when it has the owner key's file but can't use
// the key just now.
func (a *Agent) RefuseLists() { a.refuseLists.Store(true) }

func (a *Agent) Add(k agent.AddedKey) error     { return a.keyring.Add(k) }
func (a *Agent) Remove(k ssh.PublicKey) error   { return a.keyring.Remove(k) }
func (a *Agent) RemoveAll() error               { return a.keyring.RemoveAll() }
func (a *Agent) Lock(p []byte) error            { return a.keyring.Lock(p) }
func (a *Agent) Unlock(p []byte) error          { return a.keyring.Unlock(p) }
func (a *Agent) Signers() ([]ssh.Signer, error) { return a.keyring.Signers() }
func (a *Agent) Extension(t string, c []byte) ([]byte, error) {
	return a.keyring.Extension(t, c)
}

// RefuseAfter lets the agent serve n more signing requests and refuses every
// later one, as when the owner cancels the approval. Refused requests still count
// in Signs.
func (a *Agent) RefuseAfter(n int) { a.refuseFrom.Store(a.signs.Load() + int64(n) + 1) }

// countSign counts a signing request and reports whether it is refused.
func (a *Agent) countSign() error {
	n := a.signs.Add(1)
	if from := a.refuseFrom.Load(); from > 0 && n >= from {
		return errors.New("trusttest: signing refused")
	}
	return nil
}

func (a *Agent) Sign(k ssh.PublicKey, data []byte) (*ssh.Signature, error) {
	if err := a.countSign(); err != nil {
		return nil, err
	}
	return a.keyring.Sign(k, data)
}

func (a *Agent) SignWithFlags(k ssh.PublicKey, data []byte, f agent.SignatureFlags) (*ssh.Signature, error) {
	if err := a.countSign(); err != nil {
		return nil, err
	}
	return a.keyring.SignWithFlags(k, data, f)
}

// DiscardStore keeps nothing: it satisfies sshsrv.Store for tests that do not
// look at what a server saves.
type DiscardStore struct{}

func (DiscardStore) SaveRevocations(*trust.Revocations) error { return nil }
func (DiscardStore) SaveHostCert(*ssh.Certificate) error      { return nil }
func (DiscardStore) SaveSinkRecord(trust.SinkRecord) error    { return nil }
