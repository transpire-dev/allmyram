// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package sink

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"sync"

	"github.com/google/renameio/v2"
	"github.com/tailscale/tailcat"

	"allmyram.org/internal/otlplink"
	"allmyram.org/internal/version"
)

// RunnerEntry is one runner the sink collects from. Address is the
// runner's tailcat address, a secret: never log it.
type RunnerEntry struct {
	Name    string `json:"name"`
	Address string `json:"address"`
}

// ParseRunners reads a runner list in JSON and checks it: every runner has
// a name of its own and an address that parses. Errors name the runner,
// never its address.
func ParseRunners(b []byte) ([]RunnerEntry, error) {
	var rs []RunnerEntry
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&rs); err != nil {
		return nil, fmt.Errorf("runner list: %w", version.CantRead("the runner list", err))
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("runner list: unexpected data after the list")
	}
	seen := make(map[string]bool, len(rs))
	// atAddress maps each address to the runner listed there.
	atAddress := make(map[string]string, len(rs))
	for i, r := range rs {
		if r.Name == "" {
			return nil, fmt.Errorf("runner list: entry %d has no name", i)
		}
		if seen[r.Name] {
			return nil, fmt.Errorf("runner list: %q is listed twice", r.Name)
		}
		seen[r.Name] = true
		if _, err := tailcat.ParseAddr(tailcat.Addr(r.Address)); err != nil {
			return nil, fmt.Errorf("runner list: runner %q: address: %w", r.Name, err)
		}
		if other, ok := atAddress[r.Address]; ok {
			return nil, fmt.Errorf("runner list: runners %q and %q have the same address", other, r.Name)
		}
		atAddress[r.Address] = r.Name
	}
	return rs, nil
}

// LoadRunners reads the runner list saved at path. A missing file is an
// empty list.
func LoadRunners(path string) ([]RunnerEntry, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	rs, err := ParseRunners(b)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return rs, nil
}

// SaveRunners writes the runner list to path atomically, 0600: the
// addresses are secrets.
func SaveRunners(path string, rs []RunnerEntry) error {
	if rs == nil {
		rs = []RunnerEntry{}
	}
	b, err := json.Marshal(rs)
	if err != nil {
		return err
	}
	return renameio.WriteFile(path, append(b, '\n'), 0o600)
}

// Pool keeps one otlplink.Collector running for each runner in the list it
// was last given.
type Pool struct {
	// Dial connects to the telemetry port of the runner at addr.
	Dial func(ctx context.Context, addr tailcat.Addr) (net.Conn, error)
	// Handle stores one batch; see otlplink.Collector.Handle.
	Handle func(runner, kind string, body []byte) error
	// Log is slog.Default() if nil.
	Log *slog.Logger

	mu      sync.Mutex
	running map[string]*pooledCollector
}

type pooledCollector struct {
	address string
	stop    context.CancelFunc
	done    chan struct{}
}

// Set makes the pool collect from exactly the runners in rs. A runner that
// stays at the same address keeps its connection; a runner gone from rs, or
// moved to another address, has its collector stopped and its connection
// closed before Set returns. A batch from it that was already being stored
// lands before Set returns too, since a collector stops only once its
// handlers have.
//
// New collectors run until ctx is done or a later Set stops them, and a
// collector Set keeps goes on running under the ctx it started with, so
// callers pass the same long-lived ctx (the sink's own) to every Set.
func (p *Pool) Set(ctx context.Context, rs []RunnerEntry) {
	p.mu.Lock()
	defer p.mu.Unlock()
	want := make(map[string]string, len(rs))
	for _, r := range rs {
		want[r.Name] = r.Address
	}
	for name, c := range p.running {
		if addr, ok := want[name]; ok && addr == c.address {
			continue
		}
		c.stop()
		<-c.done
		delete(p.running, name)
	}
	if p.running == nil {
		p.running = map[string]*pooledCollector{}
	}
	for name, addr := range want {
		if _, ok := p.running[name]; ok {
			continue
		}
		cctx, stop := context.WithCancel(ctx)
		c := &pooledCollector{address: addr, stop: stop, done: make(chan struct{})}
		col := &otlplink.Collector{
			Runner: name,
			Dial: func(ctx context.Context) (net.Conn, error) {
				return p.Dial(ctx, tailcat.Addr(addr))
			},
			Handle: p.Handle,
			Log:    p.Log,
		}
		go func() {
			defer close(c.done)
			col.Run(cctx)
		}()
		p.running[name] = c
	}
}
