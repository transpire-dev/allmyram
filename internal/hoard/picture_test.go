// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package hoard

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"allmyram.org/internal/ledger"
	"allmyram.org/internal/owner"
	"allmyram.org/internal/sinkquery"
)

// The picture tests' sink clock: an hour behind the laptop's testNow, so a
// test that mixes the two clocks up sees runners and runs in the wrong
// state.
var sinkNow = testNow.Add(-time.Hour)

// pictureEx is the laptop's files for the picture tests: healthInfo's
// runners and sinks, alpha's and collector's host certificates ending in 30
// days.
func pictureEx() owner.Expiries {
	ends := testNow.Add(30 * 24 * time.Hour)
	return healthInfo(map[string]time.Time{"alpha": ends, "collector": ends}, testNow.Add(10*time.Hour), testNow.Add(10*time.Hour))
}

// beat is a heartbeat from runner at the sink clock's at, received at once,
// listing runs.
func beat(runner string, at time.Time, runs ...sinkquery.HeartbeatRun) sinkquery.Heartbeat {
	if runs == nil {
		runs = []sinkquery.HeartbeatRun{}
	}
	return sinkquery.Heartbeat{
		Runner: runner, Time: sinkquery.Time{Time: at}, Received: sinkquery.Time{Time: at},
		UptimeSeconds: 3600, HoardableBytes: int64p(8 << 30), AvailableForJobsBytes: int64p(2 << 30), ActiveRuns: runs,
	}
}

func hbRun(runID string) sinkquery.HeartbeatRun {
	return sinkquery.HeartbeatRun{RunID: runID, MemoryBytes: 1 << 20, CPUSeconds: 12.5}
}

// snapshotLine is a snapshot sent at the sink clock's at, from a sink that
// started listening at started.
func snapshotLine(at, started time.Time, runners ...sinkquery.Heartbeat) sinkquery.FollowLine {
	return sinkquery.FollowLine{Type: sinkquery.FollowSnapshot, Time: rowTimep(at), SinkStarted: rowTimep(started), Runners: runners}
}

func heartbeatLine(hb sinkquery.Heartbeat) sinkquery.FollowLine {
	return sinkquery.FollowLine{Type: sinkquery.FollowHeartbeat, Heartbeat: &hb}
}

func runEndLine(e sinkquery.RunEnd) sinkquery.FollowLine {
	return sinkquery.FollowLine{Type: sinkquery.FollowRunEnd, RunEnd: &e}
}

// sinkEnd is the sink's ending of runID on alpha, created at created and
// finished ten minutes later.
func sinkEnd(runID string, created time.Time) sinkquery.RunEnd {
	return sinkquery.RunEnd{
		Runner: "alpha", RunID: runID, Reason: "Completed", Created: rowTimep(created), Finished: rowTimep(created.Add(10 * time.Minute)),
		MemoryPeakBytes: 3 << 20, MemoryLimitBytes: 1 << 30, UsedGiBMinutes: 1, ReservedGiBMinutes: 10, CoreMinutes: 2,
	}
}

// newTestPicture is a picture of pictureEx with the sink collector over
// lines, every run ID in them known, and the ledger read whole.
func newTestPicture(lines ...ledger.Line) *picture {
	known := map[string]bool{}
	for _, l := range lines {
		if l.RunID != "" {
			known[l.RunID] = true
		}
	}
	p := newPicture(pictureEx(), "collector", lines, known, true)
	p.clock = func() time.Time { return testNow }
	return p
}

// eventsOf is the types of events and, for runner and run events, the name
// or identity and state, one string each.
func eventsOf(events []Event) []string {
	var out []string
	for _, e := range events {
		switch e.Type {
		case EventRunner:
			out = append(out, fmt.Sprintf("runner %s %s", e.Runner.Name, e.Runner.State))
		case EventRun:
			id := e.Run.Key
			if id == "" {
				id = e.Run.RunID
			}
			out = append(out, fmt.Sprintf("run %s %s", id, e.Run.State))
		default:
			out = append(out, e.Type)
		}
	}
	return out
}

func checkEvents(t *testing.T, events []Event, want ...string) {
	t.Helper()
	if got := eventsOf(events); !slices.Equal(got, want) {
		t.Errorf("events = %q; want %q", got, want)
	}
}

// followLine gives p l and fails the test on anything to save, or to ask
// about after a line other than a snapshot.
func followLine(t *testing.T, p *picture, l sinkquery.FollowLine, now time.Time) []Event {
	t.Helper()
	events, save, ask := p.follow(l, now)
	if len(save) != 0 || len(ask) != 0 && l.Type != sinkquery.FollowSnapshot {
		t.Fatalf("following a %s line saves %+v and asks about %v; want neither", l.Type, save, ask)
	}
	return events
}

// readLedger gives p lines the ledger gained and fails the test on
// anything to save.
func readLedger(t *testing.T, p *picture, lines []ledger.Line, now time.Time) []Event {
	t.Helper()
	events, save := p.ledgerLines(lines, now)
	if len(save) != 0 {
		t.Fatalf("reading %d ledger lines saves %+v; want nothing", len(lines), save)
	}
	return events
}

func runEvent(t *testing.T, events []Event, id string) Run {
	t.Helper()
	for _, e := range events {
		if e.Type == EventRun && (e.Run.Key == id || e.Run.Key == "" && e.Run.RunID == id) {
			return *e.Run
		}
	}
	t.Fatalf("no run event for %s in %q", id, eventsOf(events))
	return Run{}
}

func runnerEvent(t *testing.T, events []Event, name string) RunnerHealth {
	t.Helper()
	for _, e := range events {
		if e.Type == EventRunner && e.Runner.Name == name {
			return *e.Runner
		}
	}
	t.Fatalf("no runner event for %s in %q", name, eventsOf(events))
	return RunnerHealth{}
}

func TestPictureSnapshotIsHealth(t *testing.T) {
	alpha := beat("alpha", sinkNow.Add(-10*time.Second), hbRun(rid(1)))
	p := newTestPicture()
	events := followLine(t, p, snapshotLine(sinkNow, sinkNow.Add(-time.Hour), alpha), testNow)
	if len(events) == 0 || events[0].Type != EventSnapshot {
		t.Fatalf("events = %q; want a snapshot first", eventsOf(events))
	}
	if !events[0].Time.Equal(testNow) {
		t.Errorf("snapshot time = %v; want the laptop's %v", events[0].Time, testNow)
	}

	// The same as the sink's runners and active queries give it.
	rows := []sinkquery.Runner{{Runner: "alpha", LastHeartbeat: alpha.Time, AgeSeconds: 10, UptimeSeconds: 3600, HoardableBytes: int64p(8 << 30), AvailableForJobsBytes: int64p(2 << 30)}}
	active := []sinkquery.ActiveRun{{Runner: "alpha", RunID: rid(1), Seen: alpha.Time, AgeSeconds: 10, MemoryBytes: 1 << 20, CPUSeconds: 12.5}}
	f := &fakeLaptop{sink: "collector", expiries: pictureEx(), answer: sinkAnswers(t, rows, active)}
	want, err := newTestHoard(t, f, testNow).Health(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// The stream's health gives no notes: see Health.Notes.
	want.Notes = nil
	if got, want := mustJSON(t, events[0].Health), mustJSON(t, want); got != want {
		t.Errorf("snapshot's health =\n%s\nwant Health's\n%s", got, want)
	}
	if got := runnerByName(t, *events[0].Health, "bravo").State; got != RunnerQuiet {
		t.Errorf("bravo is %q; want quiet", got)
	}
	if _, ok := p.settleDue(); ok {
		t.Error("an old sink leaves a settle due")
	}
}

// The picture's runner rows carry each heartbeat's pressure readings as
// the sink's runners query gives them: a Mac's level, a Linux runner's
// percentages.
func TestPictureRowsCarryThePressureReadings(t *testing.T) {
	mac := beat("alpha", sinkNow.Add(-10*time.Second))
	warn := "warn"
	mac.MemoryPressureLevel = &warn
	linux := beat("bravo", sinkNow.Add(-10*time.Second))
	mem, cpu := 1.5, 0.25
	linux.MemoryPressureSome, linux.CPUPressureSome = &mem, &cpu
	p := newTestPicture()
	followLine(t, p, snapshotLine(sinkNow, sinkNow.Add(-time.Hour), mac, linux), testNow)

	rows, _ := p.sinkRows()
	if len(rows) != 2 {
		t.Fatalf("rows = %+v; want alpha and bravo", rows)
	}
	if a := rows[0]; a.MemoryPressureLevel == nil || *a.MemoryPressureLevel != "warn" || a.MemoryPressureSome != nil {
		t.Errorf("alpha = %+v; want level warn and no percentage", a)
	}
	if b := rows[1]; b.MemoryPressureLevel != nil || b.MemoryPressureSome == nil || *b.MemoryPressureSome != 1.5 ||
		b.CPUPressureSome == nil || *b.CPUPressureSome != 0.25 {
		t.Errorf("bravo = %+v; want percentages 1.5 and 0.25 and no level", b)
	}
}

func TestPictureYoungSinkLeavesUnheardRunnersNull(t *testing.T) {
	p := newTestPicture()
	events := followLine(t, p, snapshotLine(sinkNow, sinkNow.Add(-10*time.Second), beat("alpha", sinkNow)), testNow)
	hl := events[0].Health
	if got := runnerByName(t, *hl, "bravo").State; got != "" {
		t.Errorf("bravo is %q; want null", got)
	}
	if got := runnerByName(t, *hl, "alpha").State; got != RunnerUp {
		t.Errorf("alpha is %q; want up", got)
	}
	due, ok := p.settleDue()
	if want := testNow.Add(50 * time.Second); !ok || !due.Equal(want) {
		t.Fatalf("settleDue = %v, %v; want %v", due, ok, want)
	}
	if got := p.settle(due.Add(-time.Millisecond)); len(got) != 0 {
		t.Errorf("settle before due = %q; want nothing", eventsOf(got))
	}
	// alpha is heard; bravo, charlie and delta never were.
	got := p.settle(due)
	checkEvents(t, got, "runner bravo quiet", "runner charlie quiet", "runner delta quiet")
	if _, ok := p.settleDue(); ok {
		t.Error("settleDue is still set after settle")
	}
	if r := runnerEvent(t, got, "bravo"); r.LastHeartbeat != nil || r.AgeSeconds != nil || r.ActiveRuns == nil {
		t.Errorf("bravo = %+v; want no heartbeat and no active runs", r)
	}
}

func TestPictureGoesByTheSinkClock(t *testing.T) {
	p := newTestPicture()
	// The laptop's clock is an hour ahead of the sink's.
	events := followLine(t, p, snapshotLine(sinkNow, sinkNow.Add(-time.Hour), beat("alpha", sinkNow.Add(-time.Second))), testNow)
	if got := runnerByName(t, *events[0].Health, "alpha").State; got != RunnerUp {
		t.Errorf("snapshot: alpha is %q; want up", got)
	}
	events = followLine(t, p, heartbeatLine(beat("alpha", sinkNow.Add(30*time.Second))), testNow.Add(time.Hour))
	if got := runnerEvent(t, events, "alpha").State; got != RunnerUp {
		t.Errorf("heartbeat: alpha is %q; want up", got)
	}
}

func TestPictureHeartbeatGivesARunnerEvent(t *testing.T) {
	p := newTestPicture()
	followLine(t, p, snapshotLine(sinkNow, sinkNow.Add(-time.Hour)), testNow)
	hb := beat("alpha", sinkNow.Add(time.Second), hbRun(rid(9)))
	hb.Received = sinkquery.Time{Time: hb.Time.Add(250 * time.Millisecond)}
	events := followLine(t, p, heartbeatLine(hb), testNow)
	if events[0].Type != EventRunner {
		t.Fatalf("events = %q; want the runner event first", eventsOf(events))
	}
	alpha := runnerEvent(t, events, "alpha")
	if alpha.State != RunnerUp {
		t.Errorf("alpha is %q; want up", alpha.State)
	}
	if want := []ActiveRun{{RunID: rid(9), MemoryBytes: 1 << 20, CPUSeconds: 12.5}}; !slices.Equal(alpha.ActiveRuns, want) {
		t.Errorf("alpha's active runs = %+v; want %+v", alpha.ActiveRuns, want)
	}
	if alpha.AgeSeconds == nil || *alpha.AgeSeconds != 0.25 {
		t.Errorf("alpha's age = %v; want 0.25, received less its time", alpha.AgeSeconds)
	}
	if alpha.LastHeartbeat == nil || !alpha.LastHeartbeat.Equal(hb.Time.Time) {
		t.Errorf("alpha's last heartbeat = %v; want %v", alpha.LastHeartbeat, hb.Time)
	}
	wantCert := certAt(pictureEx().Runners[0].HostCertExpires, testNow)
	if mustJSON(t, alpha.HostCert) != mustJSON(t, wantCert) {
		t.Errorf("alpha's host cert = %s; want %s", mustJSON(t, alpha.HostCert), mustJSON(t, wantCert))
	}
}

func TestPictureHeartbeatFirstListingARunGivesARunEvent(t *testing.T) {
	submitted := testNow.Add(-10 * time.Minute)
	lines := startedRun("k1", rid(1), submitted)
	p := newTestPicture(lines...)
	followLine(t, p, snapshotLine(sinkNow, sinkNow.Add(-time.Hour)), testNow)

	hb := beat("alpha", sinkNow.Add(time.Second), hbRun(rid(1)))
	events := followLine(t, p, heartbeatLine(hb), testNow)
	checkEvents(t, events, "runner alpha up", "run k1 running")
	r := runEvent(t, events, "k1")
	if r.Live == nil || !r.Live.Seen.Equal(hb.Time.Time) || r.Live.MemoryBytes != 1<<20 {
		t.Errorf("live = %+v; want seen %v, 1 MiB", r.Live, hb.Time)
	}
	if r.Submit == nil || r.Submit.RepoKey != "repo-a" {
		t.Errorf("submit = %+v; want the ledger's", r.Submit)
	}
	if want := testNow.Sub(submitted.Add(time.Minute)).Seconds(); r.DurationSeconds == nil || *r.DurationSeconds != want {
		t.Errorf("duration = %v; want %v", r.DurationSeconds, want)
	}

	// Runs gives the same run from the same ledger and active row.
	active := []sinkquery.ActiveRun{{Runner: "alpha", RunID: rid(1), Seen: hb.Time, AgeSeconds: 0, MemoryBytes: 1 << 20, CPUSeconds: 12.5}}
	f := &fakeLaptop{sink: "collector", expiries: pictureEx(), answer: sinkWith(t, nil, active)}
	h := newTestHoard(t, f, testNow)
	appendLines(t, h, lines...)
	if got, want := mustJSON(t, r), mustJSON(t, runByID(t, h.Runs(context.Background(), RunsFilter{}), rid(1))); got != want {
		t.Errorf("run event's run =\n%s\nwant Runs's\n%s", got, want)
	}

	events = followLine(t, p, heartbeatLine(beat("alpha", sinkNow.Add(31*time.Second), hbRun(rid(1)))), testNow.Add(30*time.Second))
	checkEvents(t, events, "runner alpha up")
}

func TestPictureRunFromElsewhere(t *testing.T) {
	for _, whole := range []bool{true, false} {
		p := newPicture(pictureEx(), "collector", nil, map[string]bool{}, whole)
		events := followLine(t, p, snapshotLine(sinkNow, sinkNow.Add(-time.Hour), beat("alpha", sinkNow, hbRun(rid(7)))), testNow)
		r := runEvent(t, events, rid(7))
		if r.Elsewhere != whole || r.State != StateRunning || r.Live == nil || r.Submit != nil || r.Runner != "alpha" {
			t.Errorf("ledger whole %v: run = %s; want running on alpha, elsewhere %v", whole, mustJSON(t, r), whole)
		}
	}

	// A run ID the ledger holds outside the picture's lines is not from
	// elsewhere; the picture leaves it out, as Runs leaves out a run of
	// the ledger outside its window.
	p := newPicture(pictureEx(), "collector", nil, map[string]bool{rid(7): true}, true)
	events := followLine(t, p, snapshotLine(sinkNow, sinkNow.Add(-time.Hour), beat("alpha", sinkNow, hbRun(rid(7)))), testNow)
	checkEvents(t, events, "snapshot")
}

func TestPictureRunEndIsSavedOnceAndShown(t *testing.T) {
	started := testNow.Add(-30 * time.Minute)
	p := newTestPicture(startedRun("k1", rid(1), started.Add(-time.Minute))...)
	followLine(t, p, snapshotLine(sinkNow, sinkNow.Add(-time.Hour)), testNow)

	end := sinkEnd(rid(1), started)
	events, save, ask := p.follow(runEndLine(end), testNow)
	checkEvents(t, events, "run k1 ended")
	if r := runEvent(t, events, "k1"); r.End == nil || r.End.From != ledger.FromSink || r.End.Sink == nil {
		t.Errorf("end = %+v; want the sink's", r.End)
	}
	if len(save) != 1 || mustJSON(t, save[0]) != mustJSON(t, sinkEndLine(end)) || len(ask) != 0 {
		t.Fatalf("save = %+v, ask %v; want sinkEndLine's line alone", save, ask)
	}

	// The saved line read back from the ledger, and the same ending sent
	// again, as a sink resending its backlog does, change nothing: no
	// event, no save. Nor does another ending for the ended run.
	checkEvents(t, readLedger(t, p, save, testNow))
	checkEvents(t, followLine(t, p, runEndLine(end), testNow))
	other := end
	other.Reason, other.ExitCode = "Failed", 1
	checkEvents(t, followLine(t, p, runEndLine(other), testNow))

	// A run from elsewhere is shown once and not saved.
	checkEvents(t, followLine(t, p, runEndLine(sinkEnd(rid(8), started)), testNow), "run "+rid(8)+" ended")
	checkEvents(t, followLine(t, p, runEndLine(sinkEnd(rid(8), started)), testNow))

	// An ending with no finished time is neither.
	unfinished := sinkEnd(rid(1), started)
	unfinished.Finished = nil
	checkEvents(t, followLine(t, p, runEndLine(unfinished), testNow))
	p2 := newTestPicture(startedRun("k2", rid(2), started)...)
	unfinished.RunID = rid(2)
	checkEvents(t, followLine(t, p2, runEndLine(unfinished), testNow))
}

func TestPictureRunEndOfARunTheLedgerEndedFromTheSinkIsNotSaved(t *testing.T) {
	started := testNow.Add(-30 * time.Minute)
	end := sinkEnd(rid(1), started)
	p := newTestPicture(append(startedRun("k1", rid(1), started.Add(-time.Minute)), sinkEndLine(end))...)
	checkEvents(t, followLine(t, p, runEndLine(end), testNow))
}

func TestPictureRunnerQuietMakesRunsUnknown(t *testing.T) {
	p := newTestPicture(startedRun("k1", rid(1), testNow.Add(-10*time.Minute))...)
	clock := testNow
	p.clock = func() time.Time { return clock }
	hb := beat("alpha", sinkNow, hbRun(rid(1)))
	followLine(t, p, snapshotLine(sinkNow, sinkNow.Add(-time.Hour), hb), testNow)
	quiet := sinkquery.FollowLine{Type: sinkquery.FollowRunnerQuiet, Quiet: &sinkquery.RunnerQuiet{Runner: "alpha", LastHeartbeat: hb.Time}}
	clock = clock.Add(61 * time.Second)
	events := followLine(t, p, quiet, clock)
	checkEvents(t, events, "runner alpha lost", "run k1 unknown")
	r := runEvent(t, events, "k1")
	if r.Live == nil || !r.Live.Seen.Equal(hb.Time.Time) {
		t.Errorf("live = %+v; want seen %v", r.Live, hb.Time)
	}
	if r.DurationSeconds != nil {
		t.Errorf("duration = %v; want none for an unknown run", *r.DurationSeconds)
	}
	// The age is as hoard gives it then: the heartbeat was 0 s old when it
	// arrived, 61 s ago by the picture's clock.
	if a := runnerEvent(t, events, "alpha"); a.AgeSeconds == nil || *a.AgeSeconds != 61 {
		t.Errorf("alpha's age = %v; want 61", a.AgeSeconds)
	}

	// A quiet runner with no run in flight is quiet, and its next
	// heartbeat makes it up again.
	// That heartbeat no longer lists k1: it is started, as Runs gives it.
	checkEvents(t, followLine(t, p, heartbeatLine(beat("alpha", sinkNow.Add(2*time.Minute))), clock), "runner alpha up", "run k1 started")
	quiet.Quiet.LastHeartbeat = sinkquery.Time{Time: sinkNow.Add(2 * time.Minute)}
	clock = clock.Add(61 * time.Second)
	checkEvents(t, followLine(t, p, quiet, clock), "runner alpha quiet")
}

// quietLine is the sink's runner_quiet for hb's runner, sent at the sink
// clock's sent; nil sent is a line from a sink older than its time.
func quietLine(hb sinkquery.Heartbeat, sent *sinkquery.Time) sinkquery.FollowLine {
	return sinkquery.FollowLine{Type: sinkquery.FollowRunnerQuiet, Time: sent, Quiet: &sinkquery.RunnerQuiet{Runner: hb.Runner, LastHeartbeat: hb.Time}}
}

// After runner_quiet the runner is not up, whatever the picture's own clock
// says: the sink's word stands until the runner's next heartbeat.
func TestPictureRunnerQuietTakesTheSinksWord(t *testing.T) {
	for _, c := range []struct {
		name string
		// gap is how long after the heartbeat the picture takes in the
		// quiet line, by its own clock: a heartbeat taken in late leaves
		// little time between them.
		gap     time.Duration
		sent    *sinkquery.Time
		wantAge float64
	}{
		{"back to back", 0, rowTimep(sinkNow.Add(61 * time.Second)), 61},
		{"heartbeat taken in late", 2 * time.Second, rowTimep(sinkNow.Add(61 * time.Second)), 61},
		// The sink's quiet is due 60 s after it heard the runner, no later.
		{"at the sink's due time", 0, rowTimep(sinkNow.Add(60 * time.Second)), (QuietAfter + time.Nanosecond).Seconds()},
		{"an older sink's line, with no time", 0, nil, (QuietAfter + time.Nanosecond).Seconds()},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := newTestPicture(startedRun("k1", rid(1), testNow.Add(-10*time.Minute))...)
			clock := testNow
			p.clock = func() time.Time { return clock }
			followLine(t, p, snapshotLine(sinkNow, sinkNow.Add(-time.Hour)), clock)
			hb := beat("alpha", sinkNow, hbRun(rid(1)))
			checkEvents(t, followLine(t, p, heartbeatLine(hb), clock), "runner alpha up", "run k1 running")

			clock = clock.Add(c.gap)
			events := followLine(t, p, quietLine(hb, c.sent), clock)
			checkEvents(t, events, "runner alpha lost", "run k1 unknown")
			if a := runnerEvent(t, events, "alpha"); a.AgeSeconds == nil || *a.AgeSeconds != c.wantAge {
				t.Errorf("alpha's age = %v; want %v", a.AgeSeconds, c.wantAge)
			}
			// It stays lost as the picture's clock goes on, its age growing
			// by that clock, until its next heartbeat.
			clock = clock.Add(10 * time.Second)
			if a := runnerByName(t, p.health(clock), "alpha"); a.State != RunnerLost || *a.AgeSeconds != c.wantAge+10 {
				t.Errorf("10 s on, alpha = %s, %v s; want lost, %v s", a.State, *a.AgeSeconds, c.wantAge+10)
			}
			checkEvents(t, followLine(t, p, heartbeatLine(beat("alpha", sinkNow.Add(2*time.Minute), hbRun(rid(1)))), clock),
				"runner alpha up", "run k1 running")
		})
	}
}

// A runner whose clock runs ahead and which then goes quiet is quiet too.
func TestPictureRunnerQuietWithARunnerClockAhead(t *testing.T) {
	p := newTestPicture()
	followLine(t, p, snapshotLine(sinkNow, sinkNow.Add(-time.Hour)), testNow)
	hb := beat("alpha", sinkNow.Add(5*time.Minute))
	hb.Received = sinkquery.Time{Time: sinkNow}
	followLine(t, p, heartbeatLine(hb), testNow)
	events := followLine(t, p, quietLine(hb, rowTimep(sinkNow.Add(70*time.Second))), testNow)
	if a := runnerEvent(t, events, "alpha"); a.State != RunnerQuiet || *a.AgeSeconds != 70 {
		t.Errorf("alpha = %s, %v s; want quiet, 70 s, the sink's silence", a.State, *a.AgeSeconds)
	}
}

// In a snapshot, a heartbeat received more than QuietAfter before the
// snapshot's time is quiet, even when its own time, by a runner's clock that
// runs ahead, is recent.
func TestPictureSnapshotGoesByWhenTheSinkHeardARunner(t *testing.T) {
	hb := beat("alpha", sinkNow.Add(-5*time.Second))
	hb.Received = sinkquery.Time{Time: sinkNow.Add(-70 * time.Second)}
	p := newTestPicture()
	events := followLine(t, p, snapshotLine(sinkNow, sinkNow.Add(-time.Hour), hb), testNow)
	if a := runnerByName(t, *events[0].Health, "alpha"); a.State != RunnerQuiet || *a.AgeSeconds != 70 {
		t.Errorf("alpha = %s, %v s; want quiet, 70 s", a.State, *a.AgeSeconds)
	}
	// Received exactly QuietAfter before is still up.
	hb.Received = sinkquery.Time{Time: sinkNow.Add(-QuietAfter)}
	events = followLine(t, p, snapshotLine(sinkNow, sinkNow.Add(-time.Hour), hb), testNow)
	if a := runnerByName(t, *events[0].Health, "alpha"); a.State != RunnerUp || *a.AgeSeconds != 5 {
		t.Errorf("alpha = %s, %v s; want up, 5 s", a.State, *a.AgeSeconds)
	}
}

func TestPictureLedgerBatchGivesOneEventPerRun(t *testing.T) {
	p := newTestPicture()
	var lines []ledger.Line
	for i := range 100 {
		at := testNow.Add(time.Duration(i) * time.Second)
		key := fmt.Sprintf("k%d", i)
		lines = append(lines, startedRun(key, rid(i+1), at)...)
		lines = append(lines, clientEndLine(key, rid(i+1), "alpha", at.Add(2*time.Minute), ledger.End{State: "exited", Reason: "Completed"}))
	}
	events := readLedger(t, p, lines, testNow)
	if len(events) != 100 {
		t.Fatalf("%d events; want 100", len(events))
	}
	for _, e := range events {
		if e.Type != EventRun || e.Run.State != ledger.StateEnded || e.Run.Key == "" {
			t.Fatalf("event %s; want an ended run with its key", mustJSON(t, e))
		}
	}
}

func TestPictureLedgerSubmitShowsNoReply(t *testing.T) {
	p := newTestPicture()
	events := readLedger(t, p, []ledger.Line{submitLine("k1", "alpha", "repo-a", testNow)}, testNow)
	checkEvents(t, events, "run k1 no_reply")

	// Its run ID arrives later: the same run, by its key.
	checkEvents(t, readLedger(t, p, []ledger.Line{startedLine("k1", rid(1), "alpha", testNow.Add(time.Second))}, testNow), "run k1 started")
}

func TestPictureLedgerSinkEndingIsShown(t *testing.T) {
	started := testNow.Add(-30 * time.Minute)
	p := newTestPicture(startedRun("k1", rid(1), started.Add(-time.Minute))...)
	events := readLedger(t, p, []ledger.Line{sinkEndLine(sinkEnd(rid(1), started))}, testNow)
	checkEvents(t, events, "run k1 ended")
	if r := runEvent(t, events, "k1"); r.End == nil || r.End.From != ledger.FromSink {
		t.Errorf("end = %+v; want the sink's", r.End)
	}
}

func TestPictureRepeatedLedgerLineChangesNothing(t *testing.T) {
	lines := startedRun("k1", rid(1), testNow.Add(-time.Minute))
	p := newTestPicture(lines...)
	checkEvents(t, readLedger(t, p, lines, testNow))
	end := clientEndLine("k1", rid(1), "alpha", testNow, ledger.End{State: "exited", Reason: "Completed"})
	checkEvents(t, readLedger(t, p, []ledger.Line{end}, testNow), "run k1 ended")
	checkEvents(t, readLedger(t, p, []ledger.Line{end}, testNow))
}

func TestPictureIgnoresUnknownLines(t *testing.T) {
	p := newTestPicture()
	checkEvents(t, followLine(t, p, sinkquery.FollowLine{Type: "later"}, testNow))
}

func TestPictureHeartbeatDoesNotBringBackAnEndedRun(t *testing.T) {
	started := testNow.Add(-30 * time.Minute)
	p := newTestPicture(startedRun("k1", rid(1), started.Add(-time.Minute))...)
	followLine(t, p, snapshotLine(sinkNow, sinkNow.Add(-time.Hour)), testNow)
	p.follow(runEndLine(sinkEnd(rid(1), started)), testNow)
	followLine(t, p, runEndLine(sinkEnd(rid(8), started)), testNow)

	// A heartbeat written before the ends arrives after them.
	events := followLine(t, p, heartbeatLine(beat("alpha", sinkNow, hbRun(rid(1)), hbRun(rid(8)))), testNow)
	checkEvents(t, events, "runner alpha up")
	if a := runnerEvent(t, events, "alpha"); len(a.ActiveRuns) != 0 {
		t.Errorf("alpha's active runs = %+v; want none, both ended", a.ActiveRuns)
	}
	_, _, ask := p.follow(snapshotLine(sinkNow, sinkNow.Add(-time.Hour), beat("alpha", sinkNow, hbRun(rid(1)), hbRun(rid(8)))), testNow)
	if len(ask) != 0 {
		t.Errorf("snapshot asks about %v; want nothing", ask)
	}
}

func TestPictureSnapshotListingALostRunnersRunGivesUnknown(t *testing.T) {
	p := newTestPicture(startedRun("k1", rid(1), testNow.Add(-time.Hour))...)
	events := followLine(t, p, snapshotLine(sinkNow, sinkNow.Add(-2*time.Hour), beat("alpha", sinkNow.Add(-5*time.Minute), hbRun(rid(1)))), testNow)
	checkEvents(t, events, "snapshot", "run k1 unknown")
	if got := runnerByName(t, *events[0].Health, "alpha").State; got != RunnerLost {
		t.Errorf("alpha is %q; want lost", got)
	}
}

func TestPictureSnapshotSettlesRunsThatVanished(t *testing.T) {
	lines := append(startedRun("k1", rid(1), testNow.Add(-time.Hour)), startedRun("k2", rid(2), testNow.Add(-50*time.Minute))...)
	// k3 started and was never seen running; k4 ended; k5 is older than
	// the picture asks about.
	lines = append(lines, startedRun("k3", rid(3), testNow.Add(-40*time.Minute))...)
	lines = append(lines, startedRun("k4", rid(4), testNow.Add(-30*time.Minute))...)
	lines = append(lines, clientEndLine("k4", rid(4), "alpha", testNow.Add(-20*time.Minute), ledger.End{State: "exited", Reason: "Completed"}))
	lines = append(lines, startedRun("k5", rid(5), testNow.Add(-9*24*time.Hour))...)
	// k6 is as old, and was seen running.
	lines = append(lines, startedRun("k6", rid(6), testNow.Add(-9*24*time.Hour))...)
	p := newTestPicture(lines...)
	events, _, _ := p.follow(snapshotLine(sinkNow, sinkNow.Add(-time.Hour), beat("alpha", sinkNow, hbRun(rid(1)), hbRun(rid(2)), hbRun(rid(6)), hbRun(rid(9)))), testNow)
	checkEvents(t, events, "snapshot", "run k1 running", "run k2 running", "run k6 running", "run "+rid(9)+" running")

	// After a reconnect, only k2 is still listed.
	events, save, ask := p.follow(snapshotLine(sinkNow.Add(time.Minute), sinkNow.Add(-time.Hour), beat("alpha", sinkNow.Add(time.Minute), hbRun(rid(2)))), testNow.Add(time.Minute))
	checkEvents(t, events, "snapshot", "run k1 started", "run k6 started", "run "+rid(9)+" ended")
	if len(save) != 0 {
		t.Errorf("save = %+v; want nothing", save)
	}
	if want := []string{rid(3), rid(1), rid(6)}; !slices.Equal(ask, want) {
		t.Errorf("ask = %v; want %v, newest first", ask, want)
	}
	if r := runEvent(t, events, "k1"); r.Live != nil || r.Submit == nil {
		t.Errorf("k1 = %s; want no live, and its submit", mustJSON(t, r))
	}
	if r := runEvent(t, events, rid(9)); r.End != nil || !r.Elsewhere || r.Live != nil {
		t.Errorf("%s = %s; want ended from elsewhere, with no end and no live", rid(9), mustJSON(t, r))
	}

	// The picture does not know the run from elsewhere ended: a sink that
	// restarted lists it again, and it is back.
	events, _, _ = p.follow(snapshotLine(sinkNow.Add(2*time.Minute), sinkNow.Add(-time.Hour), beat("alpha", sinkNow.Add(2*time.Minute), hbRun(rid(2)), hbRun(rid(9)))), testNow)
	checkEvents(t, events, "snapshot", "run "+rid(9)+" running")
}

func TestPictureEndingUpdatesTheRunnerListingIt(t *testing.T) {
	started := testNow.Add(-30 * time.Minute)
	lines := append(startedRun("k1", rid(1), started.Add(-time.Minute)), startedRun("k2", rid(2), started)...)
	p := newTestPicture(lines...)
	// alpha's heartbeat is five minutes old: lost, with k1 and k2 in flight.
	followLine(t, p, snapshotLine(sinkNow, sinkNow.Add(-time.Hour), beat("alpha", sinkNow.Add(-5*time.Minute), hbRun(rid(1)), hbRun(rid(2)))), testNow)

	events, _, _ := p.follow(runEndLine(sinkEnd(rid(1), started)), testNow)
	checkEvents(t, events, "run k1 ended", "runner alpha lost")
	if a := runnerEvent(t, events, "alpha"); len(a.ActiveRuns) != 1 || a.ActiveRuns[0].RunID != rid(2) {
		t.Errorf("alpha's active runs = %+v; want k2's alone", a.ActiveRuns)
	}
	// This laptop saw k2 end: alpha has nothing in flight and is quiet.
	end := clientEndLine("k2", rid(2), "alpha", testNow, ledger.End{State: "exited", Reason: "Completed"})
	checkEvents(t, readLedger(t, p, []ledger.Line{end}, testNow), "run k2 ended", "runner alpha quiet")
}

func TestPictureLateReplyRunCarriesKeyAndRunID(t *testing.T) {
	// The reply to k1's submit is late: the sink lists its run first.
	p := newTestPicture(submitLine("k1", "alpha", "repo-a", testNow.Add(-time.Minute)))
	events := followLine(t, p, snapshotLine(sinkNow, sinkNow.Add(-time.Hour), beat("alpha", sinkNow, hbRun(rid(1)))), testNow)
	checkEvents(t, events, "snapshot", "run "+rid(1)+" running")

	// The keyed event carries the run ID too, so a viewer replaces the
	// row it holds under the run ID alone.
	events = readLedger(t, p, []ledger.Line{startedLine("k1", rid(1), "alpha", testNow)}, testNow)
	checkEvents(t, events, "run k1 running")
	if r := runEvent(t, events, "k1"); r.Key != "k1" || r.RunID != rid(1) || r.Elsewhere {
		t.Errorf("k1 = %s; want key k1 and run ID %s, not from elsewhere", mustJSON(t, r), rid(1))
	}
	// A later snapshot still listing it sends nothing more for it.
	events, _, _ = p.follow(snapshotLine(sinkNow.Add(time.Minute), sinkNow.Add(-time.Hour), beat("alpha", sinkNow.Add(time.Minute), hbRun(rid(1)))), testNow)
	checkEvents(t, events, "snapshot")
}

func TestPictureSnapshotTakesNewExpiries(t *testing.T) {
	p := newTestPicture()
	ex := pictureEx()
	ex.DayKey = testNow.Add(48 * time.Hour)
	p.setExpiries(ex)
	events := followLine(t, p, snapshotLine(sinkNow, sinkNow.Add(-time.Hour)), testNow)
	if d := events[0].Health.Laptop.DayKey.DaysLeft; d == nil || *d != 2 {
		t.Errorf("day key days left = %v; want 2", d)
	}
}

func TestPictureTrimsRunsThatEndedLongAgo(t *testing.T) {
	end := ledger.End{State: "exited", Reason: "Completed"}
	var old []ledger.Line
	for i := range 50 {
		at := testNow.Add(-10*24*time.Hour + time.Duration(i)*time.Minute)
		key := fmt.Sprintf("old%d", i)
		old = append(old, startedRun(key, rid(100+i), at)...)
		old = append(old, clientEndLine(key, rid(100+i), "alpha", at.Add(2*time.Minute), end))
	}
	// k0 ended 7 days ago and is kept; k1 still runs.
	current := append(startedRun("k0", rid(2), testNow.Add(-7*24*time.Hour)), clientEndLine("k0", rid(2), "alpha", testNow.Add(-7*24*time.Hour+time.Hour), end))
	current = append(current, startedRun("k1", rid(1), testNow.Add(-time.Hour))...)
	p := newTestPicture(append(slices.Clone(old), current...)...)
	// The twin has the old runs as history only, as Watch gives a picture
	// the lines older than its own: they still make k1's usual time.
	twin := newTestPicture(current...)
	twin.addHistory(ledger.Runs(old))
	clock := testNow
	p.clock = func() time.Time { return clock }
	twin.clock = p.clock
	before := len(p.lines)

	followLine(t, p, snapshotLine(sinkNow, sinkNow.Add(-time.Hour)), testNow)
	clock = testNow.Add(59 * time.Minute)
	readLedger(t, p, nil, clock)
	if len(p.lines) != before {
		t.Fatalf("%d lines held within the hour; want %d", len(p.lines), before)
	}
	clock = testNow.Add(61 * time.Minute)
	readLedger(t, p, nil, clock)
	if len(p.lines) != len(current) {
		t.Errorf("%d lines held after the hour; want %d, k0's and k1's", len(p.lines), len(current))
	}
	if len(p.seen) != len(current) {
		t.Errorf("%d lines seen after the hour; want %d", len(p.seen), len(current))
	}

	// k1's events are as a picture that never held the old runs' lines
	// gives them.
	followLine(t, twin, snapshotLine(sinkNow, sinkNow.Add(-time.Hour)), testNow)
	hb := heartbeatLine(beat("alpha", sinkNow.Add(time.Hour), hbRun(rid(1))))
	got, want := followLine(t, p, hb, clock), followLine(t, twin, hb, clock)
	if mustJSON(t, got) != mustJSON(t, want) {
		t.Errorf("after the trim:\n%s\nwant\n%s", mustJSON(t, got), mustJSON(t, want))
	}
	endLine := clientEndLine("k1", rid(1), "alpha", clock, end)
	if got, want := readLedger(t, p, []ledger.Line{endLine}, clock), readLedger(t, twin, []ledger.Line{endLine}, clock); mustJSON(t, got) != mustJSON(t, want) {
		t.Errorf("after the trim:\n%s\nwant\n%s", mustJSON(t, got), mustJSON(t, want))
	}
}

func TestPictureTrimsUnansweredAndUnendedRunsAndForgetsThem(t *testing.T) {
	long := testNow.Add(-10 * 24 * time.Hour)
	lines := []ledger.Line{submitLine("lost", "alpha", "repo-a", long)}
	lines = append(lines, startedRun("never", rid(3), long)...)
	lines = append(lines, startedRun("old", rid(4), long)...)
	lines = append(lines, clientEndLine("old", rid(4), "alpha", long.Add(time.Hour), ledger.End{State: "exited", Reason: "Completed"}))
	current := startedRun("k1", rid(1), testNow.Add(-time.Hour))
	p := newTestPicture(append(lines, current...)...)
	clock := testNow
	p.clock = func() time.Time { return clock }
	readLedger(t, p, nil, clock)
	clock = clock.Add(2 * time.Hour)
	readLedger(t, p, nil, clock)
	if len(p.lines) != len(current) {
		t.Errorf("%d lines held; want %d, k1's", len(p.lines), len(current))
	}
	// Their run IDs are forgotten too.
	if isKnown(p, rid(3)) || isKnown(p, rid(4)) || !isKnown(p, rid(1)) {
		t.Errorf("known = %v; want k1's run ID alone", p.known)
	}
	// A keyless ending of a run this laptop first saw by attach is shown.
	attached := clientEndLine("", rid(5), "alpha", clock, ledger.End{State: "exited", Reason: "Completed"})
	checkEvents(t, readLedger(t, p, []ledger.Line{attached}, clock), "run "+rid(5)+" ended")
}

func TestPictureKeepsAnOldRunShownLive(t *testing.T) {
	long := testNow.Add(-10 * 24 * time.Hour)
	p := newTestPicture(startedRun("k1", rid(1), long)...)
	clock := testNow
	p.clock = func() time.Time { return clock }
	checkEvents(t, followLine(t, p, snapshotLine(sinkNow, sinkNow.Add(-time.Hour), beat("alpha", sinkNow, hbRun(rid(1)))), testNow), "snapshot", "run k1 running")
	clock = clock.Add(2 * time.Hour)
	readLedger(t, p, nil, clock)
	if len(p.lines) != 2 {
		t.Errorf("%d lines held; want k1's 2, shown running", len(p.lines))
	}
}

func TestPictureNewRunAndItsKeylessEndingInOneBatch(t *testing.T) {
	end := clientEndLine("", rid(1), "alpha", testNow, ledger.End{State: "exited", Reason: "Completed"})
	for _, batch := range [][]ledger.Line{
		append(startedRun("k1", rid(1), testNow.Add(-time.Minute)), end),
		append([]ledger.Line{end}, startedRun("k1", rid(1), testNow.Add(-time.Minute))...),
	} {
		checkEvents(t, readLedger(t, newTestPicture(), batch, testNow), "run k1 ended")
	}
}

// factsSinkAnswers answers runners, active and runs (with nothing) as the
// sink would over the same facts as a snapshot.
func factsSinkAnswers(t *testing.T, sinkTime time.Time, hbs []sinkquery.Heartbeat) func(context.Context, sinkquery.Request) ([]byte, error) {
	var rows []sinkquery.Runner
	var active []sinkquery.ActiveRun
	for _, hb := range hbs {
		age := sinkTime.Sub(hb.Time.Time).Seconds()
		rows = append(rows, sinkquery.Runner{Runner: hb.Runner, LastHeartbeat: hb.Time, AgeSeconds: age, UptimeSeconds: hb.UptimeSeconds, HoardableBytes: hb.HoardableBytes, AvailableForJobsBytes: hb.AvailableForJobsBytes})
		for _, a := range hb.ActiveRuns {
			active = append(active, sinkquery.ActiveRun{Runner: hb.Runner, RunID: a.RunID, Seen: hb.Time, AgeSeconds: age, MemoryBytes: a.MemoryBytes, CPUSeconds: a.CPUSeconds})
		}
	}
	return func(ctx context.Context, req sinkquery.Request) ([]byte, error) {
		switch req.Name {
		case sinkquery.Runners:
			return jsonLines(t, rows), nil
		case sinkquery.Active:
			return jsonLines(t, active), nil
		case sinkquery.Runs:
			return nil, nil
		}
		return nil, fmt.Errorf("unexpected query %q", req.Name)
	}
}

// TestPictureMatchesHoardAndRuns gives the picture and the hoard and runs
// commands the same facts, and wants every object byte for byte the same:
// a runner up, one lost and one quiet, each with a row, and one unheard;
// runs running, unknown, from elsewhere, no_reply, and ended by the sink.
func TestPictureMatchesHoardAndRuns(t *testing.T) {
	started := testNow.Add(-2 * time.Hour)
	end := sinkEnd(rid(4), started)
	lines := append(startedRun("k1", rid(1), started), startedRun("k2", rid(2), started.Add(time.Minute))...)
	lines = append(lines, submitLine("k3", "alpha", "repo-a", started.Add(2*time.Minute)))
	lines = append(lines, startedRun("k4", rid(4), started.Add(-time.Minute))...)
	lines = append(lines, sinkEndLine(end))
	hbs := []sinkquery.Heartbeat{
		beat("alpha", sinkNow.Add(-10*time.Second), hbRun(rid(1)), hbRun(rid(9))),
		beat("bravo", sinkNow.Add(-5*time.Minute), hbRun(rid(2))),
		beat("charlie", sinkNow.Add(-10*time.Minute)),
	}

	f := &fakeLaptop{sink: "collector", expiries: pictureEx(), answer: factsSinkAnswers(t, sinkNow, hbs)}
	h := newTestHoard(t, f, testNow)
	appendLines(t, h, lines...)
	health, err := h.Health(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// The stream's health gives no notes: see Health.Notes.
	health.Notes = nil
	list := h.Runs(context.Background(), RunsFilter{})
	if list.Sink.Error != "" {
		t.Fatalf("Runs: %s", list.Sink.Error)
	}

	// The picture hears the snapshot first, and then the ledger's lines,
	// so it sends an event for every run.
	p := newTestPicture()
	events, _, _ := p.follow(snapshotLine(sinkNow, sinkNow.Add(-time.Hour), hbs...), testNow)
	events = append(events, readLedger(t, p, lines, testNow)...)
	if got, want := mustJSON(t, events[0].Health), mustJSON(t, health); got != want {
		t.Errorf("snapshot's health =\n%s\nwant Health's\n%s", got, want)
	}
	for _, name := range []string{"alpha", "bravo", "charlie", "delta"} {
		t.Logf("%s is %s", name, runnerByName(t, health, name).State)
	}
	if len(list.Runs) != 5 {
		t.Fatalf("Runs gives %s; want 5 runs", mustJSON(t, list.Runs))
	}
	last := map[string]Run{}
	for _, e := range events {
		if e.Type == EventRun {
			last[cmpOrKey(*e.Run)] = *e.Run
		}
	}
	for _, want := range list.Runs {
		got, ok := last[cmpOrKey(want)]
		if !ok {
			t.Errorf("no run event for %s", mustJSON(t, want))
			continue
		}
		if mustJSON(t, got) != mustJSON(t, want) {
			t.Errorf("run event's run =\n%s\nwant Runs's\n%s", mustJSON(t, got), mustJSON(t, want))
		}
	}
	states := map[string]string{}
	for _, r := range list.Runs {
		states[cmpOrKey(r)] = r.State
	}
	want := map[string]string{"k1": StateRunning, "k2": StateUnknown, "k3": ledger.StateNoReply, "k4": ledger.StateEnded, rid(9): StateRunning}
	if mustJSON(t, states) != mustJSON(t, want) {
		t.Errorf("states = %v; want %v", states, want)
	}
}

// cmpOrKey is a run's key, else its run ID.
func cmpOrKey(r Run) string {
	if r.Key != "" {
		return r.Key
	}
	return r.RunID
}

func TestPictureHeartbeatNoLongerListingARunSettlesIt(t *testing.T) {
	started := testNow.Add(-time.Hour)
	lines := startedRun("k1", rid(1), started)
	p := newTestPicture(lines...)
	followLine(t, p, snapshotLine(sinkNow, sinkNow.Add(-time.Hour), beat("alpha", sinkNow, hbRun(rid(1)), hbRun(rid(9)))), testNow)

	// The run-end batch was lost: the next heartbeat lists neither run.
	events := followLine(t, p, heartbeatLine(beat("alpha", sinkNow.Add(30*time.Second))), testNow)
	checkEvents(t, events, "runner alpha up", "run k1 started", "run "+rid(9)+" ended")
	f := &fakeLaptop{sink: "collector", expiries: pictureEx(), answer: sinkWith(t, nil, nil)}
	h := newTestHoard(t, f, testNow)
	appendLines(t, h, lines...)
	if got, want := mustJSON(t, runEvent(t, events, "k1")), mustJSON(t, runByID(t, h.Runs(context.Background(), RunsFilter{}), rid(1))); got != want {
		t.Errorf("k1 =\n%s\nwant Runs's\n%s", got, want)
	}
	if r := runEvent(t, events, rid(9)); r.End != nil || r.Live != nil {
		t.Errorf("%s = %s; want dropped, with no end and no live", rid(9), mustJSON(t, r))
	}
	// The next heartbeat sends nothing more for them.
	checkEvents(t, followLine(t, p, heartbeatLine(beat("alpha", sinkNow.Add(60*time.Second))), testNow), "runner alpha up")

	// A run_end arriving after still wins.
	events, _, _ = p.follow(runEndLine(sinkEnd(rid(1), started)), testNow)
	checkEvents(t, events, "run k1 ended")
	checkEvents(t, followLine(t, p, runEndLine(sinkEnd(rid(9), started)), testNow), "run "+rid(9)+" ended")
}

func TestPictureTrimsKnownAndHeldItCannotReach(t *testing.T) {
	p := newPicture(pictureEx(), "collector", nil, map[string]bool{rid(50): true}, true)
	clock := testNow
	p.clock = func() time.Time { return clock }
	p.held["run "+rid(60)] = Run{Run: ledger.Run{RunID: rid(60), Runner: "bravo", State: StateRunning}}
	readLedger(t, p, nil, clock)
	clock = clock.Add(2 * time.Hour)
	readLedger(t, p, nil, clock)
	if !isKnown(p, rid(50)) {
		t.Error("a known run ID is trimmed before 8 days pass")
	}
	if len(p.held) != 0 {
		t.Errorf("held = %v; want nothing: no runner lists %s", p.held, rid(60))
	}
	clock = clock.Add(8 * 24 * time.Hour)
	readLedger(t, p, nil, clock)
	if isKnown(p, rid(50)) {
		t.Error("a known run ID with no lines is kept past 8 days")
	}
}

func isKnown(p *picture, runID string) bool {
	_, ok := p.known[runID]
	return ok
}

// TestPictureRunEndBeforeTheStartedLine: the sink's ending of one of this
// laptop's runs arrives before the ledger's line that names its run ID.
// The ending is kept; when that line is read, the run is sent once, ended,
// with its figures, and the ending is saved once. The saved line read back
// sends and saves nothing.
func TestPictureRunEndBeforeTheStartedLine(t *testing.T) {
	started := testNow.Add(-30 * time.Minute)
	p := newTestPicture(submitLine("k1", "alpha", "repo-a", started.Add(-time.Minute)))
	followLine(t, p, snapshotLine(sinkNow, sinkNow.Add(-time.Hour)), testNow)

	end := sinkEnd(rid(1), started)
	checkEvents(t, followLine(t, p, runEndLine(end), testNow), "run "+rid(1)+" ended")

	events, save := p.ledgerLines([]ledger.Line{startedLine("k1", rid(1), "alpha", started)}, testNow)
	checkEvents(t, events, "run k1 ended")
	r := runEvent(t, events, "k1")
	if r.RunID != rid(1) || r.End == nil || r.End.From != ledger.FromSink || r.DurationSeconds == nil || r.PeakMemoryBytes == nil || r.Elsewhere {
		t.Errorf("k1 = %s; want ended by the sink, with its run ID and figures, not from elsewhere", mustJSON(t, r))
	}
	if len(save) != 1 || mustJSON(t, save[0]) != mustJSON(t, sinkEndLine(end)) {
		t.Fatalf("save = %+v; want sinkEndLine's line alone", save)
	}

	checkEvents(t, readLedger(t, p, save, testNow))
	checkEvents(t, followLine(t, p, runEndLine(end), testNow))
	checkEvents(t, readLedger(t, p, []ledger.Line{startedLine("k1", rid(1), "alpha", started)}, testNow))
}

// TestPictureRunEndBeforeTheStartedLineAfterSavedElsewhere: another watch
// saved the ending first; the ledger gives both lines, and nothing is
// saved again.
func TestPictureRunEndBeforeTheStartedLineAfterSavedElsewhere(t *testing.T) {
	started := testNow.Add(-30 * time.Minute)
	p := newTestPicture(submitLine("k1", "alpha", "repo-a", started.Add(-time.Minute)))
	end := sinkEnd(rid(1), started)
	followLine(t, p, runEndLine(end), testNow)
	events, save := p.ledgerLines([]ledger.Line{startedLine("k1", rid(1), "alpha", started), sinkEndLine(end)}, testNow)
	checkEvents(t, events, "run k1 ended")
	if len(save) != 0 {
		t.Errorf("save = %+v; want nothing: the ledger has the sink's ending", save)
	}
}

// TestPictureTrimsAKeptEnding: an ending kept for a run ID the ledger has
// not named is dropped by the trim, with endedElsewhere.
func TestPictureTrimsAKeptEnding(t *testing.T) {
	started := testNow.Add(-30 * time.Minute)
	p := newTestPicture(submitLine("k1", "alpha", "repo-a", started.Add(-time.Minute)))
	clock := testNow
	p.clock = func() time.Time { return clock }
	followLine(t, p, snapshotLine(sinkNow, sinkNow.Add(-time.Hour)), testNow)
	followLine(t, p, runEndLine(sinkEnd(rid(1), started)), testNow)
	clock = testNow.Add(pictureSpan + 2*time.Hour)
	readLedger(t, p, nil, clock)
	if len(p.endings) != 0 {
		t.Errorf("%d endings kept after the trim; want none", len(p.endings))
	}
}

// A run whose ending the picture heard stays ended while a heartbeat it
// holds still lists it, as one from a runner gone offline, however long
// ago: the trim keeps that ending, so no snapshot sends the run again.
func TestPictureKeepsAnEndingAHeldHeartbeatStillLists(t *testing.T) {
	p := newTestPicture()
	clock := testNow
	p.clock = func() time.Time { return clock }
	zulu := beat("zulu", sinkNow, hbRun(rid(5)))
	followLine(t, p, snapshotLine(sinkNow, sinkNow.Add(-time.Hour), zulu), clock)
	end := sinkEnd(rid(5), sinkNow.Add(-time.Minute))
	end.Runner = "zulu"
	followLine(t, p, runEndLine(end), clock)
	if got := p.strangersRuns(clock); len(got) != 0 {
		t.Fatalf("after the ending, strangersRuns = %q; want none", eventsOf(got))
	}
	clock = testNow.Add(pictureSpan + 2*time.Hour)
	readLedger(t, p, nil, clock)
	if got := p.strangersRuns(clock); len(got) != 0 {
		t.Errorf("after the trim, strangersRuns = %q; want none", eventsOf(got))
	}
}

// A run of this laptop's that ended while a heartbeat the picture holds
// still lists it, as the last one of a runner gone offline, keeps its
// lines through the trim: dropped, it would count as in flight again and
// make that runner lost.
func TestPictureKeepsALedgerEndingAHeldHeartbeatStillLists(t *testing.T) {
	started := testNow.Add(-30 * time.Minute)
	p := newTestPicture(startedRun("k1", rid(1), started)...)
	clock := testNow
	p.clock = func() time.Time { return clock }
	followLine(t, p, snapshotLine(sinkNow, sinkNow.Add(-time.Hour), beat("alpha", sinkNow, hbRun(rid(1)))), clock)
	end := clientEndLine("k1", rid(1), "alpha", testNow, ledger.End{State: "Exited", Reason: "Completed"})
	readLedger(t, p, []ledger.Line{end}, clock)
	if a := runnerByName(t, p.health(clock), "alpha"); len(a.ActiveRuns) != 0 {
		t.Fatalf("after the ending, alpha's active runs = %+v; want none", a.ActiveRuns)
	}
	clock = testNow.Add(pictureSpan + 2*time.Hour)
	readLedger(t, p, nil, clock)
	if a := runnerByName(t, p.health(clock), "alpha"); a.State != RunnerQuiet || len(a.ActiveRuns) != 0 {
		t.Errorf("after the trim, alpha = %s with %+v; want quiet with none", a.State, a.ActiveRuns)
	}
}

func TestPictureRunOnTheStreamGetsItsUsualTime(t *testing.T) {
	// A run submitted after the picture began: its events carry its usual
	// time from the history the picture holds.
	p := newTestPicture(fiveAt2mLines()...)
	started := testNow.Add(-36 * time.Minute)
	r := runEvent(t, readLedger(t, p, currentRun(100, started), testNow), "h100")
	if got, want := usualText(r), usualAt2m(started); got != want {
		t.Errorf("started: %s; want %s", got, want)
	}
	r = runEvent(t, followLine(t, p, heartbeatLine(beat("alpha", sinkNow, hbRun(rid(100)))), testNow), "h100")
	if got, want := usualText(r), usualAt2m(started); got != want || r.State != StateRunning || !r.Overdue(testNow) {
		t.Errorf("running: %s (%s, overdue %v); want %s, running and overdue", got, r.State, r.Overdue(testNow), want)
	}
}

func TestPictureLaterEventsKeepTheUsualTime(t *testing.T) {
	// A run the picture began with, as a list gave it: the snapshot that
	// lists it, and its ending, carry its usual time; the ending has no
	// overdue_at.
	started := testNow.Add(-36 * time.Minute)
	p := newTestPicture(append(fiveAt2mLines(), currentRun(100, started)...)...)
	r := runEvent(t, followLine(t, p, aSnapshot(hbRun(rid(100))), testNow), "h100")
	if got, want := usualText(r), usualAt2m(started); got != want || r.State != StateRunning {
		t.Errorf("running: %s (%s); want %s, running", got, r.State, want)
	}
	events, save, _ := p.follow(runEndLine(sinkEnd(rid(100), started)), testNow)
	if len(save) != 1 {
		t.Errorf("the ending saves %d lines; want 1", len(save))
	}
	r = runEvent(t, events, "h100")
	if got := usualText(r); got != "usual 120, overdue at none" || r.State != ledger.StateEnded {
		t.Errorf("ended: %s (%s); want usual 120, no overdue_at, ended", got, r.State)
	}
}

func TestPictureForgetsHistoryPastItsReach(t *testing.T) {
	// The trim forgets history no run the picture could send can reach:
	// submitted more than pictureSpan and HistoryWindow ago. The five were
	// submitted 1.5 to 5.5 days before testNow.
	clock := testNow
	p := newTestPicture(fiveAt2mLines()...)
	p.clock = func() time.Time { return clock }
	p.trim() // starts the count
	clock = clock.Add(pictureSpan + HistoryWindow - 6*24*time.Hour)
	p.trim()
	if len(p.history.runs) != 1 {
		t.Fatalf("history = %v; want the five runs still", p.history)
	}
	clock = clock.Add(7 * 24 * time.Hour)
	p.trim()
	if len(p.history.runs) != 0 {
		t.Errorf("history = %v; want none", p.history)
	}
}

func TestPictureSendsAUsualTimeThatArrivesMidRun(t *testing.T) {
	// Four successes, then two runs of the same command. When the first
	// completes, the second, still running, has its fifth and so a usual
	// time: it is sent again, though its state is unchanged.
	lines := fiveAt2mLines()[:12]
	lines = append(lines, currentRun(99, testNow.Add(-50*time.Minute))...)
	lines = append(lines, currentRun(100, testNow.Add(-36*time.Minute))...)
	p := newTestPicture(lines...)
	events := followLine(t, p, aSnapshot(hbRun(rid(99)), hbRun(rid(100))), testNow)
	if got := usualText(runEvent(t, events, "h100")); got != "usual none, overdue at none" {
		t.Errorf("before: %s; want none", got)
	}
	ended := clientEndLine("h99", rid(99), "alpha", testNow.Add(-48*time.Minute), ledger.End{State: "Exited", Reason: "Completed"})
	events = readLedger(t, p, []ledger.Line{ended}, testNow)
	r := runEvent(t, events, "h100")
	if got, want := usualText(r), usualAt2m(testNow.Add(-36*time.Minute)); got != want || r.State != StateRunning {
		t.Errorf("after: %s (%s); want %s, running", got, r.State, want)
	}
	// Nothing more is sent while it stays so.
	checkEvents(t, readLedger(t, p, nil, testNow))
}

func TestPictureKeepsTheHistoryOfALongLiveRun(t *testing.T) {
	// A run submitted ten days ago is still listed, so the trim keeps it
	// past pictureSpan; its history, 11 to 15 days ago, stays with it.
	clock := testNow
	var lines []ledger.Line
	for n := 1; n <= 5; n++ {
		lines = append(lines, pastRun(n, testNow.Add(-10*24*time.Hour-time.Duration(n)*24*time.Hour), 2*time.Minute)...)
	}
	lines = append(lines, currentRun(100, testNow.Add(-10*24*time.Hour))...)
	p := newTestPicture(lines...)
	p.clock = func() time.Time { return clock }
	followLine(t, p, aSnapshot(hbRun(rid(100))), testNow)
	clock = testNow.Add(25 * 24 * time.Hour)
	p.trim()
	key, _ := historyKey(p.runs[p.byID[rid(100)]])
	if got := len(p.history.runs[key]); got != 5 {
		t.Errorf("%d history runs kept; want 5", got)
	}
}

func TestPictureUnchangedHeartbeatFindsNoHistory(t *testing.T) {
	// fill builds history's sorted runs of a command when it first needs
	// them. Cleared after the snapshot, they stay unbuilt through a
	// heartbeat that changes no run's state, so it sent nothing and looked
	// up no history; the heartbeat that ends the run sends it, and does.
	started := testNow.Add(-36 * time.Minute)
	p := newTestPicture(append(fiveAt2mLines(), currentRun(100, started)...)...)
	followLine(t, p, aSnapshot(hbRun(rid(100))), testNow)
	clear(p.history.sorted)
	events := followLine(t, p, heartbeatLine(beat("alpha", sinkNow.Add(30*time.Second), hbRun(rid(100)))), testNow)
	checkEvents(t, events, "runner alpha up")
	if len(p.history.sorted) != 0 {
		t.Errorf("an unchanged heartbeat looked up history: %v", p.history.sorted)
	}
	events = followLine(t, p, heartbeatLine(beat("alpha", sinkNow.Add(time.Minute))), testNow)
	if got := usualText(runEvent(t, events, "h100")); got != usualAt2m(started) || len(p.history.sorted) != 1 {
		t.Errorf("settled: %s, %d sorted; want %s and the history looked up", got, len(p.history.sorted), usualAt2m(started))
	}
}
