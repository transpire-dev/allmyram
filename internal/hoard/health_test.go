// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package hoard

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"allmyram.org/internal/ledger"
	"allmyram.org/internal/owner"
	"allmyram.org/internal/sinkquery"
)

// healthInfo is the laptop's Info for the health tests: the runners alpha,
// bravo, charlie and delta, the sinks collector and yankee (an older sink
// still in client.json), and the expiries in hosts (by name), dayKey and
// clientCert. A name missing from hosts was never connected to.
func healthInfo(hosts map[string]time.Time, dayKey, clientCert time.Time) owner.Expiries {
	ex := owner.Expiries{DayKey: dayKey, ClientCert: clientCert}
	for _, name := range []string{"alpha", "bravo", "charlie", "delta"} {
		ex.Runners = append(ex.Runners, owner.MemberInfo{Name: name, HostCertExpires: hosts[name]})
	}
	for _, name := range []string{"collector", "yankee"} {
		ex.Sinks = append(ex.Sinks, owner.MemberInfo{Name: name, HostCertExpires: hosts[name]})
	}
	return ex
}

// jsonLines is rows as the sink answers them: one JSON object a line.
func jsonLines[T any](t *testing.T, rows []T) []byte {
	t.Helper()
	var b []byte
	for _, r := range rows {
		line, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		b = append(append(b, line...), '\n')
	}
	return b
}

// sinkAnswers answers runners with runners and active with active.
func sinkAnswers(t *testing.T, runners []sinkquery.Runner, active []sinkquery.ActiveRun) func(context.Context, sinkquery.Request) ([]byte, error) {
	return func(ctx context.Context, req sinkquery.Request) ([]byte, error) {
		switch req.Name {
		case sinkquery.Runners:
			return jsonLines(t, runners), nil
		case sinkquery.Active:
			return jsonLines(t, active), nil
		}
		return nil, fmt.Errorf("unexpected query %q", req.Name)
	}
}

func int64p(n int64) *int64 { return &n }

// rowTimep is t as a row of the sink gives it, for a field that may be null.
func rowTimep(t time.Time) *sinkquery.Time { return &sinkquery.Time{Time: t} }

// statesRows are TestHealthStates's rows, with heartbeats at clock less
// each row's age.
func statesRows(clock time.Time) ([]sinkquery.Runner, []sinkquery.ActiveRun) {
	beat := func(age float64) time.Time { return clock.Add(-time.Duration(age * float64(time.Second))) }
	runners := []sinkquery.Runner{
		{Runner: "alpha", LastHeartbeat: sinkquery.Time{Time: beat(10)}, AgeSeconds: 10, HoardableBytes: int64p(8 << 30), AvailableForJobsBytes: int64p(2 << 30)},
		{Runner: "bravo", LastHeartbeat: sinkquery.Time{Time: beat(600)}, AgeSeconds: 600},
		{Runner: "charlie", LastHeartbeat: sinkquery.Time{Time: beat(600)}, AgeSeconds: 600, HoardableBytes: int64p(2 << 30)},
	}
	active := []sinkquery.ActiveRun{
		{Runner: "alpha", RunID: "r-00000000000000a1", Seen: sinkquery.Time{Time: beat(10)}, AgeSeconds: 10, MemoryBytes: 1 << 30, CPUSeconds: 12.5},
		{Runner: "charlie", RunID: "r-00000000000000c1", Seen: sinkquery.Time{Time: beat(600)}, AgeSeconds: 600, MemoryBytes: 3 << 30, CPUSeconds: 99},
	}
	return runners, active
}

// runnerByName is the RunnerHealth of name in hl, failing the test when it
// is missing.
func runnerByName(t *testing.T, hl Health, name string) RunnerHealth {
	t.Helper()
	for _, r := range hl.Runners {
		if r.Name == name {
			return r
		}
	}
	t.Fatalf("no runner %q in %+v", name, hl.Runners)
	return RunnerHealth{}
}

func runnerNames(hl Health) []string {
	var names []string
	for _, r := range hl.Runners {
		names = append(names, r.Name)
	}
	return names
}

// checkStates checks TestHealthStates's answer.
func checkStates(t *testing.T, hl Health, clock time.Time) {
	t.Helper()
	if got := strings.Join(runnerNames(hl), " "); got != "alpha bravo charlie delta" {
		t.Errorf("runners = %s; want alpha bravo charlie delta", got)
	}
	want := map[string]RunnerState{"alpha": RunnerUp, "bravo": RunnerQuiet, "charlie": RunnerLost, "delta": RunnerQuiet}
	for name, state := range want {
		if got := runnerByName(t, hl, name).State; got != state {
			t.Errorf("%s is %q; want %q", name, got, state)
		}
	}

	alpha := runnerByName(t, hl, "alpha")
	if got, want := alpha.ActiveRuns, []ActiveRun{{RunID: "r-00000000000000a1", MemoryBytes: 1 << 30, CPUSeconds: 12.5}}; !slices.Equal(got, want) {
		t.Errorf("alpha's active runs = %+v; want %+v", got, want)
	}
	if alpha.LastHeartbeat == nil || !alpha.LastHeartbeat.Equal(clock.Add(-10*time.Second)) {
		t.Errorf("alpha's last heartbeat = %v; want %v", alpha.LastHeartbeat, clock.Add(-10*time.Second))
	}
	if alpha.AgeSeconds == nil || *alpha.AgeSeconds != 10 {
		t.Errorf("alpha's age = %v; want 10", alpha.AgeSeconds)
	}
	if alpha.HoardableBytes == nil || *alpha.HoardableBytes != 8<<30 {
		t.Errorf("alpha's hoardable bytes = %v; want %d", alpha.HoardableBytes, int64(8<<30))
	}
	if alpha.AvailableForJobsBytes == nil || *alpha.AvailableForJobsBytes != 2<<30 {
		t.Errorf("alpha's bytes available for jobs = %v; want %d", alpha.AvailableForJobsBytes, int64(2<<30))
	}
	if got := runnerByName(t, hl, "bravo"); got.HoardableBytes != nil || len(got.ActiveRuns) != 0 {
		t.Errorf("bravo = %+v; want no hoardable bytes and no active runs", got)
	}
	charlie := runnerByName(t, hl, "charlie")
	if got, want := charlie.ActiveRuns, []ActiveRun{{RunID: "r-00000000000000c1", MemoryBytes: 3 << 30, CPUSeconds: 99}}; !slices.Equal(got, want) {
		t.Errorf("charlie's active runs = %+v; want %+v", got, want)
	}

	delta := runnerByName(t, hl, "delta")
	if delta.LastHeartbeat != nil || delta.AgeSeconds != nil || delta.HoardableBytes != nil {
		t.Errorf("delta = %+v; want no heartbeat", delta)
	}
	if delta.ActiveRuns == nil || len(delta.ActiveRuns) != 0 {
		t.Errorf("delta's active runs = %#v; want []", delta.ActiveRuns)
	}
	doc, err := json.Marshal(delta)
	if err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{`"last_heartbeat":null`, `"active_runs":[]`, `"state":"quiet"`} {
		if !strings.Contains(string(doc), part) {
			t.Errorf("delta's JSON %s has no %s", doc, part)
		}
	}
	if !hl.Sink.Answered || !hl.Sink.Asked || hl.Sink.Name != "collector" || hl.Sink.Error != "" {
		t.Errorf("Sink = %+v; want collector, answered", hl.Sink)
	}
}

func TestHealthStates(t *testing.T) {
	runners, active := statesRows(testNow)
	f := &fakeLaptop{sink: "collector", expiries: healthInfo(nil, time.Time{}, time.Time{}), answer: sinkAnswers(t, runners, active)}
	h := newTestHoard(t, f, testNow)
	hl, err := h.Health(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !hl.Time.Equal(testNow) {
		t.Errorf("Time = %v; want %v", hl.Time, testNow)
	}
	checkStates(t, hl, testNow)
	var names []string
	for _, req := range f.requests() {
		names = append(names, req.Name)
	}
	if got := strings.Join(names, " "); got != "runners active" {
		t.Errorf("asked %s; want runners active", got)
	}
}

func TestHealthTwoIntervalsExactly(t *testing.T) {
	for _, tc := range []struct {
		age  float64
		want RunnerState
	}{{60, RunnerUp}, {60.5, RunnerQuiet}} {
		runners := []sinkquery.Runner{{Runner: "alpha", LastHeartbeat: sinkquery.Time{Time: testNow}, AgeSeconds: tc.age}}
		f := &fakeLaptop{sink: "collector", expiries: healthInfo(nil, time.Time{}, time.Time{}), answer: sinkAnswers(t, runners, nil)}
		hl, err := newTestHoard(t, f, testNow).Health(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if got := runnerByName(t, hl, "alpha").State; got != tc.want {
			t.Errorf("age %v is %q; want %q", tc.age, got, tc.want)
		}
	}
}

func TestHealthGoesByTheSinkClock(t *testing.T) {
	// The rows' times are by the sink's clock, an hour behind the laptop's.
	sinkClock := testNow.Add(-time.Hour)
	runners, active := statesRows(sinkClock)
	f := &fakeLaptop{sink: "collector", expiries: healthInfo(nil, time.Time{}, time.Time{}), answer: sinkAnswers(t, runners, active)}
	hl, err := newTestHoard(t, f, testNow).Health(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	checkStates(t, hl, sinkClock)
}

func TestHealthCertificates(t *testing.T) {
	hosts := map[string]time.Time{
		"alpha":     testNow.Add(62*24*time.Hour + 3*time.Hour),
		"bravo":     testNow.Add(5 * time.Hour),
		"charlie":   testNow.Add(-30 * time.Hour),
		"collector": testNow.Add(10*24*time.Hour + time.Hour),
		"yankee":    testNow.Add(-100 * 24 * time.Hour),
	}
	dayKey := testNow.Add(5 * time.Hour)
	clientCert := testNow.Add(-30 * time.Hour)
	f := &fakeLaptop{sink: "collector", expiries: healthInfo(hosts, dayKey, clientCert)}
	hl, err := newTestHoard(t, f, testNow).Health(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	check := func(what string, got Cert, expires time.Time, days int) {
		t.Helper()
		if got.Expires == nil || !got.Expires.Equal(expires) {
			t.Errorf("%s expires %v; want %v", what, got.Expires, expires)
		}
		if got.DaysLeft == nil || *got.DaysLeft != days {
			t.Errorf("%s has %v days left; want %d", what, got.DaysLeft, days)
		}
	}
	check("alpha's host certificate", runnerByName(t, hl, "alpha").HostCert, hosts["alpha"], 62)
	check("bravo's host certificate", runnerByName(t, hl, "bravo").HostCert, hosts["bravo"], 0)
	check("charlie's host certificate", runnerByName(t, hl, "charlie").HostCert, hosts["charlie"], -2)
	if got := runnerByName(t, hl, "delta").HostCert; got.Expires != nil || got.DaysLeft != nil {
		t.Errorf("delta's host certificate = %+v; want null expires and days_left", got)
	}
	check("the sink's host certificate", hl.Sink.HostCert, hosts["collector"], 10)
	check("the day key", hl.Laptop.DayKey, dayKey, 0)
	check("the client certificate", hl.Laptop.ClientCert, clientCert, -2)

	doc, err := json.Marshal(runnerByName(t, hl, "delta").HostCert)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(doc); got != `{"expires":null,"days_left":null}` {
		t.Errorf("delta's host certificate is %s", got)
	}
}

// checkNoStates checks that hl has every runner with its certificate and
// nothing the sink would have said.
func checkNoStates(t *testing.T, hl Health, alphaExpires time.Time) {
	t.Helper()
	if got := strings.Join(runnerNames(hl), " "); got != "alpha bravo charlie delta" {
		t.Errorf("runners = %s; want alpha bravo charlie delta", got)
	}
	for _, r := range hl.Runners {
		if r.State != "" || r.LastHeartbeat != nil || r.AgeSeconds != nil || r.HoardableBytes != nil {
			t.Errorf("%s = %+v; want no state and no heartbeat", r.Name, r)
		}
		if r.ActiveRuns == nil || len(r.ActiveRuns) != 0 {
			t.Errorf("%s's active runs = %#v; want []", r.Name, r.ActiveRuns)
		}
		doc, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		for _, part := range []string{`"state":null`, `"last_heartbeat":null`, `"age_seconds":null`, `"hoardable_bytes":null`, `"active_runs":[]`} {
			if !strings.Contains(string(doc), part) {
				t.Errorf("%s's JSON %s has no %s", r.Name, doc, part)
			}
		}
	}
	if got := runnerByName(t, hl, "alpha").HostCert.Expires; got == nil || !got.Equal(alphaExpires) {
		t.Errorf("alpha's host certificate expires %v; want %v", got, alphaExpires)
	}
}

func TestHealthSinkDidNotAnswer(t *testing.T) {
	alphaExpires := testNow.Add(40 * 24 * time.Hour)
	collectorExpires := testNow.Add(20 * 24 * time.Hour)
	f := &fakeLaptop{
		sink:     "collector",
		expiries: healthInfo(map[string]time.Time{"alpha": alphaExpires, "collector": collectorExpires}, time.Time{}, time.Time{}),
		answer: func(ctx context.Context, req sinkquery.Request) ([]byte, error) {
			return nil, fmt.Errorf("sink \"collector\": %w", sinkquery.ErrUnsupported)
		},
	}
	hl, err := newTestHoard(t, f, testNow).Health(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	checkNoStates(t, hl, alphaExpires)
	s := hl.Sink
	if s.Name != "collector" || !s.Asked || s.Answered || !s.TooOld {
		t.Errorf("Sink = %+v; want collector, asked, not answered, too old", s)
	}
	if !strings.Contains(s.Error, "too old") {
		t.Errorf("Sink.Error = %q; want it to say the sink is too old", s.Error)
	}
	if s.HostCert.Expires == nil || !s.HostCert.Expires.Equal(collectorExpires) {
		t.Errorf("the sink's host certificate expires %v; want %v", s.HostCert.Expires, collectorExpires)
	}
}

func TestHealthActiveFailed(t *testing.T) {
	alphaExpires := testNow.Add(40 * 24 * time.Hour)
	runners, _ := statesRows(testNow)
	f := &fakeLaptop{
		sink:     "collector",
		expiries: healthInfo(map[string]time.Time{"alpha": alphaExpires}, time.Time{}, time.Time{}),
		answer: func(ctx context.Context, req sinkquery.Request) ([]byte, error) {
			if req.Name == sinkquery.Runners {
				return jsonLines(t, runners), nil
			}
			return nil, errors.New("the sink's DuckDB failed")
		},
	}
	hl, err := newTestHoard(t, f, testNow).Health(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	checkNoStates(t, hl, alphaExpires)
	if s := hl.Sink; s.Name != "collector" || !s.Asked || s.Answered || !strings.Contains(s.Error, "DuckDB failed") {
		t.Errorf("Sink = %+v; want collector, asked, not answered, with active's error", s)
	}
}

func TestHealthNoSink(t *testing.T) {
	alphaExpires := testNow.Add(40 * 24 * time.Hour)
	f := &fakeLaptop{expiries: healthInfo(map[string]time.Time{"alpha": alphaExpires}, time.Time{}, time.Time{})}
	hl, err := newTestHoard(t, f, testNow).Health(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	checkNoStates(t, hl, alphaExpires)
	if got, want := hl.Sink.SinkStatus, (SinkStatus{Skipped: "the laptop has no sink"}); got != want {
		t.Errorf("Sink = %+v; want %+v", got, want)
	}
	if got := f.requests(); len(got) != 0 {
		t.Errorf("QuerySink was given %+v; want nothing", got)
	}
}

func TestHealthLeavesOutAStranger(t *testing.T) {
	runners, active := statesRows(testNow)
	runners = append(runners, sinkquery.Runner{Runner: "zulu", LastHeartbeat: sinkquery.Time{Time: testNow}, AgeSeconds: 1})
	active = append(active, sinkquery.ActiveRun{Runner: "zulu", RunID: "r-00000000000000f1", Seen: sinkquery.Time{Time: testNow}, AgeSeconds: 1})
	f := &fakeLaptop{sink: "collector", expiries: healthInfo(nil, time.Time{}, time.Time{}), answer: sinkAnswers(t, runners, active)}
	hl, err := newTestHoard(t, f, testNow).Health(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range hl.Runners {
		if r.Name == "zulu" {
			t.Errorf("Runners has zulu: %+v", r)
		}
	}
	checkStates(t, hl, testNow)
}

func TestHealthBudget(t *testing.T) {
	alphaExpires := testNow.Add(40 * 24 * time.Hour)
	f := &fakeLaptop{
		sink:     "collector",
		expiries: healthInfo(map[string]time.Time{"alpha": alphaExpires}, time.Time{}, time.Time{}),
		answer: func(ctx context.Context, req sinkquery.Request) ([]byte, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		},
	}
	h := newTestHoard(t, f, testNow)
	h.budget = 100 * time.Millisecond
	start := time.Now()
	hl, err := h.Health(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Errorf("Health took %v; want under 2s", took)
	}
	checkNoStates(t, hl, alphaExpires)
	if s := hl.Sink; !s.Asked || s.Answered || !strings.Contains(s.Error, "did not answer within") {
		t.Errorf("Sink = %+v; want asked, not answered within the budget", s)
	}
}

// TestHealthOneBudgetForBoth checks that runners and active share one
// budget: active, asked after runners answers, has runners's deadline.
func TestHealthOneBudgetForBoth(t *testing.T) {
	runners, _ := statesRows(testNow)
	var mu sync.Mutex
	deadlines := map[string]time.Time{}
	f := &fakeLaptop{
		sink:     "collector",
		expiries: healthInfo(nil, time.Time{}, time.Time{}),
		answer: func(ctx context.Context, req sinkquery.Request) ([]byte, error) {
			d, ok := ctx.Deadline()
			if !ok {
				t.Errorf("%s was asked with no deadline", req.Name)
				return nil, errors.New("no deadline")
			}
			mu.Lock()
			deadlines[req.Name] = d
			mu.Unlock()
			if req.Name == sinkquery.Runners {
				return jsonLines(t, runners), nil
			}
			<-ctx.Done()
			return nil, ctx.Err()
		},
	}
	h := newTestHoard(t, f, testNow)
	h.budget = 100 * time.Millisecond
	hl, err := h.Health(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if r, a := deadlines[sinkquery.Runners], deadlines[sinkquery.Active]; r.IsZero() || !r.Equal(a) {
		t.Errorf("runners's deadline %v, active's %v; want one deadline", r, a)
	}
	if s := hl.Sink; s.Answered || !strings.Contains(s.Error, "did not answer within") {
		t.Errorf("Sink = %+v; want not answered within the budget", s)
	}
	for _, r := range hl.Runners {
		if r.State != "" {
			t.Errorf("%s is %q; want no state", r.Name, r.State)
		}
	}
}

func TestHealthJSON(t *testing.T) {
	runners, active := statesRows(testNow)
	hosts := map[string]time.Time{"alpha": testNow.Add(40 * 24 * time.Hour), "collector": testNow.Add(20 * 24 * time.Hour)}
	f := &fakeLaptop{
		sink:     "collector",
		expiries: healthInfo(hosts, testNow.Add(10*time.Hour), testNow.Add(30*24*time.Hour)),
		answer:   sinkAnswers(t, runners, active),
	}
	hl, err := newTestHoard(t, f, testNow).Health(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(hl)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Time    *time.Time                 `json:"time"`
		Runners []map[string]any           `json:"runners"`
		Sink    map[string]json.RawMessage `json:"sink"`
		Laptop  map[string]json.RawMessage `json:"laptop"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Time == nil || len(doc.Runners) != 4 {
		t.Errorf("document %s; want a time and four runners", b)
	}
	for _, key := range []string{"name", "state", "last_heartbeat", "age_seconds", "hoardable_bytes", "active_runs", "host_cert"} {
		if _, ok := doc.Runners[0][key]; !ok {
			t.Errorf("runner %v has no %q", doc.Runners[0], key)
		}
	}
	for _, key := range []string{"name", "asked", "answered", "day_key_busy", "host_cert"} {
		if _, ok := doc.Sink[key]; !ok {
			t.Errorf("sink %s has no %q", b, key)
		}
	}
	if got := string(doc.Sink["name"]); got != `"collector"` {
		t.Errorf("sink name is %s", got)
	}
	for _, key := range []string{"day_key", "client_cert"} {
		if _, ok := doc.Laptop[key]; !ok {
			t.Errorf("laptop %s has no %q", b, key)
		}
	}
	var cert struct {
		Expires  *time.Time `json:"expires"`
		DaysLeft *int       `json:"days_left"`
	}
	if err := json.Unmarshal(doc.Sink["host_cert"], &cert); err != nil || cert.DaysLeft == nil || *cert.DaysLeft != 20 {
		t.Errorf("sink host_cert = %s (%v); want 20 days left", doc.Sink["host_cert"], err)
	}
	if !strings.Contains(string(b), `"active_runs":[{"run_id":"r-00000000000000a1","memory_bytes":1073741824,"cpu_seconds":12.5}]`) {
		t.Errorf("document %s does not list alpha's run", b)
	}
}

func TestHealthLaptopUnreadable(t *testing.T) {
	f := &fakeLaptop{sink: "collector", expiriesErr: errors.New("client.json: permission denied")}
	if _, err := newTestHoard(t, f, testNow).Health(context.Background()); err == nil || !strings.Contains(err.Error(), "permission denied") {
		t.Errorf("Health = %v; want the laptop's error", err)
	}
}

// The client certificate's expiry is read again after the sink is asked,
// since asking it can write a new certificate.
func TestHealthReadsTheClientCertAfterTheSink(t *testing.T) {
	runners, active := statesRows(testNow)
	renewed := testNow.Add(20 * time.Hour)
	var asked bool
	f := &fakeLaptop{
		sink:     "collector",
		expiries: healthInfo(nil, testNow.Add(20*time.Hour), time.Time{}),
		clientCert: func() (time.Time, error) {
			if !asked {
				t.Error("ClientCertExpires was read before the sink was asked")
			}
			return renewed, nil
		},
		answer: func(ctx context.Context, req sinkquery.Request) ([]byte, error) {
			asked = true
			if req.Name == sinkquery.Runners {
				return jsonLines(t, runners), nil
			}
			return jsonLines(t, active), nil
		},
	}
	hl, err := newTestHoard(t, f, testNow).Health(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if c := hl.Laptop.ClientCert; c.Expires == nil || !c.Expires.Equal(renewed) {
		t.Errorf("ClientCert = %+v; want the renewed %v", c, renewed)
	}

	// A read that fails keeps what Expiries said.
	before := testNow.Add(time.Hour)
	f.expiries.ClientCert = before
	f.clientCert = func() (time.Time, error) { return time.Time{}, errors.New("client.crt: permission denied") }
	hl, err = newTestHoard(t, f, testNow).Health(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if c := hl.Laptop.ClientCert; c.Expires == nil || !c.Expires.Equal(before) {
		t.Errorf("ClientCert = %+v; want Expiries' %v", c, before)
	}
}

// Connecting to the sink notes the host certificate it presents, so its
// end is read again after the sink is asked: an expired one the sink has
// since replaced is not reported. A read that fails keeps the first.
func TestHealthReadsTheSinkCertAfterTheSink(t *testing.T) {
	runners, active := statesRows(testNow)
	ended, renewed := testNow.Add(-time.Hour), testNow.Add(30*24*time.Hour)
	f := &fakeLaptop{sink: "collector", expiries: healthInfo(map[string]time.Time{"collector": ended}, time.Time{}, time.Time{})}
	f.answer = func(ctx context.Context, req sinkquery.Request) ([]byte, error) {
		f.expiries = healthInfo(map[string]time.Time{"collector": renewed}, time.Time{}, time.Time{})
		return sinkAnswers(t, runners, active)(ctx, req)
	}
	hl, err := newTestHoard(t, f, testNow).Health(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if c := hl.Sink.HostCert; c.Expires == nil || !c.Expires.Equal(renewed) {
		t.Errorf("the sink's host certificate = %+v; want the renewed %v", c, renewed)
	}
	if slices.ContainsFunc(hl.Problems, func(p Problem) bool { return strings.Contains(p.Text, "collector's certificate") }) {
		t.Errorf("problems %q name the sink's certificate", hl.Problems)
	}

	f.expiries = healthInfo(map[string]time.Time{"collector": ended}, time.Time{}, time.Time{})
	f.answer = func(ctx context.Context, req sinkquery.Request) ([]byte, error) {
		f.expiriesErr = errors.New("client.json: permission denied")
		return sinkAnswers(t, runners, active)(ctx, req)
	}
	hl, err = newTestHoard(t, f, testNow).Health(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if c := hl.Sink.HostCert; c.Expires == nil || !c.Expires.Equal(ended) {
		t.Errorf("the sink's host certificate = %+v; want the first read's %v", c, ended)
	}
}

func TestHealthNotesARunPastItsUsualTime(t *testing.T) {
	// alpha, up, runs rid(100), 36m in, and rid(101), 5m in; their usual
	// time is 2m, so rid(100) is past its 7m. rid(103), past it too by the
	// ledger, is one the sink does not list: it may have ended unseen.
	runners := []sinkquery.Runner{{Runner: "alpha", LastHeartbeat: sinkquery.Time{Time: testNow.Add(-10 * time.Second)}, AgeSeconds: 10}}
	active := []sinkquery.ActiveRun{activeRow("alpha", rid(100), 10, 1), activeRow("alpha", rid(101), 10, 1)}
	health := func(lines ...ledger.Line) (Health, string) {
		t.Helper()
		f := &fakeLaptop{sink: "collector", expiries: healthInfo(nil, time.Time{}, time.Time{}), answer: sinkAnswers(t, runners, active)}
		h := newTestHoard(t, f, testNow)
		appendLines(t, h, lines...)
		hl, err := h.Health(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		return hl, mustJSON(t, hl)
	}
	lines := append(fiveAt2mLines(), currentRun(100, testNow.Add(-36*time.Minute))...)
	lines = append(lines, currentRun(101, testNow.Add(-5*time.Minute))...)
	lines = append(lines, currentRun(103, testNow.Add(-36*time.Minute))...)
	hl, doc := health(lines...)
	want := `"notes":[{"run_id":"r-0000000000000064","runner":"alpha","text":"r-0000000000000064 on alpha has run 36m; it usually takes 2m"}]`
	if !strings.Contains(doc, want) {
		t.Errorf("health %s; want %s in it", doc, want)
	}

	// The note is advisory: without it, the verdict and problems are the
	// same.
	plain, plainDoc := health()
	if hl.Verdict != VerdictOK || hl.Verdict != plain.Verdict || mustJSON(t, hl.Problems) != mustJSON(t, plain.Problems) {
		t.Errorf("verdict %s, problems %s; want ok and %s, as without the note", hl.Verdict, mustJSON(t, hl.Problems), mustJSON(t, plain.Problems))
	}
	if !strings.Contains(plainDoc, `"notes":[]`) {
		t.Errorf("health %s; want notes [] when there are none", plainDoc)
	}
}

func TestHealthNotesNothingWithoutTheSink(t *testing.T) {
	// The sink did not answer, so which runs are running is not known:
	// notes are left out, not [], which would say none is past its time.
	f := &fakeLaptop{sink: "collector", expiries: healthInfo(nil, time.Time{}, time.Time{}), answer: func(context.Context, sinkquery.Request) ([]byte, error) {
		return nil, errors.New("connection refused")
	}}
	h := newTestHoard(t, f, testNow)
	appendLines(t, h, append(fiveAt2mLines(), currentRun(100, testNow.Add(-36*time.Minute))...)...)
	hl, err := h.Health(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got := mustJSON(t, hl); strings.Contains(got, `"notes"`) || hl.NotesLedgerUnread {
		t.Errorf("health %s, NotesLedgerUnread %v; want no notes, and not for the ledger", got, hl.NotesLedgerUnread)
	}
}

// overdueHealth is Health with alpha up and running rid(100), 36m into a
// run whose usual time is 2m, and rid(102), 3h in, over a ledger that
// change, when not nil, then spoils.
func overdueHealth(t *testing.T, change func(h *Hoard)) Health {
	t.Helper()
	return overdueHealthOver(t, fiveAt2mLines(), change)
}

// overdueHealthOver is overdueHealth with the history in history.
func overdueHealthOver(t *testing.T, history []ledger.Line, change func(h *Hoard)) Health {
	t.Helper()
	runners := []sinkquery.Runner{{Runner: "alpha", LastHeartbeat: sinkquery.Time{Time: testNow.Add(-10 * time.Second)}, AgeSeconds: 10}}
	active := []sinkquery.ActiveRun{activeRow("alpha", rid(100), 10, 1), activeRow("alpha", rid(102), 10, 1)}
	f := &fakeLaptop{sink: "collector", expiries: healthInfo(nil, time.Time{}, time.Time{}), answer: sinkAnswers(t, runners, active)}
	h := newTestHoard(t, f, testNow)
	appendLines(t, h, history...)
	appendLines(t, h, currentRun(102, testNow.Add(-3*time.Hour))...)
	appendLines(t, h, currentRun(100, testNow.Add(-36*time.Minute))...)
	if change != nil {
		change(h)
	}
	hl, err := h.Health(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return hl
}

func TestHealthNotesNewestFirst(t *testing.T) {
	hl := overdueHealth(t, nil)
	want := `[{"run_id":"r-0000000000000064","runner":"alpha","text":"r-0000000000000064 on alpha has run 36m; it usually takes 2m"},` +
		`{"run_id":"r-0000000000000066","runner":"alpha","text":"r-0000000000000066 on alpha has run 3h00m; it usually takes 2m"}]`
	if got := mustJSON(t, hl.Notes); got != want {
		t.Errorf("notes %s; want %s", got, want)
	}
	if hl.NotesLedgerUnread {
		t.Error("NotesLedgerUnread with the ledger read whole")
	}
}

func TestHealthNotesDespiteASkippedLineInAHistoryWeek(t *testing.T) {
	// A line that is not a ledger line in a week read only for history
	// costs at most one run of history; the notes are still given, and the
	// fifth run, in that week beside the line, is still history.
	history := append(fiveAt2mLines()[:12], pastRun(5, testNow.Add(-24*24*time.Hour), 2*time.Minute)...)
	hl := overdueHealthOver(t, history, func(h *Hoard) {
		f, err := os.OpenFile(h.dir.File(filepath.Join("ledger", "2026-W47.jsonl")), os.O_WRONLY|os.O_APPEND, 0)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.WriteString("not json\n"); err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	})
	if got := len(hl.Notes); got != 2 || hl.NotesLedgerUnread {
		t.Errorf("%d notes, NotesLedgerUnread %v; want 2, false", got, hl.NotesLedgerUnread)
	}
}

func TestHealthNotesAbsentWhenTheLedgerCannotBeRead(t *testing.T) {
	skipAsRoot(t)
	for name, spoil := range map[string]func(h *Hoard){
		// The week of the runs cannot be read.
		"unread file": func(h *Hoard) {
			if err := os.Chmod(h.dir.File(filepath.Join("ledger", "2026-W51.jsonl")), 0); err != nil {
				t.Fatal(err)
			}
		},
		// A line of it is not a ledger line: it may have been a run's.
		"skipped line": func(h *Hoard) {
			f, err := os.OpenFile(h.dir.File(filepath.Join("ledger", "2026-W51.jsonl")), os.O_WRONLY|os.O_APPEND, 0)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.WriteString("not json\n"); err != nil {
				t.Fatal(err)
			}
			if err := f.Close(); err != nil {
				t.Fatal(err)
			}
		},
		// A week before them that their history reaches cannot be read.
		"unread history week": func(h *Hoard) {
			if err := os.WriteFile(h.dir.File(filepath.Join("ledger", "2026-W47.jsonl")), nil, 0); err != nil {
				t.Fatal(err)
			}
		},
		// The ledger's directory cannot be listed.
		"unlistable": func(h *Hoard) {
			dir := h.dir.File("ledger")
			if err := os.Chmod(dir, 0); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { os.Chmod(dir, 0o700) })
		},
	} {
		hl := overdueHealth(t, spoil)
		if got := mustJSON(t, hl); strings.Contains(got, `"notes"`) || hl.Verdict != VerdictOK || !hl.NotesLedgerUnread {
			t.Errorf("%s: health %s, NotesLedgerUnread %v; want no notes for the ledger, and verdict ok", name, got, hl.NotesLedgerUnread)
		}
	}
}

func TestPictureHealthHasNoNotes(t *testing.T) {
	// The event stream's runs carry overdue_at, which a viewer compares
	// with its clock; its health gives no notes, which would go stale.
	hl := newTestPicture().health(testNow)
	if got := mustJSON(t, hl); strings.Contains(got, "notes") {
		t.Errorf("picture health %s; want no notes", got)
	}
}

func TestHealthNotesOnlyRunsOnRunnersItShowsUp(t *testing.T) {
	// The runners query found alpha's heartbeat stale, so Health shows
	// alpha lost, though the active query, asked after, has a fresh row;
	// and echo is no runner of client.json. Neither run gets a note.
	for name, runners := range map[string][]sinkquery.Runner{
		"lost":     {{Runner: "alpha", LastHeartbeat: sinkquery.Time{Time: testNow.Add(-10 * time.Minute)}, AgeSeconds: 600}},
		"stranger": {{Runner: "echo", LastHeartbeat: sinkquery.Time{Time: testNow.Add(-10 * time.Second)}, AgeSeconds: 10}},
	} {
		runner := runners[0].Runner
		f := &fakeLaptop{sink: "collector", expiries: healthInfo(nil, time.Time{}, time.Time{}),
			answer: sinkAnswers(t, runners, []sinkquery.ActiveRun{activeRow(runner, rid(100), 10, 1)})}
		h := newTestHoard(t, f, testNow)
		appendLines(t, h, onRunner(append(fiveAt2mLines(), currentRun(100, testNow.Add(-36*time.Minute))...), runner)...)
		hl, err := h.Health(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if got := mustJSON(t, hl.Notes); got != "[]" {
			t.Errorf("%s: notes %s; want []", name, got)
		}
	}
}
