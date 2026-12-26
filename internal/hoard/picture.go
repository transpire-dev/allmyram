// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package hoard

import (
	"encoding/json"
	"maps"
	"slices"
	"time"

	"allmyram.org/internal/ledger"
	"allmyram.org/internal/owner"
	"allmyram.org/internal/sinkquery"
)

// pictureSpan is how far back the ledger lines a picture starts from reach,
// and so the runs of this laptop's that a snapshot asks the sink about.
const pictureSpan = 8 * 24 * time.Hour

// picture is what `allmyram watch` knows of the hoard: the sink's follow
// lines and the laptop's ledger lines go in, and the events a viewer
// applies by key come out. It builds every object with the code Health and
// Runs use, so an event holds what they would give at that moment. It does
// no I/O and is not safe for concurrent use: one goroutine owns it.
type picture struct {
	ex          owner.Expiries
	sinkName    string
	ledgerWhole bool // the ledger was read with no error, skipped line or unread file
	// known is every run ID of the ledger, older lines' too, with the
	// latest time of its lines; zero, for one with no lines here, until the
	// first trim stamps it. The trim forgets one older than pictureSpan.
	known map[string]time.Time

	lines []ledger.Line   // the ledger's lines of the last pictureSpan, and the sink endings saved
	seen  map[string]bool // the ledger's lines among lines, by their JSON
	runs  []ledger.Run    // lines folded, newest first
	byID  map[string]int  // run ID → index in runs
	byKey map[string]int  // key → index in runs
	// history is the runs that can be the history of a run the picture
	// sends: those of runs as each refold finds them, and any older that
	// addHistory gave. The trim forgets those no run it could send reaches.
	history *history

	runners map[string]*heard // by name: the runners the sink has heard since it started
	unheard RunnerState       // the state of a runner it has not: "" while the sink is young
	due     time.Time         // laptop time when unheard becomes RunnerQuiet; zero when none is due

	held           map[string]Run       // by identity: the run each run event last sent
	endedElsewhere map[string]time.Time // run IDs of runs from elsewhere that have ended, and when the picture heard so
	saved          map[string]bool      // sink endings the picture saved, by their JSON, until the ledger gives them back
	// endings are the sink's endings of the runs in endedElsewhere, kept
	// in case the ledger later names one as this laptop's: the sink can
	// tell of a run's end before this laptop's started line is read.
	endings map[string]sinkquery.RunEnd

	clock    func() time.Time // the picture's own clock, which times the trim
	lastTrim time.Time        // zero until the first line arrives
}

// trimEvery is how often the picture drops the lines of runs that ended
// more than pictureSpan ago, so a watch that runs for weeks holds no more
// than the last pictureSpan.
const trimEvery = time.Hour

// heard is a runner's latest heartbeat as the picture knows it.
type heard struct {
	hb sinkquery.Heartbeat
	// ageAt is seconds from the heartbeat's time to the sink's clock at the
	// line that told of it; arrived is the picture's clock then.
	ageAt   float64
	arrived time.Time
}

// newPicture is a picture over the laptop's files ex, the sink sinkName and
// the ledger's lines of the last pictureSpan. known is every run ID of the
// ledger; ledgerWhole says it was read with no error, skipped line or
// unread file, so a run ID it lacks is from elsewhere. The picture sends
// nothing for these lines: a viewer reads `runs --json` for the history.
func newPicture(ex owner.Expiries, sinkName string, lines []ledger.Line, known map[string]bool, ledgerWhole bool) *picture {
	p := &picture{
		ex: ex, sinkName: sinkName, ledgerWhole: ledgerWhole, known: map[string]time.Time{},
		lines: slices.Clone(lines), seen: map[string]bool{}, history: newHistory(nil),
		runners: map[string]*heard{}, unheard: RunnerQuiet,
		held: map[string]Run{}, endedElsewhere: map[string]time.Time{}, saved: map[string]bool{},
		endings: map[string]sinkquery.RunEnd{},
		clock:   time.Now,
	}
	for id, ok := range known {
		if ok {
			p.known[id] = time.Time{}
		}
	}
	for _, l := range lines {
		p.seen[lineID(l)] = true
		p.know(l)
	}
	p.refold()
	return p
}

// addHistory adds to the picture's history those of runs, folded from
// ledger lines older than its own, that can be another run's history.
func (p *picture) addHistory(runs []ledger.Run) {
	for _, r := range runs {
		p.history.note(r)
	}
}

// setExpiries replaces the laptop's files the picture's objects are built
// from.
func (p *picture) setExpiries(ex owner.Expiries) { p.ex = ex }

// knowsRunner says whether name is one of the runners of the laptop's files
// the picture holds.
func (p *picture) knowsRunner(name string) bool {
	return slices.ContainsFunc(p.ex.Runners, func(m owner.MemberInfo) bool { return m.Name == name })
}

// follow takes one line of the sink's follow stream, at the laptop's now.
// It returns the events to send, the lines to append to the ledger (the
// sink's ending of a run of this laptop's that the ledger has no sink
// ending for), and after a snapshot the run IDs to ask the sink's runs
// query about: every run of this laptop's from the last pictureSpan that
// has not ended and that the snapshot does not list. A line of a type it
// does not know gives nothing.
func (p *picture) follow(l sinkquery.FollowLine, now time.Time) (events []Event, save []ledger.Line, ask []string) {
	p.trim()
	switch l.Type {
	case sinkquery.FollowSnapshot:
		events, ask = p.snapshot(l, now)
	case sinkquery.FollowHeartbeat:
		if l.Heartbeat != nil {
			events = p.heartbeat(*l.Heartbeat, now)
		}
	case sinkquery.FollowRunEnd:
		if l.RunEnd != nil {
			events, save = p.runEnd(*l.RunEnd, now)
		}
	case sinkquery.FollowRunnerQuiet:
		if l.Quiet != nil {
			events = p.runnerQuiet(*l.Quiet, l.Time, now)
		}
	}
	return events, save, ask
}

// ledgerLines takes lines the ledger gained, and gives one run event for
// each run they change. A line the picture already holds changes nothing,
// and neither does a sink ending it saved, read back. Nothing it reads is
// written back: save holds only the sink's endings kept from runEnd for
// run IDs the lines show to be this laptop's.
func (p *picture) ledgerLines(lines []ledger.Line, now time.Time) (events []Event, save []ledger.Line) {
	p.trim()
	var fresh []ledger.Line
	added := map[string]bool{} // run IDs this batch makes known
	for _, l := range lines {
		id := lineID(l)
		if p.seen[id] {
			continue
		}
		p.seen[id] = true
		if p.saved[id] {
			delete(p.saved, id) // already in lines, and already sent
			continue
		}
		_, held := p.byID[l.RunID]
		if _, known := p.known[l.RunID]; l.RunID != "" && !held && known && !added[l.RunID] {
			// A line of this laptop's run older than the picture's lines,
			// such as the ending attach writes: left out, as that run is.
			continue
		}
		p.lines = append(p.lines, l)
		if _, known := p.known[l.RunID]; l.RunID != "" && !known {
			added[l.RunID] = true
		}
		p.know(l)
		fresh = append(fresh, l)
	}
	if len(fresh) == 0 {
		return nil, nil
	}
	p.refold()
	// A run these lines show to be this laptop's whose ending the sink
	// already gave, as from elsewhere: its kept ending is applied as a
	// run_end would be, and saved once, unless the ledger has the sink's
	// ending already. Only that kept ending is saved; nothing read is.
	for _, l := range fresh {
		e, kept := p.endings[l.RunID]
		i, own := p.byID[l.RunID]
		if !kept || !own {
			continue
		}
		delete(p.endings, l.RunID)
		delete(p.endedElsewhere, l.RunID)
		if end := p.runs[i].End; end != nil && end.From == ledger.FromSink {
			continue
		}
		line := sinkEndLine(e)
		p.lines = append(p.lines, line)
		p.saved[lineID(line)] = true
		save = append(save, line)
	}
	if len(save) > 0 {
		p.refold()
	}
	done := map[int]bool{}
	ended := map[string]bool{}
	for _, l := range fresh {
		i, ok := p.lineRun(l)
		if !ok || done[i] {
			continue
		}
		done[i] = true
		r := p.runs[i]
		if r.Key != "" && r.RunID != "" {
			// Shown as from elsewhere before the ledger named its key: the
			// keyed event, which carries the run ID, replaces that row in
			// a viewer.
			delete(p.held, "run "+r.RunID)
		}
		events = append(events, p.send(viewerIdentity(r), p.ledgerRun(i, now), now))
		if r.State == ledger.StateEnded && r.RunID != "" {
			ended[r.RunID] = true
		}
	}
	events = append(events, p.runnersListing(ended, now)...)
	return append(events, p.usualChanged(now)...), save
}

// usualChanged is a run event for each run of this laptop's the viewer
// holds whose usual time or overdue_at the history now gives otherwise,
// as when another run of the same command has just completed: its state
// may not have changed, so no other event would carry them.
func (p *picture) usualChanged(now time.Time) []Event {
	var events []Event
	for _, id := range slices.Sorted(maps.Keys(p.held)) {
		was := p.held[id]
		i, ok := p.byKey[was.Key]
		if !ok {
			i, ok = p.byID[was.RunID]
		}
		if !ok || viewerIdentity(p.runs[i]) != id {
			continue
		}
		r := p.ledgerRun(i, now)
		p.history.fill(&r)
		if !sameUsual(r, was) {
			events = append(events, p.send(id, r, now))
		}
	}
	return events
}

// sameUsual says whether a and b have the same usual time and overdue_at.
func sameUsual(a, b Run) bool {
	switch {
	case (a.UsualSeconds == nil) != (b.UsualSeconds == nil) || (a.OverdueAt == nil) != (b.OverdueAt == nil):
		return false
	case a.UsualSeconds != nil && *a.UsualSeconds != *b.UsualSeconds:
		return false
	}
	return a.OverdueAt == nil || a.OverdueAt.Equal(b.OverdueAt.Time)
}

// settleDue is the laptop's time when the runners a young sink has not
// heard from become quiet; false when no settle is due.
func (p *picture) settleDue() (time.Time, bool) { return p.due, !p.due.IsZero() }

// settle makes the runners the sink has not heard from quiet once the
// settle is due, with a runner event for each.
func (p *picture) settle(now time.Time) []Event {
	if p.due.IsZero() || now.Before(p.due) {
		return nil
	}
	p.due, p.unheard = time.Time{}, RunnerQuiet
	var events []Event
	for _, r := range p.health(now).Runners {
		if p.runners[r.Name] == nil {
			events = append(events, Event{Type: EventRunner, Time: Time{now}, Runner: &r})
		}
	}
	return events
}

// snapshot replaces the picture of the runners with l's, and gives the
// snapshot event, a run event for each run it lists in a state other than
// the one last sent, and one for each run last sent as running or unknown
// that it no longer lists. Ages go by the snapshot's time, the sink's clock.
func (p *picture) snapshot(l sinkquery.FollowLine, now time.Time) ([]Event, []string) {
	var sinkTime time.Time
	if l.Time != nil {
		sinkTime = l.Time.Time
	}
	p.runners = map[string]*heard{}
	for _, hb := range l.Runners {
		// A heartbeat the sink received more than QuietAfter ago is quiet,
		// even when its own time, by a runner's clock running ahead, is
		// recent: its age is then the sink's silence.
		age := sinkTime.Sub(hb.Time.Time)
		if silence := sinkTime.Sub(hb.Received.Time); silence > QuietAfter {
			age = max(age, silence)
		}
		p.runners[hb.Runner] = &heard{hb: hb, ageAt: age.Seconds(), arrived: p.clock()}
	}
	p.unheard, p.due = RunnerQuiet, time.Time{}
	if l.SinkStarted != nil {
		// A runner the sink has not heard from is not known to be quiet
		// until the sink has listened for as long as it waits for one.
		if wait := l.SinkStarted.Add(sinkquery.QuietAfter).Sub(sinkTime); wait > 0 {
			p.unheard, p.due = "", now.Add(wait)
		}
	}
	hl := p.health(now)
	events := []Event{{Type: EventSnapshot, Time: Time{now}, Health: &hl}}

	listed := map[string]bool{}
	for _, hb := range l.Runners {
		for _, a := range hb.ActiveRuns {
			id, r, ok := p.sinkRun(a.RunID, hb.Runner, now)
			if !ok {
				continue
			}
			listed[id] = true
			// A run on a runner the laptop's files lack is sent again
			// whatever it was: see strangersRuns.
			if p.held[id].State != r.State || !p.knowsRunner(hb.Runner) {
				events = append(events, p.send(id, r, now))
			}
		}
	}
	wasLive := map[string]bool{} // this laptop's runs last sent live that the snapshot does not list
	for _, id := range slices.Sorted(maps.Keys(p.held)) {
		was := p.held[id]
		if listed[id] || was.State != StateRunning && was.State != StateUnknown {
			continue
		}
		if i, ok := p.byID[was.RunID]; ok && viewerIdentity(p.runs[i]) == id {
			wasLive[id] = true
			events = append(events, p.send(id, p.ledgerRun(i, now), now))
			continue
		}
		events = append(events, p.dropElsewhere(id, now))
	}

	// A run last sent live is asked about whatever its age: a long run
	// that ended while watch was away would otherwise stay started.
	var ask []string
	for _, r := range p.runs {
		id := viewerIdentity(r)
		if r.State == ledger.StateStarted && sinkquery.ValidRunID(r.RunID) && !listed[id] &&
			(wasLive[id] || !r.Earliest().Before(now.Add(-pictureSpan))) {
			ask = append(ask, r.RunID)
		}
	}
	return events, ask
}

// strangersRuns is a run event for each run listed by the latest heartbeat
// of a runner the laptop's files lack. A snapshot lists only the laptop's
// runners, and a viewer drops every run from elsewhere that no runner of a
// snapshot lists, so these follow every snapshot sent while the stream is
// up, to keep such runs shown while they run.
func (p *picture) strangersRuns(now time.Time) []Event {
	var events []Event
	for _, name := range slices.Sorted(maps.Keys(p.runners)) {
		if p.knowsRunner(name) {
			continue
		}
		for _, a := range p.runners[name].hb.ActiveRuns {
			if id, r, ok := p.sinkRun(a.RunID, name, now); ok {
				events = append(events, p.send(id, r, now))
			}
		}
	}
	return events
}

// heartbeat takes a runner's heartbeat, aged by its received time, the
// sink's clock. It gives the runner's event, and a run event for each run
// it lists in a state other than the one last sent. A run the runner's
// previous heartbeat listed and this one does not, last sent live with no
// ending known, gets the event Runs would give for it now: this laptop's
// run as the ledger has it, and a run from elsewhere dropped, as after a
// snapshot. A run_end that follows still sends the ended run.
func (p *picture) heartbeat(hb sinkquery.Heartbeat, now time.Time) []Event {
	var before []sinkquery.HeartbeatRun
	if h := p.runners[hb.Runner]; h != nil {
		before = h.hb.ActiveRuns
	}
	p.runners[hb.Runner] = &heard{hb: hb, ageAt: hb.Received.Sub(hb.Time.Time).Seconds(), arrived: p.clock()}
	events := p.runnerChanged(hb.Runner, now)
	for _, a := range before {
		if p.ended(a.RunID) || slices.ContainsFunc(hb.ActiveRuns, func(b sinkquery.HeartbeatRun) bool { return b.RunID == a.RunID }) {
			continue
		}
		id := "run " + a.RunID
		i, own := p.byID[a.RunID]
		if own {
			id = viewerIdentity(p.runs[i])
		}
		if was := p.held[id].State; was != StateRunning && was != StateUnknown {
			continue
		}
		if own {
			events = append(events, p.send(id, p.ledgerRun(i, now), now))
		} else {
			events = append(events, p.dropElsewhere(id, now))
		}
	}
	return events
}

// quietAge is the least age of a runner that is not up: the sink's times
// are whole nanoseconds, and a runner is up at QuietAfter.
const quietAge = QuietAfter + time.Nanosecond

// runnerQuiet takes the sink's word that a runner has gone quiet: it is
// not up until its next heartbeat or a snapshot, whatever the picture's
// own clock says. Its age is reckoned from the line's time, the sink's
// clock, as the sink's runners query would give it then, or from the
// sink's silence when that is longer, as for a runner whose clock runs
// ahead; from the picture's own clock for a line of a sink older than that
// time; and never less than quietAge. It gives the runner's event, and a
// run event for each run that heartbeat lists whose state that changes.
func (p *picture) runnerQuiet(q sinkquery.RunnerQuiet, sent *sinkquery.Time, now time.Time) []Event {
	h := p.runners[q.Runner]
	if h == nil {
		return nil
	}
	age := p.age(h)
	if sent != nil {
		age = max(sent.Sub(h.hb.Time.Time), sent.Sub(h.hb.Received.Time)).Seconds()
	}
	p.runners[q.Runner] = &heard{hb: h.hb, ageAt: max(age, quietAge.Seconds()), arrived: p.clock()}
	return p.runnerChanged(q.Runner, now)
}

// runnerChanged is the events for a change to the runner name: its runner
// event when it is one of the laptop's, and a run event for each run its
// latest heartbeat lists in a state other than the one last sent.
func (p *picture) runnerChanged(name string, now time.Time) []Event {
	var events []Event
	for _, r := range p.health(now).Runners {
		if r.Name == name {
			events = append(events, Event{Type: EventRunner, Time: Time{now}, Runner: &r})
		}
	}
	for _, a := range p.runners[name].hb.ActiveRuns {
		id, r, ok := p.sinkRun(a.RunID, name, now)
		if ok && p.held[id].State != r.State {
			events = append(events, p.send(id, r, now))
		}
	}
	return events
}

// runEnd takes the sink's ending of a run. An ending with no finished time
// gives nothing, as Runs leaves it unused. A run of this laptop's gets its
// run event, and the ending is saved when the ledger has none from the
// sink. A run from elsewhere gets its last event, ended, and is not saved.
func (p *picture) runEnd(e sinkquery.RunEnd, now time.Time) ([]Event, []ledger.Line) {
	if e.Finished == nil {
		return nil, nil
	}
	line := sinkEndLine(e)
	if i, ok := p.byID[e.RunID]; ok {
		if end := p.runs[i].End; end != nil && end.From == ledger.FromSink {
			// The first ending from the sink stands. One sent again, as a
			// sink resending its backlog does, changes nothing, and a
			// viewer is not told twice.
			return nil, nil
		}
		p.lines = append(p.lines, line)
		p.saved[lineID(line)] = true
		p.refold()
		i = p.byID[e.RunID]
		events := []Event{p.send(viewerIdentity(p.runs[i]), p.ledgerRun(i, now), now)}
		events = append(events, p.runnersListing(map[string]bool{e.RunID: true}, now)...)
		return append(events, p.usualChanged(now)...), []ledger.Line{line}
	}
	_, known := p.known[e.RunID]
	if _, ok := p.endedElsewhere[e.RunID]; ok || known {
		// Ended already; or this laptop's run, older than the picture's
		// lines.
		return nil, nil
	}
	r := Run{Run: ledger.Runs([]ledger.Line{line})[0], Elsewhere: p.ledgerWhole}
	fillFigures(&r, now)
	delete(p.held, "run "+e.RunID)
	p.endedElsewhere[e.RunID] = p.clock()
	p.endings[e.RunID] = e
	events := []Event{{Type: EventRun, Time: Time{now}, Run: &r}}
	return append(events, p.runnersListing(map[string]bool{e.RunID: true}, now)...), nil
}

// dropElsewhere is the last event of the run from elsewhere held as id,
// which the sink no longer lists: ended, with no end, so a viewer drops
// it. The picture does not know it ended, so a later listing, as from a
// sink that restarted, brings it back.
func (p *picture) dropElsewhere(id string, now time.Time) Event {
	was := p.held[id]
	gone := Run{Run: ledger.Run{RunID: was.RunID, Runner: was.Runner, State: ledger.StateEnded}, Elsewhere: was.Elsewhere}
	delete(p.held, id)
	return Event{Type: EventRun, Time: Time{now}, Run: &gone}
}

// runnersListing is a runner event for each of the laptop's runners whose
// latest heartbeat lists one of runIDs: an ending takes the run out of its
// active runs, and can change its state from lost to quiet.
func (p *picture) runnersListing(runIDs map[string]bool, now time.Time) []Event {
	var events []Event
	for _, r := range p.health(now).Runners {
		h := p.runners[r.Name]
		if h != nil && slices.ContainsFunc(h.hb.ActiveRuns, func(a sinkquery.HeartbeatRun) bool { return runIDs[a.RunID] }) {
			events = append(events, Event{Type: EventRunner, Time: Time{now}, Runner: &r})
		}
	}
	return events
}

// health is the hoard's health as the picture has it at the laptop's now.
func (p *picture) health(now time.Time) Health {
	rows, active := p.sinkRows()
	return healthOf(p.ex, now, SinkStatus{Name: p.sinkName, Asked: true, Answered: true}, sinkHostCert(p.ex, p.sinkName, now), rows, active, p.unheard)
}

// sinkRows are the runners and active rows the sink's queries would give
// for the heartbeats the picture holds, in runner order.
func (p *picture) sinkRows() ([]sinkquery.Runner, []sinkquery.ActiveRun) {
	var rows []sinkquery.Runner
	var active []sinkquery.ActiveRun
	for _, name := range slices.Sorted(maps.Keys(p.runners)) {
		h := p.runners[name]
		age := p.age(h)
		rows = append(rows, sinkquery.Runner{
			Runner: name, LastHeartbeat: h.hb.Time, AgeSeconds: age, UptimeSeconds: h.hb.UptimeSeconds,
			HoardableBytes: h.hb.HoardableBytes, AvailableForJobsBytes: h.hb.AvailableForJobsBytes, IdleCores: h.hb.IdleCores,
			MemoryPressureSome: h.hb.MemoryPressureSome, MemoryPressureLevel: h.hb.MemoryPressureLevel,
			CPUPressureSome: h.hb.CPUPressureSome,
		})
		for _, a := range h.hb.ActiveRuns {
			if !p.ended(a.RunID) {
				active = append(active, sinkquery.ActiveRun{
					Runner: name, RunID: a.RunID, Seen: h.hb.Time, AgeSeconds: age, MemoryBytes: a.MemoryBytes, CPUSeconds: a.CPUSeconds,
				})
			}
		}
	}
	return rows, active
}

// age is the seconds from h's heartbeat to the sink's clock now, as the
// sink's runners query would give it: its age when it arrived, and the
// time since by the picture's clock.
func (p *picture) age(h *heard) float64 {
	return h.ageAt + p.clock().Sub(h.arrived).Seconds()
}

// sinkRun is the run the sink knows by runID, on runner, as Runs would give
// it now, and its identity for a viewer. It is false for a run that has
// ended, and for a run of this laptop's older than the picture's lines,
// which the picture leaves out as Runs leaves out a run outside its window.
func (p *picture) sinkRun(runID, runner string, now time.Time) (string, Run, bool) {
	if p.ended(runID) {
		return "", Run{}, false
	}
	if i, ok := p.byID[runID]; ok {
		return viewerIdentity(p.runs[i]), p.ledgerRun(i, now), true
	}
	if _, known := p.known[runID]; known {
		return "", Run{}, false
	}
	r := p.withLive(Run{Run: ledger.Run{RunID: runID, Runner: runner}, Elsewhere: p.ledgerWhole})
	fillFigures(&r, now)
	return "run " + runID, r, true
}

// ledgerRun is the ledger's run at index i of p.runs as Runs would give it
// now: folded, with its runner's latest reading and its figures. Its usual
// time is filled by send, so a run that is looked at and not sent, as on
// each heartbeat, looks up no history.
func (p *picture) ledgerRun(i int, now time.Time) Run {
	r := Run{Run: p.runs[i]}
	if r.RunID != "" {
		r = p.withLive(r)
	}
	fillFigures(&r, now)
	return r
}

// withLive is r with the reading of the latest heartbeat that lists it.
func (p *picture) withLive(r Run) Run {
	for _, name := range slices.Sorted(maps.Keys(p.runners)) {
		h := p.runners[name]
		for _, a := range h.hb.ActiveRuns {
			if a.RunID != r.RunID {
				continue
			}
			return liveRun(r, &sinkquery.ActiveRun{
				Runner: name, RunID: a.RunID, Seen: h.hb.Time, AgeSeconds: p.age(h), MemoryBytes: a.MemoryBytes, CPUSeconds: a.CPUSeconds,
			})
		}
	}
	return r
}

// ended says whether the picture knows the run runID has ended.
func (p *picture) ended(runID string) bool {
	if i, ok := p.byID[runID]; ok {
		return p.runs[i].State == ledger.StateEnded
	}
	_, ok := p.endedElsewhere[runID]
	return ok
}

// lineRun is the index in p.runs of the run the ledger line l is part of.
func (p *picture) lineRun(l ledger.Line) (int, bool) {
	if i, ok := p.byKey[l.Key]; ok {
		return i, true
	}
	i, ok := p.byID[l.RunID]
	return i, ok
}

// trim drops the lines of runs that ended more than pictureSpan ago, by
// the picture's clock, at most once every trimEvery, and of runs that never
// ended and began before that, unless last sent live. It forgets the run
// IDs last heard of before then that it no longer holds lines of, and what
// it sent of runs it no longer holds and no runner lists. The first call
// only starts the count, and stamps the run IDs known with no lines.
func (p *picture) trim() {
	now := p.clock()
	if p.lastTrim.IsZero() {
		p.lastTrim = now
		for id, at := range p.known {
			if at.IsZero() {
				p.known[id] = now
			}
		}
		return
	}
	if now.Sub(p.lastTrim) < trimEvery {
		return
	}
	p.lastTrim = now
	cutoff := now.Add(-pictureSpan)
	// The held heartbeats do not change while the trim runs.
	listed := p.listedRuns()
	defer p.trimHeld(listed)
	for id, at := range p.endedElsewhere {
		// An ending a held heartbeat still lists, as one of a runner gone
		// offline, is kept: forgotten, the run would show as live again.
		if at.Before(cutoff) && !listed[id] {
			delete(p.endedElsewhere, id)
			delete(p.endings, id)
		}
	}
	old := map[int]bool{}
	for i, r := range p.runs {
		live := p.held[viewerIdentity(r)].State
		// An ended run a held heartbeat still lists, as the last one of a
		// runner gone offline, is kept: dropped, it would count as in
		// flight again.
		if r.State == ledger.StateEnded && r.Ended != nil && r.Ended.Before(cutoff) && !listed[r.RunID] ||
			r.State != ledger.StateEnded && live != StateRunning && live != StateUnknown && r.Earliest().Before(cutoff) {
			old[i] = true
			delete(p.held, viewerIdentity(r))
		}
	}
	if len(old) > 0 {
		p.dropRuns(old)
	}
	// History no run the picture holds can reach is forgotten: before
	// HistoryWindow ahead of the earliest of cutoff and the submits of the
	// runs it keeps, as those last sent live.
	reach := cutoff
	for _, r := range p.runs {
		if r.Submitted != nil && r.Submitted.Before(reach) {
			reach = *r.Submitted
		}
	}
	p.history.forget(reach.Add(-HistoryWindow))
	for id, at := range p.known {
		if _, held := p.byID[id]; !held && at.Before(cutoff) {
			delete(p.known, id)
		}
	}
}

// dropRuns drops the lines of the runs at the indexes old of p.runs.
func (p *picture) dropRuns(old map[int]bool) {
	var kept []ledger.Line
	seen, saved := map[string]bool{}, map[string]bool{}
	for _, l := range p.lines {
		if i, ok := p.lineRun(l); ok && old[i] {
			continue
		}
		kept = append(kept, l)
		if id := lineID(l); p.saved[id] {
			saved[id] = true
		} else {
			seen[id] = true
		}
	}
	p.lines, p.seen, p.saved = kept, seen, saved
	p.refold()
}

// trimHeld forgets what was sent of runs the picture no longer holds lines
// of and no runner's latest heartbeat lists: those listed.
func (p *picture) trimHeld(listed map[string]bool) {
	for id, r := range p.held {
		if i, ok := p.byID[r.RunID]; ok && viewerIdentity(p.runs[i]) == id {
			continue
		}
		if i, ok := p.byKey[r.Key]; ok && viewerIdentity(p.runs[i]) == id {
			continue
		}
		if !listed[r.RunID] {
			delete(p.held, id)
		}
	}
}

// listedRuns is the run IDs the latest heartbeats the picture holds list.
func (p *picture) listedRuns() map[string]bool {
	listed := map[string]bool{}
	for _, h := range p.runners {
		for _, a := range h.hb.ActiveRuns {
			listed[a.RunID] = true
		}
	}
	return listed
}

// know notes the run ID of the ledger line l, with the latest time it has
// been heard of.
func (p *picture) know(l ledger.Line) {
	if l.RunID != "" && l.Time.After(p.known[l.RunID]) {
		p.known[l.RunID] = l.Time
	}
}

// send is the run event for r, whose identity is id, with its usual time,
// and remembers it as what the viewer holds.
func (p *picture) send(id string, r Run, now time.Time) Event {
	p.history.fill(&r)
	p.held[id] = r
	return Event{Type: EventRun, Time: Time{now}, Run: &r}
}

// refold folds p.lines into p.runs, indexes them, and notes them in the
// history.
func (p *picture) refold() {
	p.runs = ledger.Runs(p.lines)
	p.byID, p.byKey = map[string]int{}, map[string]int{}
	for i, r := range p.runs {
		p.history.note(r)
		if r.RunID != "" {
			p.byID[r.RunID] = i
		}
		if r.Key != "" {
			p.byKey[r.Key] = i
		}
	}
}

// viewerIdentity is a run's identity for a viewer: "key " and its key when
// it has one, else "run " and its run ID.
func viewerIdentity(r ledger.Run) string {
	if r.Key != "" {
		return "key " + r.Key
	}
	return "run " + r.RunID
}

// lineID tells ledger lines apart: two lines with the same JSON are one.
func lineID(l ledger.Line) string {
	b, _ := json.Marshal(l) // a Line always marshals
	return string(b)
}
