// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package sink

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"math"
	"net"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"allmyram.org/internal/crilog"
	"allmyram.org/internal/hostmetrics"
	"allmyram.org/internal/sinkquery"
	"allmyram.org/internal/telemetry"
)

// hubClock is a clock the test sets while the hub reads it.
type hubClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *hubClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *hubClock) set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = t
}

// hubStart is when every fixed-clock hub starts.
var hubStart = time.Date(2026, 12, 15, 9, 0, 0, 123456789, time.UTC)

// hubWorld is a hub on a fixed clock and a store that feeds it.
type hubWorld struct {
	t     *testing.T
	hub   *Hub
	clock *hubClock
	store testStore
}

func newHubWorld(t *testing.T, o HubOptions) *hubWorld {
	t.Helper()
	c := &hubClock{t: hubStart}
	if o.Now == nil {
		o.Now = c.now
	}
	h := NewHub(o)
	return &hubWorld{t: t, hub: h, clock: c, store: openWith(t, StoreOptions{Hub: h})}
}

func (w *hubWorld) heartbeat(runner string, hbs ...telemetry.Heartbeat) {
	w.t.Helper()
	var body []byte
	for _, h := range hbs {
		body = append(body, telemetry.HeartbeatMetrics(telemetry.Resource{Runner: runner}, h)...)
	}
	must(w.t, w.store.Append(runner, "metrics", body))
}

func (w *hubWorld) runEnd(runner string, e telemetry.RunEnd) {
	w.t.Helper()
	must(w.t, w.store.Append(runner, "logs", telemetry.RunEndLog(telemetry.Resource{Runner: runner}, e)))
}

// follower is one Serve over a net.Pipe, read from the other end.
type follower struct {
	t      *testing.T
	conn   net.Conn
	r      *bufio.Reader
	cancel context.CancelFunc
	done   chan error
}

func follow(t *testing.T, h *Hub) *follower {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	server, client := net.Pipe()
	f := &follower{t: t, conn: client, r: bufio.NewReader(client), cancel: cancel, done: make(chan error, 1)}
	go func() { f.done <- h.Serve(ctx, server) }()
	t.Cleanup(func() {
		cancel()
		client.Close()
	})
	return f
}

// next reads the follower's next line, failing the test if none comes
// within two seconds.
func (f *follower) next() sinkquery.FollowLine {
	f.t.Helper()
	l, err := f.read(2 * time.Second)
	if err != nil {
		f.t.Fatalf("reading a follow line: %v", err)
	}
	return l
}

func (f *follower) read(within time.Duration) (sinkquery.FollowLine, error) {
	must(f.t, f.conn.SetReadDeadline(time.Now().Add(within)))
	b, err := f.r.ReadBytes('\n')
	if err != nil {
		return sinkquery.FollowLine{}, err
	}
	return sinkquery.DecodeFollowLine(b)
}

// none checks that no line comes within d.
func (f *follower) none(d time.Duration) {
	f.t.Helper()
	l, err := f.read(d)
	if err == nil {
		f.t.Fatalf("got a %s line %+v, want none", l.Type, l)
	}
	var ne net.Error
	if !errors.As(err, &ne) || !ne.Timeout() {
		f.t.Fatalf("reading: %v, want a timeout", err)
	}
}

// snapshot reads the follower's first line and checks it is a snapshot.
func (f *follower) snapshot() sinkquery.FollowLine {
	f.t.Helper()
	l := f.next()
	if l.Type != sinkquery.FollowSnapshot {
		f.t.Fatalf("first line is %q, want a snapshot", l.Type)
	}
	return l
}

func (f *follower) heartbeat() sinkquery.Heartbeat {
	f.t.Helper()
	l := f.next()
	if l.Type != sinkquery.FollowHeartbeat || l.Heartbeat == nil {
		f.t.Fatalf("line = %+v, want a heartbeat", l)
	}
	return *l.Heartbeat
}

// closed checks that Serve closed its end: a read gives EOF within two
// seconds. The read runs aside, since a pipe whose far end has closed
// refuses a read deadline.
func (f *follower) closed(who string) {
	f.t.Helper()
	read := make(chan error, 1)
	go func() {
		_, err := f.r.ReadByte()
		read <- err
	}()
	select {
	case err := <-read:
		if err != io.EOF {
			f.t.Errorf("reading %s: %v, want EOF", who, err)
		}
	case <-time.After(2 * time.Second):
		f.t.Errorf("reading %s: no EOF within 2 s; its writer is still open", who)
	}
}

func (f *follower) result(within time.Duration) error {
	f.t.Helper()
	select {
	case err := <-f.done:
		return err
	case <-time.After(within):
		f.t.Fatalf("Serve did not return within %v", within)
		return nil
	}
}

func runIDs(runs []sinkquery.HeartbeatRun) []string {
	ids := []string{}
	for _, r := range runs {
		ids = append(ids, r.RunID)
	}
	return ids
}

func TestHubSnapshotFirstThenHeartbeat(t *testing.T) {
	w := newHubWorld(t, HubOptions{})
	f := follow(t, w.hub)
	snap := f.snapshot()
	if snap.SinkStarted == nil || !snap.SinkStarted.Equal(hubStart) {
		t.Errorf("sink_started = %v, want %v", snap.SinkStarted, hubStart)
	}
	if snap.Time == nil || !snap.Time.Equal(hubStart) {
		t.Errorf("time = %v, want %v", snap.Time, hubStart)
	}
	if len(snap.Runners) != 0 {
		t.Errorf("runners = %+v, want none", snap.Runners)
	}

	at := time.Date(2026, 12, 15, 8, 59, 30, 987654321, time.UTC)
	h := hb(at, 40<<30)
	h.MemPressureSome, h.CPUPressureSome = 1.25, 2.5
	h.Runs = []telemetry.RunGauge{
		{RunID: runID(2), Memory: 256 << 20, CPU: 5 * time.Second},
		{RunID: runID(1), Memory: 512 << 20, CPU: 90500 * time.Millisecond},
	}
	received := hubStart.Add(3 * time.Second)
	w.clock.set(received)
	w.heartbeat("alpha", h)

	got := f.heartbeat()
	hoardable, available, idle, mem, cpu := int64(40<<30), int64(10<<30), 3.0, 1.25, 2.5
	want := sinkquery.Heartbeat{
		Runner: "alpha", Time: sinkquery.Time{Time: at}, Received: sinkquery.Time{Time: received},
		UptimeSeconds: 3600, HoardableBytes: &hoardable, AvailableForJobsBytes: &available, IdleCores: &idle,
		MemoryPressureSome: &mem, CPUPressureSome: &cpu,
		ActiveRuns: []sinkquery.HeartbeatRun{
			{RunID: runID(1), MemoryBytes: 512 << 20, CPUSeconds: 90.5},
			{RunID: runID(2), MemoryBytes: 256 << 20, CPUSeconds: 5},
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("heartbeat = %+v\nwant        %+v", got, want)
	}
}

func TestHubSnapshotHoldsTheLatestHeartbeatOfEachRunner(t *testing.T) {
	w := newHubWorld(t, HubOptions{})
	at := hubStart.Add(-time.Minute)
	w.heartbeat("alpha", hb(at, 1<<30))
	w.heartbeat("alpha", hb(at.Add(30*time.Second), 2<<30))
	w.heartbeat("bravo", hb(at.Add(10*time.Second), 3<<30))

	snap := follow(t, w.hub).snapshot()
	if len(snap.Runners) != 2 || snap.Runners[0].Runner != "alpha" || snap.Runners[1].Runner != "bravo" {
		t.Fatalf("runners = %+v, want alpha then bravo", snap.Runners)
	}
	if a := snap.Runners[0]; !a.Time.Equal(at.Add(30*time.Second)) || *a.HoardableBytes != 2<<30 {
		t.Errorf("alpha = %+v, want its newer heartbeat", a)
	}
}

func TestHubBacklogBatchGivesTheNewestHeartbeat(t *testing.T) {
	w := newHubWorld(t, HubOptions{})
	f := follow(t, w.hub)
	f.snapshot()
	at := hubStart.Add(-time.Minute)
	w.heartbeat("alpha", hb(at, 1<<30), hb(at.Add(30*time.Second), 2<<30))

	if got := f.heartbeat(); !got.Time.Equal(at.Add(30 * time.Second)) {
		t.Errorf("heartbeat at %v, want the newer, %v", got.Time, at.Add(30*time.Second))
	}
	f.none(100 * time.Millisecond)
}

func TestHubIgnoresAnOlderHeartbeat(t *testing.T) {
	w := newHubWorld(t, HubOptions{})
	f := follow(t, w.hub)
	f.snapshot()
	at := hubStart.Add(-time.Minute)
	w.heartbeat("alpha", hb(at, 2<<30))
	w.heartbeat("alpha", hb(at.Add(-30*time.Second), 1<<30))

	if got := f.heartbeat(); !got.Time.Equal(at) {
		t.Errorf("heartbeat at %v, want %v", got.Time, at)
	}
	f.none(100 * time.Millisecond)
	snap := follow(t, w.hub).snapshot()
	if len(snap.Runners) != 1 || !snap.Runners[0].Time.Equal(at) {
		t.Errorf("runners = %+v, want alpha's heartbeat at %v", snap.Runners, at)
	}
}

func TestHubHeartbeatFromAnOlderRunnerHasNullAvailableForJobs(t *testing.T) {
	w := newHubWorld(t, HubOptions{})
	f := follow(t, w.hub)
	f.snapshot()
	must(t, w.store.Append("alpha", "metrics", olderRunnerHeartbeat(t, "alpha", hb(hubStart, 40<<30))))

	got := f.heartbeat()
	if got.HoardableBytes == nil || *got.HoardableBytes != 40<<30 || got.AvailableForJobsBytes != nil {
		t.Errorf("heartbeat = %+v, want 40 GiB hoardable and no available_for_jobs_bytes", got)
	}
}

func TestHubHeartbeatWithoutHostHasNullHoardable(t *testing.T) {
	w := newHubWorld(t, HubOptions{})
	f := follow(t, w.hub)
	f.snapshot()
	w.heartbeat("alpha", telemetry.Heartbeat{At: hubStart, Uptime: time.Hour, NoHost: true})

	got := f.heartbeat()
	if got.HoardableBytes != nil || got.AvailableForJobsBytes != nil || got.IdleCores != nil || got.MemoryPressureSome != nil || got.CPUPressureSome != nil || got.MemoryPressureLevel != nil {
		t.Errorf("heartbeat = %+v, want no host readings", got)
	}
	if got.ActiveRuns == nil || len(got.ActiveRuns) != 0 {
		t.Errorf("active_runs = %#v, want []", got.ActiveRuns)
	}
}

// A Mac's heartbeat gives its pressure level as a word and no stall
// percentages; a level other than 1, 2 or 4 is no reading.
func TestHubHeartbeatPressureLevel(t *testing.T) {
	for _, c := range []struct {
		level hostmetrics.PressureLevel
		want  *string
	}{
		{hostmetrics.PressureNormal, ptr("normal")},
		{hostmetrics.PressureWarn, ptr("warn")},
		{hostmetrics.PressureCritical, ptr("critical")},
		{3, nil},
		{8, nil},
	} {
		w := newHubWorld(t, HubOptions{})
		f := follow(t, w.hub)
		f.snapshot()
		h := hb(hubStart, 1<<30)
		h.PressureLevel = c.level
		w.heartbeat("alpha", h)

		got := f.heartbeat()
		if !reflect.DeepEqual(got.MemoryPressureLevel, c.want) {
			t.Errorf("level %d: memory_pressure_level = %v, want %v", c.level, deref(got.MemoryPressureLevel), deref(c.want))
		}
		if got.MemoryPressureSome != nil || got.CPUPressureSome != nil {
			t.Errorf("level %d: pressure some = %v, %v; want null", c.level, got.MemoryPressureSome, got.CPUPressureSome)
		}
	}

	// Linux's heartbeat, with no level, gives the percentages and no level.
	w := newHubWorld(t, HubOptions{})
	f := follow(t, w.hub)
	f.snapshot()
	w.heartbeat("alpha", hb(hubStart, 1<<30))
	if got := f.heartbeat(); got.MemoryPressureLevel != nil || got.MemoryPressureSome == nil {
		t.Errorf("heartbeat = %+v, want memory_pressure_some and no memory_pressure_level", got)
	}
}

func ptr[T any](v T) *T { return &v }

func deref(s *string) string {
	if s == nil {
		return "<nil>"
	}
	return *s
}

// A heartbeat with no runs says so with an empty list, never null.
func TestHubHeartbeatLineListsNoRunsAsEmpty(t *testing.T) {
	w := newHubWorld(t, HubOptions{})
	f := follow(t, w.hub)
	f.snapshot()
	w.heartbeat("alpha", hb(hubStart, 1<<30))

	must(t, f.conn.SetReadDeadline(time.Now().Add(2*time.Second)))
	line, err := f.r.ReadString('\n')
	must(t, err)
	if !strings.Contains(line, `"active_runs":[]`) {
		t.Errorf("line = %s, want \"active_runs\":[]", line)
	}
}

func TestHubRunEnd(t *testing.T) {
	w := newHubWorld(t, HubOptions{})
	f := follow(t, w.hub)
	f.snapshot()
	t0 := hubStart.Add(-time.Hour).Add(7 * time.Nanosecond)
	one := telemetry.RunEnd{
		RunID: runID(1), Reason: "oom", ExitCode: 137,
		Created: t0, Finished: t0.Add(90 * time.Second),
		MemoryPeak: 3 << 30, MemoryLimit: 4 << 30,
		UsedGiBMinutes: 4.5, ReservedGiBMinutes: 6, CoreMinutes: 2.25,
		Discarded: &telemetry.DiscardedPeaks{Tmp: 5 << 20, Overlay: 7 << 20},
		Artifacts: &telemetry.ArtifactCounts{Files: 3, Bytes: 4096},
	}
	w.runEnd("alpha", one)

	l := f.next()
	if l.Type != sinkquery.FollowRunEnd || l.RunEnd == nil {
		t.Fatalf("line = %+v, want a run_end", l)
	}
	tmp, overlay, files, size := int64(5<<20), int64(7<<20), int64(3), int64(4096)
	want := sinkquery.RunEnd{
		Runner: "alpha", RunID: runID(1), Reason: "oom", ExitCode: 137,
		Created: rowTimep(one.Created), Finished: rowTimep(one.Finished),
		MemoryPeakBytes: 3 << 30, MemoryLimitBytes: 4 << 30,
		UsedGiBMinutes: 4.5, ReservedGiBMinutes: 6, CoreMinutes: 2.25,
		TmpPeakBytes: &tmp, OverlayPeakBytes: &overlay,
		ArtifactFiles: &files, ArtifactBytes: &size,
	}
	if !reflect.DeepEqual(*l.RunEnd, want) {
		t.Errorf("run_end = %+v\nwant      %+v", *l.RunEnd, want)
	}

	noCreated := runEnd(2, t0)
	noCreated.Created = time.Time{}
	w.runEnd("bravo", noCreated)
	l = f.next()
	if l.RunEnd == nil || l.RunEnd.Runner != "bravo" || l.RunEnd.Created != nil || l.RunEnd.Finished == nil ||
		!l.RunEnd.Finished.Equal(t0) || l.RunEnd.TmpPeakBytes != nil || l.RunEnd.OverlayPeakBytes != nil ||
		l.RunEnd.ArtifactFiles != nil || l.RunEnd.ArtifactBytes != nil {
		t.Errorf("run_end = %+v, want bravo's with no created, finished %v and no peaks", l.RunEnd, t0)
	}
}

func TestHubIgnoresJobOutput(t *testing.T) {
	w := newHubWorld(t, HubOptions{})
	f := follow(t, w.hub)
	f.snapshot()
	must(t, w.store.Append("alpha", "logs", telemetry.JobOutputLog(telemetry.Resource{Runner: "alpha"}, runID(1),
		crilog.Frame{Stream: "stdout", Data: []byte("allmyram.run.end\n")}, hubStart)))
	f.none(100 * time.Millisecond)
}

// A run that ended leaves its runner's reading, and a heartbeat that still
// lists it within 120 seconds of the end does not bring it back.
func TestHubDropsARunThatEndedFromLaterHeartbeats(t *testing.T) {
	w := newHubWorld(t, HubOptions{})
	at := hubStart.Add(-time.Minute)
	h := hb(at, 1<<30)
	h.Runs = []telemetry.RunGauge{{RunID: runID(1), Memory: 1 << 20}, {RunID: runID(2), Memory: 2 << 20}}
	w.heartbeat("alpha", h)
	w.runEnd("alpha", runEnd(1, at.Add(time.Second)))

	snap := follow(t, w.hub).snapshot()
	if got := runIDs(snap.Runners[0].ActiveRuns); !reflect.DeepEqual(got, []string{runID(2)}) {
		t.Errorf("snapshot's active runs = %v, want run 2 alone", got)
	}

	f := follow(t, w.hub)
	f.snapshot()
	w.clock.set(hubStart.Add(119 * time.Second))
	h.At = at.Add(30 * time.Second)
	w.heartbeat("alpha", h)
	if got := runIDs(f.heartbeat().ActiveRuns); !reflect.DeepEqual(got, []string{runID(2)}) {
		t.Errorf("heartbeat's active runs within 120 s of the end = %v, want run 2 alone", got)
	}

	w.clock.set(hubStart.Add(121 * time.Second))
	h.At = at.Add(60 * time.Second)
	w.heartbeat("alpha", h)
	if got := runIDs(f.heartbeat().ActiveRuns); !reflect.DeepEqual(got, []string{runID(1), runID(2)}) {
		t.Errorf("heartbeat's active runs after 120 s = %v, want runs 1 and 2", got)
	}
}

// The hub and the queries read the same batches the same way.
func TestHubMatchesTheQueries(t *testing.T) {
	d := newTelemetryDir(t)
	h := NewHub(HubOptions{})
	d.testStore = openWith(t, StoreOptions{Hub: h})
	q := d.querier() // skips without DuckDB
	f := follow(t, h)
	f.snapshot()

	latest := time.Now().UTC().Add(-10 * time.Second)
	earlier := hb(latest.Add(-time.Minute), 1<<30)
	earlier.Runs = []telemetry.RunGauge{{RunID: runID(3), Memory: 3 << 20, CPU: time.Second}}
	d.heartbeat("alpha", earlier)
	a := hb(latest, 40<<30)
	a.MemPressureSome, a.CPUPressureSome, a.IdleCores = 1.25, 0.5, 2.75
	a.Runs = []telemetry.RunGauge{
		{RunID: runID(1), Memory: 512 << 20, CPU: 90500 * time.Millisecond},
		{RunID: runID(2), Memory: 256 << 20, CPU: 5 * time.Second},
	}
	d.heartbeat("alpha", a)
	d.heartbeat("bravo", telemetry.Heartbeat{At: latest.Add(-time.Second), Uptime: time.Minute, NoHost: true})
	mac := hb(latest.Add(-2*time.Second), 6<<30)
	mac.PressureLevel = hostmetrics.PressureWarn
	d.heartbeat("charlie", mac)
	// A latest heartbeat with no idle-cores reading after one with it.
	d.heartbeat("delta", hb(latest.Add(-time.Minute), 4<<30))
	noIdle := hb(latest.Add(-3*time.Second), 4<<30)
	noIdle.IdleCores, noIdle.NoIdleCores = 0, true
	d.heartbeat("delta", noIdle)
	two := runEnd(2, latest.Add(time.Second))
	two.Discarded = &telemetry.DiscardedPeaks{Tmp: 1, Overlay: 2}
	d.runEnd("alpha", two)
	three := runEnd(3, latest.Add(2*time.Second))
	three.Created = time.Time{}
	d.runEnd("alpha", three)

	var ends []sinkquery.RunEnd
	for range 8 { // six heartbeats and two run ends
		if l := f.next(); l.Type == sinkquery.FollowRunEnd {
			ends = append(ends, *l.RunEnd)
		}
	}
	snap := follow(t, h).snapshot()

	runners := query[sinkquery.Runner](t, q, sinkquery.Request{Name: sinkquery.Runners})
	if len(runners) != len(snap.Runners) {
		t.Fatalf("runners query = %+v\nhub's snapshot = %+v", runners, snap.Runners)
	}
	var wantActive []sinkquery.ActiveRun
	for i, r := range runners {
		hb := snap.Runners[i]
		got := sinkquery.Runner{
			Runner: hb.Runner, LastHeartbeat: hb.Time, AgeSeconds: r.AgeSeconds, UptimeSeconds: hb.UptimeSeconds,
			HoardableBytes: hb.HoardableBytes, AvailableForJobsBytes: hb.AvailableForJobsBytes, IdleCores: hb.IdleCores,
			MemoryPressureSome: hb.MemoryPressureSome, CPUPressureSome: hb.CPUPressureSome,
			MemoryPressureLevel: hb.MemoryPressureLevel,
		}
		if !reflect.DeepEqual(got, r) {
			t.Errorf("hub's %s = %+v\nquery's    %+v", hb.Runner, got, r)
		}
		if hb.Runner == "delta" && r.IdleCores != nil {
			t.Errorf("delta's idle_cores = %v, want null", *r.IdleCores)
		}
		for _, run := range hb.ActiveRuns {
			wantActive = append(wantActive, sinkquery.ActiveRun{
				Runner: hb.Runner, RunID: run.RunID, Seen: hb.Time, MemoryBytes: run.MemoryBytes, CPUSeconds: run.CPUSeconds})
		}
	}
	active := query[sinkquery.ActiveRun](t, q, sinkquery.Request{Name: sinkquery.Active})
	for i := range active {
		active[i].AgeSeconds = 0
	}
	if !reflect.DeepEqual(active, wantActive) {
		t.Errorf("active query = %+v\nhub's         %+v", active, wantActive)
	}
	runs := query[sinkquery.RunEnd](t, q, sinkquery.Request{Name: sinkquery.Runs, RunIDs: []string{runID(2), runID(3)}})
	if !reflect.DeepEqual(runs, ends) {
		t.Errorf("runs query = %+v\nhub's       %+v", runs, ends)
	}
}

func TestHubRunnerQuiet(t *testing.T) {
	h := NewHub(HubOptions{QuietAfter: 100 * time.Millisecond})
	s := openWith(t, StoreOptions{Hub: h})
	ctx, cancel := context.WithCancel(context.Background())
	ran := make(chan struct{})
	go func() {
		defer close(ran)
		h.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-ran
	})
	f := follow(t, h)
	f.snapshot()

	for i := range 2 {
		at := time.Now().UTC().Add(-time.Second)
		must(t, s.Append("alpha", "metrics", telemetry.HeartbeatMetrics(telemetry.Resource{Runner: "alpha"}, hb(at, 1<<30))))
		sent := time.Now()
		got := f.heartbeat()
		if !got.Time.Equal(at) {
			t.Fatalf("heartbeat %d at %v, want %v", i, got.Time, at)
		}
		l := f.next()
		if l.Type != sinkquery.FollowRunnerQuiet || l.Quiet == nil {
			t.Fatalf("line = %+v, want runner_quiet", l)
		}
		// The sink's own clock as it sent the line: QuietAfter or more after
		// the heartbeat was received.
		if l.Time == nil || l.Time.Sub(got.Received.Time) < 100*time.Millisecond {
			t.Errorf("runner_quiet's time = %v, want 100 ms or more after received, %v", l.Time, got.Received)
		}
		if waited := time.Since(sent); waited > 500*time.Millisecond {
			t.Errorf("runner_quiet came %v after the heartbeat, want within 500 ms", waited)
		}
		if l.Quiet.Runner != "alpha" || !l.Quiet.LastHeartbeat.Equal(at) {
			t.Errorf("runner_quiet = %+v, want alpha's with last_heartbeat %v", *l.Quiet, at)
		}
		f.none(300 * time.Millisecond)
	}
}

// A heartbeat older than the one kept still shows the runner is alive, so it
// puts off runner_quiet.
func TestHubOlderHeartbeatPutsOffQuiet(t *testing.T) {
	h := NewHub(HubOptions{QuietAfter: 300 * time.Millisecond})
	s := openWith(t, StoreOptions{Hub: h})
	ctx, cancel := context.WithCancel(context.Background())
	ran := make(chan struct{})
	go func() {
		defer close(ran)
		h.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-ran
	})
	f := follow(t, h)
	f.snapshot()
	at := time.Now().UTC()
	beat := func(at time.Time) {
		must(t, s.Append("alpha", "metrics", telemetry.HeartbeatMetrics(telemetry.Resource{Runner: "alpha"}, hb(at, 1<<30))))
	}
	beat(at)
	f.heartbeat()
	time.Sleep(200 * time.Millisecond)
	beat(at.Add(-time.Minute))
	older := time.Now()
	l := f.next()
	if l.Type != sinkquery.FollowRunnerQuiet {
		t.Fatalf("line = %+v, want runner_quiet", l)
	}
	if waited := time.Since(older); waited < 250*time.Millisecond {
		t.Errorf("runner_quiet came %v after the older heartbeat, want about 300 ms", waited)
	}
	if !l.Quiet.LastHeartbeat.Equal(at) {
		t.Errorf("last_heartbeat = %v, want the kept one, %v", l.Quiet.LastHeartbeat, at)
	}
}

func TestHubRefusesTheNinthFollower(t *testing.T) {
	w := newHubWorld(t, HubOptions{})
	var fs []*follower
	for range sinkquery.MaxFollowers {
		f := follow(t, w.hub)
		f.snapshot()
		fs = append(fs, f)
	}
	ninth := follow(t, w.hub)
	if err := ninth.result(time.Second); !errors.Is(err, sinkquery.ErrTooManyFollowers) {
		t.Fatalf("ninth Serve = %v, want ErrTooManyFollowers", err)
	}

	fs[0].cancel()
	if err := fs[0].result(2 * time.Second); err != nil {
		t.Fatalf("Serve after its context ended = %v, want nil", err)
	}
	fs[0].closed("a follower whose context ended")
	follow(t, w.hub).snapshot()
}

// appendHeartbeats appends n heartbeats for alpha, each under 1 s and all
// under 2 s, or 10 s under the race detector: there 1000 appends take about
// 2 s on their own.
func appendHeartbeats(t *testing.T, s testStore, from time.Time, n int) {
	t.Helper()
	allowed := 5 * time.Second
	if raceDetector {
		allowed = 10 * time.Second
	}
	begun := time.Now()
	for i := range n {
		b := telemetry.HeartbeatMetrics(telemetry.Resource{Runner: "alpha"}, hb(from.Add(time.Duration(i)*time.Second), 1<<30))
		// A store that waited on a follower's writer would block for good,
		// so each append runs apart and the test fails at 1 s rather than
		// hanging; 1 s still allows a slow disk write. An append left
		// blocked is left behind: the test has failed.
		type result struct {
			err  error
			took time.Duration // timed by the append's own goroutine
		}
		start := time.Now()
		appended := make(chan result, 1)
		go func() {
			err := s.Append("alpha", "metrics", b)
			appended <- result{err, time.Since(start)}
		}()
		var r result
		select {
		case r = <-appended:
		case <-time.After(time.Second):
			select {
			case r = <-appended: // came in time, but this goroutine was late
			default:
				t.Fatalf("append %d did not return within 1 s", i)
			}
		}
		must(t, r.err)
		if r.took > time.Second {
			t.Fatalf("append %d took %v, want under 1 s", i, r.took)
		}
	}
	if took := time.Since(begun); took > allowed {
		t.Errorf("%d appends took %v, want under %v", n, took, allowed)
	}
}

func TestAppendNeverWaitsForAFollower(t *testing.T) {
	w := newHubWorld(t, HubOptions{})
	stuck := follow(t, w.hub) // never read
	from := hubStart.Add(-time.Hour)
	appendHeartbeats(t, w.store, from, 1000)

	if err := stuck.result(2 * time.Second); !errors.Is(err, sinkquery.ErrFellBehind) {
		t.Fatalf("Serve = %v, want ErrFellBehind", err)
	}
	stuck.closed("the dropped follower")

	f := follow(t, w.hub)
	snap := f.snapshot()
	if len(snap.Runners) != 1 || !snap.Runners[0].Time.Equal(from.Add(999*time.Second)) {
		t.Fatalf("snapshot runners = %+v, want alpha's 1000th heartbeat", snap.Runners)
	}
	more := from.Add(1000 * time.Second)
	appendHeartbeats(t, w.store, more, 20)
	for i := range 20 {
		if got := f.heartbeat(); !got.Time.Equal(more.Add(time.Duration(i) * time.Second)) {
			t.Fatalf("heartbeat %d at %v, want %v", i, got.Time, more.Add(time.Duration(i)*time.Second))
		}
	}
}

// stuckWriter's Write and Close block until release is closed.
type stuckWriter struct{ release chan struct{} }

func (s stuckWriter) Write(p []byte) (int, error) {
	<-s.release
	return 0, io.ErrClosedPipe
}

func (s stuckWriter) Close() error {
	<-s.release
	return nil
}

// A follower whose writer never returns, not even from Close, still never
// makes the store wait, and its place is given up.
func TestAppendNeverWaitsForAWriterThatNeverReturns(t *testing.T) {
	w := newHubWorld(t, HubOptions{MaxFollowers: 1})
	release := make(chan struct{})
	served := make(chan error, 1)
	go func() { served <- w.hub.Serve(context.Background(), stuckWriter{release}) }()
	t.Cleanup(func() {
		close(release)
		// Bounded: an append left blocked holds the hub, and Serve with it.
		select {
		case err := <-served:
			if !errors.Is(err, sinkquery.ErrFellBehind) {
				t.Errorf("Serve = %v, want ErrFellBehind", err)
			}
		case <-time.After(2 * time.Second):
			t.Error("Serve did not return within 2 s of its writer's release")
		}
	})

	for w.hub.followerCount() == 0 {
		time.Sleep(time.Millisecond)
	}
	appendHeartbeats(t, w.store, hubStart.Add(-time.Hour), 1000)
	follow(t, w.hub).snapshot()
}

func TestHubLinesAreOneJSONObjectALine(t *testing.T) {
	w := newHubWorld(t, HubOptions{})
	f := follow(t, w.hub)
	for i := range 2 {
		must(t, f.conn.SetReadDeadline(time.Now().Add(2*time.Second)))
		line, err := f.r.ReadBytes('\n')
		must(t, err)
		var v map[string]any
		if err := json.Unmarshal(line, &v); err != nil {
			t.Errorf("line %q: %v", line, err)
		}
		if i == 0 {
			w.heartbeat("alpha", hb(hubStart, 1<<30))
		}
	}
}

// A reading that is no number, which JSON cannot carry, is no reading: the
// heartbeat still goes out, and later snapshots still can be written.
func TestHubHeartbeatWithReadingsThatAreNoNumber(t *testing.T) {
	w := newHubWorld(t, HubOptions{})
	f := follow(t, w.hub)
	f.snapshot()
	h := hb(hubStart, 1<<30)
	h.IdleCores, h.MemPressureSome, h.CPUPressureSome = math.NaN(), math.Inf(1), 0.5
	h.Runs = []telemetry.RunGauge{{RunID: runID(1), Memory: 1 << 20}}
	w.heartbeat("alpha", h)

	got := f.heartbeat()
	if got.IdleCores != nil || got.MemoryPressureSome != nil || got.CPUPressureSome == nil || *got.CPUPressureSome != 0.5 {
		t.Errorf("heartbeat = %+v, want no idle cores or memory pressure, and CPU pressure 0.5", got)
	}
	if snap := follow(t, w.hub).snapshot(); len(snap.Runners) != 1 {
		t.Errorf("snapshot runners = %+v, want alpha", snap.Runners)
	}
}

// A run ID is the run's under whichever runner lists it, as the active
// query has it: its end takes it out of every runner's reading.
func TestHubRunEndTakesTheRunFromEveryRunner(t *testing.T) {
	w := newHubWorld(t, HubOptions{})
	h := hb(hubStart, 1<<30)
	h.Runs = []telemetry.RunGauge{{RunID: runID(1), Memory: 1 << 20}}
	w.heartbeat("alpha", h)
	w.runEnd("bravo", runEnd(1, hubStart))

	snap := follow(t, w.hub).snapshot()
	if len(snap.Runners) != 1 || len(snap.Runners[0].ActiveRuns) != 0 {
		t.Errorf("snapshot runners = %+v, want alpha with no runs", snap.Runners)
	}
}

// writeStuckWriter's Write blocks until release is closed; its Close
// returns at once without ending that Write.
type writeStuckWriter struct{ release chan struct{} }

func (s writeStuckWriter) Write(p []byte) (int, error) {
	<-s.release
	return 0, io.ErrClosedPipe
}

func (s writeStuckWriter) Close() error { return nil }

// A follower that leaves gives up its place at once, even when its writer's
// Close leaves a Write blocked.
func TestHubFreesThePlaceOfAFollowerWhoseWriteStaysStuck(t *testing.T) {
	w := newHubWorld(t, HubOptions{})
	for range sinkquery.MaxFollowers - 1 {
		follow(t, w.hub).snapshot()
	}
	release := make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- w.hub.Serve(ctx, writeStuckWriter{release}) }()
	t.Cleanup(func() {
		close(release)
		if err := <-served; err != nil {
			t.Errorf("Serve = %v, want nil", err)
		}
	})
	for w.hub.followerCount() < sinkquery.MaxFollowers {
		time.Sleep(time.Millisecond)
	}
	cancel()

	deadline := time.Now().Add(2 * time.Second)
	for w.hub.followerCount() == sinkquery.MaxFollowers {
		if time.Now().After(deadline) {
			t.Fatal("the follower that left still holds its place after 2 s")
		}
		time.Sleep(time.Millisecond)
	}
	follow(t, w.hub).snapshot()
}

// A line that cannot be written as JSON is skipped and logged once for its
// type; the store's append still succeeds and the followers carry on.
func TestHubSkipsALineItCannotMarshal(t *testing.T) {
	var logged bytes.Buffer
	w := newHubWorld(t, HubOptions{Log: slog.New(slog.NewTextHandler(&logged, nil))})
	f := follow(t, w.hub)
	f.snapshot()
	real := marshalFollowLine
	t.Cleanup(func() { marshalFollowLine = real })
	marshalFollowLine = func(l sinkquery.FollowLine) ([]byte, error) {
		if l.Type == sinkquery.FollowHeartbeat || l.Type == sinkquery.FollowSnapshot {
			return nil, errors.New("cannot")
		}
		return real(l)
	}

	w.heartbeat("alpha", hb(hubStart, 1<<30))
	w.heartbeat("alpha", hb(hubStart.Add(time.Second), 1<<30))
	w.runEnd("alpha", runEnd(1, hubStart))
	if l := f.next(); l.Type != sinkquery.FollowRunEnd {
		t.Errorf("line = %+v, want the run_end, the heartbeats skipped", l)
	}
	failed := follow(t, w.hub)
	if err := failed.result(time.Second); err == nil || !strings.Contains(err.Error(), "cannot") {
		t.Errorf("Serve with a snapshot it cannot marshal = %v, want the error", err)
	}
	failed.closed("the follower that got no snapshot")
	if n := strings.Count(logged.String(), "type=heartbeat"); n != 1 {
		t.Errorf("log has %d lines for heartbeat, want 1:\n%s", n, logged.String())
	}
	if w.hub.followerCount() != 1 {
		t.Errorf("followers = %d, want the first alone", w.hub.followerCount())
	}
}
