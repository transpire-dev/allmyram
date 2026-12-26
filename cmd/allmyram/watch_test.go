// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"allmyram.org/internal/hoard"
)

func TestWatchUsage(t *testing.T) {
	t.Parallel()
	code, out, errs := runCmd(t, "watch", "extra")
	if code != 2 || out != "" || !strings.Contains(errs, "unexpected arguments") {
		t.Errorf("watch extra: code %d, stdout %q, stderr %q; want 2", code, out, errs)
	}
	code, out, errs = runCmd(t, "watch", "-h")
	if code != 0 || out != "" || !strings.Contains(errs, "never prompts") || !strings.Contains(errs, "-config") {
		t.Errorf("watch -h: code %d, stdout %q, stderr %q; want 0 saying it never prompts", code, out, errs)
	}
}

// countingWriter records each Write as one piece.
type countingWriter struct {
	mu     sync.Mutex
	pieces []string
	wrote  chan struct{}
}

func (w *countingWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	w.pieces = append(w.pieces, string(p))
	w.mu.Unlock()
	select {
	case w.wrote <- struct{}{}:
	default:
	}
	return len(p), nil
}

func (w *countingWriter) got() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]string(nil), w.pieces...)
}

func TestWatchPrinterWritesOneLinePerEvent(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 15, 14, 7, 0, 250_000_000, time.UTC)
	w := &countingWriter{}
	print := watchPrinter(w)
	for _, e := range []hoard.Event{
		{Type: hoard.EventDisconnected, Time: hoard.Time{Time: at}, Error: "the sink is too old to follow; upgrade it"},
		{Type: hoard.EventConnected, Time: hoard.Time{Time: at}},
	} {
		if err := print(e); err != nil {
			t.Fatal(err)
		}
	}
	got := w.got()
	want := []string{
		`{"type":"disconnected","time":"2026-12-15T14:07:00.250000000Z","error":"the sink is too old to follow; upgrade it"}` + "\n",
		`{"type":"connected","time":"2026-12-15T14:07:00.250000000Z"}` + "\n",
	}
	if len(got) != len(want) {
		t.Fatalf("%d writes, want %d: %q", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("write %d = %q, want %q", i, got[i], want[i])
		}
	}
}

type failingWriter struct{ err error }

func (w failingWriter) Write([]byte) (int, error) { return 0, w.err }

func openedHoard(t *testing.T) *hoard.Hoard {
	t.Helper()
	config, _ := laptopWithDayKey(t, time.Hour)
	h, err := openHoard(config)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func TestWatchExitsZeroWhenItsOutputCloses(t *testing.T) {
	t.Parallel()
	for _, err := range []error{syscall.EPIPE, io.ErrClosedPipe} {
		var errb bytes.Buffer
		code := watchUntil(context.Background(), openedHoard(t), failingWriter{err}, &errb)
		if code != 0 || errb.Len() != 0 {
			t.Errorf("%v: code %d, stderr %q; want 0 and quiet", err, code, errb.String())
		}
	}
}

func TestWatchReportsAWriteThatFailsOtherwise(t *testing.T) {
	t.Parallel()
	var errb bytes.Buffer
	code := watchUntil(context.Background(), openedHoard(t), failingWriter{errors.New("disk on fire")}, &errb)
	if code != 1 || !strings.Contains(errb.String(), "allmyram watch: could not write the output: disk on fire") {
		t.Errorf("code %d, stderr %q; want 1 saying the write failed", code, errb.String())
	}
}

func TestWatchPrintsEventsUntilInterrupted(t *testing.T) {
	t.Parallel()
	w := &countingWriter{wrote: make(chan struct{}, 1)}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h := openedHoard(t)
	done := make(chan int, 1)
	var errb bytes.Buffer
	go func() { done <- watchUntil(ctx, h, w, &errb) }()
	select {
	case <-w.wrote:
	case <-time.After(10 * time.Second):
		t.Fatal("no event written")
	}
	cancel()
	select {
	case code := <-done:
		if code != 0 || errb.Len() != 0 {
			t.Errorf("code %d, stderr %q; want 0 and quiet", code, errb.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("watch did not return after its context ended")
	}
	for _, piece := range w.got() {
		var e hoard.Event
		if !strings.HasSuffix(piece, "\n") || strings.Count(piece, "\n") != 1 || json.Unmarshal([]byte(piece), &e) != nil || e.Type == "" {
			t.Errorf("write %q is not one JSON line", piece)
		}
	}
}

// signalingWriter tells when a write has begun.
type signalingWriter struct {
	w       *os.File
	started chan struct{}
}

func (s signalingWriter) Write(p []byte) (int, error) {
	select {
	case s.started <- struct{}{}:
	default:
	}
	return s.w.Write(p)
}

func TestWatchReturnsWhenInterruptedWithAFullPipe(t *testing.T) {
	t.Parallel()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	// Fill the pipe; nobody reads it.
	w.SetWriteDeadline(time.Now().Add(200 * time.Millisecond))
	chunk := make([]byte, 4096)
	for {
		if _, err := w.Write(chunk); err != nil {
			break
		}
	}
	w.SetWriteDeadline(time.Time{})

	sw := signalingWriter{w: w, started: make(chan struct{}, 1)}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h := openedHoard(t)
	done := make(chan int, 1)
	var errb bytes.Buffer
	go func() { done <- watchUntil(ctx, h, sw, &errb) }()
	select {
	case <-sw.started:
	case <-time.After(10 * time.Second):
		t.Fatal("watch never wrote")
	}
	time.Sleep(100 * time.Millisecond)
	cancel()
	select {
	case code := <-done:
		if code != 0 || errb.Len() != 0 {
			t.Errorf("code %d, stderr %q; want 0 and quiet", code, errb.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("watch stayed blocked on a full pipe after its context ended")
	}
}

func TestWatchOnABareDirectory(t *testing.T) {
	t.Parallel()
	config := ledgerConfig(t)
	code, out, errs := runCmd(t, "watch", "--config", config)
	if code != 1 || out != "" || !strings.HasPrefix(errs, "allmyram watch: ") || !strings.Contains(errs, "client.json") {
		t.Errorf("code %d, stdout %q, stderr %q; want 1 naming client.json", code, out, errs)
	}
}

func TestUsageListsWatch(t *testing.T) {
	t.Parallel()
	var errOut bytes.Buffer
	run(nil, nil, &bytes.Buffer{}, &errOut)
	if want := "watch              print the hoard as it changes, one JSON event a line"; !strings.Contains(errOut.String(), want) {
		t.Errorf("usage lacks %q:\n%s", want, errOut.String())
	}
}

func bigEvent() hoard.Event {
	return hoard.Event{Type: hoard.EventDisconnected, Error: strings.Repeat("x", 1<<20)}
}

func TestWatchInterruptedMidWriteDeliversTheLineWhole(t *testing.T) {
	t.Parallel()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	ctx, cancel := context.WithCancel(context.Background())
	var werr error
	out := interruptibleOut(ctx, watchPrinter(w), 5*time.Second, &werr)
	got := make(chan []byte, 1)
	returned := make(chan error, 1)
	go func() { returned <- out(bigEvent()) }()
	time.Sleep(100 * time.Millisecond) // the write is blocked on the full pipe
	cancel()
	go func() {
		// The reader starts reading after the cancel.
		time.Sleep(100 * time.Millisecond)
		b, _ := bufio.NewReader(r).ReadBytes('\n')
		got <- b
	}()
	select {
	case err := <-returned:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("out = %v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("out did not return")
	}
	b := <-got
	if !bytes.HasSuffix(b, []byte("\n")) || json.Unmarshal(b, new(hoard.Event)) != nil {
		t.Errorf("read %d bytes that are not one whole JSON line", len(b))
	}
}

func TestWatchInterruptedWithAStalledReaderReturnsAfterTheGrace(t *testing.T) {
	t.Parallel()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	ctx, cancel := context.WithCancel(context.Background())
	var werr error
	out := interruptibleOut(ctx, watchPrinter(w), 300*time.Millisecond, &werr)
	returned := make(chan error, 1)
	go func() { returned <- out(bigEvent()) }()
	time.Sleep(100 * time.Millisecond)
	start := time.Now()
	cancel()
	select {
	case <-returned:
		if d := time.Since(start); d < 250*time.Millisecond || d > 2*time.Second {
			t.Errorf("returned after %v, want about the 300ms grace", d)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("out stayed blocked on a stalled reader")
	}
}
