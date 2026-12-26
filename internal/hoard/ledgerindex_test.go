// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package hoard

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"allmyram.org/internal/ledger"
)

// A Hoard reads its ledger again for Output only when the ledger has
// changed: a week it cannot read any more is not noticed while nothing is
// appended, and a run appended since is found.
func TestOutputReadsTheLedgerAgainOnlyWhenItChanged(t *testing.T) {
	skipAsRoot(t)
	f := &fakeLaptop{sink: "collector"}
	h := newTestHoard(t, f, testNow)
	old := testNow.Add(-20 * 24 * time.Hour)
	appendLines(t, h, startedRun("k1", rid(1), old)...)
	appendLines(t, h, startedRun("k2", rid(2), testNow.Add(-time.Hour))...)

	if _, err := h.Output(context.Background(), "k1", 0, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Output(context.Background(), "k3", 0, 0); !errors.Is(err, ErrNoSuchRun) {
		t.Fatalf("Output(k3) = %v; want ErrNoSuchRun", err)
	}

	// The old week cannot be read now; its name, size and time are as they were.
	week := filepath.Join(h.dir.File("ledger"), weekFileName(old))
	if _, err := os.Stat(week); err != nil {
		week += ".zst" // compressed, as a finished week
	}
	if err := os.Chmod(week, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(week, 0o600) })
	if _, err := h.Output(context.Background(), "k1", 0, 0); err != nil {
		t.Errorf("Output(k1) with the ledger unchanged = %v; want the run found without reading the ledger again", err)
	}

	// A run appended since is found, and the week that cannot be read is
	// read again, and said so for a run not found.
	appendLines(t, h, startedRun("k3", rid(3), testNow.Add(-time.Minute))...)
	if _, err := h.Output(context.Background(), "k3", 0, 0); err != nil {
		t.Errorf("Output(k3) after it was appended = %v", err)
	}
	if _, err := h.Output(context.Background(), "k9", 0, 0); !errors.Is(err, ErrLaptopFiles) {
		t.Errorf("Output(k9) with a week unreadable = %v; want ErrLaptopFiles", err)
	}

	// A ledger not read whole was not kept: once the week can be read again,
	// with nothing appended, the whole ledger is read.
	if err := os.Chmod(week, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Output(context.Background(), "k9", 0, 0); !errors.Is(err, ErrNoSuchRun) {
		t.Errorf("Output(k9) with the week readable again = %v; want ErrNoSuchRun", err)
	}
}

// A run that ends after Output found it running is ended for Cancel and
// Output at once: the index is not stale.
func TestLedgerLookupSeesARunEnd(t *testing.T) {
	f := &fakeLaptop{sink: "collector"}
	h := newTestHoard(t, f, testNow)
	appendLines(t, h, submitLine("k1", "alpha", "repo-a", testNow.Add(-time.Hour)))
	if _, err := h.Output(context.Background(), "k1", 0, 0); !errors.Is(err, ErrNeverStarted) {
		t.Fatalf("Output(k1) before its start = %v; want ErrNeverStarted", err)
	}
	appendLines(t, h, startedLine("k1", rid(1), "alpha", testNow.Add(-59*time.Minute)))
	if err := h.Cancel(context.Background(), "k1"); err != nil {
		t.Errorf("Cancel(k1) after its start = %v", err)
	}
	if got := f.cancels(); len(got) != 1 || got[0] != (cancelCall{"alpha", rid(1)}) {
		t.Errorf("cancelled %v; want k1's run on alpha", got)
	}
}

// Many requests at once find their runs.
func TestLedgerLookupConcurrently(t *testing.T) {
	f := &fakeLaptop{sink: "collector"}
	h := newTestHoard(t, f, testNow)
	for i := range 20 {
		appendLines(t, h, startedRun(fmt.Sprintf("k%d", i), rid(i), testNow.Add(-time.Duration(i)*time.Hour))...)
	}
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Go(func() {
			if _, err := h.Output(context.Background(), fmt.Sprintf("k%d", i), 0, 0); err != nil {
				t.Errorf("Output(k%d) = %v", i, err)
			}
		})
		if i%5 == 0 {
			appendLines(t, h, startedRun(fmt.Sprintf("n%d", i), rid(100+i), testNow)...)
		}
	}
	wg.Wait()
}

// weekFileName is the ledger's plain file for the week of t.
func weekFileName(t time.Time) string {
	y, w := t.UTC().ISOWeek()
	return fmt.Sprintf("%04d-W%02d.jsonl", y, w)
}

// BenchmarkOutputLedgerLookup is one page of Output with a year of ledger
// weeks behind it, 300 runs a week, all but the current week compressed.
// The sink answers at once with no rows, so the time is the laptop's.
//
//	go test ./internal/hoard -run '^$' -bench OutputLedgerLookup
func BenchmarkOutputLedgerLookup(b *testing.B) {
	f := &fakeLaptop{sink: "collector"}
	h := newTestHoard(b, f, time.Now())
	l := ledger.Open(h.dir)
	now := time.Now()
	for week := range 52 {
		for i := range 300 {
			at := now.Add(-time.Duration(week)*7*24*time.Hour - time.Duration(i)*time.Minute)
			n := week*1000 + i
			for _, line := range startedRun(fmt.Sprintf("k%d", n), rid(n), at) {
				if err := l.Append(line); err != nil && !errors.Is(err, ledger.ErrCompress) {
					b.Fatal(err)
				}
			}
		}
	}
	if err := l.CompressFinished(); err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	for b.Loop() {
		if _, err := h.Output(context.Background(), "k1", 0, 0); err != nil {
			b.Fatal(err)
		}
	}
}
