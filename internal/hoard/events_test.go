// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package hoard

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"allmyram.org/internal/ledger"
	"allmyram.org/internal/sinkquery"
)

// eventTime is when the events of these tests were printed.
var eventTime = time.Date(2026, 12, 15, 14, 7, 0, 250000000, time.UTC)

func intp(n int) *int             { return &n }
func float64p(f float64) *float64 { return &f }

// eventAlpha is runner alpha, up, with one run in flight.
func eventAlpha() RunnerHealth {
	return RunnerHealth{
		Name:           "alpha",
		State:          RunnerUp,
		LastHeartbeat:  &Time{time.Date(2026, 12, 15, 14, 6, 59, 850000000, time.UTC)},
		AgeSeconds:     float64p(0.4),
		HoardableBytes: int64p(8589934592),
		ActiveRuns:     []ActiveRun{{RunID: "r-0000000000000001", MemoryBytes: 1048576, CPUSeconds: 12.5}},
		HostCert:       Cert{Expires: &Time{time.Date(2027, 1, 14, 0, 0, 0, 0, time.UTC)}, DaysLeft: intp(29)},
	}
}

const eventAlphaJSON = `{"name":"alpha","state":"up","last_heartbeat":"2026-12-15T14:06:59.850000000Z","age_seconds":0.4,` +
	`"hoardable_bytes":8589934592,"active_runs":[{"run_id":"r-0000000000000001","memory_bytes":1048576,"cpu_seconds":12.5}],` +
	`"host_cert":{"expires":"2027-01-14T00:00:00.000000000Z","days_left":29}}`

// eventBravo is runner bravo, quiet, its last heartbeat with no host reading.
func eventBravo() RunnerHealth {
	return RunnerHealth{
		Name:          "bravo",
		State:         RunnerQuiet,
		LastHeartbeat: &Time{time.Date(2026, 12, 15, 14, 5, 59, 0, time.UTC)},
		AgeSeconds:    float64p(61.25),
		ActiveRuns:    []ActiveRun{},
		HostCert:      Cert{Expires: &Time{time.Date(2027, 1, 14, 0, 0, 0, 0, time.UTC)}, DaysLeft: intp(29)},
	}
}

const eventBravoJSON = `{"name":"bravo","state":"quiet","last_heartbeat":"2026-12-15T14:05:59.000000000Z","age_seconds":61.25,` +
	`"hoardable_bytes":null,"active_runs":[],"host_cert":{"expires":"2027-01-14T00:00:00.000000000Z","days_left":29}}`

func eventHealth() Health {
	return Health{
		Time:    Time{eventTime},
		Runners: []RunnerHealth{eventAlpha()},
		Sink: SinkHealth{
			SinkStatus: SinkStatus{Name: "collector", Asked: true, Answered: true},
			HostCert:   Cert{Expires: &Time{time.Date(2027, 1, 14, 0, 0, 0, 0, time.UTC)}, DaysLeft: intp(29)},
		},
		Laptop: LaptopHealth{
			DayKey:     Cert{Expires: &Time{time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)}, DaysLeft: intp(0)},
			ClientCert: Cert{Expires: &Time{time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)}, DaysLeft: intp(0)},
		},
	}
}

const eventHealthJSON = `{"time":"2026-12-15T14:07:00.250000000Z","runners":[` + eventAlphaJSON + `],` +
	`"sink":{"name":"collector","asked":true,"answered":true,"day_key_busy":false,"host_cert":{"expires":"2027-01-14T00:00:00.000000000Z","days_left":29}},` +
	`"laptop":{"day_key":{"expires":"2026-12-16T09:00:00.000000000Z","days_left":0},"client_cert":{"expires":"2026-12-16T09:00:00.000000000Z","days_left":0}}}`

// eventRun is a run sent from another machine, running on alpha.
func eventRun() Run {
	return Run{
		Run:       ledger.Run{RunID: "r-0000000000000001", Runner: "alpha", State: StateRunning},
		Elsewhere: true,
		Live: &Live{
			Seen:        Time{time.Date(2026, 12, 15, 14, 6, 59, 850000000, time.UTC)},
			AgeSeconds:  0.4,
			MemoryBytes: 1048576,
			CPUSeconds:  12.5,
		},
	}
}

const eventRunJSON = `{"run_id":"r-0000000000000001","runner":"alpha","state":"running","elsewhere":true,` +
	`"live":{"seen":"2026-12-15T14:06:59.850000000Z","age_seconds":0.4,"memory_bytes":1048576,"cpu_seconds":12.5}}`

func TestEventsMarshalAsWritten(t *testing.T) {
	health, alpha, bravo, run := eventHealth(), eventAlpha(), eventBravo(), eventRun()
	for _, c := range []struct {
		name  string
		event Event
		want  string
	}{
		{"snapshot", Event{Type: EventSnapshot, Time: Time{eventTime}, Health: &health},
			`{"type":"snapshot","time":"2026-12-15T14:07:00.250000000Z","health":` + eventHealthJSON + `}`},
		{"runner up", Event{Type: EventRunner, Time: Time{eventTime}, Runner: &alpha},
			`{"type":"runner","time":"2026-12-15T14:07:00.250000000Z","runner":` + eventAlphaJSON + `}`},
		{"runner quiet", Event{Type: EventRunner, Time: Time{eventTime}, Runner: &bravo},
			`{"type":"runner","time":"2026-12-15T14:07:00.250000000Z","runner":` + eventBravoJSON + `}`},
		{"run", Event{Type: EventRun, Time: Time{eventTime}, Run: &run},
			`{"type":"run","time":"2026-12-15T14:07:00.250000000Z","run":` + eventRunJSON + `}`},
		{"disconnected", Event{Type: EventDisconnected, Time: Time{eventTime}, Error: "the laptop has no sink"},
			`{"type":"disconnected","time":"2026-12-15T14:07:00.250000000Z","error":"the laptop has no sink"}`},
		{"connected", Event{Type: EventConnected, Time: Time{eventTime}},
			`{"type":"connected","time":"2026-12-15T14:07:00.250000000Z"}`},
	} {
		t.Run(c.name, func(t *testing.T) {
			b, err := json.Marshal(c.event)
			if err != nil {
				t.Fatal(err)
			}
			if string(b) != c.want {
				t.Errorf("marshalled\n got %s\nwant %s", b, c.want)
			}
		})
	}
}

func TestEventObjectsAreTheReferenceShapes(t *testing.T) {
	health, alpha, run := eventHealth(), eventAlpha(), eventRun()
	for _, c := range []struct {
		event  Event
		member string
		object any
	}{
		{Event{Type: EventSnapshot, Time: Time{eventTime}, Health: &health}, "health", health},
		{Event{Type: EventRunner, Time: Time{eventTime}, Runner: &alpha}, "runner", alpha},
		{Event{Type: EventRun, Time: Time{eventTime}, Run: &run}, "run", run},
	} {
		b, err := json.Marshal(c.event)
		if err != nil {
			t.Fatal(err)
		}
		var members map[string]json.RawMessage
		if err := json.Unmarshal(b, &members); err != nil {
			t.Fatal(err)
		}
		want, err := json.Marshal(c.object)
		if err != nil {
			t.Fatal(err)
		}
		if got := string(members[c.member]); got != string(want) {
			t.Errorf("%s event's %s is\n %s\nwant %s", c.event.Type, c.member, got, want)
		}
	}
}

func TestQuietAfterAgrees(t *testing.T) {
	if QuietAfter != sinkquery.QuietAfter {
		t.Errorf("hoard.QuietAfter %v, sinkquery.QuietAfter %v", QuietAfter, sinkquery.QuietAfter)
	}
}

// The fake's follow is frozen after this task, so its behaviour is pinned
// here: no follow is no sink; followWith sends its lines in order, then
// holds the stream until ctx ends.
func TestFakeFollow(t *testing.T) {
	if err := (&fakeLaptop{}).FollowSink(t.Context(), func([]byte) error { return nil }); err != ErrNoSink {
		t.Errorf("no follow gave %v, want ErrNoSink", err)
	}
	f := &fakeLaptop{follow: followWith(
		sinkquery.FollowLine{Type: sinkquery.FollowRunnerQuiet, Quiet: &sinkquery.RunnerQuiet{Runner: "bravo", LastHeartbeat: sinkquery.Time{Time: time.Unix(0, 1765807560000000000).UTC()}}},
		sinkquery.FollowLine{Type: "later"},
	)}
	ctx, cancel := context.WithCancel(t.Context())
	var got []string
	err := f.FollowSink(ctx, func(b []byte) error {
		got = append(got, string(b))
		if len(got) == 2 {
			cancel()
		}
		return nil
	})
	if err != context.Canceled {
		t.Errorf("FollowSink gave %v, want context.Canceled", err)
	}
	want := []string{`{"type":"runner_quiet","runner_quiet":{"runner":"bravo","last_heartbeat":1765807560000000000}}`, `{"type":"later"}`}
	if !slices.Equal(got, want) {
		t.Errorf("lines\n got %q\nwant %q", got, want)
	}
	stop := errors.New("stop")
	if err := (&fakeLaptop{follow: followWith(sinkquery.FollowLine{Type: "later"})}).FollowSink(t.Context(), func([]byte) error { return stop }); err != stop {
		t.Errorf("a line's error gave %v, want it back", err)
	}
}
