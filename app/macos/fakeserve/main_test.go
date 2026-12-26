// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"
)

// A scenario with a "now" is shown as if written at the moment it starts:
// every time in its answers and events moves by the same amount.
func TestScenarioMovesToNow(t *testing.T) {
	var sc scenario
	if err := json.Unmarshal([]byte(`{
		"now": "2026-12-15T14:07:00Z",
		"routes": {"GET /v1/runs": {"status": 200, "body": {
			"started": "2026-12-15T13:55:00.000000000Z",
			"days_left": 29,
			"time" : 1797343500100000000,
			"command": "v2026-12-15"}}},
		"events": ["{\"time\":\"2026-12-15T14:07:00.250000000Z\"}"]
	}`), &sc); err != nil {
		t.Fatal(err)
	}
	if err := sc.moveTo(time.Date(2027, 2, 1, 8, 0, 0, 5, time.UTC)); err != nil {
		t.Fatal(err)
	}
	var got struct {
		Started  string `json:"started"`
		DaysLeft int    `json:"days_left"`
		Time     int64  `json:"time"`
		Command  string `json:"command"`
	}
	if err := json.Unmarshal(sc.Routes["GET /v1/runs"].Body, &got); err != nil {
		t.Fatal(err)
	}
	if got.Started != "2027-02-01T07:48:00.000000005Z" || got.DaysLeft != 29 || got.Command != "v2026-12-15" {
		t.Errorf("body = %+v", got)
	}
	if want := time.Date(2027, 2, 1, 7, 58, 0, 100000005, time.UTC).UnixNano(); got.Time != want {
		t.Errorf("frame time = %d, want %d", got.Time, want)
	}
	if want := `{"time":"2027-02-01T08:00:00.250000005Z"}`; sc.Events[0] != want {
		t.Errorf("event = %s, want %s", sc.Events[0], want)
	}
}

func TestScenarioWithoutNowStaysPut(t *testing.T) {
	sc := scenario{Events: []string{`{"time":"2026-12-15T14:07:00.250000000Z"}`}}
	if err := sc.moveTo(time.Now()); err != nil {
		t.Fatal(err)
	}
	if want := `{"time":"2026-12-15T14:07:00.250000000Z"}`; sc.Events[0] != want {
		t.Errorf("event = %s, want it as written", sc.Events[0])
	}
}

func TestReadyVersion(t *testing.T) {
	if got := (&scenario{}).readyVersion(); got != "fake" {
		t.Errorf("version without one in the scenario = %q, want fake", got)
	}
	if got := (&scenario{Version: "v0.9.0"}).readyVersion(); got != "v0.9.0" {
		t.Errorf("version = %q, want the scenario's", got)
	}
}

// A route whose key has a query answers that query alone; any other query,
// or none, gets the route of the path.
func TestRouteByQuery(t *testing.T) {
	sc := scenario{Routes: map[string]route{
		"GET /v1/runs":          {Status: 200, Body: json.RawMessage(`"day"`)},
		"GET /v1/runs?since=7d": {Status: 200, Body: json.RawMessage(`"week"`)},
	}}
	for _, c := range []struct{ query, want string }{
		{"", `"day"`},
		{"since=24h", `"day"`},
		{"since=7d", `"week"`},
		{"since=7d&sink=0", `"day"`},
	} {
		rt, ok := sc.route("GET", "/v1/runs", c.query)
		if !ok || string(rt.Body) != c.want {
			t.Errorf("GET /v1/runs?%s = %s, %v; want %s", c.query, rt.Body, ok, c.want)
		}
	}
	if _, ok := sc.route("GET", "/v1/runs?since=7d", ""); ok {
		t.Error("GET /v1/runs%3Fsince=7d has a route; want none")
	}
	if _, ok := sc.route("GET", "/v1/hoard", "since=7d"); ok {
		t.Error("GET /v1/hoard has a route; want none")
	}
}

// A route's delay holds its answer a moment, at most maxDelay, and ends
// with the request: a viewer gone does not leave it waiting.
func TestRouteDelay(t *testing.T) {
	s := &server{sc: scenario{Routes: map[string]route{
		"GET /v1/runs": {Status: 200, Body: json.RawMessage(`"late"`), DelayMS: 300},
	}}, token: "t", listen: "127.0.0.1:4000"}
	req := httptest.NewRequest("GET", "http://127.0.0.1:4000/v1/runs", nil)
	req.Header.Set("Allmyram-Token", "t")
	w := httptest.NewRecorder()
	start := time.Now()
	s.ServeHTTP(w, req)
	if took := time.Since(start); took < 300*time.Millisecond || w.Body.String() != `"late"` {
		t.Errorf("answered %q after %v; want \"late\" after 300ms", w.Body.String(), took)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	s.sc.Routes["GET /v1/runs"] = route{Status: 200, Body: json.RawMessage(`"late"`), DelayMS: 5000}
	start = time.Now()
	s.ServeHTTP(httptest.NewRecorder(), req.WithContext(ctx))
	if took := time.Since(start); took > 2*time.Second {
		t.Errorf("a request gone waited %v; want it to end at once", took)
	}

	if err := (scenario{Routes: map[string]route{"GET /v1/runs": {DelayMS: maxDelayMS + 1}}}).check(); err == nil {
		t.Errorf("a delay over %dms was taken", maxDelayMS)
	}
}
