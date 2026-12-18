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

func sinkEndedLine(runID string, min int, end End) Line {
	end.From = FromSink
	return Line{Kind: KindEnded, Time: at(min), RunID: runID, Runner: "alpha", End: &end}
}

func TestRunsSinkEndAlone(t *testing.T) {
	runs := Runs([]Line{
		submitLine("k1", 0), startedLine("k1", "r1", 1),
		{Kind: KindEnded, Time: at(4), RunID: "r1", End: &End{Reason: "Error", From: FromSink}},
	})
	if len(runs) != 1 || runs[0].State != StateEnded || runs[0].End.From != FromSink || !runs[0].Ended.Equal(at(4)) {
		t.Fatalf("runs = %+v", runs)
	}
}

func TestRunsPrefersTheSinkEnd(t *testing.T) {
	for _, sinkMin := range []int{3, 5, 8} {
		client := endedLine("", "r1", 5, 3)
		client.End = &End{
			State: "Exited", Reason: "Failed", ExitCode: 5, Detail: "boom", From: FromClient,
			Usage: &Usage{MemoryPeakBytes: 100, CPUSeconds: 1, Discarded: &Discarded{
				TmpPeakBytes: 1, OverlayPeakBytes: 2, LargestTruncated: true,
				Largest: []DirUsage{{Path: "/var/big", Bytes: 9}},
			}},
		}
		sink := sinkEndedLine("r1", sinkMin, End{
			Reason: "Error", ExitCode: 3,
			Usage: &Usage{MemoryPeakBytes: 200, CPUSeconds: 2, Discarded: &Discarded{TmpPeakBytes: 30, OverlayPeakBytes: 40}},
			Sink:  &SinkEnd{MemoryLimitBytes: 1 << 30, CoreMinutes: 1},
		})
		runs := Runs([]Line{submitLine("k1", 0), startedLine("k1", "r1", 1), client, sink})
		if len(runs) != 1 || runs[0].End == nil {
			t.Fatalf("runs = %+v", runs)
		}
		e := runs[0].End
		if e.Reason != "Error" || e.ExitCode != 3 || e.From != FromSink || e.State != "Exited" || e.Detail != "boom" || e.Sink == nil || !runs[0].Ended.Equal(at(sinkMin)) {
			t.Errorf("sink at %d: end = %+v, ended %v", sinkMin, e, runs[0].Ended)
		}
		d := e.Usage.Discarded
		if e.Usage.MemoryPeakBytes != 200 || e.Usage.CPUSeconds != 2 || d.TmpPeakBytes != 30 || d.OverlayPeakBytes != 40 ||
			!d.LargestTruncated || len(d.Largest) != 1 || d.Largest[0].Path != "/var/big" {
			t.Errorf("sink at %d: usage = %+v discarded = %+v", sinkMin, e.Usage, d)
		}
	}
}

func TestRunsSinkEndWithoutDiscardedKeepsTheClients(t *testing.T) {
	client := endedLine("", "r1", 5, 3)
	client.End.Usage = &Usage{MemoryPeakBytes: 100, Discarded: &Discarded{
		TmpPeakBytes: 10, OverlayPeakBytes: 20, Largest: []DirUsage{{Path: "/var/big", Bytes: 9}},
	}}
	sink := sinkEndedLine("r1", 6, End{Reason: "Error", Usage: &Usage{MemoryPeakBytes: 200}, Sink: &SinkEnd{}})
	runs := Runs([]Line{startedLine("k1", "r1", 1), client, sink})
	d := runs[0].End.Usage.Discarded
	if runs[0].End.Usage.MemoryPeakBytes != 200 || d == nil || d.TmpPeakBytes != 10 || d.OverlayPeakBytes != 20 ||
		len(d.Largest) != 1 || d.Largest[0].Path != "/var/big" {
		t.Errorf("usage = %+v discarded = %+v", runs[0].End.Usage, d)
	}
}

func TestRunsKeepsTheFirstSinkEnd(t *testing.T) {
	runs := Runs([]Line{
		startedLine("k1", "r1", 1),
		sinkEndedLine("r1", 7, End{ExitCode: 7}),
		sinkEndedLine("r1", 4, End{ExitCode: 4}),
	})
	if runs[0].End.ExitCode != 4 || !runs[0].Ended.Equal(at(4)) {
		t.Errorf("end = %+v ended %v", runs[0].End, runs[0].Ended)
	}
}

func TestRunsMergeLeavesTheLinesAlone(t *testing.T) {
	client := endedLine("", "r1", 5, 3)
	client.End.Usage = &Usage{MemoryPeakBytes: 100, Discarded: &Discarded{TmpPeakBytes: 10}}
	sink := sinkEndedLine("r1", 6, End{ExitCode: 9, Usage: &Usage{MemoryPeakBytes: 200, Discarded: &Discarded{TmpPeakBytes: 30}}})
	lines := []Line{startedLine("k1", "r1", 1), client, sink}
	want := []End{*client.End, *sink.End}
	wantUsage := []Usage{*client.End.Usage, *sink.End.Usage}
	wantDiscarded := []Discarded{*client.End.Usage.Discarded, *sink.End.Usage.Discarded}
	Runs(lines)
	if !reflect.DeepEqual(*lines[1].End, want[0]) || !reflect.DeepEqual(*lines[2].End, want[1]) ||
		!reflect.DeepEqual(*lines[1].End.Usage, wantUsage[0]) || !reflect.DeepEqual(*lines[2].End.Usage, wantUsage[1]) ||
		!reflect.DeepEqual(*lines[1].End.Usage.Discarded, wantDiscarded[0]) || !reflect.DeepEqual(*lines[2].End.Usage.Discarded, wantDiscarded[1]) {
		t.Errorf("lines changed: %+v %+v", lines[1].End, lines[2].End)
	}
}

func TestMergeEndsKeepsClientArtifacts(t *testing.T) {
	client := endedLine("", "r1", 5, 3)
	client.End.Artifacts = &Artifacts{Files: 2, Bytes: 300, Skipped: 1, Expires: at(60).Add(7), NotKept: ""}
	sink := sinkEndedLine("r1", 6, End{Reason: "Error", ExitCode: 3, Sink: &SinkEnd{}})
	runs := Runs([]Line{startedLine("k1", "r1", 1), client, sink})
	if len(runs) != 1 || runs[0].End == nil || runs[0].End.From != FromSink {
		t.Fatalf("runs = %+v", runs)
	}
	if got := runs[0].End.Artifacts; got == nil || !reflect.DeepEqual(*got, *client.End.Artifacts) {
		t.Errorf("merged artifacts %+v, want the client's %+v", got, client.End.Artifacts)
	}
}

// A run whose artifacts were still being archived when this laptop first
// saw it end takes them from a later ending this laptop saw (an attach
// after the archive was done), with or without the sink's ending.
func TestRunsTakesArtifactsFromALaterClientEnd(t *testing.T) {
	first := endedLine("", "r1", 5, 3)
	later := endedLine("", "r1", 9, 3)
	later.End.Artifacts = &Artifacts{Files: 2, Bytes: 300, Expires: at(60)}
	for name, extra := range map[string][]Line{
		"client alone": nil,
		"with sink":    {sinkEndedLine("r1", 6, End{Reason: "Error", ExitCode: 3, Sink: &SinkEnd{}})},
	} {
		lines := append([]Line{startedLine("k1", "r1", 1), first, later}, extra...)
		runs := Runs(lines)
		if len(runs) != 1 || runs[0].End == nil {
			t.Fatalf("%s: runs = %+v", name, runs)
		}
		if got := runs[0].End.Artifacts; got == nil || !reflect.DeepEqual(*got, *later.End.Artifacts) {
			t.Errorf("%s: artifacts %+v, want the later ending's %+v", name, got, later.End.Artifacts)
		}
		if extra == nil && !runs[0].Ended.Equal(at(5)) {
			t.Errorf("%s: ended %v; want the first ending's time", name, runs[0].Ended)
		}
		if first.End.Artifacts != nil {
			t.Errorf("%s: the first line was changed", name)
		}
	}
}
