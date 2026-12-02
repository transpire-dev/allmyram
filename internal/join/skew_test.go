// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package join

import (
	"errors"
	"strings"
	"testing"
	"time"

	"allmyram.org/internal/skew"
)

// A runner whose clock is further from the laptop's than certificates allow
// is refused before the owner is asked, and both sides say why.
func TestClockSkewRefusedBeforeApproval(t *testing.T) {
	for _, tc := range []struct {
		off       time.Duration
		direction string
	}{
		{7*time.Minute + 30*time.Second, "ahead of"},
		{-7*time.Minute - 30*time.Second, "behind"},
	} {
		t.Run(tc.direction, func(t *testing.T) {
			r := newRig(t)
			r.params.Now = func() time.Time { return time.Now().Add(tc.off) }
			o := r.run(nil)
			if !errors.Is(o.laptopErr, ErrClockSkew) {
				t.Fatalf("laptop: %v, want ErrClockSkew", o.laptopErr)
			}
			for _, want := range []string{"runner's clock is 7m", tc.direction + " this laptop's", "set the clock right on whichever machine is wrong"} {
				if !strings.Contains(o.laptopErr.Error(), want) {
					t.Errorf("laptop error %q does not contain %q", o.laptopErr, want)
				}
			}
			if !errors.Is(o.runnerErr, ErrLaptopRefusedClock) {
				t.Fatalf("runner: %v, want ErrLaptopRefusedClock", o.runnerErr)
			}
			if !strings.Contains(o.runnerErr.Error(), "clock") {
				t.Errorf("runner error %q does not mention the clocks", o.runnerErr)
			}
			if len(r.approved) != 0 || len(r.shown) != 0 {
				t.Fatalf("approved %d, shown %d; want neither", len(r.approved), len(r.shown))
			}
			r.noWrites()
		})
	}
}

// Clocks a couple of minutes apart, within what certificates allow, join.
func TestSmallClockSkewJoins(t *testing.T) {
	for _, off := range []time.Duration{2 * time.Minute, -2 * time.Minute} {
		r := newRig(t)
		r.params.Now = func() time.Time { return time.Now().Add(off) }
		o := r.run(nil)
		if o.laptopErr != nil || o.runnerErr != nil {
			t.Fatalf("runner clock off by %v: laptop: %v; runner: %v", off, o.laptopErr, o.runnerErr)
		}
	}
}

// The laptop judges the gap by its own clock, LaptopHooks.Now.
func TestLaptopClockJudgesSkew(t *testing.T) {
	r := newRig(t)
	r.laptopNow = func() time.Time { return time.Now().Add(-7 * time.Minute) }
	o := r.run(nil)
	if !errors.Is(o.laptopErr, ErrClockSkew) || !strings.Contains(o.laptopErr.Error(), "ahead of") {
		t.Fatalf("laptop: %v, want ErrClockSkew with the runner ahead", o.laptopErr)
	}
}

// Knowing its own clock is right, the laptop says the runner's is wrong.
func TestClockSkewRefusalNamesTheRunner(t *testing.T) {
	r := newRig(t)
	r.params.Now = func() time.Time { return time.Now().Add(7*time.Minute + 30*time.Second) }
	asked := 0
	r.laptopOffset = func() skew.Offset { asked++; return skew.Offset{Kind: skew.Measured, Fast: 100 * time.Millisecond} }
	o := r.run(nil)
	if !errors.Is(o.laptopErr, ErrClockSkew) {
		t.Fatalf("laptop: %v, want ErrClockSkew", o.laptopErr)
	}
	for _, want := range []string{"this laptop's clock is correct", "set the clock right on the runner"} {
		if !strings.Contains(o.laptopErr.Error(), want) {
			t.Errorf("laptop error %q does not contain %q", o.laptopErr, want)
		}
	}
	if asked != 1 {
		t.Errorf("asked the laptop's offset %d times, want 1", asked)
	}
}

// Clocks within what certificates allow join without the laptop measuring.
func TestJoinMeasuresOnlyOnSkew(t *testing.T) {
	r := newRig(t)
	asked := 0
	r.laptopOffset = func() skew.Offset { asked++; return skew.Offset{} }
	if o := r.run(nil); o.laptopErr != nil || o.runnerErr != nil {
		t.Fatalf("laptop: %v; runner: %v", o.laptopErr, o.runnerErr)
	}
	if asked != 0 {
		t.Errorf("asked the laptop's offset %d times", asked)
	}
}
