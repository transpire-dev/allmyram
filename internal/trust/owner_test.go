// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package trust_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"

	"allmyram.org/internal/trust"
	"allmyram.org/internal/trust/trusttest"
)

func TestOwnerSignerVerifies(t *testing.T) {
	ag := trusttest.StartAgent(t)
	pub := ag.AddP256Owner(t)
	o, err := trust.ConnectOwner(ag.Socket, pub)
	must(t, err)
	defer o.Close()

	day, _, err := trust.NewDayKey(o.Signer(), t0)
	must(t, err)
	must(t, trust.CheckDayCert(pub, day.Cert, t0))
	if ag.Signs() != 1 {
		t.Errorf("agent signed %d times, want 1", ag.Signs())
	}
}

func TestOwnerMissingFromAgent(t *testing.T) {
	ag := trusttest.StartAgent(t)
	ag.AddP256Owner(t)
	other := trusttest.Ed25519Signer(t).PublicKey()
	_, err := trust.ConnectOwner(ag.Socket, other)
	if !errors.Is(err, trust.ErrOwnerKeyMissing) {
		t.Fatalf("err = %v, want trust.ErrOwnerKeyMissing", err)
	}
}

func TestOwnerBadSocket(t *testing.T) {
	pub := trusttest.Ed25519Signer(t).PublicKey()
	if _, err := trust.ConnectOwner(t.TempDir()+"/none", pub); err == nil {
		t.Fatal("connected to a socket that does not exist")
	}
	if _, err := trust.AgentHasKey(context.Background(), t.TempDir()+"/none", pub); err == nil {
		t.Fatal("AgentHasKey reached a socket that does not exist")
	}
	if _, err := trust.AgentKeys(context.Background(), t.TempDir()+"/none"); err == nil {
		t.Fatal("AgentKeys reached a socket that does not exist")
	}
}

func TestAgentHasKeyNeverSigns(t *testing.T) {
	ag := trusttest.StartAgent(t)
	pub := ag.AddP256Owner(t)
	other := trusttest.Ed25519Signer(t).PublicKey()

	has, err := trust.AgentHasKey(context.Background(), ag.Socket, pub)
	must(t, err)
	if !has {
		t.Error("AgentHasKey = false for a key in the agent")
	}
	has, err = trust.AgentHasKey(context.Background(), ag.Socket, other)
	must(t, err)
	if has {
		t.Error("AgentHasKey = true for a key not in the agent")
	}
	keys, err := trust.AgentKeys(context.Background(), ag.Socket)
	must(t, err)
	if len(keys) != 1 || string(keys[0].Marshal()) != string(pub.Marshal()) {
		t.Errorf("AgentKeys = %v, want just the owner key", keys)
	}
	if ag.Signs() != 0 {
		t.Errorf("agent signed %d times, want 0", ag.Signs())
	}
}

func TestEd25519Owner(t *testing.T) {
	ag := trusttest.StartAgent(t)
	pub := ag.AddEd25519Owner(t)
	o, err := trust.ConnectOwner(ag.Socket, pub)
	must(t, err)
	defer o.Close()

	day, _, err := trust.NewDayKey(o.Signer(), t0)
	must(t, err)
	must(t, trust.CheckDayCert(pub, day.Cert, t0))

	client := trusttest.Ed25519Signer(t).PublicKey()
	approval, err := trust.SignApproval(o.Signer(), client)
	must(t, err)
	cert, err := day.SignClient(client, approval, t0)
	must(t, err)
	if _, err := trust.CheckClientCert(pub, cert, t0, nil); err != nil {
		t.Fatal(err)
	}
}

// silentAgent serves a unix socket that reads requests and never answers,
// until the test ends. asked receives once, when the first request arrives.
func silentAgent(t *testing.T) (socket string, asked <-chan struct{}) {
	t.Helper()
	// macOS limits unix socket paths to about 104 bytes, which t.TempDir
	// often exceeds, so use a short directory.
	dir, err := os.MkdirTemp("", "agent")
	must(t, err)
	t.Cleanup(func() { os.RemoveAll(dir) })
	socket = filepath.Join(dir, "s")
	ln, err := net.Listen("unix", socket)
	must(t, err)
	done := make(chan struct{})
	t.Cleanup(func() { close(done); ln.Close() })
	got := make(chan struct{}, 1)
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			// Hang up when the test ends, so a client still stuck is freed.
			go func() { <-done; conn.Close() }()
			go func() {
				buf := make([]byte, 1)
				if _, err := conn.Read(buf); err != nil {
					return
				}
				select {
				case got <- struct{}{}:
				default:
				}
				io.Copy(io.Discard, conn)
			}()
		}
	}()
	return socket, got
}

// An agent that accepts the connection and never answers holds AgentKeys
// only until the caller's deadline.
func TestAgentKeysGivesUpAtTheDeadline(t *testing.T) {
	socket, _ := silentAgent(t)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := trust.AgentKeys(ctx, socket)
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("AgentKeys took %v", elapsed)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("AgentKeys = %v, want an error wrapping context.DeadlineExceeded", err)
	}
}

// Cancelling a context that has no deadline ends a listing the agent never
// answers.
func TestAgentKeysGivesUpWhenCancelled(t *testing.T) {
	socket, asked := silentAgent(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := make(chan error, 1)
	go func() {
		_, err := trust.AgentKeys(ctx, socket)
		result <- err
	}()
	select {
	case <-asked:
	case <-time.After(5 * time.Second):
		t.Fatal("AgentKeys never sent its request")
	}
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("AgentKeys = %v, want an error wrapping context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("AgentKeys did not return within 2s of the cancel")
	}
}

// With a deadline set, a working agent still lists its keys.
func TestAgentKeysWithADeadline(t *testing.T) {
	ag := trusttest.StartAgent(t)
	pub := ag.AddP256Owner(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	keys, err := trust.AgentKeys(ctx, ag.Socket)
	must(t, err)
	if len(keys) != 1 || string(keys[0].Marshal()) != string(pub.Marshal()) {
		t.Errorf("AgentKeys = %v, want just the owner key", keys)
	}
}

// A listing that outlasts ConnectOwnerWithin's wait fails with a timeout
// instead of waiting for ever.
func TestConnectOwnerWithinGivesUpOnASilentAgent(t *testing.T) {
	socket, _ := silentAgent(t)
	pub := trusttest.Ed25519Signer(t).PublicKey()
	began := time.Now()
	done := make(chan error, 1)
	go func() {
		_, err := trust.ConnectOwnerWithin(socket, pub, 200*time.Millisecond)
		done <- err
	}()
	var err error
	select {
	case err = <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("still waiting after 10s: the listing has no deadline")
	}
	if !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("err = %v, want a timeout", err)
	}
	if took := time.Since(began); took > 5*time.Second {
		t.Errorf("gave up after %v", took)
	}
}

// slowSigner is an agent whose signing takes a while, as the owner answering
// a prompt does.
type slowSigner struct {
	agent.ExtendedAgent
	delay time.Duration
}

func (s slowSigner) Sign(k ssh.PublicKey, data []byte) (*ssh.Signature, error) {
	time.Sleep(s.delay)
	return s.ExtendedAgent.Sign(k, data)
}

func (s slowSigner) SignWithFlags(k ssh.PublicKey, data []byte, f agent.SignatureFlags) (*ssh.Signature, error) {
	time.Sleep(s.delay)
	return s.ExtendedAgent.SignWithFlags(k, data, f)
}

// The wait bounds the listing only: a signature may take as long as the owner
// needs.
func TestConnectOwnerWithinDoesNotBoundSigning(t *testing.T) {
	dir, err := os.MkdirTemp("", "agent")
	must(t, err)
	t.Cleanup(func() { os.RemoveAll(dir) })
	socket := filepath.Join(dir, "s")
	ln, err := net.Listen("unix", socket)
	must(t, err)
	t.Cleanup(func() { ln.Close() })
	keyring := agent.NewKeyring().(agent.ExtendedAgent)
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	must(t, err)
	must(t, keyring.Add(agent.AddedKey{PrivateKey: k}))
	signer, err := ssh.NewSignerFromKey(k)
	must(t, err)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() { defer c.Close(); agent.ServeAgent(slowSigner{keyring, 600 * time.Millisecond}, c) }()
		}
	}()
	o, err := trust.ConnectOwnerWithin(socket, signer.PublicKey(), 200*time.Millisecond)
	must(t, err)
	defer o.Close()
	if _, err := o.Signer().Sign(nil, []byte("data")); err != nil {
		t.Fatalf("signing after the listing wait: %v", err)
	}
}

// An agent that hangs up is not a timeout, however late the caller looks.
func TestConnectOwnerWithinKeepsOtherErrors(t *testing.T) {
	dir, err := os.MkdirTemp("", "agent")
	must(t, err)
	t.Cleanup(func() { os.RemoveAll(dir) })
	socket := filepath.Join(dir, "s")
	ln, err := net.Listen("unix", socket)
	must(t, err)
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	pub := trusttest.Ed25519Signer(t).PublicKey()
	_, err = trust.ConnectOwnerWithin(socket, pub, 5*time.Second)
	if err == nil || errors.Is(err, os.ErrDeadlineExceeded) {
		t.Errorf("err = %v, want the hang-up, not a timeout", err)
	}
}

// An agent that answers a request for its keys with a failure is told
// apart from one that lacks the key: Hoard's does that when it has the
// owner key but can't use it just now.
func TestAnAgentThatRefusesToListIsNotMissingTheKey(t *testing.T) {
	ag := trusttest.StartAgent(t)
	pub := ag.AddP256Owner(t)
	ag.RefuseLists()
	_, err := trust.ConnectOwnerWithin(ag.Socket, pub, 5*time.Second)
	if !errors.Is(err, trust.ErrAgentRefusedList) || errors.Is(err, trust.ErrOwnerKeyMissing) {
		t.Errorf("ConnectOwnerWithin = %v, want ErrAgentRefusedList", err)
	}
	_, err = trust.AgentKeys(context.Background(), ag.Socket)
	if !errors.Is(err, trust.ErrAgentRefusedList) {
		t.Errorf("AgentKeys = %v, want ErrAgentRefusedList", err)
	}
}
