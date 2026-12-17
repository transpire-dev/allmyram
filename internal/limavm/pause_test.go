// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package limavm

import (
	"allmyram.org/internal/warden"
	"testing"
)

func TestPauseAdmission(t *testing.T) {
	ctx := t.Context()
	b := NewBackend(nil, warden.Client{}, nil, 0, "", "")
	b.runs["active"] = struct{}{}
	if err := b.Pause(ctx); err == nil {
		t.Fatal("paused with active job")
	}
	delete(b.runs, "active")
	b.paused = true
	if err := b.Pause(ctx); err == nil {
		t.Fatal("admitted second native job")
	}
	if err := b.Warm(ctx); err == nil {
		t.Fatal("warm allowed during pause")
	}
	if err := b.admit(ctx, "other"); err == nil {
		t.Fatal("admitted Linux job during pause")
	}
	b.Resume()
	if b.paused {
		t.Fatal("still paused")
	}
}
