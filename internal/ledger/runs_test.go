// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package ledger

import (
	"reflect"
	"slices"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)

func at(min int) time.Time { return t0.Add(time.Duration(min) * time.Minute) }

func submitLine(key string, min int) Line {
	return Line{Kind: KindSubmit, Time: at(min), Key: key, Runner: "alpha", Submit: &Submit{Image: "img-" + key}}
}

func startedLine(key, runID string, min int) Line {
	return Line{Kind: KindStarted, Time: at(min), Key: key, RunID: runID, Runner: "alpha"}
}

func endedLine(key, runID string, min int, exit int) Line {
	return Line{Kind: KindEnded, Time: at(min), Key: key, RunID: runID, Runner: "alpha",
		End: &End{State: "succeeded", ExitCode: exit, From: "client"}}
}

func TestRunsJoinsTheThreeLines(t *testing.T) {
	runs := Runs([]Line{submitLine("k1", 0), startedLine("k1", "r1", 1), endedLine("k1", "r1", 2, 0)})
	if len(runs) != 1 {
		t.Fatalf("got %d runs, want 1", len(runs))
	}
	r := runs[0]
	if r.State != StateEnded || r.Key != "k1" || r.RunID != "r1" || r.Runner != "alpha" {
		t.Errorf("run = %+v", r)
	}
	if r.Submitted == nil || !r.Submitted.Equal(at(0)) || r.Started == nil || !r.Started.Equal(at(1)) ||
		r.Ended == nil || !r.Ended.Equal(at(2)) {
		t.Errorf("times = %v %v %v", r.Submitted, r.Started, r.Ended)
	}
	if r.Submit == nil || r.Submit.Image != "img-k1" || r.End == nil {
		t.Errorf("submit/end = %v %v", r.Submit, r.End)
	}
}

func TestRunsInAnyOrder(t *testing.T) {
	lines := []Line{submitLine("k1", 0), startedLine("k1", "r1", 1), endedLine("", "r1", 2, 0)}
	want := Runs(lines)
	got := Runs([]Line{lines[2], lines[1], lines[0]})
	if len(got) != 1 || got[0].State != StateEnded || got[0].Key != "k1" || got[0].Submit == nil {
		t.Fatalf("reversed = %+v", got)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("reversed %+v differs from %+v", got, want)
	}
}

func TestRunsNoReply(t *testing.T) {
	runs := Runs([]Line{submitLine("k1", 0)})
	if len(runs) != 1 || runs[0].State != StateNoReply || runs[0].Key != "k1" || runs[0].RunID != "" {
		t.Fatalf("runs = %+v", runs)
	}
}

func TestRunsStarted(t *testing.T) {
	runs := Runs([]Line{submitLine("k1", 0), startedLine("k1", "r1", 1)})
	if len(runs) != 1 || runs[0].State != StateStarted || runs[0].RunID != "r1" || runs[0].Ended != nil {
		t.Fatalf("runs = %+v", runs)
	}
}

func TestRunsEndedByRunIDOnly(t *testing.T) {
	runs := Runs([]Line{submitLine("k1", 0), startedLine("k1", "r1", 1), endedLine("", "r1", 2, 0)})
	if len(runs) != 1 || runs[0].State != StateEnded || runs[0].Key != "k1" || runs[0].End == nil {
		t.Fatalf("runs = %+v", runs)
	}
}

func TestRunsEndedWithoutSubmit(t *testing.T) {
	runs := Runs([]Line{endedLine("", "r9", 2, 0)})
	if len(runs) != 1 || runs[0].State != StateEnded || runs[0].Submit != nil || runs[0].RunID != "r9" ||
		runs[0].Runner != "alpha" {
		t.Fatalf("runs = %+v", runs)
	}
}

func TestRunsKeepsTheFirstEnd(t *testing.T) {
	lines := []Line{
		submitLine("k1", 0), startedLine("k1", "r1", 1),
		endedLine("", "r1", 5, 7), endedLine("", "r1", 3, 3),
	}
	runs := Runs(lines)
	if len(runs) != 1 || runs[0].End == nil || runs[0].End.ExitCode != 3 || !runs[0].Ended.Equal(at(3)) {
		t.Fatalf("runs = %+v", runs)
	}
}

func TestRunsNewestFirst(t *testing.T) {
	runs := Runs([]Line{submitLine("old", 0), submitLine("new", 20), submitLine("mid", 10)})
	var keys []string
	for _, r := range runs {
		keys = append(keys, r.Key)
	}
	if !slices.Equal(keys, []string{"new", "mid", "old"}) {
		t.Errorf("order = %v", keys)
	}
}

func TestRunsNewestFirstByEarliestTime(t *testing.T) {
	runs := Runs([]Line{
		submitLine("slow", 0), startedLine("slow", "r1", 1), endedLine("slow", "r1", 60, 0), // latest line is the newest overall
		submitLine("quiet", 20),
		endedLine("", "attached", 10, 0), // no submit: ordered by its end
	})
	var ids []string
	for _, r := range runs {
		ids = append(ids, r.Key+"/"+r.RunID)
	}
	if !slices.Equal(ids, []string{"quiet/", "/attached", "slow/r1"}) {
		t.Errorf("order = %v", ids)
	}
}

func TestRunsOrderTiesByRunIDThenKey(t *testing.T) {
	lines := []Line{
		submitLine("kb", 0), submitLine("ka", 0), // a missing run ID sorts first
		startedLine("ky", "r2", 0), startedLine("kz", "r1", 0),
	}
	reversed := slices.Clone(lines)
	slices.Reverse(reversed)
	want := Runs(lines)
	if got := Runs(reversed); !reflect.DeepEqual(got, want) {
		t.Errorf("order depends on input: %v vs %v", ids(got), ids(want))
	}
	if got := ids(want); !slices.Equal(got, []string{"/ka", "/kb", "r1/kz", "r2/ky"}) {
		t.Errorf("order = %v", got)
	}
}

// ids names each run by run ID and key.
func ids(runs []Run) []string {
	var out []string
	for _, r := range runs {
		out = append(out, r.RunID+"/"+r.Key)
	}
	return out
}

func TestRunEarliestIsTheFirstOfTheThreeTimes(t *testing.T) {
	at := func(m int) *time.Time {
		v := time.Date(2026, 12, 14, 10, m, 0, 0, time.UTC)
		return &v
	}
	for _, c := range []struct {
		name string
		run  Run
		want time.Time
	}{
		{"none", Run{}, time.Time{}},
		{"end only", Run{Ended: at(5)}, *at(5)},
		{"submit last", Run{Submitted: at(9), Started: at(3), Ended: at(7)}, *at(3)},
		{"submit first", Run{Submitted: at(1), Started: at(3), Ended: at(7)}, *at(1)},
	} {
		if got := c.run.Earliest(); !got.Equal(c.want) {
			t.Errorf("%s: Earliest = %v, want %v", c.name, got, c.want)
		}
	}
}

// A refused submit's ended line has the key and no run ID: it ends the run
// the submit began, which never had a run ID.
func TestRunsRefusedSubmit(t *testing.T) {
	refused := Line{Kind: KindEnded, Time: at(1), Key: "k1", Runner: "alpha",
		End: &End{Reason: ReasonRefused, Detail: "runner \"alpha\": egress self-check has not passed", From: "client"}}
	runs := Runs([]Line{submitLine("k1", 0), refused})
	if len(runs) != 1 {
		t.Fatalf("got %d runs, want 1: %+v", len(runs), runs)
	}
	r := runs[0]
	if r.State != StateEnded || r.RunID != "" || r.Key != "k1" || r.Submit == nil || r.End == nil || r.End.Reason != ReasonRefused {
		t.Errorf("run = %+v (end %+v); want one ended, refused run with its submit and no run ID", r, r.End)
	}
}
