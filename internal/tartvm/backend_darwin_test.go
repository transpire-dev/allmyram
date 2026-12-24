// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package tartvm

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"allmyram.org/internal/runner"
	"allmyram.org/internal/warden"
)

var _ runner.LogRemover = (*Backend)(nil)

func TestDisabledAndMissingBase(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	ctx := t.Context()
	if b, err := New(ctx, "", root); err != nil || b != nil {
		t.Fatalf("disabled: %v %v", b, err)
	}
	if _, err := New(ctx, "tart", root); err == nil {
		t.Fatal("relative tool path accepted")
	}
	dir := filepath.Join(root, "tart", "vms", "r-0123456789abcdef")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := New(ctx, "", root); err == nil {
		t.Fatal("ignored orphan")
	}
	if _, err := New(ctx, "/missing/tart", root); err == nil {
		t.Fatal("missing executable")
	}
}

func TestRejectUnsafeVMOperations(t *testing.T) {
	t.Parallel()
	b := &Backend{}
	ctx := context.Background()
	for _, id := range []string{"", "base", "../r-0123456789abcdef", "-h"} {
		if _, err := b.Stop(ctx, id); err == nil {
			t.Fatalf("stop %q", id)
		}
	}
	id := "r-0123456789abcdef"
	if _, err := b.Create(ctx, warden.CreateRequest{RunID: id}); err == nil {
		t.Fatal("accepted non-native job")
	}
	st, err := b.Status(ctx, id)
	if err != nil || st.State != warden.StateUnknown {
		t.Fatalf("status %+v %v", st, err)
	}
	if _, err := b.Stop(ctx, id); err != nil {
		t.Fatal(err)
	}
}

func TestGuestState(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		exit  int
		err   error
		state string
	}{{0, nil, warden.StateExited}, {1, nil, warden.StateExited}, {-1, context.Canceled, warden.StateUnknown}} {
		st := guestState(tt.exit, tt.err, "run.log")
		if st.State != tt.state || st.ExitCode != tt.exit || st.LogPath != "run.log" {
			t.Fatal(st)
		}
	}
}

func TestRejectHostShare(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"AppleVirtIOFS", "virtiofs", "apfs"} {
		t.Run(kind, func(t *testing.T) {
			cmd := exec.Command("/bin/bash", "-ec", "mounts=$1; "+checkGuestMounts, "mount-check", "/dev/disk0 on /Volumes/My Shared Files ("+kind+", local, nodev)")
			output, err := cmd.CombinedOutput()
			if kind == "apfs" {
				if err != nil || len(output) != 0 {
					t.Fatalf("%v: %s", err, output)
				}
			} else if err == nil || string(output) != "unexpected guest share\n" {
				t.Fatalf("wanted share refusal, got %v: %q", err, output)
			}
		})
	}
}

// RemoveLogs deletes a finished native run's log and no other file, and
// refuses the run whose guest is current and a run ID that is not one.
func TestRemoveLogs(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	b := &Backend{root: root}
	ctx := context.Background()
	dir := filepath.Join(root, "macos-logs")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	done, live, other := "r-0000000000000001", "r-0000000000000002", "r-0000000000000003"
	for _, id := range []string{done, live, other} {
		if err := os.WriteFile(filepath.Join(dir, id+".log"), []byte("x\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	b.setCurrent(&run{id: live})
	// Create holds mu while a guest boots, for minutes; RemoveLogs of
	// another run must not wait for it.
	b.mu.Lock()
	removed := make(chan error, 1)
	go func() { removed <- b.RemoveLogs(ctx, done) }()
	select {
	case err := <-removed:
		b.mu.Unlock()
		if err != nil {
			t.Fatalf("RemoveLogs: %v", err)
		}
	case <-time.After(5 * time.Second):
		b.mu.Unlock()
		t.Fatal("RemoveLogs waited for the lock a booting guest's Create holds")
	}
	if _, err := os.Lstat(filepath.Join(dir, done+".log")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the finished run's log is still there (lstat err %v)", err)
	}
	if err := b.RemoveLogs(ctx, done); err != nil {
		t.Errorf("RemoveLogs of a log already gone: %v", err)
	}
	if err := b.RemoveLogs(ctx, live); err == nil {
		t.Error("RemoveLogs of the current guest's run succeeded")
	}
	for _, id := range []string{live, other} {
		if _, err := os.Stat(filepath.Join(dir, id+".log")); err != nil {
			t.Errorf("run %s's log went: %v", id, err)
		}
	}
	for _, id := range []string{"", "../x", "base"} {
		if err := b.RemoveLogs(ctx, id); err == nil {
			t.Errorf("RemoveLogs(%q) succeeded", id)
		}
	}
}

// runningBackend is a Backend whose current run's job is in flight, with
// the guest's memory call answered by the file it returns.
func runningBackend(t *testing.T) (b *Backend, answer, calls string) {
	t.Helper()
	tart, calls := fakeTart(t, "")
	answer = filepath.Join(t.TempDir(), "memory")
	t.Setenv("FAKE_TART_STUB", "memory")
	t.Setenv("FAKE_TART_STUB_OUT", answer)
	b = nativeBackend(t, tart, t.TempDir())
	b.current.status = warden.StatusResponse{State: warden.StateRunning, LogPath: "run.log"}
	b.current.finished = make(chan struct{})
	return b, answer, calls
}

func guestAnswers(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func pollMemory(t *testing.T, ctx context.Context, b *Backend) warden.StatusResponse {
	t.Helper()
	st, err := b.Status(ctx, b.current.id)
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	return st
}

// TestStatusReportsGuestMemory: a poll of a running native job answers
// with the sum the guest measured, and no CPU.
func TestStatusReportsGuestMemory(t *testing.T) {
	b, answer, _ := runningBackend(t)
	guestAnswers(t, answer, "1073741824\n")
	st := pollMemory(t, t.Context(), b)
	want := warden.StatusResponse{State: warden.StateRunning, LogPath: "run.log", Usage: warden.Usage{MemoryCurrent: 1 << 30, MemoryPeak: 1 << 30}}
	if st != want {
		t.Fatalf("Status = %+v, want %+v", st, want)
	}
}

// TestStatusKeepsThePeak: the peak is the largest sum so far, the current
// figure the latest.
func TestStatusKeepsThePeak(t *testing.T) {
	b, answer, _ := runningBackend(t)
	guestAnswers(t, answer, "300\n")
	pollMemory(t, t.Context(), b)
	guestAnswers(t, answer, "100\n")
	if st := pollMemory(t, t.Context(), b); st.MemoryCurrent != 100 || st.MemoryPeak != 300 {
		t.Fatalf("second Status usage = %+v, want current 100, peak 300", st.Usage)
	}
}

// TestStatusKeepsFiguresWhenTheGuestCallFails: a guest call that fails,
// says nothing, says something that is not a size, or outlasts the poll is
// a missing sample: the poll answers with the last figures and no error.
func TestStatusKeepsFiguresWhenTheGuestCallFails(t *testing.T) {
	b, answer, _ := runningBackend(t)
	guestAnswers(t, answer, "300\n")
	pollMemory(t, t.Context(), b)
	want := warden.Usage{MemoryCurrent: 300, MemoryPeak: 300}

	t.Setenv("FAKE_TART_FAIL", "memory")
	if st := pollMemory(t, t.Context(), b); st.Usage != want || st.State != warden.StateRunning {
		t.Errorf("after a failed call: %+v, want the running job with %+v", st, want)
	}
	t.Setenv("FAKE_TART_FAIL", "")
	for _, said := range []string{"", "12x\n", "-5\n", "1 2\n"} {
		guestAnswers(t, answer, said)
		if st := pollMemory(t, t.Context(), b); st.Usage != want {
			t.Errorf("after the guest said %q: %+v, want %+v", said, st.Usage, want)
		}
	}

	t.Setenv("FAKE_TART_HANG", "memory")
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	st := pollMemory(t, ctx, b)
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("a hanging guest call held the poll for %v", d)
	}
	if st.Usage != want {
		t.Errorf("after a hanging call: %+v, want %+v", st.Usage, want)
	}

	// The runner's main poll passes its own lifetime's context, which has
	// no deadline: the call is bounded all the same.
	start = time.Now()
	st = pollMemory(t, t.Context(), b)
	if d := time.Since(start); d > memoryCallLimit+2*time.Second {
		t.Errorf("a hanging guest call held a poll with no deadline for %v", d)
	}
	if st.Usage != want {
		t.Errorf("after a hanging call with no deadline: %+v, want %+v", st.Usage, want)
	}
}

// TestFinishedStatusAndStopCarryThePeak: once the job has finished, the
// poll answers with its final state and the peak without asking the guest,
// and Stop reports the same peak.
func TestFinishedStatusAndStopCarryThePeak(t *testing.T) {
	b, answer, calls := runningBackend(t)
	guestAnswers(t, answer, "300\n")
	pollMemory(t, t.Context(), b)
	guestAnswers(t, answer, "100\n")
	pollMemory(t, t.Context(), b)
	r := b.current
	r.final = guestState(0, nil, "run.log")
	close(r.finished)
	st := pollMemory(t, t.Context(), b)
	if st.State != warden.StateExited || st.MemoryPeak != 300 {
		t.Errorf("finished Status = %+v, want exited with peak 300", st)
	}
	if got, err := os.ReadFile(calls); err != nil || string(got) != "memory\nmemory\n" {
		t.Errorf("guest commands %q (%v), want none after the job finished", got, err)
	}
	resp, err := b.Stop(t.Context(), r.id)
	if err != nil || resp.MemoryPeak != 300 {
		t.Errorf("Stop = %+v, %v; want peak 300", resp, err)
	}
}

// pollHeldByGuest starts a poll of b's current run whose guest call waits
// on the FIFO at answer, and returns once the call has been made. say then
// answers the call with text and returns what the poll answered; it fails
// the test, rather than waiting for ever, when the call has gone.
func pollHeldByGuest(t *testing.T, b *Backend, answer, calls string) (say func(text string) warden.StatusResponse) {
	t.Helper()
	if err := syscall.Mkfifo(answer, 0o600); err != nil {
		t.Fatal(err)
	}
	polled := make(chan warden.StatusResponse, 1)
	id := b.current.id
	go func() {
		st, _ := b.Status(t.Context(), id)
		polled <- st
	}()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if got, _ := os.ReadFile(calls); string(got) == "memory\n" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the poll never asked the guest")
		}
	}
	return func(text string) warden.StatusResponse {
		t.Helper()
		// A non-blocking open finds no reader, rather than waiting for
		// one, once the guest call has gone.
		for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
			f, err := os.OpenFile(answer, os.O_WRONLY|syscall.O_NONBLOCK, 0)
			if err == nil {
				_, err = f.WriteString(text)
				if err = errors.Join(err, f.Close()); err != nil {
					t.Fatal(err)
				}
				break
			}
			if !errors.Is(err, syscall.ENXIO) {
				t.Fatal(err)
			}
			select {
			case st := <-polled:
				t.Fatalf("the poll answered %+v before the guest did", st)
			default:
			}
			if time.Now().After(deadline) {
				t.Fatal("the guest call never read its answer")
			}
		}
		select {
		case st := <-polled:
			return st
		case <-time.After(5 * time.Second):
			t.Fatal("the poll did not answer after the guest did")
			return warden.StatusResponse{}
		}
	}
}

// lockWithin takes b.mu, failing the test if a poll keeps it.
func lockWithin(t *testing.T, b *Backend) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !b.mu.TryLock(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("a poll held the backend's lock across its guest call")
		}
	}
}

// TestStatusSampleDoesNotLandOnAnotherRun: a sample that comes back after
// its run was stopped and another took the guest, even under the same ID,
// is dropped.
func TestStatusSampleDoesNotLandOnAnotherRun(t *testing.T) {
	b, answer, calls := runningBackend(t)
	first := b.current
	say := pollHeldByGuest(t, b, answer, calls)
	next := &run{id: first.id, guestDir: first.guestDir, status: first.status, finished: make(chan struct{})}
	lockWithin(t, b)
	b.setCurrent(next)
	b.mu.Unlock()
	if st := say("500\n"); st.MemoryCurrent != 0 || st.MemoryPeak != 0 {
		t.Errorf("Status = %+v, want no figures from the earlier run's sample", st)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if next.memory != 0 || next.peak != 0 || first.memory != 0 || first.peak != 0 {
		t.Errorf("the sample landed: next %d/%d, earlier %d/%d", next.memory, next.peak, first.memory, first.peak)
	}
}

// TestStatusAnswersAsTheGuestCallBegan: a job that finishes while a poll
// waits on the guest is still running in that poll's answer, so that the
// runner sees a time limit that passed meanwhile before it sees the exit;
// the next poll reports the exit, with the sample in its peak.
func TestStatusAnswersAsTheGuestCallBegan(t *testing.T) {
	b, answer, calls := runningBackend(t)
	r := b.current
	say := pollHeldByGuest(t, b, answer, calls)
	r.final = guestState(0, nil, "run.log")
	close(r.finished)
	if st := say("500\n"); st.State != warden.StateRunning || st.MemoryPeak != 500 {
		t.Errorf("the poll held by the guest answered %+v, want running with peak 500", st)
	}
	if st := pollMemory(t, t.Context(), b); st.State != warden.StateExited || st.MemoryPeak != 500 {
		t.Errorf("the next poll answered %+v, want exited with peak 500", st)
	}
}
