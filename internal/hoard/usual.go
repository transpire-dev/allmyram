// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package hoard

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"slices"
	"time"

	"allmyram.org/internal/ledger"
)

// How a run's usual time, and the moment it becomes overdue, are found. The
// numbers are to be tried; they live here alone.
const (
	// HistoryRuns is how many of the newest earlier successes of the same
	// command make a run's history.
	HistoryRuns = 10
	// MinHistoryRuns is the fewest a history may hold to give a usual time.
	MinHistoryRuns = 5
	// HistoryWindow is how far before a run its history may reach.
	HistoryWindow = 30 * 24 * time.Hour
	// FenceIQRs is how many interquartile ranges past the third quartile
	// Tukey's upper fence lies.
	FenceIQRs = 1.5
	// OverdueFloor is how far past its usual time a run must also be to be
	// overdue, so a job whose runs all take the same time is not overdue a
	// second after it.
	OverdueFloor = 5 * time.Minute
)

// usualOf is the usual time of a run whose history took durations, in any
// order: their median; and how long the run may take before it is overdue:
// Tukey's upper fence over them, Q3 + FenceIQRs x (Q3 - Q1), or the median
// plus OverdueFloor, whichever is later. ok is false, and the others zero,
// for fewer than MinHistoryRuns durations.
func usualOf(durations []time.Duration) (median, threshold time.Duration, ok bool) {
	if len(durations) < MinHistoryRuns {
		return 0, 0, false
	}
	sorted := slices.Sorted(slices.Values(durations))
	median = quartile(sorted, 0.5)
	return median, max(fenceOf(sorted), median+OverdueFloor), true
}

// fenceOf is Tukey's upper fence over durations, in any order, of which
// there is at least one.
func fenceOf(durations []time.Duration) time.Duration {
	sorted := slices.Sorted(slices.Values(durations))
	q1, q3 := quartile(sorted, 0.25), quartile(sorted, 0.75)
	return q3 + time.Duration(math.Round(FenceIQRs*float64(q3-q1)))
}

// quartile is the p quantile of sorted, which is not empty, by linear
// interpolation between the two durations either side of the zero-based
// position p x (n - 1).
func quartile(sorted []time.Duration, p float64) time.Duration {
	pos := p * float64(len(sorted)-1)
	lo := int(math.Floor(pos))
	hi := min(lo+1, len(sorted)-1)
	return sorted[lo] + time.Duration(math.Round((pos-float64(lo))*float64(sorted[hi]-sorted[lo])))
}

// reasonCompleted is the runner's reason for a job that ran to its end.
const reasonCompleted = "Completed"

// Overdue says whether r has run past its usual time at now: the sink says
// it is running, and now is after its OverdueAt. A run the ledger alone has
// as started may have ended unseen, as a detached run can, so it is not.
func (r Run) Overdue(now time.Time) bool {
	return r.State == StateRunning && !r.Elsewhere && r.OverdueAt != nil && now.After(r.OverdueAt.Time)
}

// history is the ledger's runs that can be another run's history: those
// that completed with exit code 0 and have a duration.
type history struct {
	// runs are by what a run must share with its history (see historyKey),
	// then by their idempotency key.
	runs map[string]map[string]historyRun
	// sorted are the runs of a historyKey, oldest first, made when fill
	// first needs them and dropped when they change, so a list of many runs
	// of one command finds each run's history without going through them
	// all.
	sorted map[string][]historyRun
}

// historyRun is a run of a history.
type historyRun struct {
	submitted time.Time
	took      time.Duration
}

// newHistory is the history of runs.
func newHistory(runs []ledger.Run) *history {
	hs := &history{runs: map[string]map[string]historyRun{}, sorted: map[string][]historyRun{}}
	for _, r := range runs {
		hs.note(r)
	}
	return hs
}

// historyKey is what a run's history must share with it: its repo,
// target, runner and every argument of its command. It is false for a run
// with no submit, or whose command was truncated or removed, which no run
// can match.
func historyKey(r ledger.Run) (string, bool) {
	s := r.Submit
	if s == nil || r.Submitted == nil || s.CommandTruncated || len(s.Command) == 0 {
		return "", false
	}
	// JSON keeps the fields and arguments apart, whatever they hold.
	b, _ := json.Marshal(append([]string{s.RepoKey, s.Target, r.Runner}, s.Command...)) // strings always marshal
	return string(b), true
}

// note adds r to hs when it can be another run's history, with the
// duration DurationSeconds gives it, and takes it out when it no longer
// can, as when a later ending replaced the one it had.
func (hs *history) note(r ledger.Run) {
	key, ok := historyKey(r)
	if !ok || r.Key == "" {
		return
	}
	took, ok := durationOf(Run{Run: r}, time.Time{})
	if !ok || r.State != ledger.StateEnded || r.End == nil || r.End.Reason != reasonCompleted || r.End.ExitCode != 0 {
		if _, had := hs.runs[key][r.Key]; had {
			delete(hs.runs[key], r.Key)
			delete(hs.sorted, key)
		}
		return
	}
	h := historyRun{submitted: *r.Submitted, took: took}
	if hs.runs[key][r.Key] == h {
		return
	}
	if hs.runs[key] == nil {
		hs.runs[key] = map[string]historyRun{}
	}
	hs.runs[key][r.Key] = h
	delete(hs.sorted, key)
}

// forget drops the runs of hs submitted before t.
func (hs *history) forget(t time.Time) {
	for key, runs := range hs.runs {
		n := len(runs)
		maps.DeleteFunc(runs, func(_ string, p historyRun) bool { return p.submitted.Before(t) })
		if len(runs) != n {
			delete(hs.sorted, key)
		}
		if len(runs) == 0 {
			delete(hs.runs, key)
		}
	}
}

// fill sets r's UsualSeconds from its history in hs: the HistoryRuns
// newest runs that share its historyKey, submitted before it and no more
// than HistoryWindow before; and, for a run that started and has not
// ended, OverdueAt: its start, the one DurationSeconds counts from, plus
// the threshold usualOf gives. Both are nil when there is no usual time.
func (hs *history) fill(r *Run) {
	r.UsualSeconds, r.OverdueAt = nil, nil
	key, ok := historyKey(r.Run)
	// A command with no history is cached nothing: watch sees many that
	// never succeed, and only keys with runs are dropped as they change.
	if !ok || len(hs.runs[key]) == 0 {
		return
	}
	sorted, ok := hs.sorted[key]
	if !ok {
		sorted = slices.SortedFunc(maps.Values(hs.runs[key]), func(a, b historyRun) int {
			return cmp.Or(a.submitted.Compare(b.submitted), cmp.Compare(a.took, b.took))
		})
		hs.sorted[key] = sorted
	}
	// The runs submitted before r, newest first, back to HistoryWindow.
	i, _ := slices.BinarySearchFunc(sorted, *r.Submitted, func(p historyRun, t time.Time) int { return p.submitted.Compare(t) })
	var durations []time.Duration
	for j := i - 1; j >= 0 && len(durations) < HistoryRuns && !sorted[j].submitted.Before(r.Submitted.Add(-HistoryWindow)); j-- {
		durations = append(durations, sorted[j].took)
	}
	median, threshold, ok := usualOf(durations)
	if !ok {
		return
	}
	s := median.Seconds()
	r.UsualSeconds = &s
	if r.State != ledger.StateEnded && r.Started != nil {
		r.OverdueAt = &Time{r.Started.Add(threshold)}
	}
}

// DurationText is d as `allmyram runs` and `allmyram hoard` show a run's
// time: 45s, 12m or 1h04m, cut down to the whole second or minute.
func DurationText(d time.Duration) string {
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d/time.Second))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d/time.Minute))
	}
	return fmt.Sprintf("%dh%02dm", int(d/time.Hour), int(d%time.Hour/time.Minute))
}
