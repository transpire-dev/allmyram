// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package sinkquery

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"
)

// at is the Time of ns nanoseconds since the epoch, as decoding gives it.
func at(ns int64) Time { return Time{time.Unix(0, ns).UTC()} }

func ptr[T any](v T) *T { return &v }

// alphaHeartbeat is the heartbeat of the literal heartbeatJSON.
func alphaHeartbeat() Heartbeat {
	return Heartbeat{
		Runner:                "alpha",
		Time:                  at(1765807620250000000),
		Received:              at(1765807620400000000),
		UptimeSeconds:         3600,
		HoardableBytes:        ptr(int64(8589934592)),
		AvailableForJobsBytes: ptr(int64(2147483648)),
		IdleCores:             ptr(2.5),
		MemoryPressureSome:    ptr(0.1),
		CPUPressureSome:       ptr(0.0),
		ActiveRuns:            []HeartbeatRun{{RunID: id1, MemoryBytes: 1048576, CPUSeconds: 12.5}},
	}
}

const heartbeatJSON = `{"runner":"alpha","time":1765807620250000000,"received":1765807620400000000,"uptime_seconds":3600,"hoardable_bytes":8589934592,"available_for_jobs_bytes":2147483648,"idle_cores":2.5,"memory_pressure_some":0.1,"memory_pressure_level":null,"cpu_pressure_some":0,"active_runs":[{"run_id":"r-0000000000000001","memory_bytes":1048576,"cpu_seconds":12.5}]}`

// macHeartbeat is the heartbeat of the literal macHeartbeatJSON: a Mac's,
// with a pressure level and no stall percentages.
func macHeartbeat() Heartbeat {
	return Heartbeat{
		Runner:                "macbook",
		Time:                  at(1765807620250000000),
		Received:              at(1765807620400000000),
		UptimeSeconds:         60,
		HoardableBytes:        ptr(int64(4294967296)),
		AvailableForJobsBytes: ptr(int64(4294967296)),
		MemoryPressureLevel:   ptr("warn"),
		ActiveRuns:            []HeartbeatRun{},
	}
}

const macHeartbeatJSON = `{"runner":"macbook","time":1765807620250000000,"received":1765807620400000000,"uptime_seconds":60,"hoardable_bytes":4294967296,"available_for_jobs_bytes":4294967296,"idle_cores":null,"memory_pressure_some":null,"memory_pressure_level":"warn","cpu_pressure_some":null,"active_runs":[]}`

func TestFollowLinesMarshalAsWritten(t *testing.T) {
	hb := alphaHeartbeat()
	mac := macHeartbeat()
	for _, c := range []struct {
		line FollowLine
		want string
	}{
		{
			FollowLine{
				Type:        FollowSnapshot,
				Time:        ptr(at(1765807620500000000)),
				SinkStarted: ptr(at(1765800000000000000)),
				Runners:     []Heartbeat{hb},
			},
			`{"type":"snapshot","time":1765807620500000000,"sink_started":1765800000000000000,"runners":[` + heartbeatJSON + `]}`,
		},
		{
			FollowLine{Type: FollowHeartbeat, Heartbeat: &hb},
			`{"type":"heartbeat","heartbeat":` + heartbeatJSON + `}`,
		},
		{
			FollowLine{Type: FollowHeartbeat, Heartbeat: &mac},
			`{"type":"heartbeat","heartbeat":` + macHeartbeatJSON + `}`,
		},
		{
			FollowLine{Type: FollowRunEnd, RunEnd: &RunEnd{
				Runner: "alpha", RunID: id1, Reason: "Completed", ExitCode: 0,
				Created: ptr(at(1765807500000000000)), Finished: ptr(at(1765807615000000000)),
				MemoryPeakBytes: 268435456, MemoryLimitBytes: 1073741824,
				UsedGiBMinutes: 0.5, ReservedGiBMinutes: 1.75, CoreMinutes: 1.25,
				TmpPeakBytes: ptr(int64(4096)), OverlayPeakBytes: nil,
				ArtifactFiles: ptr(int64(3)), ArtifactBytes: ptr(int64(2048)),
			}},
			`{"type":"run_end","run_end":{"runner":"alpha","run_id":"r-0000000000000001","reason":"Completed","exit_code":0,` +
				`"created":1765807500000000000,"finished":1765807615000000000,"memory_peak_bytes":268435456,"memory_limit_bytes":1073741824,` +
				`"used_gib_minutes":0.5,"reserved_gib_minutes":1.75,"core_minutes":1.25,"tmp_peak_bytes":4096,"overlay_peak_bytes":null,"artifact_files":3,"artifact_bytes":2048}}`,
		},
		{
			FollowLine{Type: FollowRunnerQuiet, Time: ptr(at(1765807620500000000)), Quiet: &RunnerQuiet{Runner: "bravo", LastHeartbeat: at(1765807560000000000)}},
			`{"type":"runner_quiet","time":1765807620500000000,"runner_quiet":{"runner":"bravo","last_heartbeat":1765807560000000000}}`,
		},
		{
			// From a sink older than runner_quiet's time.
			FollowLine{Type: FollowRunnerQuiet, Quiet: &RunnerQuiet{Runner: "bravo", LastHeartbeat: at(1765807560000000000)}},
			`{"type":"runner_quiet","runner_quiet":{"runner":"bravo","last_heartbeat":1765807560000000000}}`,
		},
	} {
		t.Run(c.line.Type, func(t *testing.T) {
			b, err := json.Marshal(c.line)
			if err != nil {
				t.Fatal(err)
			}
			if string(b) != c.want {
				t.Errorf("marshalled\n got %s\nwant %s", b, c.want)
			}
			got, err := DecodeFollowLine([]byte(c.want))
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, c.line) {
				t.Errorf("decoded\n got %+v\nwant %+v", got, c.line)
			}
		})
	}
}

func TestFollowSnapshotWithNoRunners(t *testing.T) {
	got, err := DecodeFollowLine([]byte(`{"type":"snapshot","time":1765807620500000000,"sink_started":1765800000000000000}`))
	if err != nil {
		t.Fatal(err)
	}
	if got.Type != FollowSnapshot || len(got.Runners) != 0 {
		t.Errorf("decoded %+v, want a snapshot with no runners", got)
	}
	b, err := json.Marshal(FollowLine{Type: FollowSnapshot, Time: ptr(at(1765807620500000000)), SinkStarted: ptr(at(1765800000000000000)), Runners: []Heartbeat{}})
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"type":"snapshot","time":1765807620500000000,"sink_started":1765800000000000000}`; string(b) != want {
		t.Errorf("marshalled\n got %s\nwant %s", b, want)
	}
}

func TestHeartbeatWithNoRunsSaysEmptyList(t *testing.T) {
	hb := alphaHeartbeat()
	hb.ActiveRuns = []HeartbeatRun{}
	hb.HoardableBytes, hb.AvailableForJobsBytes = nil, nil
	b, err := json.Marshal(hb)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"runner":"alpha","time":1765807620250000000,"received":1765807620400000000,"uptime_seconds":3600,"hoardable_bytes":null,"available_for_jobs_bytes":null,"idle_cores":2.5,"memory_pressure_some":0.1,"memory_pressure_level":null,"cpu_pressure_some":0,"active_runs":[]}`
	if string(b) != want {
		t.Errorf("marshalled\n got %s\nwant %s", b, want)
	}
}

func TestDecodeFollowLineKeepsAnUnknownType(t *testing.T) {
	got, err := DecodeFollowLine([]byte(`{"type":"later","x":1}`))
	if err != nil {
		t.Fatalf("an unknown type gave %v", err)
	}
	if got.Type != "later" {
		t.Errorf("Type = %q, want later", got.Type)
	}
	// A later type may give a field a known type uses a meaning of its own.
	got, err = DecodeFollowLine([]byte(`{"type":"runner_count","runners":2}`))
	if err != nil {
		t.Fatalf("an unknown type reusing a known field gave %v", err)
	}
	if !reflect.DeepEqual(got, FollowLine{Type: "runner_count"}) {
		t.Errorf("decoded %+v, want only its type", got)
	}
	if _, err := DecodeFollowLine([]byte(`not json`)); err == nil {
		t.Error("not json decoded with no error")
	}
}

func TestFollowErrorWords(t *testing.T) {
	for _, c := range []struct {
		err  error
		want string
	}{
		{ErrFollowUnsupported, "the sink is too old to follow; upgrade it"},
		{ErrTooManyFollowers, "follow: the sink already serves 8 followers, the most it takes"},
		{ErrFellBehind, "follow: this follower fell behind and was dropped; reconnect for a new snapshot"},
	} {
		if got := c.err.Error(); got != c.want {
			t.Errorf("got %q, want %q", got, c.want)
		}
	}
}
