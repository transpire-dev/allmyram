// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package ledger

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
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
	lines, skipped, unread, err := l.Read(since)
	if err != nil || len(unread) != 0 {
		t.Fatalf("err %v, unread %v", err, unread)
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
	lines, skipped, unread, err := l.Read(time.Time{})
	if err != nil || len(unread) != 0 || len(lines) != 0 || skipped != 0 {
		t.Fatalf("Read = %v, %d, %v, %v; want nothing", lines, skipped, unread, err)
	}
}

func TestReadSkipsBrokenLines(t *testing.T) {
	l, _ := openLedger(t)
	writeWeek(t, l, week50, jsonLine(t, KindSubmit, week50, "a")+
		"{\"kind\":\n\nnot json\n"+jsonLine(t, KindEnded, week50, "b"))
	lines, skipped, unread, err := l.Read(time.Time{})
	if err != nil || len(unread) != 0 {
		t.Fatalf("err %v, unread %v", err, unread)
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
	lines, skipped, unread, err := l.Read(time.Time{})
	if err != nil || len(unread) != 0 {
		t.Fatalf("err %v, unread %v", err, unread)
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

func TestReadBeforeReadsOnlyTheWeeksBetween(t *testing.T) {
	l, _ := openLedger(t)
	writeWeek(t, l, week49, jsonLine(t, KindSubmit, week49, "w49"))
	writeWeek(t, l, week50, "not json\n"+jsonLine(t, KindSubmit, week50, "w50"))
	writeWeek(t, l, week51, "not json\n"+jsonLine(t, KindSubmit, week51, "w51"))
	for _, c := range []struct {
		since, before time.Time
		want          string
		skipped       int
	}{
		// Weeks from since's up to, not including, before's.
		{week49.Add(48 * time.Hour), week51, "w49,w50", 1},
		{time.Time{}, week50, "w49", 0},
		{week50, week50.Add(24 * time.Hour), "", 0},
		{week51, week49, "", 0},
	} {
		lines, skipped, unread, err := l.ReadBefore(c.since, c.before)
		if err != nil || len(unread) != 0 || keys(lines) != c.want || skipped != c.skipped {
			t.Errorf("ReadBefore(%v, %v) = %q, %d skipped, %v unread, %v; want %q, %d skipped",
				c.since, c.before, keys(lines), skipped, unread, err, c.want, c.skipped)
		}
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

func TestReadLineOfExactlyMaxLineBytes(t *testing.T) {
	l, _ := openLedger(t)
	pad := MaxLineBytes - len(jsonLine(t, KindSubmit, week50, "k")) + 1
	line := jsonLine(t, KindSubmit, week50, strings.Repeat("k", pad))
	if len(line) != MaxLineBytes {
		t.Fatalf("line is %d bytes, want %d", len(line), MaxLineBytes)
	}
	writeWeek(t, l, week50, line+jsonLine(t, KindEnded, week50, "b"))
	lines := readAll(t, l, time.Time{})
	if len(lines) != 2 {
		t.Fatalf("got %d lines, want 2", len(lines))
	}
	if lines[1].Key != "b" {
		t.Errorf("second line key %q, want b", lines[1].Key)
	}
}

func TestReadSkipsAnOversizedLine(t *testing.T) {
	l, _ := openLedger(t)
	writeWeek(t, l, week50, jsonLine(t, KindSubmit, week50, "a")+
		strings.Repeat("x", 3*MaxLineBytes)+"\n"+jsonLine(t, KindEnded, week50, "b"))
	lines, skipped, unread, err := l.Read(time.Time{})
	if err != nil || len(unread) != 0 {
		t.Fatalf("err %v, unread %v", err, unread)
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

func TestReadSkipsAFileItCannotDecompress(t *testing.T) {
	l, _ := openLedger(t)
	l.now = func() time.Time { return week51 }
	writeWeek(t, l, week49, jsonLine(t, KindSubmit, week49, "a"))
	writeWeek(t, l, week50, jsonLine(t, KindSubmit, week50, "b"))
	writeWeek(t, l, week51, jsonLine(t, KindSubmit, week51, "c"))
	if err := l.CompressFinished(); err != nil {
		t.Fatal(err)
	}
	bad := "2026-W50.jsonl.zst"
	if err := os.WriteFile(filepath.Join(l.dir, bad), []byte("this is not zstd data at all"), 0o600); err != nil {
		t.Fatal(err)
	}
	lines, skipped, unread, err := l.Read(time.Time{})
	if err != nil || skipped != 0 {
		t.Fatalf("err %v, skipped %d", err, skipped)
	}
	if got := keys(lines); got != "a,c" {
		t.Errorf("keys %q, want a,c", got)
	}
	if !slices.Equal(unread, []string{bad}) {
		t.Errorf("unread %v, want [%s]", unread, bad)
	}
}

func TestReadKeepsTheFramesBeforeATruncatedOne(t *testing.T) {
	l, _ := openLedger(t)
	l.now = func() time.Time { return week51 }
	writeWeek(t, l, week50, jsonLine(t, KindSubmit, week50, "a"))
	if err := l.CompressFinished(); err != nil {
		t.Fatal(err)
	}
	writeWeek(t, l, week50, jsonLine(t, KindSubmit, week50, "b"))
	if err := l.CompressFinished(); err != nil {
		t.Fatal(err)
	}
	name := "2026-W50.jsonl.zst"
	path := filepath.Join(l.dir, name)
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(path, fi.Size()-3); err != nil {
		t.Fatal(err)
	}
	lines, _, unread, err := l.Read(time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if got := keys(lines); got != "a" {
		t.Errorf("keys %q, want a", got)
	}
	if !slices.Equal(unread, []string{name}) {
		t.Errorf("unread %v, want [%s]", unread, name)
	}
}

// Stamps are equal while nothing is written, and differ after an append
// and after compression.
func TestStamps(t *testing.T) {
	l, _ := openLedger(t)
	l.now = func() time.Time { return week51 }
	if s, err := l.Stamps(); err != nil || s != nil {
		t.Fatalf("Stamps of a missing ledger = %v, %v; want none", s, err)
	}
	writeWeek(t, l, week50, jsonLine(t, KindSubmit, week50, "a"))
	writeWeek(t, l, week51, jsonLine(t, KindSubmit, week51, "b"))
	stamps := func() []FileStamp {
		t.Helper()
		s, err := l.Stamps()
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	first := stamps()
	if len(first) != 2 || first[0].Name != "2026-W50.jsonl" || first[1].Name != "2026-W51.jsonl" {
		t.Fatalf("Stamps = %+v; want the two weeks by name", first)
	}
	if again := stamps(); !slices.Equal(first, again) {
		t.Errorf("Stamps changed with nothing written: %+v, then %+v", first, again)
	}
	writeWeek(t, l, week51, jsonLine(t, KindEnded, week51, "b"))
	appended := stamps()
	if slices.Equal(first, appended) {
		t.Errorf("Stamps did not change after an append: %+v", appended)
	}
	if err := l.CompressFinished(); err != nil {
		t.Fatal(err)
	}
	if compressed := stamps(); slices.Equal(appended, compressed) || compressed[0].Name != "2026-W50.jsonl.zst" {
		t.Errorf("Stamps after compression = %+v; want week 50 compressed", compressed)
	}
}
