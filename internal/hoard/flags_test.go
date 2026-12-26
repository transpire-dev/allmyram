// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package hoard

import (
	"fmt"
	"testing"
	"time"

	"allmyram.org/internal/ledger"
)

func TestParseSince(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		in   string
		want time.Time
	}{
		{"90m", now.Add(-90 * time.Minute)},
		{"36h", now.Add(-36 * time.Hour)},
		{"7d", now.Add(-7 * 24 * time.Hour)},
		{"0d", now},
		{"0s", now},
		// all is every run the ledger holds: the zero time, before them all.
		{"all", time.Time{}},
	} {
		got, err := ParseSince(c.in, now)
		if err != nil || !got.Equal(c.want) {
			t.Errorf("ParseSince(%q) = %v, %v; want %v", c.in, got, err, c.want)
		}
	}
	for _, in := range []string{"", "soon", "-1h", "-1d", "1.5d", "d", "99999999999999d", "All", "ALL"} {
		if _, err := ParseSince(in, now); err == nil || err.Error() != fmt.Sprintf("%q is not a duration, a number of days or all", in) {
			t.Errorf("ParseSince(%q) = %v; want an error", in, err)
		}
	}
}

func TestParseState(t *testing.T) {
	for in, want := range map[string]string{
		"no_reply": ledger.StateNoReply,
		"no-reply": ledger.StateNoReply,
		"started":  ledger.StateStarted,
		"running":  StateRunning,
		"unknown":  StateUnknown,
		"ended":    ledger.StateEnded,
	} {
		if got, ok := ParseState(in); !ok || got != want {
			t.Errorf("ParseState(%q) = %q, %v; want %q", in, got, ok, want)
		}
	}
	for _, in := range []string{"", "Ended", "done"} {
		if got, ok := ParseState(in); ok {
			t.Errorf("ParseState(%q) = %q; want refused", in, got)
		}
	}
}
