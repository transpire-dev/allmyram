// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package ledger

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func TestCompressFinishedLeavesTheCurrentWeek(t *testing.T) {
	l, _ := openLedger(t)
	l.now = func() time.Time { return week51 }
	writeWeek(t, l, week50, jsonLine(t, KindSubmit, week50, "a")+jsonLine(t, KindEnded, week50, "b"))
	writeWeek(t, l, week51, jsonLine(t, KindSubmit, week51, "c"))
	before := readAll(t, l, time.Time{})

	if err := l.CompressFinished(); err != nil {
		t.Fatal(err)
	}

	zst := filepath.Join(l.dir, "2026-W50.jsonl.zst")
	fi, err := os.Stat(zst)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("mode %v, want 0600", fi.Mode().Perm())
	}
	if exists(filepath.Join(l.dir, "2026-W50.jsonl")) {
		t.Error("plain week 50 file remains")
	}
	if !exists(filepath.Join(l.dir, "2026-W51.jsonl")) {
		t.Error("current week file is gone")
	}
	if exists(filepath.Join(l.dir, "2026-W51.jsonl.zst")) {
		t.Error("current week was compressed")
	}
	after := readAll(t, l, time.Time{})
	if keys(after) != "a,b,c" || keys(before) != keys(after) {
		t.Errorf("keys before %q, after %q; want a,b,c", keys(before), keys(after))
	}
}

func TestCompressFinishedMissingDirectory(t *testing.T) {
	l, _ := openLedger(t)
	if err := l.CompressFinished(); err != nil {
		t.Fatal(err)
	}
	if exists(l.dir) {
		t.Error("CompressFinished created the ledger directory")
	}
}

func TestCompressKeepsALateLine(t *testing.T) {
	l, _ := openLedger(t)
	l.now = func() time.Time { return week51 }
	writeWeek(t, l, week50, jsonLine(t, KindSubmit, week50, "a"))
	if err := l.CompressFinished(); err != nil {
		t.Fatal(err)
	}
	writeWeek(t, l, week50, jsonLine(t, KindEnded, week50, "late"))
	if err := l.CompressFinished(); err != nil {
		t.Fatal(err)
	}
	if exists(filepath.Join(l.dir, "2026-W50.jsonl")) {
		t.Error("plain week 50 file remains")
	}
	if got := keys(readAll(t, l, time.Time{})); got != "a,late" {
		t.Errorf("keys %q, want a,late", got)
	}
}

func TestAppendCompressesWhenAWeekBegins(t *testing.T) {
	l, _ := openLedger(t)
	l.now = func() time.Time { return week50 }
	if err := l.Append(Line{Kind: KindSubmit, Key: "a"}); err != nil {
		t.Fatal(err)
	}
	if err := l.Append(Line{Kind: KindEnded, Key: "b"}); err != nil {
		t.Fatal(err)
	}
	if exists(filepath.Join(l.dir, "2026-W50.jsonl.zst")) {
		t.Fatal("week 50 compressed while current")
	}
	l.now = func() time.Time { return week51 }
	if err := l.Append(Line{Kind: KindSubmit, Key: "c"}); err != nil {
		t.Fatal(err)
	}
	if !exists(filepath.Join(l.dir, "2026-W50.jsonl.zst")) || exists(filepath.Join(l.dir, "2026-W50.jsonl")) {
		t.Error("week 50 is not compressed")
	}
	if got := keys(readAll(t, l, time.Time{})); got != "a,b,c" {
		t.Errorf("keys %q, want a,b,c", got)
	}
}

func TestAppendWrapsErrCompressAfterWritingTheLine(t *testing.T) {
	l, _ := openLedger(t)
	l.now = func() time.Time { return week51 }
	writeWeek(t, l, week50, jsonLine(t, KindSubmit, week50, "a"))
	// A directory where the compressed file belongs makes compression fail.
	if err := os.Mkdir(filepath.Join(l.dir, "2026-W50.jsonl.zst"), 0o700); err != nil {
		t.Fatal(err)
	}
	err := l.Append(Line{Kind: KindSubmit, Key: "c"})
	if !errors.Is(err, ErrCompress) {
		t.Fatalf("err = %v, want ErrCompress", err)
	}
	lines := readLines(t, filepath.Join(l.dir, "2026-W51.jsonl"))
	if len(lines) != 1 || !strings.Contains(string(lines[0]), `"key":"c"`) {
		t.Errorf("week 51 file holds %q, want the appended line", lines)
	}
}

func TestAppendOfAnOldLineLeavesWeeksPlain(t *testing.T) {
	l, _ := openLedger(t)
	l.now = func() time.Time { return week51 }
	writeWeek(t, l, week49, jsonLine(t, KindSubmit, week49, "a"))
	if err := l.Append(Line{Kind: KindSubmit, Time: week50, Key: "b"}); err != nil {
		t.Fatal(err)
	}
	if exists(filepath.Join(l.dir, "2026-W49.jsonl.zst")) {
		t.Error("appending to a finished week compressed another")
	}
}

func TestAppendFailureIsNotErrCompress(t *testing.T) {
	l, _ := openLedger(t)
	err := l.Append(Line{Kind: KindSubmit, Submit: &Submit{Image: strings.Repeat("x", MaxLineBytes)}})
	if !errors.Is(err, ErrLineTooLong) || errors.Is(err, ErrCompress) {
		t.Errorf("err = %v, want ErrLineTooLong only", err)
	}
}

func TestCompressTwiceAtOnce(t *testing.T) {
	l, _ := openLedger(t)
	l.now = func() time.Time { return week51 }
	var content string
	var want []string
	for i := range 200 {
		k := strconv.Itoa(i)
		content += jsonLine(t, KindSubmit, week50, k)
		want = append(want, k)
	}
	writeWeek(t, l, week50, content)

	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = l.CompressFinished()
		}()
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	zsts, _ := filepath.Glob(filepath.Join(l.dir, "*.zst"))
	if len(zsts) != 1 {
		t.Errorf("%d .zst files, want 1", len(zsts))
	}
	if got := keys(readAll(t, l, time.Time{})); got != strings.Join(want, ",") {
		t.Errorf("lines read back differ: got %d bytes of keys", len(got))
	}
}

func TestDuckDBReadsTheLedger(t *testing.T) {
	duckdb, err := exec.LookPath("duckdb")
	if err != nil {
		t.Skip("duckdb is not on the PATH")
	}
	l, _ := openLedger(t)
	l.now = func() time.Time { return week51 }
	week48 := week49.Add(-7 * 24 * time.Hour)
	// Week 48 compressed once; week 49 compressed twice (two frames); week 51 plain.
	writeWeek(t, l, week48, jsonLine(t, KindSubmit, week48, "a")+jsonLine(t, KindEnded, week48, "b"))
	writeWeek(t, l, week49, jsonLine(t, KindSubmit, week49, "c"))
	if err := l.CompressFinished(); err != nil {
		t.Fatal(err)
	}
	writeWeek(t, l, week49, jsonLine(t, KindEnded, week49, "d"))
	writeWeek(t, l, week51, jsonLine(t, KindSubmit, week51, "e")+jsonLine(t, KindEnded, week51, "f"))
	if err := l.CompressFinished(); err != nil {
		t.Fatal(err)
	}

	query := "select count(*) from read_json('" + l.dir + "/*.jsonl*', format='newline_delimited')"
	out, err := exec.Command(duckdb, "-noheader", "-list", "-c", query).Output() // stdout only
	if err != nil {
		t.Fatalf("duckdb: %v", err)
	}
	if got := strings.TrimSpace(string(out)); got != "6" {
		t.Errorf("duckdb counted %q lines, want 6", got)
	}
}

func TestCompressFinishedCarriesOnPastAFailingWeek(t *testing.T) {
	l, _ := openLedger(t)
	l.now = func() time.Time { return week51 }
	week48 := week49.Add(-7 * 24 * time.Hour)
	for _, w := range []time.Time{week48, week49, week50} {
		writeWeek(t, l, w, jsonLine(t, KindSubmit, w, weekFile(w)))
	}
	week47 := week49.Add(-14 * 24 * time.Hour)
	writeWeek(t, l, week47, jsonLine(t, KindSubmit, week47, "w47"))
	// A directory where a week's compressed file belongs makes that week fail.
	for _, w := range []string{"2026-W47", "2026-W49"} {
		if err := os.Mkdir(filepath.Join(l.dir, w+".jsonl.zst"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	err := l.CompressFinished()
	if err == nil || !strings.Contains(err.Error(), "2026-W49") || !strings.Contains(err.Error(), "2026-W47") {
		t.Fatalf("err = %v, want one naming weeks 47 and 49", err)
	}
	for _, w := range []string{"2026-W48", "2026-W50"} {
		if !exists(filepath.Join(l.dir, w+".jsonl.zst")) || exists(filepath.Join(l.dir, w+".jsonl")) {
			t.Errorf("%s is not compressed", w)
		}
	}
	if !exists(filepath.Join(l.dir, "2026-W49.jsonl")) {
		t.Error("week 49's plain file is gone")
	}
}

func TestCompressStagesInTmpOutsideTheWatchedDirectory(t *testing.T) {
	l, _ := openLedger(t)
	l.now = func() time.Time { return week51 }
	writeWeek(t, l, week50, jsonLine(t, KindSubmit, week50, "a"))
	if err := l.CompressFinished(); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(filepath.Join(l.dir, "tmp"))
	if err != nil || !fi.IsDir() || fi.Mode().Perm() != 0o700 {
		t.Fatalf("tmp: %v, %v; want a directory with mode 0700", fi, err)
	}
	entries, err := os.ReadDir(l.dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if got := strings.Join(names, ","); got != "2026-W50.jsonl.zst,compress.lock,tmp" {
		t.Errorf("ledger holds %s, want the compressed week, the lock and tmp", got)
	}
}

func TestATmpDirectoryChangesNoReading(t *testing.T) {
	l, _ := openLedger(t)
	l.now = func() time.Time { return week51 }
	writeWeek(t, l, week50, jsonLine(t, KindSubmit, week50, "a")+jsonLine(t, KindStarted, week50, "a"))
	writeWeek(t, l, week51, jsonLine(t, KindSubmit, week51, "b"))
	if err := l.CompressFinished(); err != nil {
		t.Fatal(err)
	}
	read := func() ([]Line, []string) {
		lines := readAll(t, l, time.Time{})
		weeks, err := l.weekNames()
		if err != nil {
			t.Fatal(err)
		}
		return lines, weeks
	}
	lines, weeks := read()
	tail := l.Tail()

	// A pending file left in tmp, named as a week file would be, of a week
	// the ledger itself does not have.
	tmp := filepath.Join(l.dir, "tmp")
	if err := os.MkdirAll(tmp, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmp, "2026-W49.jsonl"), []byte(jsonLine(t, KindSubmit, week49, "stray")), 0o600); err != nil {
		t.Fatal(err)
	}
	lines2, weeks2 := read()
	if !reflect.DeepEqual(lines2, lines) || !slices.Equal(weeks2, weeks) {
		t.Errorf("with tmp: lines %q weeks %v, want %q %v", keys(lines2), weeks2, keys(lines), weeks)
	}
	if !reflect.DeepEqual(Runs(lines2), Runs(lines)) {
		t.Errorf("with tmp, Runs differs")
	}
	if n := tail.ReadNew(); len(n.Lines) != 0 || n.Skipped != 0 || len(n.Unread) != 0 || tail.opens.Load() != 0 {
		t.Errorf("with tmp, the tail read %d lines, %d skipped, unread %v, from %d opens", len(n.Lines), n.Skipped, n.Unread, tail.opens.Load())
	}
}
