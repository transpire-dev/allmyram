// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package hoard

import (
	"slices"
	"testing"
	"time"

	"allmyram.org/internal/ledger"
)

// minutes is each of ms as a duration of that many minutes.
func minutes(ms ...float64) []time.Duration {
	var ds []time.Duration
	for _, m := range ms {
		ds = append(ds, time.Duration(m*float64(time.Minute)))
	}
	return ds
}

func TestUsualOf(t *testing.T) {
	for _, c := range []struct {
		name              string
		durations         []time.Duration
		median, threshold time.Duration
		ok                bool
	}{
		{name: "none", durations: nil},
		{name: "four runs are too few", durations: minutes(2, 2, 2, 2)},
		// Five at 3m: Q1 = Q3 = median = 3m, so the fence is 3m and the
		// floor, 3m + 5m, decides.
		{name: "five equal runs", durations: minutes(3, 3, 3, 3, 3), median: 3 * time.Minute, threshold: 8 * time.Minute, ok: true},
		// Nine at 2m and one at 50m, sorted: 2m x9, 50m; n-1 = 9. Q1 at
		// 2.25 and Q3 at 6.75 both fall between 2m and 2m, so the IQR is 0
		// and the fence 2m. The median, at 4.5, is 2m. The freak run moves
		// nothing: the floor, 2m + 5m = 7m, decides.
		{name: "one freak long run", durations: minutes(2, 2, 2, 50, 2, 2, 2, 2, 2, 2), median: 2 * time.Minute, threshold: 7 * time.Minute, ok: true},
		// 1m..10m; n-1 = 9. Q1 at 2.25: 3m + 0.25 x 1m = 3m15s. Q3 at
		// 6.75: 7m + 0.75 x 1m = 7m45s. IQR 4m30s; fence 7m45s + 1.5 x
		// 4m30s = 7m45s + 6m45s = 14m30s. Median at 4.5: 5m30s; floor
		// 10m30s. The fence decides.
		{name: "a spread 1m to 10m", durations: minutes(10, 9, 8, 7, 6, 5, 4, 3, 2, 1), median: 5*time.Minute + 30*time.Second, threshold: 14*time.Minute + 30*time.Second, ok: true},
		// 1, 2, 4, 8, 16 minutes, given out of order; n-1 = 4. Q1 at 1:
		// 2m. Median at 2: 4m. Q3 at 3: 8m. IQR 6m; fence 8m + 9m = 17m.
		// Floor 4m + 5m = 9m. The fence decides.
		{name: "quartiles on samples", durations: minutes(16, 1, 8, 2, 4), median: 4 * time.Minute, threshold: 17 * time.Minute, ok: true},
		// 10s, 20s, 40s, 80s, 160s, 320s; n-1 = 5. Q1 at 1.25: 20s + 0.25 x
		// 20s = 25s. Median at 2.5: 40s + 0.5 x 40s = 60s. Q3 at 3.75: 80s
		// + 0.75 x 80s = 140s. IQR 115s; fence 140s + 172.5s = 312.5s.
		// Floor 60s + 300s = 360s, which decides.
		{name: "quartiles between samples", durations: []time.Duration{320 * time.Second, 10 * time.Second, 160 * time.Second, 20 * time.Second, 80 * time.Second, 40 * time.Second}, median: 60 * time.Second, threshold: 360 * time.Second, ok: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			given := slices.Clone(c.durations)
			median, threshold, ok := usualOf(c.durations)
			if median != c.median || threshold != c.threshold || ok != c.ok {
				t.Errorf("usualOf = %v, %v, %v; want %v, %v, %v", median, threshold, ok, c.median, c.threshold, c.ok)
			}
			if !slices.Equal(c.durations, given) {
				t.Errorf("usualOf changed its argument to %v", c.durations)
			}
		})
	}
}

// TestQuartileFence pins the fence alone, where the floor would hide it.
func TestQuartileFence(t *testing.T) {
	// 10s, 20s, 40s, 80s, 160s, 320s, as in TestUsualOf: 312.5s.
	got := fenceOf([]time.Duration{10 * time.Second, 20 * time.Second, 40 * time.Second, 80 * time.Second, 160 * time.Second, 320 * time.Second})
	if want := 312500 * time.Millisecond; got != want {
		t.Errorf("fence = %v; want %v", got, want)
	}
}

// TestHistoryKeepsNothingForACommandWithNone: a watch sees many commands
// that never succeed; filling their runs must leave nothing behind.
func TestHistoryKeepsNothingForACommandWithNone(t *testing.T) {
	hs := newHistory(nil)
	submitted := testNow
	r := Run{Run: ledger.Run{Key: "k", Runner: "alpha", State: StateRunning, Submitted: &submitted, Started: &submitted,
		Submit: &ledger.Submit{RepoKey: "repo-a", Command: []string{"once"}}}}
	hs.fill(&r)
	if len(hs.sorted) != 0 || r.UsualSeconds != nil {
		t.Errorf("sorted = %v, usual %v; want nothing", hs.sorted, r.UsualSeconds)
	}
}
