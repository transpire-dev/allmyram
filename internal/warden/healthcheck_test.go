// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package warden

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"allmyram.org/job"
)

func TestHealthcheckArgv(t *testing.T) {
	for _, tc := range []struct {
		test, want []string
	}{
		{[]string{"CMD", "pg_isready", "-U", "t"}, []string{"pg_isready", "-U", "t"}},
		{[]string{"CMD-SHELL", "curl -f x || exit 1"}, []string{"/bin/sh", "-c", "curl -f x || exit 1"}},
	} {
		if got := healthcheckArgv(job.Healthcheck{Test: tc.test}); !slices.Equal(got, tc.want) {
			t.Errorf("%q: argv %q, want %q", tc.test, got, tc.want)
		}
	}
}

func TestCapText(t *testing.T) {
	long := strings.Repeat("a", 5000)
	if got := capText([]byte(long), 4096, false); got != long[:4096] {
		t.Errorf("head of %d bytes: got %d bytes", len(long), len(got))
	}
	if got := capText([]byte(long+"END"), 4096, true); len(got) != 4096 || !strings.HasSuffix(got, "END") {
		t.Errorf("tail: got %d bytes ending %q", len(got), got[len(got)-3:])
	}
	if got := capText([]byte("short"), 4096, true); got != "short" {
		t.Errorf("short text changed to %q", got)
	}
	// A cut never splits a character, and invalid UTF-8 is replaced before
	// the cut, so the text stays within the cap once JSON has carried it.
	euro := strings.Repeat("€", 2000) // 3 bytes each
	for _, keepEnd := range []bool{false, true} {
		got := capText([]byte(euro), 4096, keepEnd)
		if len(got) > 4096 || !utf8.ValidString(got) || len(got) < 4093 {
			t.Errorf("keepEnd %v: %d bytes, valid %v", keepEnd, len(got), utf8.ValidString(got))
		}
	}
	bad := capText(append([]byte("ok"), 0xff, 0xfe), 4096, false)
	if !utf8.ValidString(bad) || !strings.HasPrefix(bad, "ok") {
		t.Errorf("invalid UTF-8 came out as %q", bad)
	}
}

// criLogLine is one line of a CRI log file.
func criLogLine(stream, tag, text string) string {
	return fmt.Sprintf("2026-11-30T12:00:00.000000000Z %s %s %s\n", stream, tag, text)
}

func TestLogTail(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "db.log")
	var b strings.Builder
	for i := range 2000 {
		b.WriteString(criLogLine("stdout", "F", fmt.Sprintf("line %04d %s", i, strings.Repeat("x", 60))))
	}
	b.WriteString(criLogLine("stderr", "P", "partial "))
	b.WriteString(criLogLine("stderr", "F", "then the end"))
	b.WriteString("2026-11-30T12:00:00.000000000Z stdout F unfinished") // no newline yet
	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := logTail(path, 4096)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) > 4096 || len(got) < 4000 {
		t.Errorf("tail is %d bytes, want close to 4096", len(got))
	}
	if !strings.HasSuffix(got, "line 1999 "+strings.Repeat("x", 60)+"\npartial then the end\n") {
		t.Errorf("tail ends %q", got[max(0, len(got)-120):])
	}
	if strings.Contains(got, "2026-11-30T") || strings.Contains(got, "stdout F") || strings.Contains(got, "unfinished") {
		t.Errorf("tail carries CRI's framing or an unfinished line: %q", got)
	}
}

func TestLogTailSmallAndMissing(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "db.log")
	if err := os.WriteFile(path, []byte(criLogLine("stdout", "F", "ready")+"not a CRI line\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, err := logTail(path, 4096); err != nil || got != "ready\n" {
		t.Errorf("tail %q, %v; want %q", got, err, "ready\n")
	}
	if got, err := logTail(filepath.Join(dir, "absent.log"), 4096); err == nil || got != "" {
		t.Errorf("missing log gave %q, %v; want an error", got, err)
	}
}
