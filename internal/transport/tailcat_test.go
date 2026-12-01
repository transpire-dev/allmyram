// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package transport

import (
	"context"
	"errors"
	"io/fs"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"tailscale.com/types/key"
)

// stubConn is a net.Conn that only knows its remote address.
type stubConn struct {
	net.Conn
	remote net.Addr
}

func (c stubConn) RemoteAddr() net.Addr { return c.remote }

func TestPeerIs(t *testing.T) {
	k1, k2 := key.NewNode().Public(), key.NewNode().Public()
	c := stubConn{remote: net.TCPAddrFromAddrPort(netip.AddrPortFrom(NodeAddr(k1), 40000))}
	if !PeerIs(c, k1) {
		t.Error("PeerIs(conn from k1, k1) = false")
	}
	if PeerIs(c, k2) {
		t.Error("PeerIs(conn from k1, k2) = true")
	}
}

func someone() []key.NodePublic { return []key.NodePublic{key.NewNode().Public()} }

func TestListenRefusesEmptyAllowList(t *testing.T) {
	_, err := Listen(context.Background(), filepath.Join(t.TempDir(), "k"), nil, nil)
	if err == nil || !strings.Contains(err.Error(), "empty allow list") {
		t.Errorf("err = %v", err)
	}
}

func TestListenRefusesKeyFileWiderThan0600(t *testing.T) {
	path := filepath.Join(t.TempDir(), "k")
	if err := os.WriteFile(path, []byte(`{}`), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := Listen(context.Background(), path, someone(), nil)
	if err == nil || !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), "0644") {
		t.Errorf("err = %v", err)
	}
	if _, err := DialPort(context.Background(), "tcx", SSHPort, path, nil); err == nil || !strings.Contains(err.Error(), "0644") {
		t.Errorf("Dial err = %v", err)
	}
}

func TestListenRefusesKeyFileWithoutPresharedKey(t *testing.T) {
	path := filepath.Join(t.TempDir(), "k")
	k := key.NewNode()
	text, _ := k.MarshalText()
	body := `{"Private":"` + string(text) + `","Region":{"RegionID":1,"RegionCode":"x","Nodes":[]}}`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := Listen(context.Background(), path, someone(), nil)
	if err == nil || !strings.Contains(err.Error(), "incomplete") {
		t.Errorf("err = %v", err)
	}
}

// Dial must never make an identity: a new one is in no runner's allow list,
// and every connection would then fail as if the runner were down.
func TestDialNeverCreatesClientIdentity(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tailcat.json")
	if _, err := DialPort(context.Background(), "tcx", SSHPort, path, nil); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Dial err = %v, want one that says the identity does not exist", err)
	}
	if _, err := LoadClientPublicKey(path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("LoadClientPublicKey err = %v, want not-exist", err)
	}
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("an identity was created: %v", err)
	}
}

// Two `allmyram client-key`s racing to make the identity must agree on one.
func TestClientPublicKeyConcurrentCreate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tailcat.json")
	const n = 16
	keys := make([]key.NodePublic, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() { keys[i], errs[i] = ClientPublicKey(path) })
	}
	wg.Wait()
	for i := range n {
		if errs[i] != nil {
			t.Fatalf("call %d: %v", i, errs[i])
		}
		if keys[i] != keys[0] {
			t.Fatalf("call %d got %v, call 0 got %v", i, keys[i], keys[0])
		}
	}
	if k, err := LoadClientPublicKey(path); err != nil || k != keys[0] {
		t.Errorf("stored identity %v, %v; want %v", k, err, keys[0])
	}
}
