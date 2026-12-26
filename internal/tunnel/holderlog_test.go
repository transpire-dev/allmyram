// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package tunnel

import (
	"bufio"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// logLines reads path's lines, with the time stamp each starts with
// checked and taken off.
func logLines(t *testing.T, path string) []string {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var lines []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		stamp, rest, ok := strings.Cut(sc.Text(), " ")
		if !ok {
			t.Fatalf("%s: line %q has no time stamp", path, sc.Text())
		}
		if _, err := time.Parse(logStamp, stamp); err != nil || len(stamp) != len(logStamp) || !strings.HasSuffix(stamp, "Z") {
			t.Fatalf("%s: line %q does not start with a UTC time to the nanosecond (%v)", path, sc.Text(), err)
		}
		lines = append(lines, rest)
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	return lines
}

func fileSize(t *testing.T, path string) int64 {
	t.Helper()
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Errorf("%s has mode %v, want 0600", path, st.Mode().Perm())
	}
	return st.Size()
}

// A tunnel the Mac app keeps up all day logs for as long as it runs. Its log
// is moved to log.1 when it would pass logCap and started again, so the two
// files together never hold more than twice logCap, and the latest lines are
// always there, in order, across the move.
func TestHolderLogIsCappedWithOneBackup(t *testing.T) {
	path := filepath.Join(t.TempDir(), "log")
	w, err := openLog(path)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	lg := log.New(w, "", 0)
	pad := strings.Repeat("x", 1000)
	n := int(3*logCap/1000) + 7 // enough for two moves
	for i := range n {
		lg.Printf("line %d %s", i, pad)
	}

	if s := fileSize(t, path); s > logCap {
		t.Errorf("the log is %d bytes, more than its cap of %d", s, logCap)
	}
	if s := fileSize(t, path+".1"); s > logCap {
		t.Errorf("the backup is %d bytes, more than the cap of %d", s, logCap)
	}
	older, newer := logLines(t, path+".1"), logLines(t, path)
	all := append(older, newer...)
	if len(older) == 0 || len(newer) == 0 {
		t.Fatalf("backup has %d lines and log %d; want both non-empty", len(older), len(newer))
	}
	first := n - len(all)
	if first <= 0 {
		t.Fatalf("the two files hold %d lines of %d written: the first move did not drop the oldest", len(all), n)
	}
	for i, l := range all {
		if want := fmt.Sprintf("line %d %s", first+i, pad); l != want {
			t.Fatalf("line %d of backup+log is %.20q..., want %.20q...: the lines are not the latest, in order", i, l, want)
		}
	}
}

// A new holder starts its log afresh, and drops the backup the last one left.
func TestHolderLogStartsEmpty(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "log")
	for _, p := range []string{path, path + ".1"} {
		if err := os.WriteFile(p, []byte("from the last holder\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	w, err := openLog(path)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	log.New(w, "", 0).Print("tunnel ready")
	if got := logLines(t, path); len(got) != 1 || got[0] != "tunnel ready" {
		t.Errorf("the new log holds %q, want only this holder's line", got)
	}
	if _, err := os.Stat(path + ".1"); !os.IsNotExist(err) {
		t.Errorf("the last holder's backup is still there (%v)", err)
	}
}
