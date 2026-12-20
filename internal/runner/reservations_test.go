// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package runner

import (
	"context"
	"errors"
	"testing"
	"time"

	"allmyram.org/internal/warden"
)

// waitUnused waits for UnusedReservations to read want.
func (g *testRig) waitUnused(want int64) {
	g.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for g.r.UnusedReservations() != want {
		if time.Now().After(deadline) {
			g.t.Fatalf("unused reservations %d, want %d", g.r.UnusedReservations(), want)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// Two submits in quick succession each reserve the whole of their memory
// limit as soon as they are recorded, before either sandbox exists, so
// neither is counted against headroom the other has taken. What a run
// uses comes off its reservation, and a run gives the rest up when it
// finishes or is cancelled.
func TestQuickSubmitsReserveTheirLimitsUntilTheyEnd(t *testing.T) {
	g := newTestRig(t)
	repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
	g.backend.blockCreate = make(chan struct{})
	g.backend.createEntered = make(chan struct{}, 2)
	ids := make(chan string, 2)
	for range 2 {
		go func() {
			id, err := g.r.Submit(context.Background(), SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap})
			if err != nil {
				t.Error(err)
			}
			ids <- id
		}()
	}
	<-g.backend.createEntered
	<-g.backend.createEntered
	if got := g.r.UnusedReservations(); got != 2*gibibyte {
		t.Fatalf("unused reservations with both sandboxes being created %d, want 2 GiB", got)
	}
	close(g.backend.blockCreate)
	a, b := <-ids, <-ids

	g.backend.setStatus(a, warden.StatusResponse{State: warden.StateRunning, Usage: warden.Usage{MemoryCurrent: 256 << 20}})
	g.backend.setStatus(b, warden.StatusResponse{State: warden.StateRunning, Usage: warden.Usage{MemoryCurrent: 768 << 20}})
	g.waitUnused(2*gibibyte - gibibyte)

	g.backend.setStatus(a, warden.StatusResponse{State: warden.StateExited, Reason: "Completed"})
	g.waitFor(a, tornDown)
	g.waitUnused(gibibyte - 768<<20)

	if err := g.r.Cancel(context.Background(), b); err != nil {
		t.Fatal(err)
	}
	g.waitUnused(0)
}

// A run using more than its limit, as memory.current can briefly read
// above memory.max, reserves nothing more and takes nothing from others.
func TestRunOverItsLimitReservesNothing(t *testing.T) {
	g := newTestRig(t)
	repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
	id, err := g.r.Submit(context.Background(), SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap})
	if err != nil {
		t.Fatal(err)
	}
	g.backend.setStatus(id, warden.StatusResponse{State: warden.StateRunning, Usage: warden.Usage{MemoryCurrent: 2 * gibibyte}})
	g.waitUnused(0)
}

func TestFailedStartGivesUpItsReservation(t *testing.T) {
	g := newTestRig(t)
	repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
	g.backend.createErr = errors.New("boom")
	id, err := g.r.Submit(context.Background(), SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap})
	if err == nil {
		t.Fatal("Submit worked; want the start to fail")
	}
	g.waitFor(id, tornDown)
	g.waitUnused(0)
}

// A runner shutting down lets go of its runs, and with them their
// reservations; the next process starts with none, and Reconcile ends the
// runs left from before rather than taking them on.
func TestShutdownAndRestartHoldNoReservations(t *testing.T) {
	g := newTestRig(t)
	repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
	id, err := g.r.Submit(context.Background(), SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap})
	if err != nil {
		t.Fatal(err)
	}
	if got := g.r.UnusedReservations(); got != gibibyte {
		t.Fatalf("unused reservations %d, want 1 GiB", got)
	}
	g.r.Close()
	if got := g.r.UnusedReservations(); got != 0 {
		t.Errorf("unused reservations after Close %d, want 0", got)
	}

	// A new process: the run's record says it is still running.
	g2 := newTestRig(t)
	left := Record{RunID: id, State: Running, Job: testJob(), Created: time.Now().UTC()}
	if err := g2.r.store.Put(left); err != nil {
		t.Fatal(err)
	}
	if err := g2.r.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	if rec := g2.record(id); active(rec.State) {
		t.Errorf("record %+v after Reconcile, want the run ended", rec)
	}
	if got := g2.r.UnusedReservations(); got != 0 {
		t.Errorf("unused reservations after Reconcile %d, want 0", got)
	}
}
