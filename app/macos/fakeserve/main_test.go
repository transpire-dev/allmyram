// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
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
