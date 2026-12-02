// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package client

import (
	"context"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"tailscale.com/types/key"

	"allmyram.org/internal/laptopdir"
	"allmyram.org/internal/sshsrv"
	"allmyram.org/internal/trust"
)

// serveSink serves, on loopback, an sshsrv in role sink named name, with a
// host certificate from the rig's day key, and returns its address, its
// host key and its store.
func (g *rig) serveSink(name string) (string, ssh.PublicKey, *recordingStore) {
	g.t.Helper()
	hostKey := newSigner(g.t)
	cert, err := g.day.SignHost(hostKey.PublicKey(), name, trust.RoleSink, time.Now())
	if err != nil {
		g.t.Fatal(err)
	}
	store := &recordingStore{}
	srv, err := sshsrv.NewServer(sshsrv.Config{
		Role: trust.RoleSink, Name: name, Owner: g.owner.PublicKey(), HostKey: hostKey, HostCert: cert,
		Revocations: trust.NewRevocations(g.owner.PublicKey()), Store: store,
	})
	if err != nil {
		g.t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		g.t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	var served sync.WaitGroup
	g.t.Cleanup(func() {
		ln.Close()
		cancel()
		served.Wait()
	})
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			served.Add(1)
			go func() {
				defer served.Done()
				srv.ServeConn(ctx, c)
			}()
		}
	}()
	return ln.Addr().String(), hostKey.PublicKey(), store
}

// A client finds a sink in client.json's sinks and checks its host
// certificate as a sink's, renewing it in that role; the same sink listed as
// a runner fails the host check.
func TestClientLoadsSinkWithSinkRole(t *testing.T) {
	g := newRig(t)
	addr, hostKey, store := g.serveSink("collector")
	hostLine := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(hostKey)))
	err := g.laptop().UpdateConfig(func(c *laptopdir.Config) error {
		return c.AddSink("collector", laptopdir.SinkEntry{Address: addr, HostKey: hostLine, ClientNodeKey: key.NewNode().Public().String()})
	})
	if err != nil {
		t.Fatal(err)
	}

	var signedAs []trust.Role
	signHost := func(k ssh.PublicKey, name string, role trust.Role) (*ssh.Certificate, error) {
		signedAs = append(signedAs, role)
		return g.day.SignHost(k, name, role, time.Now().Add(time.Minute))
	}
	var warn strings.Builder
	c := g.clientWith("collector", Options{SignHost: signHost, Warn: &warn})
	if err := c.RenewHostCert(context.Background()); err != nil {
		t.Fatalf("renewing the sink's host certificate: %v", err)
	}
	if warn.Len() != 0 {
		t.Errorf("warnings: %s", warn.String())
	}
	if len(signedAs) != 1 || signedAs[0] != trust.RoleSink {
		t.Errorf("SignHost was asked for roles %v, want [sink]", signedAs)
	}
	store.mu.Lock()
	renewed := len(store.hostCerts)
	store.mu.Unlock()
	if renewed != 1 {
		t.Errorf("the sink saved %d host certificates, want the renewal", renewed)
	}

	// The same sink named as a runner.
	err = g.laptop().UpdateConfig(func(c *laptopdir.Config) error {
		delete(c.Sinks, "collector")
		return c.AddRunner("collector", laptopdir.RunnerEntry{Address: addr, HostKey: hostLine})
	})
	if err != nil {
		t.Fatal(err)
	}
	err = g.clientWith("collector", Options{}).SyncTrust(context.Background())
	if err == nil || !strings.Contains(err.Error(), "role") {
		t.Fatalf("a sink listed as a runner: %v, want a host check failure over its role", err)
	}
}

// A name listed as both a runner and a sink, which AddRunner and AddSink
// never write, is refused rather than guessed at.
func TestClientLoadRefusesNameInBothKinds(t *testing.T) {
	g := newRig(t)
	err := g.laptop().UpdateConfig(func(c *laptopdir.Config) error {
		c.Sinks = map[string]laptopdir.SinkEntry{runnerName: {Address: "127.0.0.1:1", HostKey: "x", ClientNodeKey: "y"}}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Load(g.configPath, runnerName, Options{Dial: g.dial}); err == nil || !strings.Contains(err.Error(), "both") {
		t.Fatalf("Load = %v, want a refusal of a name that is both a runner and a sink", err)
	}
}

// SendRunnerList is for a sink only, and refuses a list over what the sink
// takes; neither dials.
func TestSendRunnerListRefusals(t *testing.T) {
	g := newRig(t)
	addr, hostKey, _ := g.serveSink("collector")
	err := g.laptop().UpdateConfig(func(c *laptopdir.Config) error {
		return c.AddSink("collector", laptopdir.SinkEntry{
			Address: addr, HostKey: strings.TrimSpace(string(ssh.MarshalAuthorizedKey(hostKey))), ClientNodeKey: key.NewNode().Public().String(),
		})
	})
	if err != nil {
		t.Fatal(err)
	}

	err = g.clientWith(runnerName, Options{}).SendRunnerList(context.Background(), nil)
	if err == nil || !strings.Contains(err.Error(), "not a sink") {
		t.Errorf("SendRunnerList to a runner = %v, want a refusal", err)
	}
	big := []ListedRunner{{Name: "a", Address: strings.Repeat("x", maxRunnerList)}}
	err = g.clientWith("collector", Options{}).SendRunnerList(context.Background(), big)
	if err == nil || !strings.Contains(err.Error(), "more than") {
		t.Errorf("SendRunnerList of %d bytes = %v, want a refusal", maxRunnerList, err)
	}
	if n := g.dials.Load(); n != 0 {
		t.Errorf("dialled %d times, want none", n)
	}
}

// Errors about a sink call it a sink.
func TestSinkErrorsNameASink(t *testing.T) {
	g := newRig(t)
	addr, _, _ := g.serveSink("collector")
	otherKey := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(newSigner(t).PublicKey())))
	for name, entry := range map[string]laptopdir.SinkEntry{
		// A port nothing listens on, held by a listener closed at once.
		`could not reach sink "collector"`: {Address: closedAddr(t), HostKey: otherKey},
		// The sink's certificate does not certify the pinned host key.
		`sink "collector" failed its host check`: {Address: addr, HostKey: otherKey},
	} {
		err := g.laptop().UpdateConfig(func(c *laptopdir.Config) error {
			delete(c.Sinks, "collector")
			entry.ClientNodeKey = key.NewNode().Public().String()
			return c.AddSink("collector", entry)
		})
		if err != nil {
			t.Fatal(err)
		}
		err = g.clientWith("collector", Options{}).SyncTrust(context.Background())
		if err == nil || !strings.Contains(err.Error(), name) || strings.Contains(err.Error(), "runner") {
			t.Errorf("SyncTrust = %v, want an error saying %s and never runner", err, name)
		}
	}
}

// closedAddr returns a loopback address nothing listens on.
func closedAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	return addr
}
