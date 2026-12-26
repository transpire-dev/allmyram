// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package hoard

import (
	"encoding/json"
	"time"

	"allmyram.org/internal/ledger"
)

// TimeLayout is the one shape of every time in RunList and Health: UTC,
// RFC 3339, exactly nine fractional digits, and Z. Nanoseconds, as the
// ledger and the sink record them, so no two times come back tied.
const TimeLayout = "2006-01-02T15:04:05.000000000Z"

// Time is a time as RunList and Health give it: in TimeLayout, whatever its
// zone and precision. It reads back any RFC 3339 time.
type Time struct{ time.Time }

func (t Time) MarshalJSON() ([]byte, error) {
	return []byte(`"` + t.UTC().Format(TimeLayout) + `"`), nil
}

// apiTime is t as a *Time; nil for nil.
func apiTime(t *time.Time) *Time {
	if t == nil {
		return nil
	}
	return &Time{*t}
}

// apiTimeUnlessZero is t as a *Time; nil for the zero time, which a ledger
// line holds for a time the sink's record lacked.
func apiTimeUnlessZero(t time.Time) *Time {
	if t.IsZero() {
		return nil
	}
	return &Time{t}
}

// MarshalJSON gives the run as the API has it: the ledger run's fields at
// the top level, then the sink's. The ledger's own types keep the JSON the
// ledger writes to its files, so the run is copied into runJSON, which has
// the same fields with every time a Time.
func (r Run) MarshalJSON() ([]byte, error) {
	return json.Marshal(runJSON{
		Key: r.Key, RunID: r.RunID, Runner: r.Runner, State: r.State,
		Submitted: apiTime(r.Submitted), Started: apiTime(r.Started), Ended: apiTime(r.Ended),
		Submit: r.Submit, End: endJSONOf(r.End),
		Elsewhere: r.Elsewhere, Live: r.Live, DurationSeconds: r.DurationSeconds, PeakMemoryBytes: r.PeakMemoryBytes,
		UsualSeconds: r.UsualSeconds, OverdueAt: r.OverdueAt,
	})
}

// runJSON is a Run's JSON: ledger.Run's fields, then Run's own.
type runJSON struct {
	Key       string         `json:"key,omitempty"`
	RunID     string         `json:"run_id,omitempty"`
	Runner    string         `json:"runner,omitempty"`
	State     string         `json:"state"`
	Submitted *Time          `json:"submitted,omitempty"`
	Started   *Time          `json:"started,omitempty"`
	Ended     *Time          `json:"ended,omitempty"`
	Submit    *ledger.Submit `json:"submit,omitempty"`
	End       *endJSON       `json:"end,omitempty"`

	Elsewhere       bool     `json:"elsewhere,omitempty"`
	Live            *Live    `json:"live,omitempty"`
	DurationSeconds *float64 `json:"duration_seconds,omitempty"`
	PeakMemoryBytes *int64   `json:"peak_memory_bytes,omitempty"`
	UsualSeconds    *float64 `json:"usual_seconds,omitempty"`
	OverdueAt       *Time    `json:"overdue_at,omitempty"`
}

// endJSON is a ledger.End's JSON in the API.
type endJSON struct {
	State           string         `json:"state,omitempty"` // "" for an ending only the sink gave
	Reason          string         `json:"reason"`
	ExitCode        int            `json:"exit_code"`
	Detail          string         `json:"detail,omitempty"`
	DetailTruncated bool           `json:"detail_truncated,omitempty"`
	Usage           *ledger.Usage  `json:"usage,omitempty"`
	Artifacts       *artifactsJSON `json:"artifacts,omitempty"`
	From            string         `json:"from"`
	Sink            *sinkEndJSON   `json:"sink,omitempty"`
}

// artifactsJSON is a ledger.Artifacts's JSON in the API.
type artifactsJSON struct {
	Files   int    `json:"files"`
	Bytes   int64  `json:"bytes"`
	Skipped int    `json:"skipped,omitempty"`
	Expires *Time  `json:"expires,omitempty"`
	NotKept string `json:"not_kept,omitempty"`
}

func endJSONOf(e *ledger.End) *endJSON {
	if e == nil {
		return nil
	}
	j := &endJSON{
		State: e.State, Reason: e.Reason, ExitCode: e.ExitCode, Detail: e.Detail,
		DetailTruncated: e.DetailTruncated, Usage: e.Usage, From: e.From,
	}
	if a := e.Artifacts; a != nil {
		j.Artifacts = &artifactsJSON{Files: a.Files, Bytes: a.Bytes, Skipped: a.Skipped, Expires: apiTimeUnlessZero(a.Expires), NotKept: a.NotKept}
	}
	if s := e.Sink; s != nil {
		j.Sink = &sinkEndJSON{
			Created: apiTimeUnlessZero(s.Created), Finished: apiTimeUnlessZero(s.Finished), MemoryLimitBytes: s.MemoryLimitBytes,
			ReservedGiBMinutes: s.ReservedGiBMinutes, CoreMinutes: s.CoreMinutes,
		}
		// The sink says it does not know with 0.
		if s.UsedGiBMinutes != 0 {
			used := s.UsedGiBMinutes
			j.Sink.UsedGiBMinutes = &used
		}
	}
	return j
}

// sinkEndJSON is a ledger.SinkEnd's JSON in the API.
type sinkEndJSON struct {
	Created            *Time    `json:"created,omitempty"`  // absent when the sink's record lacked it
	Finished           *Time    `json:"finished,omitempty"` // as created
	MemoryLimitBytes   int64    `json:"memory_limit_bytes"`
	UsedGiBMinutes     *float64 `json:"used_gib_minutes,omitempty"` // absent when the sink did not give it
	ReservedGiBMinutes float64  `json:"reserved_gib_minutes"`
	CoreMinutes        float64  `json:"core_minutes"`
}
