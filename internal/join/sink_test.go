// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package join

import (
	"context"
	"crypto/rand"
	"errors"
	"net"
	"net/netip"
	"strings"
	"testing"
	"time"

	"allmyram.org/internal/trust"

	"golang.org/x/crypto/ssh"
	"tailscale.com/types/key"
)

// asSink makes the rig's member a sink with a lasting client key, answering
// a sink invite from a laptop that sends no tailnet peer.
func (r *rig) asSink() key.NodePublic {
	client := key.NewNode().Public()
	r.params.Role = trust.RoleSink
	r.params.ClientNodeKey = client
	r.hello.Role = trust.RoleSink
	r.hello.TailnetPeer = netip.Addr{}
	return client
}

func TestSinkJoin(t *testing.T) {
	r := newRig(t)
	client := r.asSink()
	o := r.run(nil)
	if o.laptopErr != nil || o.runnerErr != nil {
		t.Fatalf("laptop: %v; sink: %v", o.laptopErr, o.runnerErr)
	}
	if len(r.approved) != 1 || r.approved[0].Role != trust.RoleSink || r.approved[0].ClientNodeKey != client {
		t.Fatalf("the owner was asked about %+v, want a sink with client key %s", r.approved, client)
	}
	p := o.pending
	if p.Role != trust.RoleSink || p.ClientNodeKey != client || p.ClientNodeKey == r.params.NodeKey {
		t.Fatalf("pending %+v, want role sink and the sink's lasting client key %s", p, client)
	}
	if len(r.committed) != 1 || r.committed[0].Role != trust.RoleSink || r.committed[0].ClientNodeKey != client {
		t.Fatalf("committed %+v", r.committed)
	}
	if len(r.saved) != 1 {
		t.Fatalf("saved %d times, want 1", len(r.saved))
	}
	s := r.saved[0]
	host := r.params.HostKey.PublicKey()
	if err := trust.CheckHostCert(r.owner.PublicKey(), s.HostCert, time.Now(), trust.HostCheck{Name: "smaug", HostKey: host, Role: trust.RoleSink}); err != nil {
		t.Fatalf("saved host certificate as a sink's: %v", err)
	}
	if err := trust.CheckHostCert(r.owner.PublicKey(), s.HostCert, time.Now(), trust.HostCheck{Name: "smaug", HostKey: host, Role: trust.RoleRunner}); err == nil {
		t.Fatal("the sink's host certificate passes as a runner's")
	}
	tf, err := VerifyBundle(r.inv, s.Bundle, "smaug", host, trust.RoleSink)
	if err != nil {
		t.Fatalf("saved bundle: %v", err)
	}
	if tf.EgressCheckTailnetPeer != "" || len(tf.Allowed) != 1 || tf.Allowed[0] != r.hello.NodeKey.String() {
		t.Fatalf("sink bundle %+v, want no tailnet peer and the laptop's node key allowed", tf)
	}
	if _, err := VerifyBundle(r.inv, s.Bundle, "smaug", host, trust.RoleRunner); err == nil {
		t.Fatal("the sink's bundle verifies as a runner's")
	}
}

// A runner answering a sink invite, and a sink answering a runner invite,
// are refused before the owner is asked, and nothing is written on either
// side.
func TestRoleMismatchRefused(t *testing.T) {
	t.Run("runner answers a sink invite", func(t *testing.T) {
		r := newRig(t)
		r.hello.Role = trust.RoleSink
		o := r.run(nil)
		if !errors.Is(o.laptopErr, ErrRoleMismatch) || !strings.Contains(o.laptopErr.Error(), "a runner answered an invite for a sink") {
			t.Fatalf("laptop: %v, want ErrRoleMismatch naming both roles", o.laptopErr)
		}
		if !errors.Is(o.runnerErr, ErrLaptopRefusedRole) {
			t.Fatalf("runner: %v, want ErrLaptopRefusedRole", o.runnerErr)
		}
		if len(r.approved) != 0 || len(r.shown) != 0 {
			t.Fatal("the owner was asked, or a fingerprint shown")
		}
		r.noWrites()
	})
	t.Run("sink answers a runner invite", func(t *testing.T) {
		r := newRig(t)
		r.asSink()
		r.hello.Role = trust.RoleRunner
		r.hello.TailnetPeer = netip.MustParseAddr("100.64.1.2")
		o := r.run(nil)
		if !errors.Is(o.laptopErr, ErrRoleMismatch) || !errors.Is(o.runnerErr, ErrLaptopRefusedRole) {
			t.Fatalf("laptop: %v; sink: %v", o.laptopErr, o.runnerErr)
		}
		r.noWrites()
	})
}

// A sink's hello must carry a lasting client key, and a runner's none.
func TestHelloClientNodeKeyFollowsRole(t *testing.T) {
	r := newRig(t)
	r.params.ClientNodeKey = key.NewNode().Public()
	if o := r.run(nil); o.runnerErr == nil || !strings.Contains(o.runnerErr.Error(), "client node key") {
		t.Fatalf("a runner with a client node key: %v", o.runnerErr)
	}
	r = newRig(t)
	r.asSink()
	r.params.ClientNodeKey = key.NodePublic{}
	if o := r.run(nil); o.runnerErr == nil || !strings.Contains(o.runnerErr.Error(), "client node key") {
		t.Fatalf("a sink without a client node key: %v", o.runnerErr)
	}

	// The laptop refuses the same from a member that sends it anyway.
	r = newRig(t)
	r.asSink()
	o := r.run(func(dir string, i int, f []byte) []byte {
		if dir != "runner->laptop" || i != 0 {
			return f
		}
		var m runnerHelloMsg
		unmarshalT(t, f, &m)
		var b runnerHelloBody
		unmarshalT(t, m.Body, &b)
		b.ClientNodeKey = ""
		m.Body = marshalT(t, b)
		sig, err := r.params.HostKey.Sign(rand.Reader, runnerHelloSigned(m.Body))
		if err != nil {
			t.Fatal(err)
		}
		m.Sig = ssh.Marshal(sig)
		return marshalT(t, m)
	})
	if o.laptopErr == nil || !strings.Contains(o.laptopErr.Error(), "client node key") {
		t.Fatalf("laptop: %v, want a refusal of a sink hello without a client node key", o.laptopErr)
	}
	r.noWrites()
}

func TestSinkBundleNeedsNoEgressPeer(t *testing.T) {
	inv, priv := testInvite(t)
	b, host := testBundle(t)
	b.Role = trust.RoleSink
	b.Trust.EgressCheckTailnetPeer = ""
	data, err := SignBundle(priv, b)
	if err != nil {
		t.Fatalf("a sink bundle without a tailnet peer: %v", err)
	}
	if _, err := VerifyBundle(inv, data, "smaug", host, trust.RoleSink); err != nil {
		t.Fatal(err)
	}
	b.Trust.EgressCheckTailnetPeer = "100.64.1.2"
	if _, err := SignBundle(priv, b); err == nil || !strings.Contains(err.Error(), "egress_check_tailnet_peer") {
		t.Fatalf("a sink bundle with a tailnet peer: %v, want a refusal", err)
	}
}

func TestRunnerBundleStillNeedsEgressPeer(t *testing.T) {
	_, priv := testInvite(t)
	b, _ := testBundle(t)
	b.Trust.EgressCheckTailnetPeer = ""
	if _, err := SignBundle(priv, b); err == nil || !strings.Contains(err.Error(), "egress_check_tailnet_peer") {
		t.Fatalf("a runner bundle without a tailnet peer: %v, want a refusal", err)
	}
	b.Role = ""
	b.Trust.EgressCheckTailnetPeer = "100.64.1.2"
	if _, err := SignBundle(priv, b); err == nil || !strings.Contains(err.Error(), "role") {
		t.Fatalf("a bundle with no role: %v, want a refusal", err)
	}
}

// A runner invite needs the laptop's tailnet peer for the runner's egress
// self-check: RunLaptop refuses to start without one, before it sends
// anything. A sink invite needs none (TestSinkJoin).
func TestRunnerInviteNeedsTailnetPeer(t *testing.T) {
	r := newRig(t)
	r.hello.TailnetPeer = netip.Addr{}
	laptopConn, runnerConn := net.Pipe()
	defer runnerConn.Close()
	defer laptopConn.Close()
	_, err := RunLaptop(context.Background(), laptopConn, r.peer, r.inv, r.signPriv, r.hello, r.hooks())
	if err == nil || !strings.Contains(err.Error(), "for a runner needs a tailnet peer") {
		t.Fatalf("RunLaptop = %v, want a refusal of a runner invite without a tailnet peer", err)
	}
	if len(r.replacementAsked) != 0 || len(r.approved) != 0 {
		t.Fatal("a hook was called")
	}
}
