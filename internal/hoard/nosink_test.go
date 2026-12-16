// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package hoard

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A laptop whose client.json names no sink, and which has no owner key
// either, is a laptop with no sink: Health, Runs and Watch say so, as the
// contract does, rather than report the missing owner key as the sink's
// failure.
func TestNoSinkWithoutAnOwnerKey(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "allmyram")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(dir, "client.json")
	if err := os.WriteFile(config, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	h, err := Open(config)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	want := SinkStatus{Skipped: ErrNoSink.Error()}
	health, err := h.Health(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if health.Sink.SinkStatus != want {
		t.Errorf("Health's sink = %+v; want %+v", health.Sink.SinkStatus, want)
	}
	if list := h.Runs(ctx, RunsFilter{}); list.Sink != want {
		t.Errorf("Runs' sink = %+v; want %+v", list.Sink, want)
	}

	first := make(chan Event, 1)
	watchCtx, stop := context.WithCancel(ctx)
	defer stop()
	go h.Watch(watchCtx, func(e Event) error {
		select {
		case first <- e:
		default:
		}
		return nil
	}, testWarn{t})
	select {
	case e := <-first:
		if e.Type != EventDisconnected || e.Error != ErrNoSink.Error() || e.Sink == nil || *e.Sink != want {
			t.Errorf("Watch's first event = %+v (sink %+v); want disconnected: %s", e, e.Sink, ErrNoSink)
		}
	case <-ctx.Done():
		t.Fatal("Watch sent no event")
	}
}

// testWarn fails the test on any warning.
type testWarn struct{ t *testing.T }

func (w testWarn) Write(p []byte) (int, error) {
	w.t.Errorf("unexpected warning: %q", p)
	return len(p), nil
}
