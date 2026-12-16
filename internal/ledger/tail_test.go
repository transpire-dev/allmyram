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

// fillWeek writes about size bytes of whole submit lines to the plain file of
// week50, for a file that already holds a lot when a tail starts.
func fillWeek(t *testing.T, l *Ledger, size int) {
	t.Helper()
	one := jsonLine(t, KindSubmit, week50, "old")
	writeWeek(t, l, week50, strings.Repeat(one, size/len(one)+1))
}

// readNew is t.ReadNew, failing the test on a file it could not read.
func readNew(t *testing.T, tl *Tail) NewLines {
	t.Helper()
	n := tl.ReadNew()
	if len(n.Unread) != 0 {
		t.Fatalf("unread %v", n.Unread)
	}
	return n
}

func TestTailStartsAtTheEnd(t *testing.T) {
	l, _ := openLedger(t)
	writeWeek(t, l, week49, jsonLine(t, KindSubmit, week49, "a"))
	writeWeek(t, l, week50, jsonLine(t, KindSubmit, week50, "b"))
	tl := l.Tail()
	if n := readNew(t, tl); len(n.Lines) != 0 || n.Skipped != 0 {
		t.Fatalf("first read gave %d lines, %d skipped; want nothing", len(n.Lines), n.Skipped)
	}
	if got := tl.opens.Load(); got != 0 {
		t.Errorf("%d files opened with nothing new, want 0", got)
	}
	writeWeek(t, l, week50, jsonLine(t, KindSubmit, week50, "c"))
	if got := keys(readNew(t, tl).Lines); got != "c" {
		t.Errorf("keys %q, want c", got)
	}
}

func TestTailReadsOnlyNewBytes(t *testing.T) {
	l, _ := openLedger(t)
	fillWeek(t, l, 1<<20)
	tl := l.Tail()
	added := jsonLine(t, KindStarted, week50, "new")
	writeWeek(t, l, week50, added)
	if got := keys(readNew(t, tl).Lines); got != "new" {
		t.Errorf("keys %q, want new", got)
	}
	if got := tl.bytesRead.Load(); got != int64(len(added)) {
		t.Errorf("read %d bytes, want %d (the line appended)", got, len(added))
	}
}

func TestTailHoldsBackAPartialLine(t *testing.T) {
	l, _ := openLedger(t)
	writeWeek(t, l, week50, jsonLine(t, KindSubmit, week50, "a"))
	tl := l.Tail()
	whole := jsonLine(t, KindSubmit, week50, "b")
	half := len(whole) / 2
	writeWeek(t, l, week50, whole[:half])
	if n := readNew(t, tl); len(n.Lines) != 0 || n.Skipped != 0 {
		t.Fatalf("half a line gave %d lines, %d skipped; want nothing", len(n.Lines), n.Skipped)
	}
	writeWeek(t, l, week50, whole[half:])
	if got := keys(readNew(t, tl).Lines); got != "b" {
		t.Errorf("keys %q, want b", got)
	}
}

func TestTailReadsANewWeekFromTheStart(t *testing.T) {
	l, _ := openLedger(t)
	writeWeek(t, l, week50, jsonLine(t, KindSubmit, week50, "a"))
	tl := l.Tail()
	writeWeek(t, l, week51, jsonLine(t, KindSubmit, week51, "b")+jsonLine(t, KindStarted, week51, "c"))
	if got := keys(readNew(t, tl).Lines); got != "b,c" {
		t.Errorf("keys %q, want b,c", got)
	}
}

func TestTailForgetsARemovedFileAndReadsARecreatedOneFromTheStart(t *testing.T) {
	l, _ := openLedger(t)
	l.now = func() time.Time { return week51 }
	writeWeek(t, l, week50, jsonLine(t, KindSubmit, week50, "a")+jsonLine(t, KindStarted, week50, "b"))
	tl := l.Tail()
	if err := l.CompressFinished(); err != nil {
		t.Fatal(err)
	}
	if n := readNew(t, tl); len(n.Lines) != 0 {
		t.Fatalf("compression gave %d lines, want none", len(n.Lines))
	}
	// The week's file comes back shorter than the place the tail had in it.
	writeWeek(t, l, week50, jsonLine(t, KindEnded, week50, "c"))
	if got := keys(readNew(t, tl).Lines); got != "c" {
		t.Errorf("keys %q, want c", got)
	}
}

func TestTailReadsAFileReplacedBetweenReadsFromTheStart(t *testing.T) {
	l, _ := openLedger(t)
	l.now = func() time.Time { return week51 }
	writeWeek(t, l, week50, jsonLine(t, KindSubmit, week50, "a"))
	tl := l.Tail()
	if err := l.CompressFinished(); err != nil {
		t.Fatal(err)
	}
	// Compressed and recreated with more than it held before, all between
	// two reads: its size says nothing, only that it is another file.
	writeWeek(t, l, week50, jsonLine(t, KindEnded, week50, "b")+jsonLine(t, KindEnded, week50, "c"))
	if got := keys(readNew(t, tl).Lines); got != "b,c" {
		t.Errorf("keys %q, want b,c", got)
	}
}

// A filesystem may give a recreated file the number of the one just removed
// (ext4 does), so the file's identity cannot tell them apart. Rewriting in
// place gives the same condition everywhere.
func TestTailReadsAFileRewrittenInPlaceFromTheStart(t *testing.T) {
	l, _ := openLedger(t)
	l.now = func() time.Time { return week51 }
	writeWeek(t, l, week50, jsonLine(t, KindSubmit, week50, "a"))
	tl := l.Tail()
	rewritten := jsonLine(t, KindEnded, week50, "b") + jsonLine(t, KindEnded, week50, "c")
	if err := os.WriteFile(filepath.Join(l.dir, weekFile(week50)), []byte(rewritten), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := keys(readNew(t, tl).Lines); got != "b,c" {
		t.Errorf("keys %q, want b,c", got)
	}
	// And again once the tail has read from it.
	rewritten = jsonLine(t, KindEnded, week50, "d") + jsonLine(t, KindEnded, week50, "e") + jsonLine(t, KindEnded, week50, "f")
	if err := os.WriteFile(filepath.Join(l.dir, weekFile(week50)), []byte(rewritten), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := keys(readNew(t, tl).Lines); got != "d,e,f" {
		t.Errorf("keys %q, want d,e,f", got)
	}
}

// Two endings can differ only in their time and run and end in the same
// bytes, so the end of what was read does not tell two files apart.
func TestTailKnowsAReplacedFileWhoseLinesEndAlike(t *testing.T) {
	l, _ := openLedger(t)
	l.now = func() time.Time { return week51 }
	path := filepath.Join(l.dir, weekFile(week50))
	ending := func(at time.Time, key string) string {
		t.Helper()
		b, err := json.Marshal(Line{Kind: KindEnded, Time: at, Key: key, End: &End{
			State: "exited", Reason: "the command ended", Detail: strings.Repeat("x", 80), From: FromSink,
		}})
		if err != nil {
			t.Fatal(err)
		}
		return string(b) + "\n"
	}
	later := week50.Add(time.Second)
	old, first := ending(week50, "a"), ending(later, "a")
	if len(old) != len(first) || old[len(old)-100:] != first[len(first)-100:] {
		t.Fatalf("the two endings must be as long and end alike:\n%s%s", old, first)
	}
	writeWeek(t, l, week50, old)
	tl := l.Tail()
	if err := os.WriteFile(path, []byte(first+ending(later, "b")), 0o600); err != nil {
		t.Fatal(err)
	}
	n := readNew(t, tl)
	if got := keys(n.Lines); got != "a,b" {
		t.Fatalf("keys %q, want a,b", got)
	}
	if !n.Lines[0].Time.Equal(later) {
		t.Errorf("first line's time %v, want the rewritten file's %v", n.Lines[0].Time, later)
	}
}

// A rewrite that leaves the size as it was is still another file.
func TestTailReadsAFileRewrittenToTheSameSizeFromTheStart(t *testing.T) {
	l, _ := openLedger(t)
	l.now = func() time.Time { return week51 }
	path := filepath.Join(l.dir, weekFile(week50))
	writeWeek(t, l, week50, jsonLine(t, KindEnded, week50, "a"))
	tl := l.Tail()
	if err := os.WriteFile(path, []byte(jsonLine(t, KindEnded, week50, "b")), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, time.Time{}, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got := keys(readNew(t, tl).Lines); got != "b" {
		t.Errorf("keys %q, want b", got)
	}
	// Unchanged since, it is not opened again.
	before := tl.opens.Load()
	if n := readNew(t, tl); len(n.Lines) != 0 || tl.opens.Load() != before {
		t.Errorf("an unchanged file gave %d lines from %d opens", len(n.Lines), tl.opens.Load()-before)
	}
}

func TestTailIgnoresCompressedFiles(t *testing.T) {
	l, _ := openLedger(t)
	l.now = func() time.Time { return week51 }
	tl := l.Tail()
	writeWeek(t, l, week50, jsonLine(t, KindSubmit, week50, "a"))
	if err := l.CompressFinished(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(l.dir, "2026-W50.jsonl.zst")); err != nil {
		t.Fatal(err)
	}
	if n := readNew(t, tl); len(n.Lines) != 0 || n.Skipped != 0 {
		t.Errorf("gave %d lines, %d skipped; want nothing", len(n.Lines), n.Skipped)
	}
	if got := tl.opens.Load(); got != 0 {
		t.Errorf("%d files opened, want 0", got)
	}
}

func TestTailUnreadableFileKeepsItsPlace(t *testing.T) {
	l, _ := openLedger(t)
	writeWeek(t, l, week50, jsonLine(t, KindSubmit, week50, "a"))
	tl := l.Tail()
	path := filepath.Join(l.dir, weekFile(week50))
	if err := os.Chmod(path, 0o200); err != nil {
		t.Fatal(err)
	}
	writeWeek(t, l, week50, jsonLine(t, KindStarted, week50, "b"))
	n := tl.ReadNew()
	if len(n.Lines) != 0 || !slices.Equal(n.Unread, []string{weekFile(week50)}) {
		t.Fatalf("gave %d lines, unread %v; want none and [%s]", len(n.Lines), n.Unread, weekFile(week50))
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	writeWeek(t, l, week50, jsonLine(t, KindEnded, week50, "c"))
	if got := keys(readNew(t, tl).Lines); got != "b,c" {
		t.Errorf("keys %q, want b,c", got)
	}
}

func TestTailCountsSkippedLines(t *testing.T) {
	l, _ := openLedger(t)
	writeWeek(t, l, week50, "")
	tl := l.Tail()
	writeWeek(t, l, week50, "not json\n"+`{"time":"2026-12-09T10:00:00Z"}`+"\n\n"+jsonLine(t, KindSubmit, week50, "a"))
	n := readNew(t, tl)
	if got := keys(n.Lines); got != "a" {
		t.Errorf("keys %q, want a", got)
	}
	if n.Skipped != 2 {
		t.Errorf("skipped %d, want 2", n.Skipped)
	}
}

func TestTailIgnoresNamesThatAreNotWeeks(t *testing.T) {
	l, _ := openLedger(t)
	writeWeek(t, l, week50, "")
	tl := l.Tail()
	for _, name := range []string{"compress.lock", "2026-W50.before-edit.jsonl", ".2026-W50.jsonl.zst123"} {
		if err := os.WriteFile(filepath.Join(l.dir, name), []byte(jsonLine(t, KindSubmit, week50, "x")), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if n := readNew(t, tl); len(n.Lines) != 0 || tl.opens.Load() != 0 {
		t.Errorf("gave %d lines from %d opens, want none", len(n.Lines), tl.opens.Load())
	}
}

// lineOfSize is a submit line for week50 that is exactly size bytes with its
// newline.
func lineOfSize(t *testing.T, size int) string {
	t.Helper()
	short := jsonLine(t, KindSubmit, week50, "k")
	s := jsonLine(t, KindSubmit, week50, strings.Repeat("k", size-len(short)+1))
	if len(s) != size {
		t.Fatalf("made a line of %d bytes, want %d", len(s), size)
	}
	return s
}

func TestTailHoldsAPartialLineUnderTheReadCap(t *testing.T) {
	l, _ := openLedger(t)
	writeWeek(t, l, week50, "")
	tl := l.Tail()
	writeWeek(t, l, week50, strings.Repeat("x", maxRead-1))
	if n := readNew(t, tl); len(n.Lines) != 0 || n.Skipped != 0 {
		t.Fatalf("a partial line under the cap gave %d lines, %d skipped; want it held back", len(n.Lines), n.Skipped)
	}
	writeWeek(t, l, week50, "\n"+jsonLine(t, KindSubmit, week50, "a"))
	n := readNew(t, tl)
	if got := keys(n.Lines); got != "a" || n.Skipped != 1 {
		t.Errorf("keys %q, %d skipped; want a, and the finished long line skipped once", got, n.Skipped)
	}
}

func TestTailSkipsPastAPartialLineOverTheReadCap(t *testing.T) {
	l, _ := openLedger(t)
	writeWeek(t, l, week50, "")
	tl := l.Tail()
	writeWeek(t, l, week50, strings.Repeat("x", maxRead+1))
	if n := readNew(t, tl); len(n.Lines) != 0 || n.Skipped != 1 {
		t.Fatalf("a partial line over the cap gave %d lines, %d skipped; want it skipped once", len(n.Lines), n.Skipped)
	}
	// The writer goes on with the same line; none of it is read again.
	writeWeek(t, l, week50, strings.Repeat("x", 100))
	before := tl.bytesRead.Load()
	if n := readNew(t, tl); len(n.Lines) != 0 || n.Skipped != 0 {
		t.Fatalf("more of the skipped line gave %d lines, %d skipped; want nothing", len(n.Lines), n.Skipped)
	}
	if got := tl.bytesRead.Load() - before; got != 100 {
		t.Errorf("read %d bytes for 100 appended", got)
	}
	writeWeek(t, l, week50, "end\n"+jsonLine(t, KindSubmit, week50, "a"))
	n := readNew(t, tl)
	if got := keys(n.Lines); got != "a" || n.Skipped != 0 {
		t.Errorf("keys %q, %d skipped; want a, and the long line not counted again", got, n.Skipped)
	}
}

func TestTailSkipsALineOverMaxLineBytes(t *testing.T) {
	l, _ := openLedger(t)
	writeWeek(t, l, week50, "")
	tl := l.Tail()
	writeWeek(t, l, week50, lineOfSize(t, MaxLineBytes+1)+lineOfSize(t, MaxLineBytes))
	n := readNew(t, tl)
	if len(n.Lines) != 1 || n.Skipped != 1 {
		t.Errorf("%d lines, %d skipped; want the line of MaxLineBytes kept and the longer one skipped, as Read does", len(n.Lines), n.Skipped)
	}
	if lines := readAll2(t, l); len(lines) != len(n.Lines) {
		t.Errorf("Read keeps %d lines, the tail %d", len(lines), len(n.Lines))
	}
}

// readAll2 is every line Read gives, ignoring skipped ones.
func readAll2(t *testing.T, l *Ledger) []Line {
	t.Helper()
	lines, _, unread, err := l.Read(time.Time{})
	if err != nil || len(unread) != 0 {
		t.Fatalf("err %v, unread %v", err, unread)
	}
	return lines
}

func TestTailDoesNotReopenAnUnchangedPartialLine(t *testing.T) {
	l, _ := openLedger(t)
	writeWeek(t, l, week50, "")
	tl := l.Tail()
	writeWeek(t, l, week50, `{"kind":"sub`)
	readNew(t, tl)
	before := tl.opens.Load()
	writeWeek(t, l, week51, jsonLine(t, KindSubmit, week51, "b"))
	if got := keys(readNew(t, tl).Lines); got != "b" {
		t.Errorf("keys %q, want b", got)
	}
	if got := tl.opens.Load() - before; got != 1 {
		t.Errorf("%d files opened, want 1: the week that grew", got)
	}
}

func TestTailKeepsItsPlacesWhenTheDirectoryCannotBeListed(t *testing.T) {
	l, _ := openLedger(t)
	writeWeek(t, l, week50, jsonLine(t, KindSubmit, week50, "a"))
	tl := l.Tail()
	if err := os.Chmod(l.dir, 0o300); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(l.dir, 0o700) })
	writeWeek(t, l, week50, jsonLine(t, KindStarted, week50, "b"))
	n := tl.ReadNew()
	if len(n.Lines) != 0 || !slices.Equal(n.Unread, []string{"ledger"}) {
		t.Fatalf("gave %d lines, unread %v; want none and [ledger]", len(n.Lines), n.Unread)
	}
	if err := os.Chmod(l.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if got := keys(readNew(t, tl).Lines); got != "b" {
		t.Errorf("keys %q, want b alone", got)
	}
}
