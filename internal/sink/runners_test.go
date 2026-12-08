// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package sink

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tailscale/tailcat"
	"tailscale.com/types/key"

	"allmyram.org/internal/otlplink"
)

// testAddr is a tailcat address that parses; nothing listens at it.
func testAddr(t *testing.T) string {
	t.Helper()
	ci := &tailcat.ConnInfo{
		ServerPublic:      tailcat.NodePublic{NodePublic: key.NewNode().Public()},
		ServerDiscoPublic: tailcat.DiscoPublic{DiscoPublic: key.NewDisco().Public()},
		PresharedKey:      tailcat.NewPresharedKey(),
		RegionID:          1,
	}
	return string(ci.Addr())
}

func TestRunnersRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "runners.json")
	rs, err := LoadRunners(path)
	if err != nil || len(rs) != 0 {
		t.Fatalf("LoadRunners of a missing file = %v, %v; want an empty list", rs, err)
	}
	want := []RunnerEntry{{Name: "a", Address: testAddr(t)}, {Name: "b", Address: testAddr(t)}}
	if err := SaveRunners(path, want); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("runners.json mode %v, want 0600: addresses are secrets", info.Mode().Perm())
	}
	got, err := LoadRunners(path)
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("LoadRunners = %v, %v; want %v", got, err, want)
	}
}

func TestParseRunnersRefusals(t *testing.T) {
	addr, addr2 := testAddr(t), testAddr(t)
	for _, tc := range []struct{ name, json, want string }{
		{"bad address", `[{"name":"a","address":"not-an-address"}]`, `runner "a": address`},
		{"empty name", `[{"name":"","address":"` + addr + `"}]`, "has no name"},
		{"duplicate name", `[{"name":"a","address":"` + addr + `"},{"name":"a","address":"` + addr2 + `"}]`, `"a" is listed twice`},
		{"duplicate address", `[{"name":"a","address":"` + addr + `"},{"name":"b","address":"` + addr + `"}]`, `runners "a" and "b" have the same address`},
		{"unknown field", `[{"name":"a","address":"` + addr + `","port":1}]`, "unknown field"},
		{"names the version", `[{"name":"a","address":"` + addr + `","port":1}]`, "can't read the runner list"},
		{"not a list", `{"name":"a"}`, "cannot unmarshal"},
		{"trailing data", `[] []`, "after the list"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseRunners([]byte(tc.json))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("ParseRunners(%s) = %v, want an error containing %q", tc.json, err, tc.want)
			}
			// No error repeats an address from the list, valid or not.
			for _, a := range []string{addr, addr2, "not-an-address"} {
				if strings.Contains(err.Error(), a) {
					t.Errorf("the error %q holds the runner address %q", err, a)
				}
			}
		})
	}
	rs, err := ParseRunners([]byte(`[]`))
	if err != nil || len(rs) != 0 {
		t.Errorf("ParseRunners([]) = %v, %v; want an empty list", rs, err)
	}
}

// fakeRunner is a runner's side of the link on loopback: it attaches each
// connection the sink opens to its exporter.
type fakeRunner struct {
	ln       net.Listener
	exporter *otlplink.Exporter
	accepted chan struct{}
}

func startFakeRunner(t *testing.T) *fakeRunner {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	r := &fakeRunner{ln: ln, exporter: otlplink.NewExporter(), accepted: make(chan struct{}, 16)}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			r.exporter.Attach(c)
			r.accepted <- struct{}{}
		}
	}()
	t.Cleanup(func() {
		ln.Close()
		r.exporter.Detach()
	})
	return r
}

// waitAccepted waits for the sink to connect to r.
func (r *fakeRunner) waitAccepted(t *testing.T) {
	t.Helper()
	select {
	case <-r.accepted:
	case <-time.After(5 * time.Second):
		t.Fatal("the sink did not connect")
	}
}

// send sends one metrics batch and returns Send's result.
func (r *fakeRunner) send() error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return r.exporter.Send(ctx, "metrics", nil)
}

// waitDisconnected waits until r's exporter has no sink connection. The
// sink closed it, but r's HTTP/2 client may first fail a request as a reset
// stream (a *RetryError) before it notices the connection is gone, so r
// keeps sending until Send says it is not connected.
func (r *fakeRunner) waitDisconnected(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		err := r.send()
		if errors.Is(err, otlplink.ErrNotConnected) {
			return
		}
		if _, retry := errors.AsType[*otlplink.RetryError](err); !retry {
			t.Fatalf("a batch after the sink dropped the runner: %v, want ErrNotConnected or a *RetryError", err)
		}
		if time.Now().After(deadline) {
			t.Fatalf("still connected 5s after the sink dropped the runner: %v", err)
		}
	}
}

// handled records which runners' batches the sink stored.
type handled struct {
	mu      sync.Mutex
	runners []string
}

func (h *handled) handle(runner, kind string, body []byte) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.runners = append(h.runners, runner)
	return nil
}

func (h *handled) take() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	rs := h.runners
	h.runners = nil
	slices.Sort(rs)
	return rs
}

// The pool runs a collector for each listed runner, labelling what arrives
// with the name it was given; a runner dropped from the list has its
// connection closed, and one added back is dialed at its new address.
func TestPoolSetStartsAndStops(t *testing.T) {
	a, b, b2 := startFakeRunner(t), startFakeRunner(t), startFakeRunner(t)
	var h handled
	pool := &Pool{
		Dial: func(ctx context.Context, addr tailcat.Addr) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "tcp", string(addr))
		},
		Handle: h.handle,
	}
	ctx := context.Background()
	t.Cleanup(func() { pool.Set(ctx, nil) })

	pool.Set(ctx, []RunnerEntry{{Name: "alpha", Address: a.ln.Addr().String()}, {Name: "beta", Address: b.ln.Addr().String()}})
	a.waitAccepted(t)
	b.waitAccepted(t)
	if err := a.send(); err != nil {
		t.Fatalf("alpha's batch: %v", err)
	}
	if err := b.send(); err != nil {
		t.Fatalf("beta's batch: %v", err)
	}
	if got := h.take(); !slices.Equal(got, []string{"alpha", "beta"}) {
		t.Errorf("batches stored for %v, want alpha and beta", got)
	}

	pool.Set(ctx, []RunnerEntry{{Name: "alpha", Address: a.ln.Addr().String()}})
	b.waitDisconnected(t)
	if err := a.send(); err != nil {
		t.Errorf("alpha's batch after beta left: %v", err)
	}
	select {
	case <-a.accepted:
		t.Error("the sink redialed alpha, which stayed in the list")
	default:
	}

	pool.Set(ctx, []RunnerEntry{{Name: "alpha", Address: a.ln.Addr().String()}, {Name: "beta", Address: b2.ln.Addr().String()}})
	b2.waitAccepted(t)
	if err := b2.send(); err != nil {
		t.Fatalf("beta's batch at its new address: %v", err)
	}
	if got := h.take(); !slices.Equal(got, []string{"alpha", "beta"}) {
		t.Errorf("batches stored for %v, want alpha and beta", got)
	}
}
