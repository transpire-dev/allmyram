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
// may come in any order. Where a kind repeats for a run, the earliest line wins;
// for ended lines that is the earliest from the sink and the earliest from
// anything else, and when both exist the sink's ending takes precedence.
// Artifacts missing from that ending (still being archived when it was
// seen) come from the earliest later ending this laptop recorded with them.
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
	// An end is the earliest from the sink and the earliest from anything
	// else; mergeEnds joins them. A run whose artifacts were still being
	// archived at its first ending takes them from the earliest later one
	// that has them.
	type ends struct {
		sink, other *Line
		artifacts   *Line // the earliest non-sink ending with artifacts
	}
	endsOf := map[*Run]*ends{}
	for i, l := range lines {
		if l.Kind != KindEnded {
			continue
		}
		r := find(l)
		e := endsOf[r]
		if e == nil {
			e = &ends{}
			endsOf[r] = e
		}
		slot := &e.other
		if l.End != nil && l.End.From == FromSink {
			slot = &e.sink
		}
		if *slot == nil || l.Time.Before((*slot).Time) {
			*slot = &lines[i]
		}
		if slot == &e.other && l.End != nil && l.End.Artifacts != nil && (e.artifacts == nil || l.Time.Before(e.artifacts.Time)) {
			e.artifacts = &lines[i]
		}
	}
	for r, e := range endsOf {
		if e.other != nil && e.other.End != nil && e.other.End.Artifacts == nil && e.artifacts != nil {
			end := *e.other.End
			end.Artifacts = e.artifacts.End.Artifacts
			other := *e.other
			other.End = &end
			e.other = &other
		}
		switch {
		case e.sink == nil:
			r.Ended, r.End = &e.other.Time, e.other.End
		case e.other == nil:
			r.Ended, r.End = &e.sink.Time, e.sink.End
		default:
			r.Ended, r.End = &e.sink.Time, mergeEnds(e.sink.End, e.other.End)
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

// mergeEnds is the sink's ending with what only this laptop saw: the state,
// detail, artifacts and the largest discarded directories. It works on
// copies.
func mergeEnds(sink, client *End) *End {
	if sink == nil || client == nil {
		return cmp.Or(sink, client)
	}
	merged := *sink
	merged.State, merged.Detail, merged.DetailTruncated = client.State, client.Detail, client.DetailTruncated
	merged.Artifacts = client.Artifacts
	if client.Usage == nil {
		return &merged
	}
	if sink.Usage == nil {
		merged.Usage = client.Usage
		return &merged
	}
	u := *sink.Usage
	merged.Usage = &u
	switch {
	case sink.Usage.Discarded == nil:
		u.Discarded = client.Usage.Discarded
	case client.Usage.Discarded != nil:
		d := *sink.Usage.Discarded
		d.Largest, d.LargestTruncated = client.Usage.Discarded.Largest, client.Usage.Discarded.LargestTruncated
		u.Discarded = &d
	}
	return &merged
}
