// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package skew

import (
	"testing"
	"time"
)

func TestExplain(t *testing.T) {
	var (
		unknown  = Offset{}
		os       = Offset{Kind: OSSynced}
		correct  = Offset{Kind: Measured, Fast: 200 * time.Millisecond}
		fast7    = Offset{Kind: Measured, Fast: 7 * time.Minute}
		slow7    = Offset{Kind: Measured, Fast: -7 * time.Minute}
		fast3    = Offset{Kind: Measured, Fast: 3 * time.Minute}
		slow4    = Offset{Kind: Measured, Fast: -4 * time.Minute}
		peer     = `runner "smaug"`
		gapAhead = `runner "smaug"'s clock is 7m0s ahead of this laptop's`
	)
	for _, tc := range []struct {
		name            string
		gap             time.Duration
		peerOff, ownOff Offset
		what, fixOn     string
	}{
		{"nothing known", 7 * time.Minute, unknown, unknown, gapAhead, "whichever machine is wrong"},
		{"runner fast, laptop correct", 7 * time.Minute, fast7, correct,
			gapAhead + `; runner "smaug"'s clock is 7m0s fast and this laptop's is correct`, `runner "smaug"`},
		{"runner fast, laptop synchronised by its OS", 7 * time.Minute, fast7, os,
			gapAhead + `; runner "smaug"'s clock is 7m0s fast and this laptop's is kept by its OS`, `runner "smaug"`},
		{"laptop slow, runner synchronised by its OS", 7 * time.Minute, os, slow7,
			gapAhead + `; this laptop's clock is 7m0s slow and runner "smaug"'s is kept by its OS`, "this laptop"},
		{"runner synchronised by its OS, laptop unknown", 7 * time.Minute, os, unknown,
			gapAhead + `; runner "smaug"'s clock is kept by its OS`, "this laptop"},
		{"both wrong", 7 * time.Minute, fast3, slow4,
			gapAhead + `; runner "smaug"'s clock is 3m0s fast and this laptop's is 4m0s slow`, "both machines"},
		{"runner fast, laptop unknown", 7 * time.Minute, fast7, unknown,
			gapAhead + `; runner "smaug"'s clock is 7m0s fast`, `runner "smaug"`},
		{"laptop slow, runner unknown", 7 * time.Minute, unknown, slow7,
			gapAhead + `; this laptop's clock is 7m0s slow`, "this laptop"},
		{"runner correct, laptop unknown", 7 * time.Minute, correct, unknown,
			gapAhead + `; runner "smaug"'s clock is correct`, "this laptop"},
		{"laptop correct, runner unknown", 7 * time.Minute, unknown, correct,
			gapAhead + `; this laptop's clock is correct`, `runner "smaug"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			what, fixOn := Explain(peer, tc.gap, tc.peerOff, tc.ownOff)
			if what != tc.what || fixOn != tc.fixOn {
				t.Errorf("Explain = %q, %q\nwant      %q, %q", what, fixOn, tc.what, tc.fixOn)
			}
		})
	}
}

func TestNTPServerSetting(t *testing.T) {
	for setting, want := range map[string]string{
		"":                 DefaultNTPServer,
		"off":              "",
		"time.example.org": "time.example.org",
	} {
		if got := NTPServer(setting); got != want {
			t.Errorf("NTPServer(%q) = %q, want %q", setting, got, want)
		}
	}
	if DefaultNTPServer != "pool.ntp.org" {
		t.Errorf("DefaultNTPServer = %q", DefaultNTPServer)
	}
}
