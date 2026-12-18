// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package hoard

import (
	"context"
	"encoding/json"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"allmyram.org/internal/ledger"
	"allmyram.org/internal/sinkquery"
)

// apiTimeShape is the one shape of a time in RunList and Health.
var apiTimeShape = regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{9}Z$`)

// oddZone is a zone that is neither UTC nor a whole hour off it.
var oddZone = time.FixedZone("odd", -(7*3600 + 30*60))

// oddTime is t in oddZone with nanoseconds no layout rounds away.
func oddTime(t time.Time) time.Time {
	return t.Truncate(time.Second).Add(123456789 * time.Nanosecond).In(oddZone)
}

// checkAPITimes fails t for every string in v's JSON that parses as an RFC
// 3339 time and is not in apiTimeShape, and returns how many times it found.
// It walks the whole document, so a time added later is checked too.
func checkAPITimes(t *testing.T, v any) int {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var doc any
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	found := 0
	var walk func(path string, v any)
	walk = func(path string, v any) {
		switch v := v.(type) {
		case map[string]any:
			for k, e := range v {
				walk(path+"."+k, e)
			}
		case []any:
			for _, e := range v {
				walk(path+"[]", e)
			}
		case string:
			if _, err := time.Parse(time.RFC3339Nano, v); err != nil {
				return
			}
			found++
			if !apiTimeShape.MatchString(v) {
				t.Errorf("%s is %q; want UTC with nine fractional digits and Z", path, v)
			}
		}
	}
	walk("", doc)
	return found
}

// Every time in a RunList is UTC with nanoseconds, whatever zone and
// precision the ledger and the sink gave it in.
func TestRunListTimesHaveOneShape(t *testing.T) {
	base := oddTime(testNow.Add(-2 * time.Hour))
	end := sinkquery.RunEnd{
		Runner: "alpha", RunID: rid(1), Reason: "Completed",
		Created: rowTimep(base.Add(time.Minute)), Finished: rowTimep(base.Add(30 * time.Minute)),
		MemoryPeakBytes: 200, UsedGiBMinutes: 1.5,
	}
	seen := oddTime(testNow.Add(-5 * time.Second))
	active := []sinkquery.ActiveRun{
		{Runner: "alpha", RunID: rid(2), Seen: sinkquery.Time{Time: seen}, AgeSeconds: 5, MemoryBytes: 1 << 20},
		{Runner: "bravo", RunID: rid(3), Seen: sinkquery.Time{Time: seen}, AgeSeconds: 5, MemoryBytes: 2 << 20},
	}
	f := &fakeLaptop{sink: "collector", answer: sinkWith(t, []sinkquery.RunEnd{end}, active)}
	h := newTestHoard(t, f, oddTime(testNow))
	appendLines(t, h, startedRun("k1", rid(1), base)...)
	appendLines(t, h, startedRun("k2", rid(2), base.Add(time.Hour))...)
	appendLines(t, h, clientEndLine("k1", rid(1), "alpha", base.Add(31*time.Minute), ledger.End{Reason: "Completed"}))

	list := h.Runs(context.Background(), RunsFilter{})
	if !list.Sink.Answered || len(list.Runs) != 3 {
		t.Fatalf("list = %s; want three runs, the sink answering", mustJSON(t, list))
	}
	// run 1: submitted, started, ended, end.sink.created and finished; run
	// 2: submitted, started, live.seen; run 3: live.seen.
	if n := checkAPITimes(t, list); n != 9 {
		t.Errorf("found %d times in %s; want 9", n, mustJSON(t, list))
	}
	r := runByID(t, list, rid(1))
	var got struct {
		Submitted string `json:"submitted"`
	}
	if err := json.Unmarshal([]byte(mustJSON(t, r)), &got); err != nil {
		t.Fatal(err)
	}
	if want := base.UTC().Format("2006-01-02T15:04:05") + ".123456789Z"; got.Submitted != want {
		t.Errorf("submitted = %q; want %q", got.Submitted, want)
	}
}

// jsonNames is the JSON names of struct type t's fields.
func jsonNames(t reflect.Type) []string {
	var names []string
	for f := range t.Fields() {
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		names = append(names, name)
	}
	return names
}

// The API's copies of the ledger's types have every field the ledger's
// have, so a field added to the ledger cannot go missing from runs --json.
func TestRunJSONHasEveryLedgerField(t *testing.T) {
	for _, c := range []struct{ ledger, api reflect.Type }{
		{reflect.TypeFor[ledger.Run](), reflect.TypeFor[runJSON]()},
		{reflect.TypeFor[ledger.End](), reflect.TypeFor[endJSON]()},
		{reflect.TypeFor[ledger.SinkEnd](), reflect.TypeFor[sinkEndJSON]()},
	} {
		api := jsonNames(c.api)
		for _, name := range jsonNames(c.ledger) {
			if !slices.Contains(api, name) {
				t.Errorf("%s has no %q, which %s has", c.api, name, c.ledger)
			}
		}
	}
}

// normalTimes is v, decoded JSON, with every string that parses as an RFC
// 3339 time in TimeLayout.
func normalTimes(v any) any {
	switch v := v.(type) {
	case map[string]any:
		for k, e := range v {
			v[k] = normalTimes(e)
		}
	case []any:
		for i, e := range v {
			v[i] = normalTimes(e)
		}
	case string:
		if t, err := time.Parse(time.RFC3339Nano, v); err == nil {
			return t.UTC().Format(TimeLayout)
		}
	}
	return v
}

// A run's JSON carries every value of its ledger run, times aside, which it
// gives in TimeLayout.
func TestRunJSONCarriesTheLedgerValues(t *testing.T) {
	at := func(m int) *time.Time { t := testNow.Add(time.Duration(m) * time.Minute).In(oddZone); return &t }
	entrypoint := []string{"/bin/sh"}
	r := Run{Run: ledger.Run{
		Key: "k1", RunID: rid(1), Runner: "alpha", State: ledger.StateEnded,
		Submitted: at(-30), Started: at(-29), Ended: at(-1),
		Submit: &ledger.Submit{
			RepoPath: "/src/x", RepoKey: "repo-a", Origin: "git@example.org:team/x.git", Branch: "main",
			Snapshot: "snap", Service: "app", ComposeFiles: []string{"compose.yaml"}, Image: "busybox",
			Entrypoint: &entrypoint, Command: []string{"make", "test"}, CommandTruncated: true,
			Services: []ledger.Service{{Name: "db", Image: "postgres"}}, TimeLimitSeconds: 600, GPU: true,
			ClientVersion: "v0.1.2",
		},
		End: &ledger.End{
			State: "exited", Reason: "Error", ExitCode: 3, Detail: "boom", DetailTruncated: true, From: ledger.FromSink,
			Usage: &ledger.Usage{MemoryPeakBytes: 200, CPUSeconds: 120, Discarded: &ledger.Discarded{
				TmpPeakBytes: 30, OverlayPeakBytes: 40, LargestTruncated: true,
				Largest: []ledger.DirUsage{{Path: "/tmp/cache", Bytes: 30, Memory: true}},
			}},
			Sink: &ledger.SinkEnd{
				Created: *at(-28), Finished: *at(-1), MemoryLimitBytes: 1 << 30,
				UsedGiBMinutes: 1.5, ReservedGiBMinutes: 4, CoreMinutes: 2,
			},
		},
	}}
	var fromLedger, fromAPI map[string]any
	if err := json.Unmarshal([]byte(mustJSON(t, r.Run)), &fromLedger); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(mustJSON(t, r)), &fromAPI); err != nil {
		t.Fatal(err)
	}
	normalTimes(fromLedger)
	for k, want := range fromLedger {
		if got := fromAPI[k]; !reflect.DeepEqual(got, want) {
			t.Errorf("%s = %v; want the ledger's %v", k, got, want)
		}
	}
}

// Every time in a Health is UTC with nanoseconds, the laptop's clock and
// its certificates' expiries included.
func TestHealthTimesHaveOneShape(t *testing.T) {
	clock := oddTime(testNow)
	runners, active := statesRows(clock)
	hosts := map[string]time.Time{}
	for _, name := range []string{"alpha", "bravo", "charlie", "delta", "collector"} {
		hosts[name] = oddTime(testNow.Add(40 * 24 * time.Hour))
	}
	f := &fakeLaptop{
		sink:     "collector",
		expiries: healthInfo(hosts, oddTime(testNow.Add(10*time.Hour)), oddTime(testNow.Add(30*24*time.Hour))),
		answer:   sinkAnswers(t, runners, active),
	}
	hl, err := newTestHoard(t, f, clock).Health(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// time; alpha's, bravo's and charlie's heartbeats; four runners' host
	// certificates and the sink's; the day key; the client certificate.
	if n := checkAPITimes(t, hl); n != 11 {
		t.Errorf("found %d times in %s; want 11", n, mustJSON(t, hl))
	}
}

// What the sink did not give is left out: an ending only the sink gave has
// no end.state, and a sink that did not give used GiB-minutes, which it
// says with 0, has no end.sink.used_gib_minutes.
func TestRunJSONLeavesOutWhatIsNotKnown(t *testing.T) {
	finished := testNow.Add(-time.Minute)
	r := Run{Run: ledger.Run{
		RunID: rid(1), Runner: "alpha", State: ledger.StateEnded, Ended: &finished,
		End: &ledger.End{Reason: "Completed", From: ledger.FromSink, Sink: &ledger.SinkEnd{
			Created: testNow.Add(-time.Hour), Finished: finished, MemoryLimitBytes: 1 << 30, ReservedGiBMinutes: 4,
		}},
	}}
	var doc struct {
		End map[string]json.RawMessage `json:"end"`
	}
	if err := json.Unmarshal([]byte(mustJSON(t, r)), &doc); err != nil {
		t.Fatal(err)
	}
	if v, ok := doc.End["state"]; ok {
		t.Errorf("end.state is %s; want it left out", v)
	}
	var sink map[string]json.RawMessage
	if err := json.Unmarshal(doc.End["sink"], &sink); err != nil {
		t.Fatal(err)
	}
	if v, ok := sink["used_gib_minutes"]; ok {
		t.Errorf("end.sink.used_gib_minutes is %s; want it left out", v)
	}
	if string(sink["reserved_gib_minutes"]) != "4" {
		t.Errorf("end.sink = %s; want reserved_gib_minutes 4", doc.End["sink"])
	}

	// Given, they are there.
	r.End.State, r.End.Sink.UsedGiBMinutes = "Exited", 1.5
	if got := mustJSON(t, r); !strings.Contains(got, `"state":"Exited"`) || !strings.Contains(got, `"used_gib_minutes":1.5`) {
		t.Errorf("run = %s; want end.state and end.sink.used_gib_minutes", got)
	}
}

// A sink that was not asked has why in skipped and no error; one that was
// asked and failed has why in error and no skipped.
func TestSinkStatusJSON(t *testing.T) {
	for _, c := range []struct {
		s          SinkStatus
		has, lacks string
	}{
		{SinkStatus{Skipped: "not asked (--no-sink)"}, `"skipped":"not asked (--no-sink)"`, `"error"`},
		{SinkStatus{Name: "collector", Asked: true, Error: "the sink did not answer within 10s"}, `"error":"the sink did not answer within 10s"`, `"skipped"`},
		{SinkStatus{Name: "collector", Asked: true, Answered: true}, `"answered":true`, `"error"`},
	} {
		got := mustJSON(t, c.s)
		if !strings.Contains(got, c.has) || strings.Contains(got, c.lacks) {
			t.Errorf("%+v is %s; want %s and no %s", c.s, got, c.has, c.lacks)
		}
	}
}

// A runner the sink said nothing of has every field the sink gives null,
// its state too.
func TestHealthJSONWhenTheSinkIsSilent(t *testing.T) {
	f := &fakeLaptop{
		sink:     "collector",
		expiries: healthInfo(nil, testNow.Add(10*time.Hour), testNow.Add(30*24*time.Hour)),
		answer: func(context.Context, sinkquery.Request) ([]byte, error) {
			return nil, context.DeadlineExceeded
		},
	}
	hl, err := newTestHoard(t, f, testNow).Health(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Runners []map[string]json.RawMessage `json:"runners"`
	}
	if err := json.Unmarshal([]byte(mustJSON(t, hl)), &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Runners) == 0 {
		t.Fatalf("health = %s; want runners", mustJSON(t, hl))
	}
	for _, r := range doc.Runners {
		for _, key := range []string{"state", "last_heartbeat", "age_seconds", "hoardable_bytes"} {
			if v, ok := r[key]; !ok || string(v) != "null" {
				t.Errorf("runner %s: %s is %s (present %v); want null", r["name"], key, v, ok)
			}
		}
	}
}

// A Time keeps its nanoseconds through JSON, so no two times that differ
// come back tied or reordered.
func TestTimeRoundTrips(t *testing.T) {
	for _, at := range []time.Time{oddTime(testNow), oddTime(testNow).Add(1), testNow, time.Unix(0, 1)} {
		b, err := json.Marshal(Time{at})
		if err != nil {
			t.Fatal(err)
		}
		var back Time
		if err := json.Unmarshal(b, &back); err != nil {
			t.Fatal(err)
		}
		if !back.Equal(at) {
			t.Errorf("%v marshals as %s and reads back as %v", at, b, back.Time)
		}
	}
}

// A run's artifacts reach the API as the ledger has them, with the expiry
// in TimeLayout.
func TestEndJSONArtifacts(t *testing.T) {
	expires := oddTime(time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC))
	r := Run{Run: ledger.Run{State: "ended", End: &ledger.End{From: ledger.FromClient, Artifacts: &ledger.Artifacts{
		Files: 2, Bytes: 300, Skipped: 1, Expires: expires,
	}}}}
	var got struct {
		End struct {
			Artifacts map[string]any `json:"artifacts"`
		} `json:"end"`
	}
	if err := json.Unmarshal([]byte(mustJSON(t, r)), &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"files": 2.0, "bytes": 300.0, "skipped": 1.0, "expires": expires.UTC().Format(TimeLayout)}
	if !reflect.DeepEqual(got.End.Artifacts, want) {
		t.Errorf("artifacts = %v; want %v", got.End.Artifacts, want)
	}

	r.End.Artifacts = &ledger.Artifacts{NotKept: "artifacts over 1 GiB, not kept"}
	got.End.Artifacts = nil
	if err := json.Unmarshal([]byte(mustJSON(t, r)), &got); err != nil {
		t.Fatal(err)
	}
	if want := (map[string]any{"files": 0.0, "bytes": 0.0, "not_kept": "artifacts over 1 GiB, not kept"}); !reflect.DeepEqual(got.End.Artifacts, want) {
		t.Errorf("artifacts = %v; want %v", got.End.Artifacts, want)
	}
}
