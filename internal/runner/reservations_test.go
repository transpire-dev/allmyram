// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package runner

import (
	"context"
	"errors"
	"math"
	"testing"
	"time"

	"allmyram.org/internal/warden"
	"allmyram.org/job"
)

// waitReserved waits for ReservedMemory to read want.
func (g *testRig) waitReserved(want int64) {
	g.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for g.r.ReservedMemory() != want {
		if time.Now().After(deadline) {
			g.t.Fatalf("reserved memory %d, want %d", g.r.ReservedMemory(), want)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// submitBlocked submits jobs at once with Create held, and returns once
// every Create has begun; closing g.backend.blockCreate lets them finish,
// and their run IDs come on the channel.
func (g *testRig) submitBlocked(repo, snap string, jobs ...job.Job) <-chan string {
	g.t.Helper()
	g.backend.blockCreate = make(chan struct{})
	g.backend.createEntered = make(chan struct{}, len(jobs))
	ids := make(chan string, len(jobs))
	failed := make(chan error, len(jobs))
	for _, j := range jobs {
		go func() {
			id, err := g.r.Submit(context.Background(), SubmitRequest{Job: j, Repo: repo, Snapshot: snap})
			if err != nil {
				g.t.Errorf("Submit: %v", err) // also when it fails after Create began
				failed <- err
			}
			ids <- id
		}()
	}
	for range jobs {
		select {
		case <-g.backend.createEntered:
		case err := <-failed:
			close(g.backend.blockCreate)
			g.t.Fatalf("Submit before Create: %v", err)
		case <-time.After(10 * time.Second):
			close(g.backend.blockCreate)
			g.t.Fatal("Create did not begin")
		}
	}
	return ids
}

// Two submits in quick succession each reserve their memory limit as soon
// as they are recorded, before either sandbox exists, so neither is counted
// against headroom the other has taken. A run gives its reservation up when
// it finishes or is cancelled.
func TestQuickSubmitsReserveTheirLimitsUntilTheyEnd(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
	ids := g.submitBlocked(repo, snap, testJob(), testJob())
	if got := g.r.ReservedMemory(); got != 2*gibibyte {
		t.Fatalf("reserved memory with both sandboxes being created %d, want 2 GiB", got)
	}
	close(g.backend.blockCreate)
	a, b := <-ids, <-ids
	if got := g.r.ReservedMemory(); got != 2*gibibyte {
		t.Fatalf("reserved memory with both running %d, want 2 GiB", got)
	}

	g.backend.setStatus(a, warden.StatusResponse{State: warden.StateExited, Reason: "Completed"})
	g.waitFor(a, tornDown)
	g.waitReserved(gibibyte)

	if err := g.r.Cancel(context.Background(), b); err != nil {
		t.Fatal(err)
	}
	g.waitReserved(0)
}

// A job's limit is at most job.MaxMemoryBytes, so Submit can't reserve
// enough to overflow with fewer than thousands of runs at once. Should the
// sum ever pass the largest int64 it stays there, never wrapping to a
// negative; the reservations are made directly, as Submit refuses limits
// this large.
func TestHugeReservationsDoNotOverflow(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	for _, id := range []string{"r-00000000000000a1", "r-00000000000000a2"} {
		c := g.r.newCtl(id, false, 6<<60)
		defer g.r.releaseCtl(c, id)
	}
	if got := g.r.ReservedMemory(); got != math.MaxInt64 {
		t.Errorf("reserved memory %d, want %d", got, int64(math.MaxInt64))
	}
}

func TestFailedStartGivesUpItsReservation(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
	g.backend.createErr = errors.New("boom")
	id, err := g.r.Submit(context.Background(), SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap})
	if err == nil {
		t.Fatal("Submit worked; want the start to fail")
	}
	g.waitFor(id, tornDown)
	g.waitReserved(0)
}

// A run whose sandbox can't be stopped may still be using memory, so it
// keeps its reservation until a Stop works.
func TestReservationHeldWhileStopFails(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
	id, err := g.r.Submit(context.Background(), SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap})
	if err != nil {
		t.Fatal(err)
	}
	g.backend.setStopErr(errWardenDown)
	g.backend.setStatus(id, warden.StatusResponse{State: warden.StateExited, Reason: "Completed"})
	g.waitStops(2)
	if got := g.r.ReservedMemory(); got != gibibyte {
		t.Errorf("reserved memory while Stop fails %d, want 1 GiB", got)
	}
	g.backend.setStopErr(nil)
	g.waitFor(id, tornDown)
	g.waitReserved(0)
}

// Once its sandbox is stopped a run uses no memory, so it gives its
// reservation up then, not after the archiving of its artifacts.
func TestReservationGoneOnceTheSandboxIsStopped(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	pub, _ := testClientKey(t)
	archiving, release := make(chan struct{}, 1), make(chan struct{})
	g.backend.onArtifacts = func(ctx context.Context, r warden.ArtifactsRequest) error {
		if !r.Discard {
			archiving <- struct{}{}
			<-release
		}
		return nil
	}
	repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
	id, err := g.r.Submit(context.Background(), SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap, ClientKey: pub, ArtifactKeyExpires: time.Now().Add(21 * 24 * time.Hour), ArtifactRecipient: testArtifactIdentity(t).Recipient().String()})
	if err != nil {
		t.Fatal(err)
	}
	g.backend.setArtifacts(id, map[string]string{"out.txt": "x"})
	g.backend.setStatus(id, exitedOK)
	select {
	case <-archiving:
	case <-time.After(10 * time.Second):
		close(release)
		t.Fatal("the run's artifacts were never archived")
	}
	if got := g.r.ReservedMemory(); got != 0 {
		t.Errorf("reserved memory while its artifacts are archived %d, want 0", got)
	}
	close(release)
	g.waitFor(id, tornDown)
}

// A runner shutting down lets go of its runs, and with them their
// reservations; the next process starts with none, and Reconcile ends the
// runs left from before rather than taking them on.
func TestShutdownAndRestartHoldNoReservations(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
	id, err := g.r.Submit(context.Background(), SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap})
	if err != nil {
		t.Fatal(err)
	}
	if got := g.r.ReservedMemory(); got != gibibyte {
		t.Fatalf("reserved memory %d, want 1 GiB", got)
	}
	g.r.Close()
	if got := g.r.ReservedMemory(); got != 0 {
		t.Errorf("reserved memory after Close %d, want 0", got)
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
	if got := g2.r.ReservedMemory(); got != 0 {
		t.Errorf("reserved memory after Reconcile %d, want 0", got)
	}
}
