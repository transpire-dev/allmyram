// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package skew

import (
	"strings"
	"testing"
	"time"
)

func TestBannerRoundTrip(t *testing.T) {
	now := time.Unix(1764000000, 700_000_000)
	for _, off := range []Offset{
		{},
		{Kind: OSSynced},
		{Kind: Measured, Fast: 7*time.Minute + 250*time.Millisecond},
		{Kind: Measured, Fast: -3 * time.Second},
	} {
		b := Banner(now, off)
		got, gotOff, ok := ParseBanner(b)
		if !ok {
			t.Fatalf("ParseBanner(%q) failed", b)
		}
		if !got.Equal(time.Unix(1764000000, 0)) {
			t.Errorf("%q: time = %v, want %v", b, got, time.Unix(1764000000, 0))
		}
		if gotOff.Kind != off.Kind || gotOff.Fast != off.Fast {
			t.Errorf("%q: offset = %+v, want %+v", b, gotOff, off)
		}
	}
}

func TestParseBannerRefusesOthers(t *testing.T) {
	for _, b := range []string{
		"",
		"Welcome to smaug\n",
		"allmyram-time\n",
		"allmyram-time x\n",
		"allmyram-time -5\n",
		"allmyram-time 1764000000\n",
		"allmyram-time 1764000000 extra\n",
		"allmyram-time 1764000000 offset unknown",
		"allmyram-time 1764000000 offset\n",
		"allmyram-time 1764000000 offset fast\n",
		"allmyram-time 1764000000 offset 12\n",
		"allmyram-time 1764000000 offset unknown extra\n",
		// Past what a time.Duration holds in milliseconds.
		"allmyram-time 1764000000 offset 9223372036854775807ms\n",
		"allmyram-time 1764000000 offset -9223372036854775808ms\n",
	} {
		if _, _, ok := ParseBanner(b); ok {
			t.Errorf("ParseBanner(%q) accepted", b)
		}
	}
}

func TestDescribe(t *testing.T) {
	for _, tc := range []struct {
		gap  time.Duration
		want string
	}{
		{7 * time.Minute, `runner "smaug"'s clock is 7m0s ahead of this laptop's`},
		{-2*time.Minute - 400*time.Millisecond, `runner "smaug"'s clock is 2m0s behind this laptop's`},
	} {
		if got := Describe(`runner "smaug"`, tc.gap); got != tc.want {
			t.Errorf("Describe(%v) = %q, want %q", tc.gap, got, tc.want)
		}
	}
}

func TestBeyond(t *testing.T) {
	if Beyond(time.Minute, time.Minute) || Beyond(-time.Minute, time.Minute) {
		t.Error("a gap equal to the limit counts as beyond it")
	}
	if !Beyond(time.Minute+time.Second, time.Minute) || !Beyond(-time.Minute-time.Second, time.Minute) {
		t.Error("a gap over the limit, either way, is not beyond it")
	}
	if !strings.Contains(Describe("x", 0), "same") {
		t.Errorf("Describe of no gap = %q", Describe("x", 0))
	}
}

// The peer's time comes in whole seconds, so the gap compares whole seconds:
// a peer exactly 7 minutes ahead reads as 7 minutes, never 6m59s.
func TestGapComparesWholeSeconds(t *testing.T) {
	laptop := time.Unix(1764000000, 900_000_000)
	peer, _, _ := ParseBanner(Banner(laptop.Add(7*time.Minute), Offset{}))
	if got := Gap(peer, laptop); got != 7*time.Minute {
		t.Errorf("Gap = %v, want 7m0s", got)
	}
}
