package trust

import (
	"errors"
	"testing"

	"allmyram/internal/trust/trusttest"
)

func TestOwnerSignerVerifies(t *testing.T) {
	ag := trusttest.StartAgent(t)
	pub := ag.AddP256Owner(t)
	o, err := ConnectOwner(ag.Socket, pub)
	must(t, err)
	defer o.Close()

	day, _, err := NewDayKey(o.Signer(), t0)
	must(t, err)
	must(t, CheckDayCert(pub, day.Cert, t0))
	if ag.Signs() != 1 {
		t.Errorf("agent signed %d times, want 1", ag.Signs())
	}
}

func TestOwnerMissingFromAgent(t *testing.T) {
	ag := trusttest.StartAgent(t)
	ag.AddP256Owner(t)
	other := trusttest.Ed25519Signer(t).PublicKey()
	_, err := ConnectOwner(ag.Socket, other)
	if !errors.Is(err, ErrOwnerKeyMissing) {
		t.Fatalf("err = %v, want ErrOwnerKeyMissing", err)
	}
}

func TestOwnerBadSocket(t *testing.T) {
	pub := trusttest.Ed25519Signer(t).PublicKey()
	if _, err := ConnectOwner(t.TempDir()+"/none", pub); err == nil {
		t.Fatal("connected to a socket that does not exist")
	}
	if _, err := AgentHasKey(t.TempDir()+"/none", pub); err == nil {
		t.Fatal("AgentHasKey reached a socket that does not exist")
	}
	if _, err := AgentKeys(t.TempDir() + "/none"); err == nil {
		t.Fatal("AgentKeys reached a socket that does not exist")
	}
}

func TestOwnerRejectsBadAgentSignature(t *testing.T) {
	owner := trusttest.Ed25519Signer(t).PublicKey()
	liar := trusttest.Ed25519Signer(t) // signs fine, but not as owner
	o := newOwner(owner, liar, nil)
	if _, err := o.Signer().Sign(nil, []byte("data")); err == nil {
		t.Fatal("a signature that does not verify under the owner key was accepted")
	}
}

func TestAgentHasKeyNeverSigns(t *testing.T) {
	ag := trusttest.StartAgent(t)
	pub := ag.AddP256Owner(t)
	other := trusttest.Ed25519Signer(t).PublicKey()

	has, err := AgentHasKey(ag.Socket, pub)
	must(t, err)
	if !has {
		t.Error("AgentHasKey = false for a key in the agent")
	}
	has, err = AgentHasKey(ag.Socket, other)
	must(t, err)
	if has {
		t.Error("AgentHasKey = true for a key not in the agent")
	}
	keys, err := AgentKeys(ag.Socket)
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
	o, err := ConnectOwner(ag.Socket, pub)
	must(t, err)
	defer o.Close()

	day, _, err := NewDayKey(o.Signer(), t0)
	must(t, err)
	must(t, CheckDayCert(pub, day.Cert, t0))

	client := trusttest.Ed25519Signer(t).PublicKey()
	approval, err := SignApproval(o.Signer(), client)
	must(t, err)
	cert, err := day.SignClient(client, approval, t0)
	must(t, err)
	if _, err := CheckClientCert(pub, cert, t0, nil); err != nil {
		t.Fatal(err)
	}
}
