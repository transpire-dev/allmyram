// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package hoard

import (
	"strings"
	"testing"
	"time"

	"allmyram.org/internal/ledger"
)

func TestParseSince(t *testing.T) {
	for _, c := range []struct {
		in   string
		want time.Duration
	}{
		{"90m", 90 * time.Minute},
		{"36h", 36 * time.Hour},
		{"7d", 7 * 24 * time.Hour},
		{"0d", 0},
		{"0s", 0},
	} {
		got, err := ParseSince(c.in)
		if err != nil || got != c.want {
			t.Errorf("ParseSince(%q) = %v, %v; want %v", c.in, got, err, c.want)
		}
	}
	for _, in := range []string{"", "soon", "-1h", "-1d", "1.5d", "d", "99999999999999d"} {
		if _, err := ParseSince(in); err == nil || !strings.Contains(err.Error(), "neither a duration nor a number of days") {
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
