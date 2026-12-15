// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package ledger

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var (
	week49 = time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	week50 = time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	week51 = time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
)

// jsonLine is a submit line for t as the ledger writes it, with a newline.
func jsonLine(t *testing.T, kind string, at time.Time, key string) string {
	t.Helper()
	b, err := json.Marshal(Line{Kind: kind, Time: at, Key: key})
	if err != nil {
		t.Fatal(err)
	}
	return string(b) + "\n"
}

// writeWeek writes content to the plain file of the week of at, creating the
// ledger directory.
func writeWeek(t *testing.T, l *Ledger, at time.Time, content string) {
	t.Helper()
	if err := os.MkdirAll(l.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(l.dir, weekFile(at))
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(content); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func readAll(t *testing.T, l *Ledger, since time.Time) []Line {
	t.Helper()
	lines, skipped, err := l.Read(since)
	if err != nil {
		t.Fatal(err)
	}
	if skipped != 0 {
		t.Fatalf("skipped %d lines, want 0", skipped)
	}
	return lines
}

func keys(lines []Line) string {
	var ks []string
	for _, ln := range lines {
		ks = append(ks, ln.Key)
	}
	return strings.Join(ks, ",")
}

func TestReadMissingDirectory(t *testing.T) {
	l, _ := openLedger(t)
	lines, skipped, err := l.Read(time.Time{})
	if err != nil || len(lines) != 0 || skipped != 0 {
		t.Fatalf("Read = %v, %d, %v; want nothing", lines, skipped, err)
	}
}

func TestReadSkipsBrokenLines(t *testing.T) {
	l, _ := openLedger(t)
	writeWeek(t, l, week50, jsonLine(t, KindSubmit, week50, "a")+
		"{\"kind\":\n\nnot json\n"+jsonLine(t, KindEnded, week50, "b"))
	lines, skipped, err := l.Read(time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if got := keys(lines); got != "a,b" {
		t.Errorf("keys %q, want a,b", got)
	}
	if skipped != 2 {
		t.Errorf("skipped %d, want 2", skipped)
	}
}

func TestReadSkipsLinesWithoutKind(t *testing.T) {
	l, _ := openLedger(t)
	writeWeek(t, l, week50, "{\"time\":\"2026-12-09T10:00:00Z\"}\n[1]\n"+jsonLine(t, KindSubmit, week50, "a"))
	lines, skipped, err := l.Read(time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if len(lines) != 1 || skipped != 2 {
		t.Errorf("got %d lines, %d skipped; want 1, 2", len(lines), skipped)
	}
}

func TestReadSinceSkipsOlderWeeks(t *testing.T) {
	l, _ := openLedger(t)
	writeWeek(t, l, week49, jsonLine(t, KindSubmit, week49, "w49"))
	writeWeek(t, l, week50, jsonLine(t, KindSubmit, week50, "w50"))
	writeWeek(t, l, week51, jsonLine(t, KindSubmit, week51, "w51"))
	// since is later in week 50 than the week 50 line; the line still comes back.
	since := week50.Add(24 * time.Hour)
	if got := keys(readAll(t, l, since)); got != "w50,w51" {
		t.Errorf("keys %q, want w50,w51", got)
	}
}

func TestReadIgnoresOtherFiles(t *testing.T) {
	l, _ := openLedger(t)
	writeWeek(t, l, week50, jsonLine(t, KindSubmit, week50, "a"))
	for _, name := range []string{"compress.lock", "notes.txt", ".2026-W50.jsonl.zst1234"} {
		if err := os.WriteFile(filepath.Join(l.dir, name), []byte("garbage\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if got := keys(readAll(t, l, time.Time{})); got != "a" {
		t.Errorf("keys %q, want a", got)
	}
}

func TestReadLongLine(t *testing.T) {
	l, _ := openLedger(t)
	writeWeek(t, l, week50, jsonLine(t, KindSubmit, week50, strings.Repeat("k", MaxLineBytes-200)))
	if lines := readAll(t, l, time.Time{}); len(lines) != 1 {
		t.Errorf("got %d lines, want 1", len(lines))
	}
}

func TestReadSkipsAnOversizedLine(t *testing.T) {
	l, _ := openLedger(t)
	writeWeek(t, l, week50, jsonLine(t, KindSubmit, week50, "a")+
		strings.Repeat("x", 3*MaxLineBytes)+"\n"+jsonLine(t, KindEnded, week50, "b"))
	lines, skipped, err := l.Read(time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if keys(lines) != "a,b" || skipped != 1 {
		t.Errorf("keys %q, skipped %d; want a,b and 1", keys(lines), skipped)
	}
}

func TestReadIgnoresBackupsOfWeekFiles(t *testing.T) {
	l, _ := openLedger(t)
	writeWeek(t, l, week50, jsonLine(t, KindSubmit, week50, "a"))
	backup := filepath.Join(l.dir, "2026-W50.before-edit.jsonl")
	if err := os.WriteFile(backup, []byte(jsonLine(t, KindSubmit, week50, "dup")), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := keys(readAll(t, l, time.Time{})); got != "a" {
		t.Errorf("keys %q, want a", got)
	}
}
