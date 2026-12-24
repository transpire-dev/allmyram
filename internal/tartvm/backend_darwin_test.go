// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package tartvm

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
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

// samplingBackend is a Backend whose current run's job is in flight, with
// its memory sampled every 10 ms through the fake tart, which answers each
// sample with what the file answer holds. end finishes the job with final;
// Stop ends it as cancelled, as the job's goroutine in Create would.
// configure, if given, sets up the Backend before the sampling starts.
func samplingBackend(t *testing.T, configure ...func(*Backend)) (b *Backend, answer, calls string, end func(final warden.StatusResponse)) {
	t.Helper()
	tart, calls := fakeTart(t, "")
	answer = filepath.Join(t.TempDir(), "memory")
	t.Setenv("FAKE_TART_STUB", "memory")
	t.Setenv("FAKE_TART_STUB_OUT", answer)
	b = nativeBackend(t, tart, t.TempDir())
	b.sampleEvery = 10 * time.Millisecond
	for _, c := range configure {
		c(b)
	}
	r := b.current
	r.status = warden.StatusResponse{State: warden.StateRunning, LogPath: "run.log"}
	r.finished = make(chan struct{})
	live, cancel := context.WithCancel(context.Background())
	r.cancel = cancel
	var once sync.Once
	end = func(final warden.StatusResponse) {
		once.Do(func() {
			r.final = final
			close(r.finished)
		})
	}
	go func() {
		<-live.Done()
		end(guestState(-1, live.Err(), "run.log"))
	}()
	b.startSampling(live, r)
	t.Cleanup(func() {
		cancel()
		<-r.sampled
	})
	return b, answer, calls, end
}

func guestAnswers(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func status(t *testing.T, b *Backend) warden.StatusResponse {
	t.Helper()
	st, err := b.Status(t.Context(), "r-0123456789abcdef")
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	return st
}

// awaitUsage waits for the sampling to bring Status to want.
func awaitUsage(t *testing.T, b *Backend, want warden.Usage) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		st := status(t, b)
		if st.Usage == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("Status usage %+v, want %+v", st.Usage, want)
		}
	}
}

// guestCalls is how many guest commands the fake tart has run.
func guestCalls(t *testing.T, calls string) int {
	t.Helper()
	got, err := os.ReadFile(calls)
	if errors.Is(err, os.ErrNotExist) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	return bytes.Count(got, []byte("\n"))
}

// awaitGuestCalls waits until the fake tart has run more than n guest
// commands.
func awaitGuestCalls(t *testing.T, calls string, n int) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); guestCalls(t, calls) <= n; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("no guest call after the first %d", n)
		}
	}
}

// awaitHangingCall waits until a guest call has started after the hang
// was set and no other has started for many sampling intervals: one is
// hanging. A call already started when the hang was set does not hang.
func awaitHangingCall(t *testing.T, calls string) {
	t.Helper()
	n := guestCalls(t, calls)
	awaitGuestCalls(t, calls, n)
	for deadline := time.Now().Add(5 * time.Second); ; {
		n = guestCalls(t, calls)
		time.Sleep(50 * time.Millisecond)
		if guestCalls(t, calls) == n {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("no guest call hung")
		}
	}
}

// assertNoMoreGuestCalls checks that no guest command runs for a while,
// many sampling intervals.
func assertNoMoreGuestCalls(t *testing.T, calls, after string) {
	t.Helper()
	n := guestCalls(t, calls)
	time.Sleep(100 * time.Millisecond)
	if got := guestCalls(t, calls); got != n {
		t.Errorf("%d guest calls after %s", got-n, after)
	}
}

// TestSamplingReportsGuestMemory: Status for a running native job answers
// with the sum the guest measured, and no CPU.
func TestSamplingReportsGuestMemory(t *testing.T) {
	b, answer, _, _ := samplingBackend(t)
	guestAnswers(t, answer, "1073741824\n")
	awaitUsage(t, b, warden.Usage{MemoryCurrent: 1 << 30, MemoryPeak: 1 << 30})
	want := warden.StatusResponse{State: warden.StateRunning, LogPath: "run.log", Usage: warden.Usage{MemoryCurrent: 1 << 30, MemoryPeak: 1 << 30}}
	if st := status(t, b); st != want {
		t.Fatalf("Status = %+v, want %+v", st, want)
	}
}

// TestSamplingKeepsThePeak: the peak is the largest sum so far, the
// current figure the latest.
func TestSamplingKeepsThePeak(t *testing.T) {
	b, answer, _, _ := samplingBackend(t)
	guestAnswers(t, answer, "300\n")
	awaitUsage(t, b, warden.Usage{MemoryCurrent: 300, MemoryPeak: 300})
	guestAnswers(t, answer, "100\n")
	awaitUsage(t, b, warden.Usage{MemoryCurrent: 100, MemoryPeak: 300})
}

// TestSamplingKeepsFiguresWhenTheGuestCallFails: a sample that fails, says
// nothing, or says something that is not a size is a missing one: Status
// keeps answering with the last figures.
func TestSamplingKeepsFiguresWhenTheGuestCallFails(t *testing.T) {
	b, answer, calls, _ := samplingBackend(t)
	guestAnswers(t, answer, "300\n")
	want := warden.Usage{MemoryCurrent: 300, MemoryPeak: 300}
	awaitUsage(t, b, want)

	t.Setenv("FAKE_TART_FAIL", "memory")
	awaitGuestCalls(t, calls, guestCalls(t, calls)+2)
	if st := status(t, b); st.Usage != want || st.State != warden.StateRunning {
		t.Errorf("after failed samples: %+v, want the running job with %+v", st, want)
	}
	t.Setenv("FAKE_TART_FAIL", "")
	for _, said := range []string{"", "12x\n", "-5\n", "1 2\n"} {
		guestAnswers(t, answer, said)
		awaitGuestCalls(t, calls, guestCalls(t, calls)+2)
		if st := status(t, b); st.Usage != want {
			t.Errorf("after the guest said %q: %+v, want %+v", said, st.Usage, want)
		}
	}
}

// TestStopEndsAHangingSample: Stop ends a sample in flight, well inside
// memoryCallLimit, reports the peak, and no sample is taken after it. The
// hanging call leaves a child holding its stdout, so the sample ends only
// memoryWaitDelay after it is killed, after Stop's own guest calls: a Stop
// that did not wait for the sampling would return before it ended.
func TestStopEndsAHangingSample(t *testing.T) {
	b, answer, calls, _ := samplingBackend(t)
	guestAnswers(t, answer, "300\n")
	want := warden.Usage{MemoryCurrent: 300, MemoryPeak: 300}
	awaitUsage(t, b, want)

	t.Setenv("FAKE_TART_HANG_HELD", "memory")
	awaitHangingCall(t, calls)
	r := b.current
	start := time.Now()
	resp, err := b.Stop(t.Context(), "r-0123456789abcdef")
	if d := time.Since(start); d > memoryCallLimit/2 {
		t.Errorf("Stop took %v with a sample hanging, want it ended well inside %v", d, memoryCallLimit)
	}
	if err != nil || resp.MemoryPeak != 300 {
		t.Errorf("Stop = %+v, %v; want peak 300", resp, err)
	}
	select {
	case <-r.sampled:
	default:
		t.Error("Stop returned while the sampling could still record")
	}
	assertNoMoreGuestCalls(t, calls, "Stop")
}

// TestFinishedStatusAndStopCarryThePeak: once the job has finished, the
// sampling ends, Status answers with the final state and the peak, and
// Stop reports the same peak.
func TestFinishedStatusAndStopCarryThePeak(t *testing.T) {
	b, answer, calls, end := samplingBackend(t)
	guestAnswers(t, answer, "300\n")
	awaitUsage(t, b, warden.Usage{MemoryCurrent: 300, MemoryPeak: 300})
	guestAnswers(t, answer, "100\n")
	awaitUsage(t, b, warden.Usage{MemoryCurrent: 100, MemoryPeak: 300})
	end(guestState(0, nil, "run.log"))
	select {
	case <-b.current.sampled:
	case <-time.After(5 * time.Second):
		t.Fatal("the sampling went on after the job finished")
	}
	assertNoMoreGuestCalls(t, calls, "the job finished")
	if st := status(t, b); st.State != warden.StateExited || st.MemoryPeak != 300 {
		t.Errorf("finished Status = %+v, want exited with peak 300", st)
	}
	resp, err := b.Stop(t.Context(), "r-0123456789abcdef")
	if err != nil || resp.MemoryPeak != 300 {
		t.Errorf("Stop = %+v, %v; want peak 300", resp, err)
	}
}

// TestSampleDoesNotLandOnAnotherRun: a sample is recorded on its own run
// only, even when another run under the same ID has taken the guest
// meanwhile.
func TestSampleDoesNotLandOnAnotherRun(t *testing.T) {
	// The call stays blocked until it is answered.
	b, answer, calls, _ := samplingBackend(t, func(b *Backend) { b.sampleLimit = time.Minute })
	if err := syscall.Mkfifo(answer, 0o600); err != nil {
		t.Fatal(err)
	}
	first := b.current
	awaitGuestCalls(t, calls, 0)
	next := &run{id: first.id, guestDir: first.guestDir, status: first.status, finished: make(chan struct{})}
	b.mu.Lock()
	b.setCurrent(next)
	b.mu.Unlock()
	answerFIFO(t, answer, "500\n")
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if _, peak := first.usage(); peak == 500 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the sample never came back")
		}
	}
	if memory, peak := next.usage(); memory != 0 || peak != 0 {
		t.Errorf("the other run has figures %d/%d, want none", memory, peak)
	}
	if st := status(t, b); st.Usage != (warden.Usage{}) {
		t.Errorf("Status for the other run = %+v, want no figures", st)
	}
}

// answerFIFO writes text to the FIFO at path for a guest call blocked
// reading it. The open does not block, so a call that has gone fails the
// test rather than hanging it.
func answerFIFO(t *testing.T, path, text string) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		f, err := os.OpenFile(path, os.O_WRONLY|syscall.O_NONBLOCK, 0)
		if err == nil {
			_, err = f.WriteString(text)
			if err = errors.Join(err, f.Close()); err != nil {
				t.Fatal(err)
			}
			return
		}
		if !errors.Is(err, syscall.ENXIO) {
			t.Fatal(err)
		}
		if time.Now().After(deadline) {
			t.Fatal("no guest call read its answer")
		}
	}
}

// TestArtifactsEndsTheSampling: the sampling ends before Artifacts makes
// its first guest call, so the job stop's own processes are never counted
// and no sample overlaps it; the peak seen before is still reported.
func TestArtifactsEndsTheSampling(t *testing.T) {
	b, answer, calls, _ := samplingBackend(t)
	guestAnswers(t, answer, "300\n")
	awaitUsage(t, b, warden.Usage{MemoryCurrent: 300, MemoryPeak: 300})
	id := "r-0123456789abcdef"
	if _, err := b.Artifacts(t.Context(), warden.ArtifactsRequest{RunID: id, Recipient: newLaptopKey(t).recipient}); err != nil {
		t.Fatalf("Artifacts: %v", err)
	}
	assertNoMoreGuestCalls(t, calls, "Artifacts")
	got, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	_, after, found := strings.Cut(string(got), "stopjob\n")
	if !found || after != "archive\n" {
		t.Errorf("guest commands from the job stop on: %q (stopjob found: %v), want only the archive", after, found)
	}
	if st := status(t, b); st.MemoryPeak != 300 {
		t.Errorf("Status after Artifacts = %+v, want peak 300", st)
	}
	resp, err := b.Stop(t.Context(), id)
	if err != nil || resp.MemoryPeak != 300 {
		t.Errorf("Stop = %+v, %v; want peak 300", resp, err)
	}
}

// TestStatusDoesNotWaitOnTheGuest: Status answers with the kept figures
// while a sample hangs in the guest. With a limit of a minute the hanging
// call ends only when the run is stopped, so a Status that returns while
// no later call has started returned while it was blocked.
func TestStatusDoesNotWaitOnTheGuest(t *testing.T) {
	b, answer, calls, _ := samplingBackend(t, func(b *Backend) { b.sampleLimit = time.Minute })
	guestAnswers(t, answer, "300\n")
	want := warden.Usage{MemoryCurrent: 300, MemoryPeak: 300}
	awaitUsage(t, b, want)

	t.Setenv("FAKE_TART_HANG", "memory")
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if _, err := os.Stat(calls + ".hung"); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no guest call hung")
		}
	}
	hanging := guestCalls(t, calls)
	polled := make(chan warden.StatusResponse, 1)
	go func() {
		st, _ := b.Status(t.Context(), "r-0123456789abcdef")
		polled <- st
	}()
	select {
	case st := <-polled:
		if st.State != warden.StateRunning || st.Usage != want {
			t.Errorf("Status = %+v, want the running job with %+v", st, want)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Status waited on the hanging guest call")
	}
	if got := guestCalls(t, calls); got != hanging {
		t.Errorf("%d guest calls, want %d: the hanging call ended before Status was checked", got, hanging)
	}
}

// TestSampleLimitOnALiveJob: a sample that hangs while the job runs on is
// ended by its limit, the kept figures stand, and the samples after it
// still land.
func TestSampleLimitOnALiveJob(t *testing.T) {
	b, answer, calls, _ := samplingBackend(t, func(b *Backend) { b.sampleLimit = 100 * time.Millisecond })
	guestAnswers(t, answer, "300\n")
	want := warden.Usage{MemoryCurrent: 300, MemoryPeak: 300}
	awaitUsage(t, b, want)

	t.Setenv("FAKE_TART_HANG", "memory")
	n := guestCalls(t, calls)
	// Two calls more than when the hang was set: at least one that hung
	// was ended, by its limit alone, for the next to start.
	awaitGuestCalls(t, calls, n+1)
	if st := status(t, b); st.Usage != want {
		t.Errorf("after hung samples: %+v, want %+v", st.Usage, want)
	}
	t.Setenv("FAKE_TART_HANG", "")
	guestAnswers(t, answer, "100\n")
	awaitUsage(t, b, warden.Usage{MemoryCurrent: 100, MemoryPeak: 300})
}

// TestSampleAnswerBounded: a guest that answers a sample with far more than
// a size can need is a missing sample, even when the answer would parse
// (leading zeros), and the host keeps no more than the bound of it.
func TestSampleAnswerBounded(t *testing.T) {
	b, answer, calls, _ := samplingBackend(t)
	guestAnswers(t, answer, "500\n")
	want := warden.Usage{MemoryCurrent: 500, MemoryPeak: 500}
	awaitUsage(t, b, want)
	guestAnswers(t, answer, strings.Repeat("0", 1<<20)+"300\n")
	awaitGuestCalls(t, calls, guestCalls(t, calls)+2)
	if st := status(t, b); st.Usage != want {
		t.Errorf("after an oversized answer: %+v, want %+v", st.Usage, want)
	}

	var kept memoryAnswer
	if n, err := kept.Write([]byte(strings.Repeat("0", 1<<20))); err == nil || n != 0 {
		t.Errorf("Write of 1 MiB = %d, %v; want it refused", n, err)
	}
	if _, err := kept.Write([]byte("9223372036854775807\n")); err != nil {
		t.Errorf("Write of the largest size: %v", err)
	}
	if _, err := kept.Write([]byte(strings.Repeat("0", maxMemoryAnswer))); err == nil || len(kept) > maxMemoryAnswer {
		t.Errorf("kept %d bytes, err %v; want at most %d and a refusal", len(kept), err, maxMemoryAnswer)
	}
}
