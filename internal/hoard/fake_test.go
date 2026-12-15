// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package hoard

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"allmyram.org/internal/laptopdir"
	"allmyram.org/internal/owner"
	"allmyram.org/internal/sinkquery"
)

// fakeLaptop is the one fake Laptop of the package's tests.
type fakeLaptop struct {
	sink        string // CurrentSink's answer
	sinkErr     error
	expiries    owner.Expiries
	expiriesErr error
	// clientCert, when set, answers ClientCertExpires; else it is
	// expiries.ClientCert.
	clientCert func() (time.Time, error)
	// answer answers each query; nil answers every query with no rows.
	answer func(ctx context.Context, req sinkquery.Request) ([]byte, error)

	mu    sync.Mutex
	asked []sinkquery.Request // every request QuerySink was given, in order
}

func (f *fakeLaptop) CurrentSink() (string, error) { return f.sink, f.sinkErr }

func (f *fakeLaptop) QuerySink(ctx context.Context, req sinkquery.Request) ([]byte, error) {
	f.mu.Lock()
	f.asked = append(f.asked, req)
	f.mu.Unlock()
	if f.answer == nil {
		return nil, nil
	}
	return f.answer(ctx, req)
}

func (f *fakeLaptop) Expiries() (owner.Expiries, error) { return f.expiries, f.expiriesErr }

func (f *fakeLaptop) ClientCertExpires() (time.Time, error) {
	if f.clientCert != nil {
		return f.clientCert()
	}
	return f.expiries.ClientCert, nil
}

// requests is every request QuerySink was given, in order.
func (f *fakeLaptop) requests() []sinkquery.Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.asked)
}

// newTestHoard is a Hoard over f and a laptop directory in t.TempDir()
// (mode 0700; tests reach it as h.dir), with the clock fixed at now and
// budget SinkBudget. Tests set h.budget to shorten it.
func newTestHoard(t *testing.T, f *fakeLaptop, now time.Time) *Hoard {
	t.Helper()
	path := filepath.Join(t.TempDir(), "allmyram")
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	dir, err := laptopdir.Open(filepath.Join(path, "client.json"))
	if err != nil {
		t.Fatal(err)
	}
	h := New(dir, f)
	h.now = func() time.Time { return now }
	return h
}
