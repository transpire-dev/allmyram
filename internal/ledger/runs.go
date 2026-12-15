// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package ledger

import (
	"cmp"
	"slices"
	"time"
)

// The states of a run.
const (
	StateNoReply = "no_reply" // submitted; the runner's answer never arrived
	StateStarted = "started"  // the runner answered; this laptop saw no end
	StateEnded   = "ended"
)

// Run is everything the ledger knows about one job.
type Run struct {
	Key       string     `json:"key,omitempty"`
	RunID     string     `json:"run_id,omitempty"`
	Runner    string     `json:"runner,omitempty"`
	State     string     `json:"state"`
	Submitted *time.Time `json:"submitted,omitempty"`
	Started   *time.Time `json:"started,omitempty"`
	Ended     *time.Time `json:"ended,omitempty"`
	Submit    *Submit    `json:"submit,omitempty"`
	End       *End       `json:"end,omitempty"`
}

// Runs folds lines into runs, newest first by the run's earliest time, ties by run ID then key. Lines
// may come in any order. Where a kind repeats for a run, the earliest line wins.
func Runs(lines []Line) []Run {
	byKey := map[string]*Run{}
	byRunID := map[string]*Run{}
	var all []*Run

	// find returns the run a line belongs to, creating it when none is known.
	find := func(l Line) *Run {
		var r *Run
		if l.Key != "" {
			r = byKey[l.Key]
		}
		if r == nil && l.RunID != "" {
			r = byRunID[l.RunID]
		}
		if r == nil {
			r = &Run{}
			all = append(all, r)
		}
		if l.Key != "" {
			if r.Key == "" {
				r.Key = l.Key
			}
			byKey[l.Key] = r
		}
		if l.RunID != "" {
			if r.RunID == "" {
				r.RunID = l.RunID
			}
			byRunID[l.RunID] = r
		}
		if r.Runner == "" {
			r.Runner = l.Runner
		}
		return r
	}

	// Submit and started lines carry the key; ended lines from attach may carry
	// only the run ID, so they join once every started line has named its run.
	for _, l := range lines {
		switch l.Kind {
		case KindSubmit:
			r := find(l)
			if r.Submitted == nil || l.Time.Before(*r.Submitted) {
				r.Submitted, r.Submit = &l.Time, l.Submit
			}
		case KindStarted:
			r := find(l)
			if r.Started == nil || l.Time.Before(*r.Started) {
				r.Started = &l.Time
			}
		}
	}
	for _, l := range lines {
		if l.Kind != KindEnded {
			continue
		}
		r := find(l)
		if r.Ended == nil || l.Time.Before(*r.Ended) {
			r.Ended, r.End = &l.Time, l.End
		}
	}

	runs := make([]Run, 0, len(all))
	for _, r := range all {
		switch {
		case r.Ended != nil:
			r.State = StateEnded
		case r.Started != nil:
			r.State = StateStarted
		default:
			r.State = StateNoReply
		}
		runs = append(runs, *r)
	}
	slices.SortFunc(runs, func(a, b Run) int {
		return cmp.Or(
			b.Earliest().Compare(a.Earliest()),
			cmp.Compare(a.RunID, b.RunID),
			cmp.Compare(a.Key, b.Key),
		)
	})
	return runs
}

// Earliest is the first of the run's submitted, started and ended times, the
// time Runs sorts by. It is the zero time for a run with none.
func (r Run) Earliest() time.Time {
	var first time.Time
	for _, t := range []*time.Time{r.Submitted, r.Started, r.Ended} {
		if t != nil && (first.IsZero() || t.Before(first)) {
			first = *t
		}
	}
	return first
}
