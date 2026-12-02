// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package trust_test

import (
	"allmyram.org/internal/trust"
	"errors"
	"testing"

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
	if _, err := trust.AgentHasKey(t.TempDir()+"/none", pub); err == nil {
		t.Fatal("AgentHasKey reached a socket that does not exist")
	}
	if _, err := trust.AgentKeys(t.TempDir() + "/none"); err == nil {
		t.Fatal("AgentKeys reached a socket that does not exist")
	}
}

func TestAgentHasKeyNeverSigns(t *testing.T) {
	ag := trusttest.StartAgent(t)
	pub := ag.AddP256Owner(t)
	other := trusttest.Ed25519Signer(t).PublicKey()

	has, err := trust.AgentHasKey(ag.Socket, pub)
	must(t, err)
	if !has {
		t.Error("AgentHasKey = false for a key in the agent")
	}
	has, err = trust.AgentHasKey(ag.Socket, other)
	must(t, err)
	if has {
		t.Error("AgentHasKey = true for a key not in the agent")
	}
	keys, err := trust.AgentKeys(ag.Socket)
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
