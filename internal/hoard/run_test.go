// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package hoard

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"allmyram.org/internal/laptopdir"
	"allmyram.org/internal/ledger"
	"allmyram.org/internal/runner"
	"allmyram.org/internal/sinkquery"
)

// Run finds one run by its key or its run ID in the whole ledger, older
// weeks included, joined with the sink as Runs joins it.
func TestRunByKeyOrRunID(t *testing.T) {
	old := testNow.Add(-40 * 24 * time.Hour)
	f := &fakeLaptop{sink: "collector", answer: sinkWith(t, nil, []sinkquery.ActiveRun{activeRow("alpha", rid(2), 5, 1<<20)})}
	h := newTestHoard(t, f, testNow)
	appendLines(t, h, startedRun("k1", rid(1), old)...)
	appendLines(t, h, startedRun("k2", rid(2), testNow.Add(-10*time.Minute))...)

	for _, id := range []string{"k1", rid(1)} {
		r, sink, ok := h.Run(context.Background(), id)
		if !ok || r.Key != "k1" || r.RunID != rid(1) || r.State != ledger.StateStarted || r.Submit == nil {
			t.Errorf("Run(%s) = %s, %v; want k1, started, with its submit", id, mustJSON(t, r), ok)
		}
		if !sink.Answered || sink.Name != "collector" {
			t.Errorf("Run(%s): sink = %+v; want answered by collector", id, sink)
		}
	}
	r, _, ok := h.Run(context.Background(), "k2")
	if !ok || r.State != StateRunning || r.Live == nil || r.Live.MemoryBytes != 1<<20 || r.DurationSeconds == nil {
		t.Errorf("Run(k2) = %s; want running, with live and a duration", mustJSON(t, r))
	}
}

// Run asks the sink how a run ended, as Runs does, and caches the ending.
func TestRunGetsItsEndingFromTheSink(t *testing.T) {
	end := sinkEnd(rid(1), testNow.Add(-time.Hour))
	f := &fakeLaptop{sink: "collector", answer: sinkWith(t, []sinkquery.RunEnd{end}, nil)}
	h := newTestHoard(t, f, testNow)
	appendLines(t, h, startedRun("k1", rid(1), testNow.Add(-time.Hour-time.Minute))...)
	appendLines(t, h, startedRun("k2", rid(2), testNow.Add(-time.Hour))...)

	r, _, ok := h.Run(context.Background(), "k1")
	if !ok || r.State != ledger.StateEnded || r.End == nil || r.End.From != ledger.FromSink || r.PeakMemoryBytes == nil {
		t.Fatalf("Run = %s; want ended by the sink, with its peak memory", mustJSON(t, r))
	}
	var asked []string
	for _, req := range f.requests() {
		if req.Name == sinkquery.Runs {
			asked = append(asked, req.RunIDs...)
		}
	}
	if !slices.Equal(asked, []string{rid(1)}) {
		t.Errorf("asked the sink about %v; want %s alone", asked, rid(1))
	}
	if got := len(sinkLines(t, h)); got != 1 {
		t.Errorf("the ledger holds %d sink endings; want 1", got)
	}
}

func TestRunNotInTheLedger(t *testing.T) {
	f := &fakeLaptop{sink: "collector", answer: sinkWith(t, nil, []sinkquery.ActiveRun{activeRow("alpha", rid(9), 5, 1)})}
	h := newTestHoard(t, f, testNow)
	appendLines(t, h, startedRun("k1", rid(1), testNow.Add(-time.Hour))...)
	// A run from elsewhere is the sink's, not the ledger's.
	for _, id := range []string{"k9", rid(9), ""} {
		if r, _, ok := h.Run(context.Background(), id); ok {
			t.Errorf("Run(%q) = %s; want none", id, mustJSON(t, r))
		}
	}
	if got := requestNames(f.requests()); got != "" {
		t.Errorf("asked the sink %s; want nothing", got)
	}
}

// Without the sink a run is the ledger's, and the sink's status says why.
func TestRunWhenTheSinkCannotAnswer(t *testing.T) {
	f := &fakeLaptop{sink: "collector", answer: func(context.Context, sinkquery.Request) ([]byte, error) {
		return nil, errors.New("no route")
	}}
	h := newTestHoard(t, f, testNow)
	appendLines(t, h, startedRun("k1", rid(1), testNow.Add(-time.Hour))...)
	r, sink, ok := h.Run(context.Background(), "k1")
	if !ok || r.State != ledger.StateStarted {
		t.Errorf("Run = %s, %v; want started", mustJSON(t, r), ok)
	}
	if !sink.Asked || sink.Answered || sink.Error != "no route" {
		t.Errorf("sink = %+v; want asked, not answered, no route", sink)
	}
}

// outputRows is the sink's output answer: one row a frame, each with more.
func outputRows(more bool, frames ...string) []byte {
	var b []byte
	for i, text := range frames {
		b = fmt.Appendf(b, `{"stream":"stdout","offset":%d,"bytes":%d,"time":1765843620250000001,"text":%q,"binary":false,"more":%t,"later":"kept"}`+"\n",
			i*10, len(text), text, more)
	}
	return b
}

// Output is the sink's output rows for the run's run ID, from the offsets
// given, without their more field, which becomes the answer's.
func TestOutput(t *testing.T) {
	f := &fakeLaptop{sink: "collector", answer: func(_ context.Context, req sinkquery.Request) ([]byte, error) {
		if req.Name != sinkquery.Output {
			return nil, fmt.Errorf("unexpected query %q", req.Name)
		}
		return outputRows(true, "hello\n", "world\n"), nil
	}}
	h := newTestHoard(t, f, testNow)
	appendLines(t, h, startedRun("k1", rid(1), testNow.Add(-time.Hour))...)

	for _, id := range []string{"k1", rid(1)} {
		out, err := h.Output(context.Background(), id, 10, 20)
		if err != nil {
			t.Fatal(err)
		}
		if !out.More || len(out.Frames) != 2 {
			t.Fatalf("Output(%s) = %s; want two frames and more", id, mustJSON(t, out))
		}
		var frame map[string]any
		if err := json.Unmarshal(out.Frames[0], &frame); err != nil {
			t.Fatal(err)
		}
		if _, ok := frame["more"]; ok || frame["text"] != "hello\n" || frame["later"] != "kept" {
			t.Errorf("frame = %s; want the sink's row without more, its other fields kept", out.Frames[0])
		}
		// The sink's time keeps every nanosecond: it is passed on as sent.
		if !strings.Contains(string(out.Frames[0]), `"time":1765843620250000001`) {
			t.Errorf("frame = %s; want the sink's time as it sent it", out.Frames[0])
		}
	}
	want := sinkquery.Request{Name: sinkquery.Output, RunIDs: []string{rid(1)}, StdoutOffset: 10, StderrOffset: 20}
	for _, req := range f.requests() {
		if !slices.Equal(req.RunIDs, want.RunIDs) || req.StdoutOffset != 10 || req.StderrOffset != 20 || req.Hours != 0 {
			t.Errorf("asked %+v; want %+v", req, want)
		}
	}
}

func TestOutputWithNoFrames(t *testing.T) {
	f := &fakeLaptop{sink: "collector"}
	h := newTestHoard(t, f, testNow)
	appendLines(t, h, startedRun("k1", rid(1), testNow.Add(-time.Hour))...)
	out, err := h.Output(context.Background(), "k1", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got := mustJSON(t, out); got != `{"frames":[],"more":false}` {
		t.Errorf("Output = %s; want no frames and no more", got)
	}
}

func TestOutputErrors(t *testing.T) {
	failing := errors.New("no route")
	f := &fakeLaptop{sink: "collector", answer: func(context.Context, sinkquery.Request) ([]byte, error) { return nil, failing }}
	h := newTestHoard(t, f, testNow)
	appendLines(t, h, startedRun("k1", rid(1), testNow.Add(-time.Hour))...)
	appendLines(t, h, submitLine("k2", "alpha", "repo-a", testNow.Add(-time.Hour)))

	if _, err := h.Output(context.Background(), "k9", 0, 0); !errors.Is(err, ErrNoSuchRun) {
		t.Errorf("Output(k9) = %v; want ErrNoSuchRun", err)
	}
	if _, err := h.Output(context.Background(), "k2", 0, 0); !errors.Is(err, ErrNeverStarted) {
		t.Errorf("Output(k2) = %v; want ErrNeverStarted", err)
	}
	if _, err := h.Output(context.Background(), "k1", 0, 0); !errors.Is(err, failing) {
		t.Errorf("Output(k1) = %v; want the sink's error", err)
	}
	if _, err := h.Output(context.Background(), "k1", -1, 0); err == nil || !strings.Contains(err.Error(), "negative") {
		t.Errorf("Output(k1, -1) = %v; want an error about the offset", err)
	}
	if n := len(f.requests()); n != 1 {
		t.Errorf("asked the sink %d times; want once, for k1", n)
	}

	f.sink = ""
	if _, err := h.Output(context.Background(), "k1", 0, 0); !errors.Is(err, ErrNoSink) {
		t.Errorf("with no sink, Output = %v; want ErrNoSink", err)
	}
}

// Cancel finds the run's runner and run ID in the ledger and cancels it
// there through the laptop, which never prompts.
func TestCancel(t *testing.T) {
	f := &fakeLaptop{}
	h := newTestHoard(t, f, testNow)
	old := testNow.Add(-40 * 24 * time.Hour)
	appendLines(t, h, submitLine("k1", "bravo", "repo-a", old), startedLine("k1", rid(1), "bravo", old.Add(time.Minute)))
	for _, id := range []string{"k1", rid(1)} {
		if err := h.Cancel(context.Background(), id); err != nil {
			t.Fatalf("Cancel(%s) = %v", id, err)
		}
	}
	want := []cancelCall{{"bravo", rid(1)}, {"bravo", rid(1)}}
	if got := f.cancels(); !slices.Equal(got, want) {
		t.Errorf("cancelled %v; want %v", got, want)
	}
}

func TestCancelErrors(t *testing.T) {
	f := &fakeLaptop{}
	h := newTestHoard(t, f, testNow)
	appendLines(t, h, startedRun("k1", rid(1), testNow.Add(-time.Hour))...)
	appendLines(t, h, submitLine("k2", "alpha", "repo-a", testNow.Add(-time.Hour)))

	if err := h.Cancel(context.Background(), "k9"); !errors.Is(err, ErrNoSuchRun) {
		t.Errorf("Cancel(k9) = %v; want ErrNoSuchRun", err)
	}
	err := h.Cancel(context.Background(), "k2")
	if !errors.Is(err, ErrNeverStarted) || !strings.Contains(err.Error(), "k2") {
		t.Errorf("Cancel(k2) = %v; want ErrNeverStarted naming k2", err)
	}
	if got := f.cancels(); len(got) != 0 {
		t.Errorf("cancelled %v; want nothing", got)
	}

	// The runner's own words for a sandbox it is still stopping, in either
	// of its two cases, are ErrStillStopping, and keep the words.
	for _, words := range []string{
		fmt.Sprintf("run %s has ended (Cancelled), but its sandbox is not stopped yet; %s (details in the runner's log)", rid(1), runner.StillStopping),
		fmt.Sprintf("run %s is not stopped yet: the warden could not stop it, and %s (details in the runner's log)", rid(1), runner.StillStopping),
	} {
		refusal := fmt.Errorf("alpha: %s", words)
		f.cancel = func(context.Context, string, string) error { return refusal }
		err = h.Cancel(context.Background(), "k1")
		if !errors.Is(err, ErrStillStopping) || !errors.Is(err, refusal) || err.Error() != refusal.Error() {
			t.Errorf("Cancel = %v; want ErrStillStopping with the runner's words", err)
		}
	}

	// Any other failure, a busy day key's included, is passed on as it is.
	f.cancel = func(context.Context, string, string) error { return fmt.Errorf("alpha: %w", laptopdir.ErrDayKeyBusy) }
	if err := h.Cancel(context.Background(), "k1"); !errors.Is(err, laptopdir.ErrDayKeyBusy) || errors.Is(err, ErrStillStopping) {
		t.Errorf("Cancel = %v; want the day key's error alone", err)
	}
}

// With part of the ledger unread, a run it gives no run ID for may have
// one there: the error says so, with neither sentinel. A run ID found is
// still used.
func TestLedgerRunIDWithALedgerReadInPart(t *testing.T) {
	f := &fakeLaptop{}
	h := newTestHoard(t, f, testNow)
	appendLines(t, h, startedRun("k1", rid(1), testNow.Add(-time.Hour))...)
	appendLines(t, h, submitLine("k2", "alpha", "repo-a", testNow.Add(-time.Hour)))
	if err := os.WriteFile(filepath.Join(h.dir.File("ledger"), "2026-W50.jsonl.zst"), []byte("this is not zstd data at all"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"k2", "k9"} {
		err := h.Cancel(context.Background(), id)
		if err == nil || errors.Is(err, ErrNoSuchRun) || errors.Is(err, ErrNeverStarted) || !errors.Is(err, ErrLaptopFiles) || !strings.Contains(err.Error(), "2026-W50.jsonl.zst") {
			t.Errorf("Cancel(%s) = %v; want ErrLaptopFiles naming the unread file, with neither other sentinel", id, err)
		}
	}
	if err := h.Cancel(context.Background(), "k1"); err != nil {
		t.Errorf("Cancel(k1) = %v", err)
	}
	// A refused submit's ending says for sure the run never started.
	appendLines(t, h, submitLine("k3", "alpha", "repo-a", testNow.Add(-time.Hour)),
		clientEndLine("k3", "", "alpha", testNow.Add(-time.Hour), ledger.End{Reason: ledger.ReasonRefused, Detail: "no room"}))
	if err := h.Cancel(context.Background(), "k3"); !errors.Is(err, ErrNeverStarted) {
		t.Errorf("Cancel(k3) = %v; want ErrNeverStarted", err)
	}
	if got := f.cancels(); !slices.Equal(got, []cancelCall{{"alpha", rid(1)}}) {
		t.Errorf("cancelled %v; want k1's run alone", got)
	}
}

// A ledger whose directory cannot be listed, or a client config that
// cannot be read, is the laptop's own files failing: ErrLaptopFiles, with
// their own words.
func TestOutputAndCancelWhenTheLaptopsFilesCannotBeRead(t *testing.T) {
	f := &fakeLaptop{sink: "collector"}
	h := newTestHoard(t, f, testNow)
	appendLines(t, h, startedRun("k1", rid(1), testNow.Add(-time.Hour))...)

	// A config that is there but cannot be read.
	if err := os.WriteFile(h.dir.ConfigPath, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	unreadable := errors.New("client.json: permission denied")
	f.sinkErr = unreadable
	_, err := h.Output(context.Background(), "k1", 0, 0)
	if !errors.Is(err, ErrLaptopFiles) || !errors.Is(err, unreadable) || err.Error() != unreadable.Error() {
		t.Errorf("Output with an unreadable config = %v; want ErrLaptopFiles in the config's words", err)
	}
	if n := len(f.requests()); n != 0 {
		t.Errorf("asked the sink %d times; want none", n)
	}
	f.sinkErr = nil

	if os.Geteuid() == 0 {
		t.Skip("root reads a directory whatever its mode")
	}
	ledgerDir := h.dir.File("ledger")
	if err := os.Chmod(ledgerDir, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(ledgerDir, 0o700) })
	if _, err := h.Output(context.Background(), "k1", 0, 0); !errors.Is(err, ErrLaptopFiles) || errors.Is(err, ErrNoSuchRun) {
		t.Errorf("Output with an unlistable ledger = %v; want ErrLaptopFiles", err)
	}
	if err := h.Cancel(context.Background(), "k1"); !errors.Is(err, ErrLaptopFiles) || errors.Is(err, ErrNoSuchRun) {
		t.Errorf("Cancel with an unlistable ledger = %v; want ErrLaptopFiles", err)
	}
	if got := f.cancels(); len(got) != 0 {
		t.Errorf("cancelled %v; want nothing", got)
	}
}
