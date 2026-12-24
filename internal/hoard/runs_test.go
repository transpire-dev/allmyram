// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package hoard

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"allmyram.org/internal/ledger"
	"allmyram.org/internal/sinkquery"
)

// rid is the run ID numbered n.
func rid(n int) string { return fmt.Sprintf("r-%016x", n) }

// appendLines writes lines to the ledger in h's laptop directory.
func appendLines(t *testing.T, h *Hoard, lines ...ledger.Line) {
	t.Helper()
	l := ledger.Open(h.dir)
	for _, line := range lines {
		if err := l.Append(line); err != nil {
			t.Fatal(err)
		}
	}
}

// ledgerLines is every line of the ledger in h's laptop directory.
func ledgerLines(t *testing.T, h *Hoard) []ledger.Line {
	t.Helper()
	lines, skipped, unread, err := ledger.Open(h.dir).Read(time.Time{})
	if err != nil || skipped != 0 || len(unread) != 0 {
		t.Fatalf("reading the ledger: skipped %d, unread %v, %v", skipped, unread, err)
	}
	return lines
}

func submitLine(key, runner, repoKey string, at time.Time) ledger.Line {
	return ledger.Line{Kind: ledger.KindSubmit, Time: at, Key: key, Runner: runner, Submit: &ledger.Submit{
		RepoPath: "/src/" + repoKey, RepoKey: repoKey, Snapshot: "snap", Image: "busybox", Command: []string{"true"},
	}}
}

func startedLine(key, runID, runner string, at time.Time) ledger.Line {
	return ledger.Line{Kind: ledger.KindStarted, Time: at, Key: key, RunID: runID, Runner: runner}
}

func clientEndLine(key, runID, runner string, at time.Time, end ledger.End) ledger.Line {
	end.From = ledger.FromClient
	return ledger.Line{Kind: ledger.KindEnded, Time: at, Key: key, RunID: runID, Runner: runner, End: &end}
}

// startedRun is the submit and started lines of a run on alpha in repo
// "repo-a", submitted at at and started a minute later.
func startedRun(key, runID string, at time.Time) []ledger.Line {
	return []ledger.Line{submitLine(key, "alpha", "repo-a", at), startedLine(key, runID, "alpha", at.Add(time.Minute))}
}

// sinkWith answers runs with the endings among ends that were asked about,
// and active with active.
func sinkWith(t *testing.T, ends []sinkquery.RunEnd, active []sinkquery.ActiveRun) func(context.Context, sinkquery.Request) ([]byte, error) {
	return func(ctx context.Context, req sinkquery.Request) ([]byte, error) {
		switch req.Name {
		case sinkquery.Runs:
			var rows []sinkquery.RunEnd
			for _, e := range ends {
				if slices.Contains(req.RunIDs, e.RunID) {
					rows = append(rows, e)
				}
			}
			return jsonLines(t, rows), nil
		case sinkquery.Active:
			return jsonLines(t, active), nil
		}
		return nil, fmt.Errorf("unexpected query %q", req.Name)
	}
}

// activeRow is a row of active for runID on runner, seen age seconds before
// testNow.
func activeRow(runner, runID string, age float64, memory int64) sinkquery.ActiveRun {
	return sinkquery.ActiveRun{
		Runner: runner, RunID: runID, Seen: sinkquery.Time{Time: testNow.Add(-time.Duration(age * float64(time.Second)))},
		AgeSeconds: age, MemoryBytes: memory, CPUSeconds: 7.5,
	}
}

// runByID is the run in list with runID, failing the test when there is none.
func runByID(t *testing.T, list RunList, runID string) Run {
	t.Helper()
	for _, r := range list.Runs {
		if r.RunID == runID {
			return r
		}
	}
	t.Fatalf("no run %s in %s", runID, runIDs(list))
	return Run{}
}

// runIDs is the run IDs of list, in order, or for a run with none its key.
func runIDs(list RunList) string {
	var ids []string
	for _, r := range list.Runs {
		ids = append(ids, cmp.Or(r.RunID, r.Key))
	}
	return strings.Join(ids, " ")
}

func requestNames(reqs []sinkquery.Request) string {
	var names []string
	for _, r := range reqs {
		names = append(names, r.Name)
	}
	return strings.Join(names, " ")
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// ledgerRuns is the runs of list as the ledger gives them.
func ledgerRuns(list RunList) []ledger.Run {
	var runs []ledger.Run
	for _, r := range list.Runs {
		runs = append(runs, r.Run)
	}
	return runs
}

func TestRunsLedgerAlone(t *testing.T) {
	f := &fakeLaptop{sink: "collector"}
	h := newTestHoard(t, f, testNow)
	lines := []ledger.Line{
		submitLine("k1", "alpha", "repo-a", testNow.Add(-3*time.Hour)),
		startedLine("k1", rid(1), "alpha", testNow.Add(-3*time.Hour+time.Minute)),
		clientEndLine("k1", rid(1), "alpha", testNow.Add(-2*time.Hour), ledger.End{State: "Exited", Reason: "Completed"}),
		submitLine("k2", "alpha", "repo-a", testNow.Add(-time.Hour)),
		startedLine("k2", rid(2), "alpha", testNow.Add(-time.Hour+time.Minute)),
		submitLine("k3", "bravo", "repo-a", testNow.Add(-30*time.Minute)),
	}
	appendLines(t, h, lines...)

	list := h.Runs(context.Background(), RunsFilter{NoSink: true})
	if got, want := mustJSON(t, ledgerRuns(list)), mustJSON(t, ledger.Runs(ledgerLines(t, h))); got != want {
		t.Errorf("runs = %s; want %s", got, want)
	}
	var states []string
	for _, r := range list.Runs {
		states = append(states, r.State)
		if r.Elsewhere || r.Live != nil {
			t.Errorf("run %s is elsewhere or live: %+v", r.Key, r)
		}
	}
	if got := strings.Join(states, " "); got != "no_reply started ended" {
		t.Errorf("states = %s; want no_reply started ended", got)
	}
	if want := (SinkStatus{Name: "collector", Skipped: "not asked (--no-sink)"}); list.Sink != want {
		t.Errorf("Sink = %+v; want %+v", list.Sink, want)
	}
	if got := f.requests(); len(got) != 0 {
		t.Errorf("the sink was asked %+v; want nothing", got)
	}
}

func TestRunsFilters(t *testing.T) {
	f := &fakeLaptop{sink: "collector", answer: sinkWith(t, nil, []sinkquery.ActiveRun{
		activeRow("alpha", rid(4), 10, 1), activeRow("bravo", rid(5), 600, 1),
	})}
	h := newTestHoard(t, f, testNow)
	ago := func(d time.Duration) time.Time { return testNow.Add(-d) }
	appendLines(t, h,
		submitLine("k0", "bravo", "repo-b", ago(72*time.Hour)),
		startedLine("k0", rid(10), "bravo", ago(72*time.Hour-time.Minute)),
		clientEndLine("k0", rid(10), "bravo", ago(71*time.Hour), ledger.End{Reason: "Completed"}),
		submitLine("k1", "alpha", "repo-a", ago(5*time.Hour)),
		startedLine("k1", rid(1), "alpha", ago(5*time.Hour-time.Minute)),
		clientEndLine("k1", rid(1), "alpha", ago(4*time.Hour+30*time.Minute), ledger.End{Reason: "Completed"}),
		submitLine("k2", "bravo", "repo-b", ago(4*time.Hour)),
		startedLine("k2", rid(2), "bravo", ago(4*time.Hour-time.Minute)),
		submitLine("k3", "alpha", "repo-a", ago(3*time.Hour)),
		submitLine("k4", "alpha", "repo-b", ago(2*time.Hour)),
		startedLine("k4", rid(4), "alpha", ago(2*time.Hour-time.Minute)),
		submitLine("k5", "bravo", "repo-a", ago(time.Hour)),
		startedLine("k5", rid(5), "bravo", ago(time.Hour-time.Minute)),
		// A run with no submit, only its start.
		startedLine("k6", rid(6), "alpha", ago(30*time.Minute)),
	)
	keys := func(list RunList) string {
		var ks []string
		for _, r := range list.Runs {
			ks = append(ks, r.Key)
		}
		return strings.Join(ks, " ")
	}
	for _, c := range []struct {
		filter RunsFilter
		want   string
	}{
		{RunsFilter{}, "k6 k5 k4 k3 k2 k1 k0"},
		{RunsFilter{Runner: "alpha"}, "k6 k4 k3 k1"},
		{RunsFilter{Runner: "bravo"}, "k5 k2 k0"},
		{RunsFilter{State: ledger.StateNoReply}, "k3"},
		{RunsFilter{State: ledger.StateStarted}, "k6 k2"},
		{RunsFilter{State: ledger.StateEnded}, "k1 k0"},
		{RunsFilter{State: StateRunning}, "k4"},
		{RunsFilter{State: StateUnknown}, "k5"},
		{RunsFilter{RepoKey: "repo-a"}, "k5 k3 k1"},
		{RunsFilter{RepoKey: "repo-b"}, "k4 k2 k0"},
		{RunsFilter{Since: ago(24 * time.Hour)}, "k6 k5 k4 k3 k2 k1"},
		{RunsFilter{Since: ago(90 * time.Minute)}, "k6 k5"},
	} {
		list := h.Runs(context.Background(), c.filter)
		if got := keys(list); got != c.want {
			t.Errorf("Runs(%+v) = %s; want %s", c.filter, got, c.want)
		}
		if !list.Sink.Answered {
			t.Errorf("Runs(%+v): Sink = %+v; want answered", c.filter, list.Sink)
		}
	}
}

func TestRunsSpanningWeeks(t *testing.T) {
	h := newTestHoard(t, &fakeLaptop{}, testNow)
	// testNow is a Monday evening: two days before is the week before.
	twoDaysAgo, hourAgo := testNow.Add(-48*time.Hour), testNow.Add(-time.Hour)
	appendLines(t, h, startedRun("k1", rid(1), twoDaysAgo)...)
	appendLines(t, h, clientEndLine("k1", rid(1), "alpha", hourAgo, ledger.End{Reason: "Completed"}))
	for _, week := range []string{"2026-W50.jsonl*", "2026-W51.jsonl"} {
		if m, _ := filepath.Glob(h.dir.File(filepath.Join("ledger", week))); len(m) != 1 {
			t.Fatalf("ledger files %s: %v; want one", week, m)
		}
	}

	list := h.Runs(context.Background(), RunsFilter{Since: testNow.Add(-72 * time.Hour), NoSink: true})
	if len(list.Runs) != 1 || list.Runs[0].Submit == nil || !list.Runs[0].Submitted.Equal(twoDaysAgo) {
		t.Errorf("since three days ago: runs = %s; want k1 once, with its submit", mustJSON(t, list.Runs))
	}
	// Two hours ago, only this week's file holds a line in the window; the
	// run's submit in last week's still keeps it out.
	for _, since := range []time.Duration{24 * time.Hour, 2 * time.Hour} {
		if list := h.Runs(context.Background(), RunsFilter{Since: testNow.Add(-since), NoSink: true}); len(list.Runs) != 0 {
			t.Errorf("since %v ago: runs = %s; want none", since, mustJSON(t, list.Runs))
		}
	}

	// A run submitted nine days ago and ended an hour ago: its submit is
	// more than a week before Since, so only reading every week finds it,
	// and it keeps the run out.
	old := newTestHoard(t, &fakeLaptop{}, testNow)
	appendLines(t, old, startedRun("k2", rid(2), testNow.Add(-9*24*time.Hour))...)
	appendLines(t, old, clientEndLine("k2", rid(2), "alpha", hourAgo, ledger.End{Reason: "Completed"}))
	if list := old.Runs(context.Background(), RunsFilter{Since: testNow.Add(-2 * time.Hour), NoSink: true}); len(list.Runs) != 0 {
		t.Errorf("a run submitted nine days ago: runs = %s; want none", mustJSON(t, list.Runs))
	}
}

func TestRunsGetsAnEndingFromTheSink(t *testing.T) {
	finished := testNow.Add(-time.Hour)
	end := sinkquery.RunEnd{
		Runner: "alpha", RunID: rid(1), Reason: "Error", ExitCode: 3,
		Created: rowTimep(testNow.Add(-2 * time.Hour)), Finished: rowTimep(finished),
		MemoryPeakBytes: 200, MemoryLimitBytes: 1 << 30, UsedGiBMinutes: 1.5, ReservedGiBMinutes: 4, CoreMinutes: 2,
		TmpPeakBytes: int64p(30), OverlayPeakBytes: int64p(40),
	}
	f := &fakeLaptop{sink: "collector", answer: sinkWith(t, []sinkquery.RunEnd{end}, nil)}
	h := newTestHoard(t, f, testNow)
	appendLines(t, h, startedRun("k1", rid(1), testNow.Add(-2*time.Hour-time.Minute))...)

	list := h.Runs(context.Background(), RunsFilter{})
	r := runByID(t, list, rid(1))
	if r.State != ledger.StateEnded || r.End == nil || r.End.From != ledger.FromSink || r.End.ExitCode != 3 || r.End.Reason != "Error" {
		t.Fatalf("run = %s; want ended by the sink with exit code 3", mustJSON(t, r))
	}
	if u := r.End.Usage; u == nil || u.CPUSeconds != 120 || u.MemoryPeakBytes != 200 || u.Discarded == nil ||
		u.Discarded.TmpPeakBytes != 30 || u.Discarded.OverlayPeakBytes != 40 {
		t.Errorf("usage = %+v; want 120 CPU seconds, peak 200, discarded 30 and 40", r.End.Usage)
	}
	want := ledger.SinkEnd{
		Created: end.Created.Time, Finished: finished, MemoryLimitBytes: 1 << 30,
		UsedGiBMinutes: 1.5, ReservedGiBMinutes: 4, CoreMinutes: 2,
	}
	if r.End.Sink == nil || mustJSON(t, *r.End.Sink) != mustJSON(t, want) {
		t.Errorf("sink end = %+v; want %+v", r.End.Sink, want)
	}
	if !list.Sink.Answered || list.Sink.Name != "collector" {
		t.Errorf("Sink = %+v; want answered by collector", list.Sink)
	}

	var cached []ledger.Line
	for _, l := range ledgerLines(t, h) {
		if l.Kind == ledger.KindEnded {
			cached = append(cached, l)
		}
	}
	if len(cached) != 1 || cached[0].End.From != ledger.FromSink || !cached[0].Time.Equal(finished) ||
		cached[0].RunID != rid(1) || cached[0].Runner != "alpha" || cached[0].Key != "" {
		t.Fatalf("ended lines = %s; want one from the sink at %v, keyless", mustJSON(t, cached), finished)
	}
	if !strings.Contains(mustJSON(t, cached[0]), `"from":"sink"`) {
		t.Errorf("the cached line %s has no \"from\":\"sink\"", mustJSON(t, cached[0]))
	}

	before := len(f.requests())
	again := h.Runs(context.Background(), RunsFilter{})
	if got := requestNames(f.requests()[before:]); got != sinkquery.Active {
		t.Errorf("the second Runs asked %s; want only active", got)
	}
	if r := runByID(t, again, rid(1)); r.End == nil || r.End.From != ledger.FromSink {
		t.Errorf("the second Runs: run = %s; want the cached ending", mustJSON(t, r))
	}
}

// A sink ending without a created time is shown and cached without one; an
// ending without a finished time is neither, since the run's end has no
// time. No zero time is shown or written.
func TestRunsWithASinkEndingMissingATime(t *testing.T) {
	finished, created := testNow.Add(-time.Hour), testNow.Add(-2*time.Hour)
	ends := []sinkquery.RunEnd{
		{Runner: "alpha", RunID: rid(1), Reason: "Completed", Finished: rowTimep(finished), MemoryLimitBytes: 1 << 30},
		{Runner: "alpha", RunID: rid(2), Reason: "Completed", Created: rowTimep(created), MemoryLimitBytes: 1 << 30},
	}
	f := &fakeLaptop{sink: "collector", answer: sinkWith(t, ends, nil)}
	h := newTestHoard(t, f, testNow)
	appendLines(t, h, startedRun("k1", rid(1), created.Add(-time.Minute))...)
	appendLines(t, h, startedRun("k2", rid(2), created.Add(-time.Minute))...)

	list := h.Runs(context.Background(), RunsFilter{})
	api := mustJSON(t, list)
	if strings.Contains(api, "0001-01-01") {
		t.Errorf("the API shows a zero time: %s", api)
	}
	one := runByID(t, list, rid(1))
	if one.State != ledger.StateEnded || one.End == nil || one.End.Sink == nil || !one.End.Sink.Finished.Equal(finished) {
		t.Fatalf("run 1 = %s; want ended by the sink at %v", mustJSON(t, one), finished)
	}
	var doc struct {
		End struct {
			Sink map[string]json.RawMessage `json:"sink"`
		} `json:"end"`
	}
	if err := json.Unmarshal([]byte(mustJSON(t, one)), &doc); err != nil {
		t.Fatal(err)
	}
	sinkEnd := doc.End.Sink
	if _, ok := sinkEnd["created"]; ok {
		t.Errorf("run 1's end.sink = %v; want no created", sinkEnd)
	}
	if _, ok := sinkEnd["finished"]; !ok {
		t.Errorf("run 1's end.sink = %v; want finished", sinkEnd)
	}
	if two := runByID(t, list, rid(2)); two.State != ledger.StateStarted || two.End != nil {
		t.Errorf("run 2 = %s; want started, with no ending", mustJSON(t, two))
	}

	var cached []ledger.Line
	for _, l := range ledgerLines(t, h) {
		if l.Kind == ledger.KindEnded {
			cached = append(cached, l)
		}
	}
	if len(cached) != 1 || cached[0].RunID != rid(1) {
		t.Fatalf("ended lines = %s; want run 1's alone", mustJSON(t, cached))
	}
	if line := mustJSON(t, cached[0]); strings.Contains(line, "0001-01-01") || strings.Contains(line, `"created"`) {
		t.Errorf("the cached line %s has a created time", line)
	}
}

// The sink's times have nanoseconds; the API and the cached ledger line keep
// every one.
func TestRunsKeepsTheSinksNanoseconds(t *testing.T) {
	created := testNow.Add(-2*time.Hour + 123_456_789)
	finished := testNow.Add(-time.Hour + 987_654_321)
	f := &fakeLaptop{sink: "collector", answer: func(ctx context.Context, req sinkquery.Request) ([]byte, error) {
		if req.Name != sinkquery.Runs {
			return nil, nil
		}
		// A row as the sink writes it, times in nanoseconds since the epoch.
		return []byte(`{"runner":"alpha","run_id":"` + rid(1) + `","reason":"Completed","exit_code":0,` +
			`"created":1797278400123456789,"finished":1797282000987654321,"memory_peak_bytes":200,"memory_limit_bytes":1073741824,` +
			`"used_gib_minutes":1.5,"reserved_gib_minutes":4,"core_minutes":2,"tmp_peak_bytes":null,"overlay_peak_bytes":null}` + "\n"), nil
	}}
	h := newTestHoard(t, f, testNow)
	appendLines(t, h, startedRun("k1", rid(1), created.Add(-time.Minute))...)

	list := h.Runs(context.Background(), RunsFilter{})
	api := mustJSON(t, list)
	for _, want := range []string{`"created":"2026-12-14T20:00:00.123456789Z"`, `"finished":"2026-12-14T21:00:00.987654321Z"`, `"ended":"2026-12-14T21:00:00.987654321Z"`} {
		if !strings.Contains(api, want) {
			t.Errorf("the API lacks %s: %s", want, api)
		}
	}
	var cached []ledger.Line
	for _, l := range ledgerLines(t, h) {
		if l.Kind == ledger.KindEnded {
			cached = append(cached, l)
		}
	}
	if len(cached) != 1 || !cached[0].Time.Equal(finished) || cached[0].End.Sink == nil ||
		!cached[0].End.Sink.Created.Equal(created) || !cached[0].End.Sink.Finished.Equal(finished) {
		t.Errorf("the cached line is %s; want created %v and finished %v to the nanosecond", mustJSON(t, cached), created, finished)
	}
}

func TestRunsShowsTheSinkFiguresWhereBothExist(t *testing.T) {
	f := &fakeLaptop{sink: "collector", answer: sinkWith(t, []sinkquery.RunEnd{{
		Runner: "alpha", RunID: rid(1), Reason: "Error", ExitCode: 1,
		Created: rowTimep(testNow.Add(-2 * time.Hour)), Finished: rowTimep(testNow.Add(-time.Hour)), MemoryPeakBytes: 200,
	}}, nil)}
	h := newTestHoard(t, f, testNow)
	appendLines(t, h, startedRun("k1", rid(1), testNow.Add(-2*time.Hour-time.Minute))...)
	appendLines(t, h, clientEndLine("k1", rid(1), "alpha", testNow.Add(-time.Hour), ledger.End{
		State: "Exited", Reason: "Error", ExitCode: 1, Detail: "boom", Usage: &ledger.Usage{MemoryPeakBytes: 100},
	}))

	r := runByID(t, h.Runs(context.Background(), RunsFilter{}), rid(1))
	if r.End == nil || r.End.Usage == nil || r.End.Usage.MemoryPeakBytes != 200 || r.End.Detail != "boom" {
		t.Fatalf("run = %s; want peak 200 and detail boom", mustJSON(t, r))
	}
	if r.PeakMemoryBytes == nil || *r.PeakMemoryBytes != 200 {
		t.Errorf("peak_memory_bytes = %v; want 200", r.PeakMemoryBytes)
	}
}

func TestRunsAsksOnlyWhatItMust(t *testing.T) {
	for _, c := range []struct {
		ago   time.Duration
		hours int
	}{{50 * time.Hour, 51}, {400 * 24 * time.Hour, 0}} {
		f := &fakeLaptop{sink: "collector", answer: sinkWith(t, nil, nil)}
		h := newTestHoard(t, f, testNow)
		appendLines(t, h,
			submitLine("k1", "alpha", "repo-a", testNow.Add(-time.Hour)),
			submitLine("k2", "alpha", "repo-a", testNow.Add(-2*time.Hour)),
			clientEndLine("k2", "", "alpha", testNow.Add(-2*time.Hour), ledger.End{Reason: ledger.ReasonRefused}),
		)
		appendLines(t, h, startedRun("k3", rid(3), testNow.Add(-3*time.Hour))...)
		appendLines(t, h, ledger.Line{Kind: ledger.KindEnded, Time: testNow.Add(-2 * time.Hour), RunID: rid(3), Runner: "alpha",
			End: &ledger.End{Reason: "Completed", From: ledger.FromSink}})
		// A runner's reply put a run ID the sink would refuse in the ledger.
		appendLines(t, h, startedRun("k5", "r-123", testNow.Add(-4*time.Hour))...)
		appendLines(t, h, startedRun("k4", rid(4), testNow.Add(-c.ago))...)

		h.Runs(context.Background(), RunsFilter{})
		reqs := f.requests()
		if got := requestNames(reqs); got != "runs active" {
			t.Fatalf("submitted %v ago: asked %s; want runs active", c.ago, got)
		}
		if !slices.Equal(reqs[0].RunIDs, []string{rid(4)}) || reqs[0].Hours != c.hours {
			t.Errorf("submitted %v ago: runs asked about %v over %d hours; want [%s] over %d", c.ago, reqs[0].RunIDs, reqs[0].Hours, rid(4), c.hours)
		}
	}
}

func TestRunsAsksInBatches(t *testing.T) {
	f := &fakeLaptop{sink: "collector", answer: sinkWith(t, nil, nil)}
	h := newTestHoard(t, f, testNow)
	var lines []ledger.Line
	for i := 1; i <= 1200; i++ {
		lines = append(lines, startedRun(fmt.Sprintf("k%d", i), rid(i), testNow.Add(-time.Duration(i)*time.Minute))...)
	}
	appendLines(t, h, lines...)

	list := h.Runs(context.Background(), RunsFilter{})
	if len(list.Runs) != 1200 {
		t.Fatalf("listed %d runs; want 1200", len(list.Runs))
	}
	reqs := f.requests()
	if got := requestNames(reqs); got != "runs runs runs active" {
		t.Fatalf("asked %s; want runs three times, then active", got)
	}
	// The oldest of each batch was submitted 500, 1000 and 1200 minutes ago.
	for i, want := range []struct{ first, last, hours int }{{1, 500, 10}, {501, 1000, 18}, {1001, 1200, 21}} {
		var ids []string
		for n := want.first; n <= want.last; n++ {
			ids = append(ids, rid(n))
		}
		if !slices.Equal(reqs[i].RunIDs, ids) || reqs[i].Hours != want.hours {
			t.Errorf("batch %d: %d IDs from %v over %d hours; want %s to %s over %d",
				i+1, len(reqs[i].RunIDs), reqs[i].RunIDs[:1], reqs[i].Hours, rid(want.first), rid(want.last), want.hours)
		}
	}
}

func TestRunsMarksRunningAndUnknown(t *testing.T) {
	rows := []sinkquery.ActiveRun{
		activeRow("alpha", rid(1), 10, 1<<20), activeRow("alpha", rid(2), 600, 2<<20), activeRow("alpha", rid(4), 60, 4<<20),
	}
	f := &fakeLaptop{sink: "collector", answer: sinkWith(t, nil, rows)}
	h := newTestHoard(t, f, testNow)
	for i := 1; i <= 4; i++ {
		appendLines(t, h, startedRun(fmt.Sprintf("k%d", i), rid(i), testNow.Add(-time.Duration(i)*time.Hour))...)
	}

	list := h.Runs(context.Background(), RunsFilter{})
	for id, want := range map[string]string{rid(1): StateRunning, rid(2): StateUnknown, rid(3): ledger.StateStarted, rid(4): StateRunning} {
		if got := runByID(t, list, id).State; got != want {
			t.Errorf("%s is %s; want %s", id, got, want)
		}
	}
	a := runByID(t, list, rid(1))
	if want := (Live{Seen: Time{rows[0].Seen.Time}, AgeSeconds: 10, MemoryBytes: 1 << 20, CPUSeconds: 7.5}); a.Live == nil || *a.Live != want {
		t.Errorf("A's live = %+v; want %+v", a.Live, want)
	}
	if a.Elsewhere || a.Submit == nil {
		t.Errorf("A = %s; want this laptop's run with its submit", mustJSON(t, a))
	}
	if b := runByID(t, list, rid(2)); b.Live == nil || b.Live.AgeSeconds != 600 {
		t.Errorf("B's live = %+v; want age 600", b.Live)
	}
	if c := runByID(t, list, rid(3)); c.Live != nil {
		t.Errorf("C's live = %+v; want none", c.Live)
	}
}

func TestRunsEndedBeatsActive(t *testing.T) {
	f := &fakeLaptop{sink: "collector", answer: sinkWith(t,
		[]sinkquery.RunEnd{{Runner: "alpha", RunID: rid(1), Reason: "Completed", Created: rowTimep(testNow.Add(-time.Hour)), Finished: rowTimep(testNow.Add(-time.Minute))}},
		[]sinkquery.ActiveRun{activeRow("alpha", rid(1), 10, 1), activeRow("alpha", rid(2), 10, 1)},
	)}
	h := newTestHoard(t, f, testNow)
	appendLines(t, h, startedRun("k1", rid(1), testNow.Add(-time.Hour))...)
	appendLines(t, h, startedRun("k2", rid(2), testNow.Add(-2*time.Hour))...)
	appendLines(t, h, clientEndLine("k2", rid(2), "alpha", testNow.Add(-time.Minute), ledger.End{Reason: "Completed"}))

	list := h.Runs(context.Background(), RunsFilter{})
	for _, id := range []string{rid(1), rid(2)} {
		if r := runByID(t, list, id); r.State != ledger.StateEnded || r.Live != nil {
			t.Errorf("%s = %s; want ended, with no live reading", id, mustJSON(t, r))
		}
	}
}

func TestRunsListsARunFromElsewhere(t *testing.T) {
	elsewhere := "r-00000000000000ee"
	f := &fakeLaptop{sink: "collector", answer: sinkWith(t, nil, []sinkquery.ActiveRun{activeRow("bravo", elsewhere, 5, 1)})}
	h := newTestHoard(t, f, testNow)
	appendLines(t, h, startedRun("k1", rid(1), testNow.Add(-time.Hour))...)

	for _, c := range []struct {
		filter RunsFilter
		want   string
	}{
		{RunsFilter{}, elsewhere + " " + rid(1)},
		{RunsFilter{Runner: "bravo"}, elsewhere},
		{RunsFilter{Runner: "alpha"}, rid(1)},
		{RunsFilter{RepoKey: "repo-a"}, rid(1)},
		{RunsFilter{State: StateRunning}, elsewhere},
	} {
		list := h.Runs(context.Background(), c.filter)
		if got := runIDs(list); got != c.want {
			t.Errorf("Runs(%+v) = %s; want %s", c.filter, got, c.want)
		}
	}
	r := runByID(t, h.Runs(context.Background(), RunsFilter{}), elsewhere)
	if !r.Elsewhere || r.Runner != "bravo" || r.State != StateRunning || r.Submit != nil || r.Live == nil || r.Key != "" {
		t.Errorf("run = %s; want bravo's, running, from elsewhere, with no submit", mustJSON(t, r))
	}
}

func TestRunsOlderRunOfThisLaptopIsNotElsewhere(t *testing.T) {
	f := &fakeLaptop{sink: "collector", answer: sinkWith(t, nil, []sinkquery.ActiveRun{activeRow("alpha", rid(1), 5, 1)})}
	h := newTestHoard(t, f, testNow)
	appendLines(t, h, startedRun("k1", rid(1), testNow.Add(-21*24*time.Hour))...)

	if list := h.Runs(context.Background(), RunsFilter{Since: testNow.Add(-24 * time.Hour)}); len(list.Runs) != 0 {
		t.Errorf("since 24 hours ago: runs = %s; want none", mustJSON(t, list.Runs))
	}
	r := runByID(t, h.Runs(context.Background(), RunsFilter{}), rid(1))
	if r.Elsewhere || r.State != StateRunning || r.Submit == nil {
		t.Errorf("since ever: run = %s; want this laptop's, running", mustJSON(t, r))
	}
}

func TestRunsDegradesWhenTheSinkCannotAnswer(t *testing.T) {
	for _, c := range []struct {
		err    error
		says   string
		tooOld bool
	}{
		{fmt.Errorf("collector: %w", sinkquery.ErrUnsupported), sinkquery.ErrUnsupported.Error(), true},
		{errors.New("query: DuckDB is not installed where the sink can run it"), "DuckDB is not installed", false},
		{context.DeadlineExceeded, "did not answer within", false},
	} {
		f := &fakeLaptop{sink: "collector", answer: func(context.Context, sinkquery.Request) ([]byte, error) { return nil, c.err }}
		h := newTestHoard(t, f, testNow)
		appendLines(t, h, startedRun("k1", rid(1), testNow.Add(-time.Hour))...)
		appendLines(t, h, startedRun("k2", rid(2), testNow.Add(-2*time.Hour))...)
		appendLines(t, h, clientEndLine("k2", rid(2), "alpha", testNow.Add(-time.Hour), ledger.End{Reason: "Completed"}))
		before := ledgerLines(t, h)

		list := h.Runs(context.Background(), RunsFilter{})
		if got, want := mustJSON(t, ledgerRuns(list)), mustJSON(t, ledger.Runs(before)); got != want {
			t.Errorf("%v: runs = %s; want the ledger's %s", c.err, got, want)
		}
		if s := list.Sink; s.Name != "collector" || !s.Asked || s.Answered || !strings.Contains(s.Error, c.says) || s.TooOld != c.tooOld {
			t.Errorf("%v: Sink = %+v; want asked, not answered, saying %q, too old %v", c.err, s, c.says, c.tooOld)
		}
		if after := ledgerLines(t, h); len(after) != len(before) {
			t.Errorf("%v: the ledger went from %d lines to %d", c.err, len(before), len(after))
		}
	}
}

func TestRunsKeepsWhatWasAnsweredBeforeAFailure(t *testing.T) {
	var lines []ledger.Line
	for i := 1; i <= 600; i++ {
		lines = append(lines, startedRun(fmt.Sprintf("k%d", i), rid(i), testNow.Add(-time.Duration(i)*time.Minute))...)
	}
	batches := 0
	f := &fakeLaptop{sink: "collector"}
	f.answer = func(ctx context.Context, req sinkquery.Request) ([]byte, error) {
		switch req.Name {
		case sinkquery.Active:
			return jsonLines(t, []sinkquery.ActiveRun{activeRow("alpha", rid(550), 5, 1)}), nil
		case sinkquery.Runs:
			if batches++; batches > 1 {
				return nil, errors.New("query: DuckDB is not installed where the sink can run it")
			}
			var rows []sinkquery.RunEnd
			for _, id := range req.RunIDs {
				rows = append(rows, sinkquery.RunEnd{Runner: "alpha", RunID: id, Reason: "Completed", Created: rowTimep(testNow.Add(-time.Hour)), Finished: rowTimep(testNow.Add(-time.Minute))})
			}
			return jsonLines(t, rows), nil
		}
		return nil, fmt.Errorf("unexpected query %q", req.Name)
	}
	h := newTestHoard(t, f, testNow)
	appendLines(t, h, lines...)

	list := h.Runs(context.Background(), RunsFilter{})
	if got := requestNames(f.requests()); got != "runs runs active" {
		t.Errorf("asked %s; want runs runs active", got)
	}
	for i := 1; i <= 600; i++ {
		r := runByID(t, list, rid(i))
		if fromSink := r.End != nil && r.End.From == ledger.FromSink; fromSink != (i <= 500) {
			t.Errorf("%s (newest %d): ending from the sink = %v", rid(i), i, fromSink)
		}
	}
	if r := runByID(t, list, rid(550)); r.State != StateRunning {
		t.Errorf("%s is %s; want running, from active", rid(550), r.State)
	}
	cached := 0
	for _, l := range ledgerLines(t, h) {
		if l.Kind == ledger.KindEnded && l.End.From == ledger.FromSink {
			cached++
		}
	}
	if cached != 500 {
		t.Errorf("the ledger holds %d sink endings; want 500", cached)
	}
	if s := list.Sink; !s.Asked || s.Answered || !strings.Contains(s.Error, "DuckDB is not installed") || !strings.Contains(s.Error, "100 runs were not asked about") {
		t.Errorf("Sink = %+v; want not answered, with 100 runs not asked about", s)
	}
}

func TestRunsNoSinkConfigured(t *testing.T) {
	for _, c := range []struct {
		f      *fakeLaptop
		config bool // write a client.json
		want   SinkStatus
		// What the ledger alone says: that there is no sink, so a reader
		// need ask for nothing more, only when there is none.
		wantNoSink SinkStatus
	}{
		{&fakeLaptop{}, false, SinkStatus{Skipped: "the laptop has no sink"}, SinkStatus{Skipped: "the laptop has no sink"}},
		{&fakeLaptop{sinkErr: errors.New("reading owner.pub: no such file")}, true, SinkStatus{Asked: true, Error: "reading owner.pub: no such file"},
			SinkStatus{Skipped: "not asked (--no-sink)"}},
		// No client config at all: no sink either.
		{&fakeLaptop{sinkErr: fmt.Errorf("stat client.json: %w", fs.ErrNotExist)}, false, SinkStatus{Skipped: "the laptop has no sink"},
			SinkStatus{Skipped: "the laptop has no sink"}},
		// A client config with a missing owner key is a fault to report.
		{&fakeLaptop{sinkErr: fmt.Errorf("owner.pub: %w", fs.ErrNotExist)}, true, SinkStatus{Asked: true, Error: "owner.pub: file does not exist"},
			SinkStatus{Skipped: "not asked (--no-sink)"}},
	} {
		h := newTestHoard(t, c.f, testNow)
		if c.config {
			if err := os.WriteFile(h.dir.ConfigPath, []byte("{}"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		appendLines(t, h, startedRun("k1", rid(1), testNow.Add(-time.Hour))...)
		list := h.Runs(context.Background(), RunsFilter{})
		if list.Sink != c.want {
			t.Errorf("Sink = %+v; want %+v", list.Sink, c.want)
		}
		if got := h.Runs(context.Background(), RunsFilter{NoSink: true}).Sink; got != c.wantNoSink {
			t.Errorf("Sink with NoSink = %+v; want %+v", got, c.wantNoSink)
		}
		if len(list.Runs) != 1 || list.Runs[0].State != ledger.StateStarted {
			t.Errorf("runs = %s; want k1, started", mustJSON(t, list.Runs))
		}
		if got := c.f.requests(); len(got) != 0 {
			t.Errorf("the sink was asked %+v; want nothing", got)
		}
	}
}

func TestRunsStopsAskingWhenTheBudgetEnds(t *testing.T) {
	f := &fakeLaptop{sink: "collector", answer: func(ctx context.Context, req sinkquery.Request) ([]byte, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}}
	h := newTestHoard(t, f, testNow)
	h.budget = 100 * time.Millisecond
	appendLines(t, h, startedRun("k1", rid(1), testNow.Add(-time.Hour))...)
	appendLines(t, h, startedRun("k2", rid(2), testNow.Add(-2*time.Hour))...)

	start := time.Now()
	list := h.Runs(context.Background(), RunsFilter{})
	if took := time.Since(start); took > 2*time.Second {
		t.Errorf("Runs took %v; want under 2s", took)
	}
	if got := runIDs(list); got != rid(1)+" "+rid(2) {
		t.Errorf("runs = %s; want both", got)
	}
	if s := list.Sink; !s.Asked || s.Answered || !strings.Contains(s.Error, "did not answer within 100ms") {
		t.Errorf("Sink = %+v; want not answered within 100ms", s)
	}
	if got := requestNames(f.requests()); got != sinkquery.Runs {
		t.Errorf("asked %s; want only runs, the budget gone before active", got)
	}
}

// A filter's SinkBudget, when set, is the sink's time in place of the
// Hoard's own, and its words say so.
func TestRunsGivesTheSinkTheFiltersBudget(t *testing.T) {
	f := &fakeLaptop{sink: "collector", answer: func(ctx context.Context, req sinkquery.Request) ([]byte, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}}
	h := newTestHoard(t, f, testNow)
	h.budget = time.Hour
	appendLines(t, h, startedRun("k1", rid(1), testNow.Add(-time.Hour))...)

	// Bounded, so a filter budget ignored fails in seconds, not an hour.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	start := time.Now()
	list := h.Runs(ctx, RunsFilter{SinkBudget: 100 * time.Millisecond})
	if took := time.Since(start); took > 2*time.Second {
		t.Errorf("Runs took %v; want under 2s, the filter's budget", took)
	}
	if s := list.Sink; !s.Asked || s.Answered || !strings.Contains(s.Error, "did not answer within 100ms") {
		t.Errorf("Sink = %+v; want not answered within 100ms", s)
	}
}

// skipAsRoot skips a test that needs file modes to be obeyed.
func skipAsRoot(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores file modes")
	}
}

func TestRunsWithAnUnwritableLedger(t *testing.T) {
	skipAsRoot(t)
	f := &fakeLaptop{sink: "collector", answer: sinkWith(t, []sinkquery.RunEnd{{
		Runner: "alpha", RunID: rid(1), Reason: "Error", ExitCode: 3, Created: rowTimep(testNow.Add(-time.Hour)), Finished: rowTimep(testNow.Add(-time.Minute)),
	}}, nil)}
	h := newTestHoard(t, f, testNow)
	appendLines(t, h, startedRun("k1", rid(1), testNow.Add(-time.Hour))...)
	dir := h.dir.File("ledger")
	files, err := filepath.Glob(filepath.Join(dir, "*"))
	if err != nil || len(files) == 0 {
		t.Fatalf("ledger files: %v, %v", files, err)
	}
	for _, p := range files {
		if err := os.Chmod(p, 0o400); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o700) })

	list := h.Runs(context.Background(), RunsFilter{})
	if r := runByID(t, list, rid(1)); r.End == nil || r.End.From != ledger.FromSink || r.End.ExitCode != 3 {
		t.Errorf("run = %s; want the sink's ending", mustJSON(t, r))
	}
	if list.Ledger.CacheError == "" || list.Ledger.Error != "" {
		t.Errorf("Ledger = %+v; want a cache error only", list.Ledger)
	}
}

func TestRunsWithAnUnreadableLedger(t *testing.T) {
	skipAsRoot(t)
	f := &fakeLaptop{sink: "collector", answer: sinkWith(t, nil, []sinkquery.ActiveRun{activeRow("alpha", rid(1), 5, 1)})}
	h := newTestHoard(t, f, testNow)
	appendLines(t, h, startedRun("k1", rid(1), testNow.Add(-time.Hour))...)
	dir := h.dir.File("ledger")
	if err := os.Chmod(dir, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o700) })

	list := h.Runs(context.Background(), RunsFilter{})
	if len(list.Runs) != 1 {
		t.Fatalf("runs = %s; want the one active lists", mustJSON(t, list.Runs))
	}
	if r := list.Runs[0]; r.RunID != rid(1) || r.Runner != "alpha" || r.Elsewhere || r.State != StateRunning || r.Live == nil {
		t.Errorf("run = %s; want alpha's, running, not elsewhere", mustJSON(t, r))
	}
	if list.Ledger.Error == "" {
		t.Errorf("Ledger = %+v; want an error", list.Ledger)
	}
	if got := requestNames(f.requests()); got != sinkquery.Active {
		t.Errorf("asked %s; want only active", got)
	}
	if !list.Sink.Answered {
		t.Errorf("Sink = %+v; want answered", list.Sink)
	}
}

func TestRunsDurationAndMemory(t *testing.T) {
	f := &fakeLaptop{sink: "collector", answer: sinkWith(t, nil, []sinkquery.ActiveRun{
		activeRow("alpha", rid(3), 10, 1<<20), activeRow("alpha", rid(4), 600, 5),
	})}
	h := newTestHoard(t, f, testNow)
	created := testNow.Add(-time.Hour)
	appendLines(t, h, startedRun("k1", rid(1), created.Add(-time.Minute))...)
	appendLines(t, h, ledger.Line{Kind: ledger.KindEnded, Time: created.Add(12 * time.Minute), RunID: rid(1), Runner: "alpha", End: &ledger.End{
		Reason: "Completed", From: ledger.FromSink, Usage: &ledger.Usage{MemoryPeakBytes: 33344716},
		Sink: &ledger.SinkEnd{Created: created, Finished: created.Add(12 * time.Minute)},
	}})
	started := testNow.Add(-3 * time.Hour)
	appendLines(t, h,
		submitLine("k2", "alpha", "repo-a", started.Add(-time.Minute)),
		startedLine("k2", rid(2), "alpha", started),
		clientEndLine("k2", rid(2), "alpha", started.Add(5*time.Minute), ledger.End{Reason: "Completed", Usage: &ledger.Usage{MemoryPeakBytes: 777}}),
		submitLine("k3", "alpha", "repo-a", testNow.Add(-3*time.Minute)),
		startedLine("k3", rid(3), "alpha", testNow.Add(-2*time.Minute)),
	)
	appendLines(t, h, startedRun("k4", rid(4), testNow.Add(-2*time.Hour))...)
	appendLines(t, h, submitLine("k5", "alpha", "repo-a", testNow.Add(-time.Minute)))
	// A peak of 0 is a run nothing measured, as a native macOS run was
	// before its backend measured one; the smallest measured peak is kept.
	appendLines(t, h,
		submitLine("k6", "alpha", "repo-a", started.Add(-time.Minute)),
		startedLine("k6", rid(6), "alpha", started),
		clientEndLine("k6", rid(6), "alpha", started.Add(time.Minute), ledger.End{Reason: "Completed", Usage: &ledger.Usage{}}),
		submitLine("k7", "alpha", "repo-a", started.Add(-time.Minute)),
		startedLine("k7", rid(7), "alpha", started),
		clientEndLine("k7", rid(7), "alpha", started.Add(time.Minute), ledger.End{Reason: "Completed", Usage: &ledger.Usage{MemoryPeakBytes: 1}}),
	)

	list := h.Runs(context.Background(), RunsFilter{})
	f64 := func(p *float64) string {
		if p == nil {
			return "none"
		}
		return fmt.Sprint(*p)
	}
	i64 := func(p *int64) string {
		if p == nil {
			return "none"
		}
		return fmt.Sprint(*p)
	}
	for _, c := range []struct{ id, duration, memory string }{
		{rid(1), "720", "33344716"},
		{rid(2), "300", "777"},
		// running and unknown: their memory is in live, not a peak
		{rid(3), "120", "none"},
		{rid(4), "none", "none"},
		{"k5", "none", "none"},
		{rid(6), "60", "none"},
		{rid(7), "60", "1"},
	} {
		var r Run
		for _, x := range list.Runs {
			if x.RunID == c.id || x.Key == c.id {
				r = x
			}
		}
		if got := f64(r.DurationSeconds); got != c.duration {
			t.Errorf("%s (%s): duration = %s; want %s", c.id, r.State, got, c.duration)
		}
		if got := i64(r.PeakMemoryBytes); got != c.memory {
			t.Errorf("%s (%s): memory = %s; want %s", c.id, r.State, got, c.memory)
		}
	}
	// The running and the unknown run carry their heartbeat's memory in live.
	for id, want := range map[string]int64{rid(3): 1 << 20, rid(4): 5} {
		if r := runByID(t, list, id); r.Live == nil || r.Live.MemoryBytes != want {
			t.Errorf("%s (%s): live = %+v; want memory_bytes %d", id, r.State, r.Live, want)
		}
	}
}

func TestRunsReportsSkippedAndUnread(t *testing.T) {
	h := newTestHoard(t, &fakeLaptop{}, testNow)
	appendLines(t, h, startedRun("k1", rid(1), testNow.Add(-time.Hour))...)
	dir := h.dir.File("ledger")
	w, err := os.OpenFile(filepath.Join(dir, "2026-W51.jsonl"), os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.WriteString("this is not JSON\n"); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "2026-W50.jsonl.zst"), []byte("this is not zstd data at all"), 0o600); err != nil {
		t.Fatal(err)
	}

	list := h.Runs(context.Background(), RunsFilter{})
	if list.Ledger.SkippedLines != 1 || !slices.Equal(list.Ledger.UnreadFiles, []string{"2026-W50.jsonl.zst"}) || list.Ledger.Error != "" {
		t.Errorf("Ledger = %+v; want one skipped line and 2026-W50.jsonl.zst unread", list.Ledger)
	}
	if len(list.Runs) != 1 {
		t.Errorf("runs = %s; want k1", mustJSON(t, list.Runs))
	}
}

func TestRunListJSON(t *testing.T) {
	empty := newTestHoard(t, &fakeLaptop{}, testNow).Runs(context.Background(), RunsFilter{NoSink: true})
	got := mustJSON(t, empty)
	for _, want := range []string{`"runs":[]`, `"unread_files":[]`, `"skipped_lines":0`} {
		if !strings.Contains(got, want) {
			t.Errorf("an empty list is %s; want %s in it", got, want)
		}
	}

	submitted, ended := testNow.Add(-time.Hour), testNow.Add(-time.Minute)
	duration, memory := 59.0*60, int64(1234)
	list := RunList{
		Runs: []Run{{
			Run: ledger.Run{
				Key: "k1", RunID: rid(1), Runner: "alpha", State: ledger.StateEnded, Submitted: &submitted, Ended: &ended,
				Submit: &ledger.Submit{RepoKey: "repo-a"}, End: &ledger.End{Reason: "Completed", From: ledger.FromClient},
			},
			DurationSeconds: &duration, PeakMemoryBytes: &memory,
		}},
		Ledger: LedgerStatus{UnreadFiles: []string{}},
		Sink:   SinkStatus{Name: "collector", Asked: true, Answered: true},
	}
	var decoded struct {
		Runs []map[string]json.RawMessage `json:"runs"`
	}
	if err := json.Unmarshal([]byte(mustJSON(t, list)), &decoded); err != nil {
		t.Fatal(err)
	}
	if len(decoded.Runs) != 1 {
		t.Fatalf("runs = %v; want one", decoded.Runs)
	}
	run := decoded.Runs[0]
	for _, key := range []string{"key", "run_id", "runner", "state", "submit", "end", "submitted", "ended", "duration_seconds", "peak_memory_bytes"} {
		if _, ok := run[key]; !ok {
			t.Errorf("the run has no %q: %s", key, mustJSON(t, run))
		}
	}
	for _, key := range []string{"elsewhere", "live", "Run", "memory_bytes"} {
		if _, ok := run[key]; ok {
			t.Errorf("the run has %q: %s", key, mustJSON(t, run))
		}
	}
	if string(run["duration_seconds"]) != "3540" || string(run["peak_memory_bytes"]) != "1234" {
		t.Errorf("duration_seconds = %s, peak_memory_bytes = %s; want 3540 and 1234", run["duration_seconds"], run["peak_memory_bytes"])
	}
}

func TestRunsWithTheBudgetGoneBeforeActive(t *testing.T) {
	f := &fakeLaptop{sink: "collector", answer: sinkWith(t, nil, nil)}
	h := newTestHoard(t, f, testNow)
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()

	list := h.Runs(ctx, RunsFilter{})
	if s := list.Sink; !s.Asked || s.Answered || !strings.Contains(s.Error, "did not answer within") {
		t.Errorf("Sink = %+v; want asked, not answered within the budget", s)
	}
	if got := f.requests(); len(got) != 0 {
		t.Errorf("the sink was asked %+v; want nothing", got)
	}
}

func TestRunsKeepsARunWhoseRunnerClockIsBehind(t *testing.T) {
	// The runner's clock says the run finished before the laptop sent it.
	f := &fakeLaptop{sink: "collector", answer: sinkWith(t, []sinkquery.RunEnd{{
		Runner: "alpha", RunID: rid(1), Reason: "Completed", Created: rowTimep(testNow.Add(-2*time.Hour - time.Minute)), Finished: rowTimep(testNow.Add(-2 * time.Hour)),
	}}, nil)}
	h := newTestHoard(t, f, testNow)
	appendLines(t, h, startedRun("k1", rid(1), testNow.Add(-30*time.Minute))...)

	// The second Runs finds the ending cached and asks only active.
	for i := 1; i <= 2; i++ {
		list := h.Runs(context.Background(), RunsFilter{Since: testNow.Add(-time.Hour)})
		if len(list.Runs) != 1 || list.Runs[0].End == nil || list.Runs[0].End.From != ledger.FromSink {
			t.Errorf("Runs #%d: runs = %s; want k1 with the sink's ending", i, mustJSON(t, list.Runs))
		}
	}
	if got := requestNames(f.requests()); got != "runs active active" {
		t.Errorf("asked %s; want runs active active", got)
	}
}

func TestRunsWithAnUnreadableOlderWeek(t *testing.T) {
	f := &fakeLaptop{sink: "collector", answer: sinkWith(t, nil, []sinkquery.ActiveRun{activeRow("alpha", rid(1), 5, 1)})}
	h := newTestHoard(t, f, testNow)
	// The run is this laptop's, in a week whose file cannot be read.
	if err := os.MkdirAll(h.dir.File("ledger"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(h.dir.File(filepath.Join("ledger", "2026-W40.jsonl.zst")), []byte("this is not zstd data at all"), 0o600); err != nil {
		t.Fatal(err)
	}

	list := h.Runs(context.Background(), RunsFilter{Since: testNow.Add(-2 * time.Hour)})
	if len(list.Runs) != 1 || list.Runs[0].Elsewhere || list.Runs[0].State != StateRunning {
		t.Errorf("runs = %s; want one running run, not marked elsewhere", mustJSON(t, list.Runs))
	}
	if !slices.Equal(list.Ledger.UnreadFiles, []string{"2026-W40.jsonl.zst"}) {
		t.Errorf("Ledger = %+v; want 2026-W40.jsonl.zst unread", list.Ledger)
	}
}

func TestRunsWithASkippedLineIsNotSureOfElsewhere(t *testing.T) {
	f := &fakeLaptop{sink: "collector", answer: sinkWith(t, nil, []sinkquery.ActiveRun{activeRow("alpha", rid(1), 5, 1)})}
	h := newTestHoard(t, f, testNow)
	// The run's only line in the ledger cannot be read.
	if err := os.MkdirAll(h.dir.File("ledger"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(h.dir.File(filepath.Join("ledger", "2026-W40.jsonl")), []byte(`{"kind":"started","run_id":"`+rid(1)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	list := h.Runs(context.Background(), RunsFilter{Since: testNow.Add(-2 * time.Hour)})
	if len(list.Runs) != 1 || list.Runs[0].Elsewhere {
		t.Errorf("runs = %s; want one run, not marked elsewhere", mustJSON(t, list.Runs))
	}
	if list.Ledger.SkippedLines != 1 {
		t.Errorf("Ledger = %+v; want one skipped line", list.Ledger)
	}
}

func TestRunsReadsOlderWeeksOnlyForARunItCouldList(t *testing.T) {
	skipAsRoot(t)
	// active lists bravo's run; asked for alpha's runs, Runs has no need to
	// read last week's file, which it cannot.
	f := &fakeLaptop{sink: "collector", answer: sinkWith(t, nil, []sinkquery.ActiveRun{activeRow("bravo", rid(9), 5, 1)})}
	h := newTestHoard(t, f, testNow)
	appendLines(t, h, startedRun("k1", rid(1), testNow.Add(-time.Hour))...)
	old := h.dir.File(filepath.Join("ledger", "2026-W40.jsonl"))
	if err := os.WriteFile(old, nil, 0); err != nil {
		t.Fatal(err)
	}

	for _, filter := range []RunsFilter{
		{Since: testNow.Add(-2 * time.Hour), Runner: "alpha"},
		{Since: testNow.Add(-2 * time.Hour), RepoKey: "repo-a"},
	} {
		list := h.Runs(context.Background(), filter)
		if got := runIDs(list); got != rid(1) || len(list.Ledger.UnreadFiles) != 0 {
			t.Errorf("Runs(%+v) = %s, Ledger %+v; want %s and nothing unread", filter, got, list.Ledger, rid(1))
		}
	}
}

func TestRunsKeepsAnAttachedRunWhoseRunnerClockIsBehind(t *testing.T) {
	// This laptop saw only the end of the run, by attaching to it; the
	// runner's clock says it ended before Since.
	f := &fakeLaptop{sink: "collector", answer: sinkWith(t, []sinkquery.RunEnd{{
		Runner: "alpha", RunID: rid(1), Reason: "Completed", Created: rowTimep(testNow.Add(-3 * time.Hour)), Finished: rowTimep(testNow.Add(-2 * time.Hour)),
	}}, nil)}
	h := newTestHoard(t, f, testNow)
	appendLines(t, h, clientEndLine("", rid(1), "alpha", testNow.Add(-30*time.Minute), ledger.End{Reason: "Completed"}))

	list := h.Runs(context.Background(), RunsFilter{Since: testNow.Add(-time.Hour)})
	if len(list.Runs) != 1 || list.Runs[0].End == nil || list.Runs[0].End.From != ledger.FromSink {
		t.Errorf("runs = %s; want the run with the sink's ending", mustJSON(t, list.Runs))
	}
}

func TestRunsReadsBackAnEndingCachedInTheWeekBeforeSince(t *testing.T) {
	// testNow is Monday 22:00, so Since two hours before is in this week;
	// the runner's clock puts the run's finish on Sunday, in last week.
	finished := testNow.Add(-23 * time.Hour)
	f := &fakeLaptop{sink: "collector", answer: sinkWith(t, []sinkquery.RunEnd{{
		Runner: "alpha", RunID: rid(1), Reason: "Error", ExitCode: 3,
		Created: rowTimep(finished.Add(-time.Minute)), Finished: rowTimep(finished), MemoryPeakBytes: 200, CoreMinutes: 2,
	}}, nil)}
	h := newTestHoard(t, f, testNow)
	appendLines(t, h, startedRun("k1", rid(1), testNow.Add(-time.Hour))...)
	since := testNow.Add(-2 * time.Hour)

	for i := 1; i <= 2; i++ {
		r := runByID(t, h.Runs(context.Background(), RunsFilter{Since: since}), rid(1))
		if r.End == nil || r.End.From != ledger.FromSink {
			t.Errorf("Runs #%d: run = %s; want the sink's ending", i, mustJSON(t, r))
		}
	}
	if got := requestNames(f.requests()); got != "runs active active" {
		t.Errorf("asked %s; want runs active active", got)
	}
	ended := 0
	for _, l := range ledgerLines(t, h) {
		if l.Kind == ledger.KindEnded {
			ended++
			if !l.Time.Equal(finished) {
				t.Errorf("the cached line is at %v; want the row's finished, %v", l.Time, finished)
			}
		}
	}
	if ended != 1 {
		t.Errorf("the ledger holds %d ended lines; want 1", ended)
	}

	r := runByID(t, h.Runs(context.Background(), RunsFilter{Since: since, NoSink: true}), rid(1))
	if r.State != ledger.StateEnded || r.End == nil || r.End.From != ledger.FromSink || r.End.ExitCode != 3 ||
		r.End.Usage == nil || r.End.Usage.MemoryPeakBytes != 200 || r.End.Usage.CPUSeconds != 120 {
		t.Errorf("with NoSink: run = %s; want ended with the sink's figures", mustJSON(t, r))
	}
}

func TestRunsLedgerAloneWithoutASinkName(t *testing.T) {
	for name, c := range map[string]struct {
		f    *fakeLaptop
		want string // Skipped
	}{
		// Said, so a reader knows the sink has nothing to add.
		"no sink":         {&fakeLaptop{}, "the laptop has no sink"},
		"unreadable sink": {&fakeLaptop{sink: "collector", sinkErr: errors.New("owner.pub is missing")}, "not asked (--no-sink)"},
	} {
		f := c.f
		h := newTestHoard(t, f, testNow)
		if f.sinkErr != nil {
			// A laptop with a client config whose sink name cannot be read.
			if err := os.WriteFile(h.dir.ConfigPath, []byte("{}"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		list := h.Runs(context.Background(), RunsFilter{NoSink: true})
		if want := (SinkStatus{Skipped: c.want}); list.Sink != want {
			t.Errorf("%s: Sink = %+v; want %+v", name, list.Sink, want)
		}
		if got := f.requests(); len(got) != 0 {
			t.Errorf("%s: the sink was asked %+v; want nothing", name, got)
		}
	}
}

// usualCommand is the command of the runs in the usual-time tests.
var usualCommand = []string{"go", "test", "./..."}

// pastRun is the lines of run n on alpha of usualCommand in repo-a,
// submitted at at and started 10 seconds later, that completed with exit
// code 0 after took: a run that can be another's history.
func pastRun(n int, at time.Time, took time.Duration) []ledger.Line {
	key := fmt.Sprintf("h%d", n)
	started := at.Add(10 * time.Second)
	submit := submitLine(key, "alpha", "repo-a", at)
	submit.Submit.Command = slices.Clone(usualCommand)
	return []ledger.Line{
		submit,
		startedLine(key, rid(n), "alpha", started),
		clientEndLine(key, rid(n), "alpha", started.Add(took), ledger.End{State: "Exited", Reason: "Completed"}),
	}
}

// currentRun is the submit and started lines of run n on alpha of
// usualCommand in repo-a, started at started and submitted 10 seconds
// before.
func currentRun(n int, started time.Time) []ledger.Line {
	return pastRun(n, started.Add(-10*time.Second), 0)[:2]
}

// fiveAt2m appends five runs that make a usual time of 2m and a threshold
// of 7m for a run submitted from testNow - 12h on: one a day for the five
// days before testNow - 12h.
func fiveAt2m(t *testing.T, h *Hoard) {
	t.Helper()
	appendLines(t, h, fiveAt2mLines()...)
}

// fiveAt2mLines is the lines fiveAt2m appends.
func fiveAt2mLines() []ledger.Line {
	var lines []ledger.Line
	for n := 1; n <= 5; n++ {
		lines = append(lines, pastRun(n, testNow.Add(-12*time.Hour-time.Duration(n)*24*time.Hour), 2*time.Minute)...)
	}
	return lines
}

// onRunner is lines with every runner named runner.
func onRunner(lines []ledger.Line, runner string) []ledger.Line {
	for i := range lines {
		lines[i].Runner = runner
	}
	return lines
}

// usualText is r's usual time and the moment it becomes overdue, as a test
// compares them.
func usualText(r Run) string {
	usual, at := "none", "none"
	if r.UsualSeconds != nil {
		usual = fmt.Sprint(*r.UsualSeconds)
	}
	if r.OverdueAt != nil {
		at = r.OverdueAt.UTC().Format(TimeLayout)
	}
	return "usual " + usual + ", overdue at " + at
}

// usualAt2m is usualText for a run started at started whose history makes
// a usual time of 2m and a threshold of 7m.
func usualAt2m(started time.Time) string {
	return "usual 120, overdue at " + started.Add(7*time.Minute).UTC().Format(TimeLayout)
}

func TestRunsUsualTimeFromEarlierWeeks(t *testing.T) {
	// The list's window is the last 24 hours, from Sunday 2026-12-13
	// 22:00 in week 50; its three runs are in week 51. Their history lies
	// in weeks 46 to 50, most of it before the window and the week more
	// Runs reads for the sink's endings.
	f := &fakeLaptop{sink: "collector", answer: sinkWith(t, nil, []sinkquery.ActiveRun{
		activeRow("alpha", rid(100), 5, 1), activeRow("alpha", rid(101), 5, 1), activeRow("alpha", rid(102), 5, 1),
	})}
	h := newTestHoard(t, f, testNow)
	for i, daysAgo := range []int{3, 9, 16, 22, 29} {
		appendLines(t, h, pastRun(i+1, testNow.Add(-time.Duration(daysAgo)*24*time.Hour), 2*time.Minute)...)
	}
	started := map[string]time.Time{
		rid(100): testNow.Add(-36*time.Minute + 123), rid(101): testNow.Add(-5 * time.Minute), rid(102): testNow.Add(-3 * time.Hour),
	}
	for n := 100; n <= 102; n++ {
		appendLines(t, h, currentRun(n, started[rid(n)])...)
	}
	if weeks, err := os.ReadDir(h.dir.File("ledger")); err != nil || len(weeks) != 6 {
		t.Fatalf("the ledger has %d week files (%v); want 6", len(weeks), err)
	}

	for _, filter := range []RunsFilter{{Since: testNow.Add(-24 * time.Hour)}, {Since: testNow.Add(-24 * time.Hour), NoSink: true}} {
		q := h.newRunsQuery(filter)
		list := q.runs(context.Background())
		if got, want := runIDs(list), rid(101)+" "+rid(100)+" "+rid(102); got != want {
			t.Errorf("NoSink %v: runs = %s; want %s, the window's", filter.NoSink, got, want)
			continue
		}
		for _, r := range list.Runs {
			if got, want := usualText(r), usualAt2m(started[r.RunID]); got != want {
				t.Errorf("NoSink %v: %s (%s): %s; want %s", filter.NoSink, r.RunID, r.State, got, want)
			}
		}
		// Only a run the sink says is running is overdue: one the ledger
		// alone has as started may have ended unseen, as a detached run
		// does.
		r := runByID(t, list, rid(100))
		if got, want := r.Overdue(testNow), !filter.NoSink; got != want {
			t.Errorf("NoSink %v: %s (%s) overdue = %v; want %v", filter.NoSink, r.RunID, r.State, got, want)
		}
		if q.historyReads != 1 {
			t.Errorf("NoSink %v: the history weeks were read %d times; want once for the list", filter.NoSink, q.historyReads)
		}
		if len(list.Ledger.UnreadFiles) != 0 || list.Ledger.SkippedLines != 0 {
			t.Errorf("NoSink %v: Ledger = %+v; want nothing unread", filter.NoSink, list.Ledger)
		}
	}
}

func TestRunsUsualTimeMatchesOnlyTheSameRun(t *testing.T) {
	started := testNow.Add(-36 * time.Minute)
	submitted := started.Add(-10 * time.Second)
	fifth := func(change func([]ledger.Line)) func() []ledger.Line {
		return func() []ledger.Line {
			l := pastRun(5, testNow.Add(-5*24*time.Hour), 2*time.Minute)
			change(l)
			return l
		}
	}
	for _, c := range []struct {
		name  string
		fifth func() []ledger.Line // the run beside four that match
		usual bool
	}{
		{"a fifth that matches", fifth(func([]ledger.Line) {}), true},
		{"submitted 30 days before to the nanosecond", func() []ledger.Line { return pastRun(5, submitted.Add(-HistoryWindow), 2*time.Minute) }, true},
		{"submitted a nanosecond more than 30 days before", func() []ledger.Line { return pastRun(5, submitted.Add(-HistoryWindow-1), 2*time.Minute) }, false},
		{"submitted after the run", func() []ledger.Line { return pastRun(5, testNow.Add(-20*time.Minute), 2*time.Minute) }, false},
		{"another repo", fifth(func(l []ledger.Line) { l[0].Submit.RepoKey = "repo-b" }), false},
		{"a longer command", fifth(func(l []ledger.Line) { l[0].Submit.Command = append(l[0].Submit.Command, "-v") }), false},
		{"a shorter command", fifth(func(l []ledger.Line) { l[0].Submit.Command = l[0].Submit.Command[:2] }), false},
		{"the command truncated", fifth(func(l []ledger.Line) { l[0].Submit.CommandTruncated = true }), false},
		{"the command removed", fifth(func(l []ledger.Line) { l[0].Submit.Command, l[0].Submit.CommandTruncated = []string{}, true }), false},
		{"the macOS target", fifth(func(l []ledger.Line) { l[0].Submit.Target = "macos" }), false},
		{"another runner", fifth(func(l []ledger.Line) { onRunner(l, "bravo") }), false},
		{"exit code 1", fifth(func(l []ledger.Line) { l[2].End.Reason, l[2].End.ExitCode = "Error", 1 }), false},
		// A macOS guest's exit is always reason Completed, with its real
		// exit code: the code alone keeps a failed run out.
		{"completed with exit code 1", fifth(func(l []ledger.Line) { l[2].End.ExitCode = 1 }), false},
		{"cancelled", fifth(func(l []ledger.Line) { l[2].End.Reason = "Cancelled" }), false},
		{"timed out", fifth(func(l []ledger.Line) { l[2].End.Reason = "TimedOut" }), false},
		{"refused", func() []ledger.Line {
			l := pastRun(5, testNow.Add(-5*24*time.Hour), 2*time.Minute)
			return []ledger.Line{l[0], clientEndLine(l[0].Key, "", "alpha", l[0].Time.Add(time.Second), ledger.End{Reason: ledger.ReasonRefused})}
		}, false},
		{"not ended", func() []ledger.Line { return pastRun(5, testNow.Add(-5*24*time.Hour), 2*time.Minute)[:2] }, false},
		{"ended before it started", fifth(func(l []ledger.Line) { l[2].Time = l[1].Time.Add(-time.Second) }), false},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newTestHoard(t, &fakeLaptop{}, testNow)
			for n := 1; n <= 4; n++ {
				appendLines(t, h, pastRun(n, testNow.Add(-time.Duration(n)*24*time.Hour), 2*time.Minute)...)
			}
			appendLines(t, h, c.fifth()...)
			appendLines(t, h, currentRun(100, started)...)
			list := h.Runs(context.Background(), RunsFilter{NoSink: true})
			want := "usual none, overdue at none"
			if c.usual {
				want = usualAt2m(started)
			}
			if got := usualText(runByID(t, list, rid(100))); got != want {
				t.Errorf("%s; want %s", got, want)
			}
		})
	}
}

func TestRunsUsualTimeNotForATruncatedOrRemovedCommand(t *testing.T) {
	for name, change := range map[string]func(*ledger.Submit){
		"truncated": func(s *ledger.Submit) { s.CommandTruncated = true },
		"removed":   func(s *ledger.Submit) { s.Command, s.CommandTruncated = []string{}, true },
		"empty":     func(s *ledger.Submit) { s.Command = []string{} },
	} {
		t.Run(name, func(t *testing.T) {
			// The run and its five would-be history runs all have the same
			// command, changed alike.
			h := newTestHoard(t, &fakeLaptop{}, testNow)
			for n := 1; n <= 5; n++ {
				l := pastRun(n, testNow.Add(-time.Duration(n)*24*time.Hour), 2*time.Minute)
				change(l[0].Submit)
				appendLines(t, h, l...)
			}
			l := currentRun(100, testNow.Add(-36*time.Minute))
			change(l[0].Submit)
			appendLines(t, h, l...)
			list := h.Runs(context.Background(), RunsFilter{NoSink: true})
			if got := usualText(runByID(t, list, rid(100))); got != "usual none, overdue at none" {
				t.Errorf("%s; want none", got)
			}
		})
	}
}

func TestRunsUsualTimeIsPerRunner(t *testing.T) {
	// Five runs on alpha give a run on bravo no usual time.
	h := newTestHoard(t, &fakeLaptop{}, testNow)
	fiveAt2m(t, h)
	appendLines(t, h, onRunner(currentRun(100, testNow.Add(-36*time.Minute)), "bravo")...)
	list := h.Runs(context.Background(), RunsFilter{NoSink: true})
	if got := usualText(runByID(t, list, rid(100))); got != "usual none, overdue at none" {
		t.Errorf("%s; want none", got)
	}
}

func TestRunsUsualTimeOfTheNewestTen(t *testing.T) {
	// Ten at 4m, then ten at 2m. The newest ten give a median of 2m; all
	// twenty would give 3m, halfway between the tenth and eleventh.
	h := newTestHoard(t, &fakeLaptop{}, testNow)
	for n := 1; n <= 20; n++ {
		took := 2 * time.Minute
		if n > 10 {
			took = 4 * time.Minute
		}
		appendLines(t, h, pastRun(n, testNow.Add(-time.Duration(n)*time.Hour), took)...)
	}
	started := testNow.Add(-10 * time.Minute)
	appendLines(t, h, currentRun(100, started)...)
	list := h.Runs(context.Background(), RunsFilter{NoSink: true})
	if got, want := usualText(runByID(t, list, rid(100))), usualAt2m(started); got != want {
		t.Errorf("%s; want %s", got, want)
	}
}

func TestRunsUsualTimeAfterNewerRefusals(t *testing.T) {
	// Five successes, then six newer refusals of the same command: the
	// refusals are no history, so they do not push the successes out of
	// the newest ten.
	h := newTestHoard(t, &fakeLaptop{}, testNow)
	fiveAt2m(t, h)
	for n := 1; n <= 6; n++ {
		at := testNow.Add(-time.Duration(n) * time.Hour)
		submit := submitLine(fmt.Sprintf("refused%d", n), "alpha", "repo-a", at)
		submit.Submit.Command = slices.Clone(usualCommand)
		appendLines(t, h, submit, clientEndLine(submit.Key, "", "alpha", at.Add(time.Second), ledger.End{Reason: ledger.ReasonRefused}))
	}
	started := testNow.Add(-10 * time.Minute)
	appendLines(t, h, currentRun(100, started)...)
	list := h.Runs(context.Background(), RunsFilter{NoSink: true})
	if got, want := usualText(runByID(t, list, rid(100))), usualAt2m(started); got != want {
		t.Errorf("%s; want %s", got, want)
	}
}

func TestRunsUsualTimeTakesTheSinksDuration(t *testing.T) {
	// The laptop saw each history run take 10m from start to end; the
	// sink's record, which DurationSeconds prefers, says 2m.
	h := newTestHoard(t, &fakeLaptop{}, testNow)
	for n := 1; n <= 5; n++ {
		at := testNow.Add(-time.Duration(n) * 24 * time.Hour)
		appendLines(t, h, pastRun(n, at, 10*time.Minute)...)
		created := at.Add(time.Minute)
		appendLines(t, h, ledger.Line{Kind: ledger.KindEnded, Time: created.Add(2 * time.Minute), RunID: rid(n), Runner: "alpha", End: &ledger.End{
			Reason: "Completed", From: ledger.FromSink, Sink: &ledger.SinkEnd{Created: created, Finished: created.Add(2 * time.Minute)},
		}})
	}
	started := testNow.Add(-10 * time.Minute)
	appendLines(t, h, currentRun(100, started)...)
	list := h.Runs(context.Background(), RunsFilter{NoSink: true})
	if got, want := usualText(runByID(t, list, rid(100))), usualAt2m(started); got != want {
		t.Errorf("%s; want %s", got, want)
	}
}

func TestRunsWithAnUnreadableHistoryWeek(t *testing.T) {
	skipAsRoot(t)
	// Week 47's file is needed only for history. It cannot be read, so the
	// run has less history, and the list says nothing of it.
	h := newTestHoard(t, &fakeLaptop{}, testNow)
	fiveAt2m(t, h)
	appendLines(t, h, currentRun(100, testNow.Add(-36*time.Minute))...)
	if err := os.WriteFile(h.dir.File(filepath.Join("ledger", "2026-W47.jsonl")), nil, 0); err != nil {
		t.Fatal(err)
	}
	list := h.Runs(context.Background(), RunsFilter{Since: testNow.Add(-24 * time.Hour), NoSink: true})
	if got := mustJSON(t, list.Ledger); got != `{"skipped_lines":0,"unread_files":[]}` {
		t.Errorf("Ledger = %s; want nothing unread", got)
	}
	if got := usualText(runByID(t, list, rid(100))); got != usualAt2m(testNow.Add(-36*time.Minute)) {
		t.Errorf("%s; want the five runs' usual time", got)
	}

	// A week inside the window that cannot be read is reported as before.
	if err := os.Chmod(h.dir.File(filepath.Join("ledger", "2026-W50.jsonl")), 0); err != nil {
		t.Fatal(err)
	}
	list = h.Runs(context.Background(), RunsFilter{Since: testNow.Add(-24 * time.Hour), NoSink: true})
	if got := list.Ledger.UnreadFiles; !slices.Equal(got, []string{"2026-W50.jsonl"}) {
		t.Errorf("unread files = %v; want [2026-W50.jsonl]", got)
	}
}

func TestRunsEndedRunKeepsItsUsualTime(t *testing.T) {
	h := newTestHoard(t, &fakeLaptop{}, testNow)
	fiveAt2m(t, h)
	appendLines(t, h, pastRun(100, testNow.Add(-time.Hour), 40*time.Minute)...)
	list := h.Runs(context.Background(), RunsFilter{NoSink: true})
	r := runByID(t, list, rid(100))
	if got := usualText(r); got != "usual 120, overdue at none" {
		t.Errorf("%s; want usual 120 and no overdue_at", got)
	}
	if r.Overdue(testNow) {
		t.Error("an ended run is overdue")
	}
	got := mustJSON(t, r)
	if !strings.Contains(got, `"usual_seconds":120`) || strings.Contains(got, "overdue_at") {
		t.Errorf("JSON = %s; want usual_seconds 120 and no overdue_at", got)
	}
}

func TestRunCarriesItsUsualTime(t *testing.T) {
	h := newTestHoard(t, &fakeLaptop{}, testNow)
	fiveAt2m(t, h)
	started := testNow.Add(-36 * time.Minute)
	appendLines(t, h, currentRun(100, started)...)
	r, _, err := h.Run(context.Background(), rid(100))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := usualText(r), usualAt2m(started); got != want {
		t.Errorf("%s; want %s", got, want)
	}
}

func TestRunOverdue(t *testing.T) {
	at := Time{testNow.Add(-time.Minute)}
	for _, c := range []struct {
		state     string
		overdueAt *Time
		now       time.Time
		want      bool
	}{
		{StateRunning, &at, testNow, true},
		{StateRunning, &at, at.Time, false}, // at overdue_at, not after it
		{StateRunning, &at, at.Add(-time.Second), false},
		{StateRunning, nil, testNow, false},
		{ledger.StateStarted, &at, testNow, false},
		{StateUnknown, &at, testNow, false},
		{ledger.StateNoReply, &at, testNow, false},
		{ledger.StateEnded, &at, testNow, false},
	} {
		r := Run{Run: ledger.Run{State: c.state}, OverdueAt: c.overdueAt}
		if got := r.Overdue(c.now); got != c.want {
			t.Errorf("%s with overdue_at %v at %v: Overdue = %v; want %v", c.state, c.overdueAt, c.now, got, c.want)
		}
	}
	elsewhere := Run{Run: ledger.Run{State: StateRunning}, Elsewhere: true, OverdueAt: &at}
	if elsewhere.Overdue(testNow) {
		t.Error("a run from elsewhere is overdue")
	}
}

func TestRunJSONOverdueAt(t *testing.T) {
	usual := 120.0
	at := Time{time.Date(2026, 12, 14, 21, 31, 0, 123, time.FixedZone("PST", -8*3600))}
	got := mustJSON(t, Run{Run: ledger.Run{State: StateRunning}, UsualSeconds: &usual, OverdueAt: &at})
	if want := `"usual_seconds":120,"overdue_at":"2026-12-15T05:31:00.000000123Z"`; !strings.Contains(got, want) {
		t.Errorf("JSON = %s; want %s in it", got, want)
	}
}

func TestRunsHistoryReadThatFails(t *testing.T) {
	skipAsRoot(t)
	// The list's own read succeeded; the ledger then cannot be listed when
	// history reads the weeks before it. The history is what the list's
	// read holds, the read is marked partial, and the list's Ledger says
	// nothing of it.
	h := newTestHoard(t, &fakeLaptop{}, testNow)
	appendLines(t, h, currentRun(100, testNow.Add(-36*time.Minute))...)
	q := h.newRunsQuery(RunsFilter{Since: testNow.Add(-24 * time.Hour), NoSink: true})
	q.read(q.f.Since)
	runs := q.selectRuns()
	dir := h.dir.File("ledger")
	if err := os.Chmod(dir, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o700) })
	q.history(runs)
	if !q.historyPartial || q.historyReads != 1 {
		t.Errorf("historyPartial %v after %d reads; want true after 1", q.historyPartial, q.historyReads)
	}
	if got := mustJSON(t, q.list.Ledger); got != `{"skipped_lines":0,"unread_files":[]}` {
		t.Errorf("Ledger = %s; want nothing of the history read", got)
	}
}
