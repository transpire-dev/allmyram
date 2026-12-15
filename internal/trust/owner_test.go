// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package trust_test

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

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

// An agent that accepts the connection and never answers holds AgentKeys
// only until the caller's deadline.
func TestAgentKeysGivesUpAtTheDeadline(t *testing.T) {
	// macOS limits unix socket paths to about 104 bytes, which t.TempDir
	// often exceeds, so use a short directory.
	dir, err := os.MkdirTemp("", "agent")
	must(t, err)
	t.Cleanup(func() { os.RemoveAll(dir) })
	socket := filepath.Join(dir, "s")
	ln, err := net.Listen("unix", socket)
	must(t, err)
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			// Read the request and never answer, until the client hangs up.
			go func() {
				defer conn.Close()
				io.Copy(io.Discard, conn)
			}()
		}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err = trust.AgentKeys(ctx, socket)
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("AgentKeys took %v", elapsed)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("AgentKeys = %v, want an error wrapping context.DeadlineExceeded", err)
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
