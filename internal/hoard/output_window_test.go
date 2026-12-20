// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package hoard

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"allmyram.org/internal/crilog"
	"allmyram.org/internal/ledger"
	"allmyram.org/internal/sink"
	"allmyram.org/internal/sink/sinktest"
	"allmyram.org/internal/sinkquery"
	"allmyram.org/internal/telemetry"
)

// Output asks the sink for the hourly files from an hour before the run's
// submit in the ledger to now, through a real sink and DuckDB. The sink
// names its files, and counts back from its current hour, by its own clock;
// the ledger has the laptop's. Here the sink's clock reads the laptop's
// time now but read an hour less when the first frame came: that frame is
// still read, and so is one received after the run ended, in the current
// hour's file. A frame received earlier than that is not, as its file is
// outside the window.
func TestOutputReadsTheHoursFromTheRunsSubmitToNow(t *testing.T) {
	// testNow is on the hour, and the run was submitted a whole number of
	// hours before it: the tightest the window gets.
	submitted := testNow.Add(-2 * time.Hour)
	var received time.Time
	dir := t.TempDir()
	store, err := sink.OpenStore(sink.StoreOptions{Dir: dir, Now: func() time.Time { return received }})
	if err != nil {
		t.Fatal(err)
	}
	frame := func(stream string, offset int64, text string, at time.Time) {
		t.Helper()
		received = at
		f := crilog.Frame{Stream: stream, Offset: offset, Data: []byte(text)}
		if err := store.Append("alpha", "logs", telemetry.JobOutputLog(telemetry.Resource{Runner: "alpha"}, rid(1), f, at)); err != nil {
			t.Fatal(err)
		}
	}
	frame("stderr", 0, "outside\n", submitted.Add(-time.Hour-time.Nanosecond))
	frame("stdout", 0, "first\n", submitted.Add(-time.Hour))
	frame("stdout", 6, "trailing\n", testNow.Add(59*time.Minute))
	q := &sink.Querier{Dir: dir, DuckDB: sinktest.DuckDB(t), Now: func() time.Time { return testNow }}

	f := &fakeLaptop{sink: "collector", answer: func(ctx context.Context, req sinkquery.Request) ([]byte, error) {
		return q.Run(ctx, req)
	}}
	h := newTestHoard(t, f, testNow)
	appendLines(t, h, startedRun("k1", rid(1), submitted)...)
	appendLines(t, h, clientEndLine("k1", rid(1), "alpha", submitted.Add(time.Hour), ledger.End{Reason: "Completed"}))

	out, err := h.Output(context.Background(), "k1", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	var texts []string
	for _, fr := range out.Frames {
		var row sinkquery.OutputFrame
		if err := json.Unmarshal(fr, &row); err != nil {
			t.Fatal(err)
		}
		texts = append(texts, row.Text)
	}
	if len(texts) != 2 || texts[0] != "first\n" || texts[1] != "trailing\n" {
		t.Errorf("frames = %q; want the first and the trailing one, not the one outside the window", texts)
	}
	if reqs := f.requests(); len(reqs) != 1 || reqs[0].Hours != 3 {
		t.Errorf("asked %+v; want one request for 3 hours", reqs)
	}
}

// A run the ledger has no submit for is asked for with no hours, so the
// sink reads every file it keeps: one this laptop only attached to, whose
// ending it recorded when the attach ended, and one whose submit is not in
// the ledger, as the time it heard the run start can be long after the
// start, if the laptop slept before the runner's reply came. So is a run
// whose start is recorded before its submit, as by a laptop clock that
// stepped back between them: its submit time bounds nothing.
func TestOutputOfARunWithNoSubmitReadsEveryFile(t *testing.T) {
	f := &fakeLaptop{sink: "collector"}
	h := newTestHoard(t, f, testNow)
	appendLines(t, h, clientEndLine("", rid(1), "alpha", testNow.Add(-time.Minute), ledger.End{Reason: "Completed"}))
	appendLines(t, h, startedLine("k2", rid(2), "alpha", testNow.Add(-time.Minute)))
	appendLines(t, h, submitLine("k3", "alpha", "repo-a", testNow.Add(-time.Hour)), startedLine("k3", rid(3), "alpha", testNow.Add(-3*time.Hour)))
	ids := []string{rid(1), "k2", "k3"}
	for _, id := range ids {
		if _, err := h.Output(context.Background(), id, 0, 0); err != nil {
			t.Fatal(err)
		}
	}
	reqs := f.requests()
	if len(reqs) != len(ids) {
		t.Fatalf("asked %+v; want one request for each of %v", reqs, ids)
	}
	for i, req := range reqs {
		if req.Hours != 0 {
			t.Errorf("asked for %s with %d hours; want none", ids[i], req.Hours)
		}
	}
}
