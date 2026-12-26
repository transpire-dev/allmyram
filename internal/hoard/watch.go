// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package hoard

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"allmyram.org/internal/ledger"
	"allmyram.org/internal/owner"
	"allmyram.org/internal/sinkquery"
)

// How Watch follows the sink again after a stream ends: after FollowRetryMin,
// doubling to FollowRetryMax, and from FollowRetryMin again after an attempt
// that lasted longer than FollowRetryMax; after TooOldRetry from a sink too
// old to follow.
const (
	FollowRetryMin = time.Second
	FollowRetryMax = 30 * time.Second
	TooOldRetry    = 5 * time.Minute
)

// rereadEvery is how often, at most, Watch reads the laptop's files again
// when a heartbeat arrives, so a runner added or a certificate renewed while
// the stream is healthy shows.
const rereadEvery = time.Minute

// Watch sends events to out until ctx ends (nil) or out fails (its error). warn gets one line
// when the ledger cannot be watched or read whole at the start, one when a sink ending cannot be saved,
// and one for each connection to the sink that sends a line that cannot be decoded.
//
// Its error is otherwise only a laptop whose own files cannot be read, as
// Health's is. It never prompts: it reaches the sink only through the
// Laptop's FollowSink and QuerySink.
//
// out is called from one goroutine, one event at a time, and Watch waits
// for it. While out has not returned, Watch takes nothing more in and holds
// nothing more than the line or read in hand: the sink's stream waits to
// hand over its next line (a sink drops a follower that falls that far
// behind, and the next connection brings a new snapshot), and the ledger's
// new lines wait in the ledger, read from where the last read stopped once
// out returns. Watch returns no sooner than out does, so out must return
// when ctx ends.
func (h *Hoard) Watch(ctx context.Context, out func(Event) error, warn io.Writer) error {
	ex, err := h.laptop.Expiries()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	// Every goroutine Watch starts has ended before it returns: cancel,
	// then wait.
	defer wg.Wait()
	defer cancel()

	l := ledger.Open(h.dir)
	reads := make(chan ledger.NewLines)
	// The watch starts before the whole read, so no line falls between the
	// two; a line both give is one line to the picture.
	// What is wrong with the ledger goes to warn in one line, once.
	var faults []string
	if w, err := l.StartWatch(); err != nil {
		faults = append(faults, fmt.Sprintf("cannot watch it, so new runs show only as the sink tells of them (%s)", oneLine(err)))
	} else {
		wg.Go(func() {
			w.Run(ctx, func(n ledger.NewLines) {
				select {
				case reads <- n:
				case <-ctx.Done():
				}
			})
		})
	}
	now := h.now()
	lines, skipped, unread, rerr := l.Read(time.Time{})
	known := map[string]bool{}
	// older are the lines before the picture's that a run it sends can
	// have history in, with a week more for the sink's endings, as Runs
	// reads.
	var recent, older []ledger.Line
	for _, ln := range lines {
		if ln.RunID != "" {
			known[ln.RunID] = true
		}
		switch {
		case !ln.Time.Before(now.Add(-pictureSpan)):
			recent = append(recent, ln)
		case !ln.Time.Before(now.Add(-pictureSpan - HistoryWindow - 7*24*time.Hour)):
			older = append(older, ln)
		}
	}
	switch {
	case rerr != nil:
		faults = append(faults, fmt.Sprintf("cannot read it, so runs sent before now are not known (%s)", oneLine(rerr)))
	case len(unread) > 0:
		faults = append(faults, fmt.Sprintf("cannot read all of %s, so some runs may not be known", strings.Join(unread, ", ")))
	}
	if skipped > 0 {
		faults = append(faults, fmt.Sprintf("skipped %d lines that are not ledger lines", skipped))
	}
	if len(faults) > 0 {
		fmt.Fprintf(warn, "allmyram: warning: the ledger in %s: %s\n", h.dir.File("ledger"), strings.Join(faults, "; "))
	}
	name, _ := h.currentSink()
	p := newPicture(ex, name, recent, known, rerr == nil && skipped == 0 && len(unread) == 0)
	p.clock = h.now
	// Folded with the recent lines, so a run that spans the two is whole.
	p.addHistory(ledger.Runs(append(older, recent...)))

	stream := make(chan streamItem)
	wg.Go(func() { h.followSink(ctx, stream) })

	wl := &watchLoop{h: h, p: p, ledger: l, out: out, warn: warn, strangers: map[string]bool{}}
	defer wl.stopSettle()
	return wl.run(ctx, stream, reads)
}

// streamItem is what the stream goroutine hands the loop: a line of the
// sink's, the first line of an attempt that could not be decoded, or the end
// of an attempt to follow it.
type streamItem struct {
	line        sinkquery.FollowLine
	undecodable bool  // set for an attempt's first line that could not be decoded; line is then empty
	ended       error // set when an attempt has ended; line is then empty
}

// followSink follows the sink until ctx ends, one attempt at a time,
// handing each line and the end of each attempt to to. After an attempt it
// waits: h.tooOldRetry for a sink too old to follow; otherwise h.retryMin,
// doubling after each attempt to h.retryMax, and h.retryMin again after an
// attempt that lasted longer than h.retryMax, by h.now: a sink that sends a
// snapshot and ends the stream at once is not tried again every
// h.retryMin. A line that cannot be decoded is skipped; the first of an
// attempt is handed on, for the loop to say so.
func (h *Hoard) followSink(ctx context.Context, to chan<- streamItem) {
	delay := h.retryMin
	for {
		began := h.now()
		told := false // an undecodable line of this attempt was handed on
		err := h.followOnce(ctx, func(b []byte) error {
			l, err := sinkquery.DecodeFollowLine(b)
			item := streamItem{line: l}
			if err != nil {
				if told {
					return nil
				}
				told = true
				item = streamItem{undecodable: true}
			}
			select {
			case to <- item:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
		if ctx.Err() != nil {
			return
		}
		if err == nil {
			err = errors.New("the sink ended the follow stream")
		}
		select {
		case to <- streamItem{ended: err}:
		case <-ctx.Done():
			return
		}
		if h.now().Sub(began) > h.retryMax {
			delay = h.retryMin
		}
		wait := delay
		if errors.Is(err, sinkquery.ErrFollowUnsupported) {
			wait = h.tooOldRetry
		} else {
			delay = min(2*delay, h.retryMax)
		}
		if !h.pause(ctx, wait) {
			return
		}
	}
}

// followOnce is one attempt to follow the sink: ErrNoSink when the laptop
// has none, as currentSink judges it.
func (h *Hoard) followOnce(ctx context.Context, line func([]byte) error) error {
	if _, err := h.currentSink(); err != nil {
		return err
	}
	return h.laptop.FollowSink(ctx, line)
}

// pause waits d, or until ctx ends, and says whether d passed.
func pause(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// watchLoop is Watch's one goroutine that owns the picture and calls out.
type watchLoop struct {
	h      *Hoard
	p      *picture
	ledger *ledger.Ledger
	out    func(Event) error
	warn   io.Writer

	disconnected bool      // a disconnected event was sent and no snapshot has come since
	lastWords    string    // the error of the last disconnected event sent since the last snapshot
	lastRead     time.Time // when the laptop's files were last read, by h.now
	// strangers are the runners heard from that the laptop's files did not
	// name when last read: their heartbeats have the files read again only
	// as any other's do.
	strangers map[string]bool

	settle   *time.Timer // armed for the picture's settleDue, else nil
	settleAt time.Time

	// The verdict and problems of the last snapshot sent: see restate.
	verdict  string
	problems []Problem
}

// run takes lines from the stream, reads from the ledger and the settle
// timer, one at a time, until ctx ends or out fails.
func (wl *watchLoop) run(ctx context.Context, stream <-chan streamItem, reads <-chan ledger.NewLines) error {
	for {
		// A select with several cases ready picks one at random: an ended
		// ctx must win.
		if ctx.Err() != nil {
			return nil
		}
		var settled <-chan time.Time
		if wl.settle != nil {
			settled = wl.settle.C
		}
		var err error
		select {
		case <-ctx.Done():
			return nil
		case item := <-stream:
			err = wl.fromStream(ctx, item)
		case n := <-reads:
			events, save := wl.p.ledgerLines(n.Lines, wl.h.now())
			wl.save(save)
			err = wl.send(ctx, events)
		case <-settled:
			wl.settle, wl.settleAt = nil, time.Time{}
			err = wl.send(ctx, wl.p.settle(wl.h.now()))
			wl.armSettle()
		}
		if err != nil {
			return err
		}
	}
}

// fromStream handles one item from the stream goroutine.
func (wl *watchLoop) fromStream(ctx context.Context, item streamItem) error {
	now := wl.h.now()
	if item.ended != nil {
		wl.disconnected = true
		words := item.ended.Error()
		if words == wl.lastWords {
			return nil
		}
		wl.lastWords = words
		// The status Health gives for the same failure.
		name, _ := wl.h.currentSink()
		sink := wl.h.sinkStatus(name, item.ended)
		return wl.send(ctx, []Event{{Type: EventDisconnected, Time: Time{now}, Error: words, Sink: &sink}})
	}
	if item.undecodable {
		// The line's bytes are not repeated: they may be anything.
		fmt.Fprintf(wl.warn, "allmyram: warning: skipped a line from sink %q that cannot be read as a follow line; others like it on this connection are skipped without a word\n", wl.p.sinkName)
		return nil
	}
	var events []Event
	if item.line.Type == sinkquery.FollowSnapshot {
		if wl.disconnected {
			events = append(events, Event{Type: EventConnected, Time: Time{now}})
		}
		wl.disconnected, wl.lastWords = false, ""
		wl.readLaptop(now)
		// A new connection: the sink it follows is the one the laptop
		// names now.
		if name, err := wl.h.currentSink(); err == nil {
			wl.p.sinkName = name
		}
	}
	// A heartbeat from a runner the picture does not know, and otherwise
	// one at most every rereadEvery, has the laptop's files read again; a
	// change sends a new snapshot. Only a heartbeat does, so an idle watch
	// does nothing.
	var reread bool
	var runner string
	if item.line.Type == sinkquery.FollowHeartbeat && item.line.Heartbeat != nil {
		runner = item.line.Heartbeat.Runner
		unknown := !wl.p.knowsRunner(runner) && !wl.strangers[runner]
		reread = unknown || now.Sub(wl.lastRead) >= rereadEvery
	}
	more, save, ask := wl.p.follow(item.line, now)
	if reread {
		changed := wl.readLaptop(now)
		if !wl.p.knowsRunner(runner) {
			wl.strangers[runner] = true
		}
		if changed {
			hl := wl.p.health(now)
			more = append(more, Event{Type: EventSnapshot, Time: Time{now}, Health: &hl})
			more = append(more, wl.p.strangersRuns(now)...)
		}
	}
	wl.save(save)
	if err := wl.send(ctx, append(events, more...)); err != nil {
		return err
	}
	wl.armSettle()
	if len(ask) > 0 {
		return wl.askEndings(ctx, ask)
	}
	return nil
}

// readLaptop reads the laptop's files again, for the picture to build its
// objects from, and says whether what they give changed. A failed read
// keeps what the picture has. The sink's name is left alone: it is the
// followed sink's until the next connection.
func (wl *watchLoop) readLaptop(now time.Time) bool {
	wl.lastRead = now
	ex, err := wl.h.laptop.Expiries()
	if err != nil {
		return false
	}
	changed := !sameExpiries(wl.p.ex, ex)
	wl.p.setExpiries(ex)
	// A stranger the files now name is a stranger no more.
	maps.DeleteFunc(wl.strangers, func(name string, _ bool) bool { return wl.p.knowsRunner(name) })
	return changed
}

// sameExpiries says whether a and b name the same members with the same
// ends, comparing times as instants.
func sameExpiries(a, b owner.Expiries) bool {
	same := func(x, y owner.MemberInfo) bool {
		return x.Name == y.Name && x.HostCertExpires.Equal(y.HostCertExpires)
	}
	return a.DayKey.Equal(b.DayKey) && a.ClientCert.Equal(b.ClientCert) &&
		slices.EqualFunc(a.Runners, b.Runners, same) && slices.EqualFunc(a.Sinks, b.Sinks, same)
}

// askEndings asks the sink's runs query how the runs ask ended, at most
// sinkquery.MaxRunIDs at a time and all within h.budget, and gives each
// ending it gets to the picture as the stream's run_end would be given. A
// batch that fails ends the asking, quietly: the runs stay as the snapshot
// left them. Meanwhile the loop takes nothing else.
func (wl *watchLoop) askEndings(ctx context.Context, ask []string) error {
	qctx, cancel := context.WithTimeout(ctx, wl.h.budget)
	defer cancel()
	for i := 0; i < len(ask); i += sinkquery.MaxRunIDs {
		batch := ask[i:min(i+sinkquery.MaxRunIDs, len(ask))]
		req := sinkquery.Request{Name: sinkquery.Runs, RunIDs: batch, Hours: wl.askHours(batch)}
		b, err := wl.h.SinkQuery(qctx, req)
		if err != nil {
			return nil
		}
		ends, err := sinkquery.Decode[sinkquery.RunEnd](b)
		if err != nil {
			return nil
		}
		for _, e := range ends {
			if !slices.Contains(batch, e.RunID) {
				continue
			}
			events, save, _ := wl.p.follow(sinkquery.FollowLine{Type: sinkquery.FollowRunEnd, RunEnd: &e}, wl.h.now())
			wl.save(save)
			if err := wl.send(ctx, events); err != nil {
				return err
			}
		}
	}
	return nil
}

// askHours is the runs query's window that reaches back to the earliest of
// the runs in batch, as Runs gives it.
func (wl *watchLoop) askHours(batch []string) int {
	var earliest time.Time
	for _, id := range batch {
		if i, ok := wl.p.byID[id]; ok {
			if t := wl.p.runs[i].Earliest(); earliest.IsZero() || t.Before(earliest) {
				earliest = t
			}
		}
	}
	return (&runsQuery{now: wl.h.now()}).hoursSince(earliest)
}

// save appends the picture's lines to the ledger. ErrCompress means the
// line was written. A line that cannot be written gets one line on warn;
// the picture already holds it.
func (wl *watchLoop) save(lines []ledger.Line) {
	for _, l := range lines {
		if err := wl.ledger.Append(l); err != nil && !errors.Is(err, ledger.ErrCompress) {
			fmt.Fprintf(wl.warn, "allmyram: warning: could not save the sink's ending of run %s to the ledger: %s\n", l.RunID, oneLine(err))
		}
	}
}

// send hands events to out in order, after restate, stopping, with nothing
// more sent, once ctx has ended. out failing once ctx has ended, as a
// writer closed on an interrupt does, is no failure.
func (wl *watchLoop) send(ctx context.Context, events []Event) error {
	for _, e := range wl.restate(events) {
		if ctx.Err() != nil {
			return nil
		}
		if err := wl.out(e); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
	}
	return nil
}

// restate is events, and after them a snapshot when they hold a runner
// event and the picture's verdict or problems now differ from those of the
// last snapshot sent. A viewer replaces runners by name and takes the
// verdict only from a snapshot, so without it a runner going lost, or a run
// ending on a lost runner, would leave the viewer's verdict stale. No
// snapshot is added while the stream is lost: the picture's sink would say
// it answered.
func (wl *watchLoop) restate(events []Event) []Event {
	runner := false
	for _, e := range events {
		switch {
		case e.Type == EventSnapshot && e.Health != nil:
			wl.verdict, wl.problems = e.Health.Verdict, e.Health.Problems
		case e.Type == EventRunner:
			runner = true
		}
	}
	if !runner || wl.disconnected {
		return events
	}
	now := wl.h.now()
	hl := wl.p.health(now)
	if hl.Verdict == wl.verdict && slices.Equal(hl.Problems, wl.problems) {
		return events
	}
	wl.verdict, wl.problems = hl.Verdict, hl.Problems
	events = append(events, Event{Type: EventSnapshot, Time: Time{now}, Health: &hl})
	return append(events, wl.p.strangersRuns(now)...)
}

// armSettle keeps the one settle timer armed for the picture's settleDue,
// or stopped when none is due. A timer that fires while the laptop's clock
// says the settle is not yet due is armed again for the rest.
func (wl *watchLoop) armSettle() {
	due, ok := wl.p.settleDue()
	if ok && wl.settle != nil && due.Equal(wl.settleAt) {
		return
	}
	wl.stopSettle()
	if ok {
		wl.settle, wl.settleAt = time.NewTimer(max(due.Sub(wl.h.now()), 0)), due
	}
}

func (wl *watchLoop) stopSettle() {
	if wl.settle != nil {
		wl.settle.Stop()
		wl.settle, wl.settleAt = nil, time.Time{}
	}
}

// oneLine is err's words on one line, for warn.
func oneLine(err error) string {
	return strings.Join(strings.Fields(err.Error()), " ")
}
