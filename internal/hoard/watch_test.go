// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package hoard

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"allmyram.org/internal/laptopdir"
	"allmyram.org/internal/ledger"
	"allmyram.org/internal/owner"
	"allmyram.org/internal/sinkquery"
)

// TestMain points HOME and XDG_CONFIG_HOME at an empty directory, so no
// test of this package can read or write the owner's real config.
func TestMain(m *testing.M) {
	home, err := os.MkdirTemp("", "hoard-test-home-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Setenv("HOME", home)
	os.Setenv("XDG_CONFIG_HOME", home)
	code := m.Run()
	os.RemoveAll(home)
	os.Exit(code)
}

// watchHoard is newTestHoard with Watch's waits short: retries from 10 ms
// to 80 ms, and 500 ms for a sink too old to follow.
func watchHoard(t *testing.T, f *fakeLaptop) *Hoard {
	t.Helper()
	h := newTestHoard(t, f, testNow)
	h.retryMin, h.retryMax, h.tooOldRetry = 10*time.Millisecond, 80*time.Millisecond, 500*time.Millisecond
	return h
}

// lockedBuffer is a bytes.Buffer safe for Watch's goroutine to write while
// a test reads.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// watching is one Watch running in its own goroutine, its events kept in
// order.
type watching struct {
	events   chan Event
	warn     *lockedBuffer
	cancel   context.CancelFunc
	finished chan struct{} // closed when Watch has returned, with err
	err      error
}

// startWatch runs h.Watch until the test ends or stop is called.
func startWatch(t *testing.T, h *Hoard) *watching {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	w := &watching{events: make(chan Event, 10000), warn: &lockedBuffer{}, cancel: cancel, finished: make(chan struct{})}
	go func() {
		w.err = h.Watch(ctx, func(e Event) error { w.events <- e; return nil }, w.warn)
		close(w.finished)
	}()
	t.Cleanup(func() { w.stop(t) })
	return w
}

// stop ends Watch's context and returns what Watch returned, failing the
// test when it takes more than a second.
func (w *watching) stop(t *testing.T) error {
	t.Helper()
	w.cancel()
	select {
	case <-w.finished:
		return w.err
	case <-time.After(time.Second):
		t.Fatal("Watch did not return within 1s of its context ending")
		return nil
	}
}

// next is the next event, failing the test when none comes within 5 s.
func (w *watching) next(t *testing.T) Event {
	t.Helper()
	select {
	case e := <-w.events:
		return e
	case <-w.finished:
		t.Fatalf("Watch returned %v while an event was awaited", w.err)
	case <-time.After(5 * time.Second):
		t.Fatal("no event within 5s")
	}
	return Event{}
}

// until is the events up to and including the first that done accepts.
func (w *watching) until(t *testing.T, done func(Event) bool) []Event {
	t.Helper()
	var got []Event
	for {
		e := w.next(t)
		got = append(got, e)
		if done(e) {
			return got
		}
	}
}

// quiet fails the test if an event arrives within d.
func (w *watching) quiet(t *testing.T, d time.Duration) {
	t.Helper()
	select {
	case e := <-w.events:
		t.Fatalf("event %q arrived; want none", eventsOf([]Event{e}))
	case <-time.After(d):
	}
}

func isRun(id, state string) func(Event) bool {
	return func(e Event) bool {
		return e.Type == EventRun && (e.Run.Key == id || e.Run.Key == "" && e.Run.RunID == id) && e.Run.State == state
	}
}

func isType(typ string) func(Event) bool { return func(e Event) bool { return e.Type == typ } }

// followTries is a follow that hands each attempt, numbered from 1, to try,
// and records when each began. It notes an attempt begun while another is
// still in progress.
type followTries struct {
	try func(n int, ctx context.Context, line func([]byte) error) error

	mu       sync.Mutex
	began    []time.Time
	inFlight atomic.Int32
	overlap  atomic.Bool
}

func (f *followTries) follow(ctx context.Context, line func([]byte) error) error {
	if f.inFlight.Add(1) > 1 {
		f.overlap.Store(true)
	}
	defer f.inFlight.Add(-1)
	f.mu.Lock()
	f.began = append(f.began, time.Now())
	n := len(f.began)
	f.mu.Unlock()
	return f.try(n, ctx, line)
}

func (f *followTries) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.began)
}

func (f *followTries) times() []time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.began)
}

// waitFor polls cond until it holds, failing the test after 5 s.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("gave up waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// await waits for ch to close, failing the test after 5 s.
func await(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatalf("gave up waiting for %s", what)
	}
}

// sendLines hands each of lines to line as JSON, stopping at its first
// error.
func sendLines(line func([]byte) error, lines ...sinkquery.FollowLine) error {
	for _, l := range lines {
		b, err := json.Marshal(l)
		if err != nil {
			return err
		}
		if err := line(b); err != nil {
			return err
		}
	}
	return nil
}

// recordedPauses replaces h's waits between attempts with a stepped clock:
// each wait is recorded and passes at once.
func recordedPauses(h *Hoard) func() []time.Duration {
	var mu sync.Mutex
	var got []time.Duration
	h.pause = func(ctx context.Context, d time.Duration) bool {
		mu.Lock()
		got = append(got, d)
		mu.Unlock()
		return ctx.Err() == nil
	}
	return func() []time.Duration {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(got)
	}
}

// aSnapshot is a snapshot from a sink that has listened for an hour, alpha
// heard at once and listing runs.
func aSnapshot(runs ...sinkquery.HeartbeatRun) sinkquery.FollowLine {
	return snapshotLine(sinkNow, sinkNow.Add(-time.Hour), beat("alpha", sinkNow, runs...))
}

// sinkLines is the ledger's sink endings in h's laptop directory.
func sinkLines(t *testing.T, h *Hoard) []ledger.Line {
	t.Helper()
	var got []ledger.Line
	for _, l := range ledgerLines(t, h) {
		if l.End != nil && l.End.From == ledger.FromSink {
			got = append(got, l)
		}
	}
	return got
}

// openDescriptors is the number of the process's open file descriptors.
func openDescriptors(t *testing.T) int {
	t.Helper()
	entries, err := os.ReadDir("/dev/fd")
	if err != nil {
		t.Fatal(err)
	}
	return len(entries)
}

// settledDescriptors waits up to 2 s for the count of open descriptors to
// fall to want, and returns it. fsnotify's kqueue backend closes its queue
// and its pipe on its own goroutine just after Close returns.
func settledDescriptors(t *testing.T, want int) int {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		n := openDescriptors(t)
		if n == want || time.Now().After(deadline) {
			return n
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// settledGoroutines waits up to 2 s for the goroutine count to fall to at
// most want, and returns it.
func settledGoroutines(want int) int {
	deadline := time.Now().Add(2 * time.Second)
	for {
		n := runtime.NumGoroutine()
		if n <= want || time.Now().After(deadline) {
			return n
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestWatchFirstSnapshot(t *testing.T) {
	f := &fakeLaptop{sink: "collector", expiries: pictureEx(), follow: followWith(aSnapshot())}
	w := startWatch(t, watchHoard(t, f))
	e := w.next(t)
	if e.Type != EventSnapshot {
		t.Fatalf("first event is %q; want a snapshot with nothing before it", eventsOf([]Event{e}))
	}
	if e.Health.Sink.Name != "collector" || len(e.Health.Runners) != 4 {
		t.Errorf("snapshot health = %+v; want collector's, with the laptop's four runners", e.Health)
	}
	w.quiet(t, 100*time.Millisecond)
}

func TestWatchDisconnectedThenConnectedThenSnapshot(t *testing.T) {
	tries := &followTries{try: func(n int, ctx context.Context, line func([]byte) error) error {
		if n == 1 {
			return errors.New("boom")
		}
		return followWith(aSnapshot())(ctx, line)
	}}
	f := &fakeLaptop{sink: "collector", expiries: pictureEx(), follow: tries.follow}
	w := startWatch(t, watchHoard(t, f))
	got := []Event{w.next(t), w.next(t), w.next(t)}
	checkEvents(t, got, EventDisconnected, EventConnected, EventSnapshot)
	if !strings.Contains(got[0].Error, "boom") {
		t.Errorf("disconnected error = %q; want it to say boom", got[0].Error)
	}
}

// steppedClock is a laptop clock a test moves by hand, safe for Watch's
// goroutines to read. Each reading moves it on by tick, as a real clock
// moves between two readings.
type steppedClock struct {
	mu   sync.Mutex
	t    time.Time
	tick time.Duration
}

func (c *steppedClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	t := c.t
	c.t = c.t.Add(c.tick)
	return t
}

func (c *steppedClock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// TestWatchBackoffResetsOnlyAfterALongAttempt steps through New's own
// waits. A sink that sends a snapshot and then ends the stream at once is
// tried again ever more slowly; only an attempt that lasted longer than
// the longest wait brings the wait back to the shortest.
func TestWatchBackoffResetsOnlyAfterALongAttempt(t *testing.T) {
	s := time.Second
	for _, tc := range []struct {
		name string
		// lasted is how long, by the laptop's clock, each attempt lasts
		// before it ends; 0 for one not listed.
		lasted map[int]time.Duration
		want   []time.Duration
	}{
		{"snapshot then the end", nil, []time.Duration{1 * s, 2 * s, 4 * s, 8 * s, 16 * s, 30 * s, 30 * s, 30 * s, 30 * s}},
		{"one attempt lasted over 30 s", map[int]time.Duration{6: 30*s + time.Nanosecond},
			[]time.Duration{1 * s, 2 * s, 4 * s, 8 * s, 16 * s, 1 * s, 2 * s, 4 * s, 8 * s}},
		{"one attempt lasted 30 s", map[int]time.Duration{6: 30 * s},
			[]time.Duration{1 * s, 2 * s, 4 * s, 8 * s, 16 * s, 30 * s, 30 * s, 30 * s, 30 * s}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clock := &steppedClock{t: testNow}
			enough := make(chan struct{})
			tries := &followTries{try: func(n int, ctx context.Context, line func([]byte) error) error {
				if n > len(tc.want) {
					close(enough)
					<-ctx.Done()
					return ctx.Err()
				}
				if err := sendLines(line, aSnapshot()); err != nil {
					return err
				}
				clock.add(tc.lasted[n])
				return errors.New("the sink ended the follow stream")
			}}
			f := &fakeLaptop{sink: "collector", expiries: pictureEx(), follow: tries.follow}
			h := newTestHoard(t, f, testNow)
			h.now = clock.now
			pauses := recordedPauses(h)
			w := startWatch(t, h)
			await(t, enough, "the last attempt")
			w.stop(t)
			if got := pauses(); !slices.Equal(got, tc.want) {
				t.Errorf("waits between attempts = %v; want %v", got, tc.want)
			}
			if tries.overlap.Load() {
				t.Error("an attempt began while another was in progress")
			}
		})
	}
}

// TestWatchRetrySchedule steps through New's own waits: reconnects are
// bounded, and an attempt never starts while another is in progress.
func TestWatchRetrySchedule(t *testing.T) {
	s := time.Second
	for _, tc := range []struct {
		name string
		err  error
		want []time.Duration
	}{
		{"lost", errors.New(`lost the connection to sink "collector"`), []time.Duration{1 * s, 2 * s, 4 * s, 8 * s, 16 * s, 30 * s, 30 * s, 30 * s, 30 * s}},
		{"too old", fmt.Errorf(`sink "collector": %w`, sinkquery.ErrFollowUnsupported), []time.Duration{TooOldRetry, TooOldRetry, TooOldRetry}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			enough := make(chan struct{})
			tries := &followTries{try: func(n int, ctx context.Context, line func([]byte) error) error {
				if n > len(tc.want) {
					close(enough)
					<-ctx.Done()
					return ctx.Err()
				}
				return tc.err
			}}
			f := &fakeLaptop{sink: "collector", expiries: pictureEx(), follow: tries.follow}
			h := newTestHoard(t, f, testNow)
			pauses := recordedPauses(h)
			w := startWatch(t, h)
			await(t, enough, "the last attempt")
			w.stop(t)
			if got := pauses(); !slices.Equal(got, tc.want) {
				t.Errorf("waits = %v; want %v", got, tc.want)
			}
			if n := tries.count(); n != len(tc.want)+1 {
				t.Errorf("%d attempts; want one more than the waits, %d", n, len(tc.want)+1)
			}
			if tries.overlap.Load() {
				t.Error("an attempt began while another was in progress")
			}
		})
	}
}

func TestNewSetsTheRetries(t *testing.T) {
	h := New(laptopdir.Dir{}, &fakeLaptop{})
	if h.retryMin != time.Second || h.retryMax != 30*time.Second || h.tooOldRetry != 5*time.Minute {
		t.Errorf("New's retries = %v, %v, %v; want 1s, 30s, 5m", h.retryMin, h.retryMax, h.tooOldRetry)
	}
}

func TestPauseWaitsOrStopsWithItsContext(t *testing.T) {
	start := time.Now()
	if !pause(context.Background(), 20*time.Millisecond) || time.Since(start) < 20*time.Millisecond {
		t.Errorf("pause(20ms) returned after %v; want true after 20ms", time.Since(start))
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	start = time.Now()
	if pause(ctx, time.Hour) || time.Since(start) > time.Second {
		t.Errorf("pause with its context ended returned true or took %v", time.Since(start))
	}
}

func TestWatchOlderSinkRetriesSlowly(t *testing.T) {
	tries := &followTries{try: func(n int, ctx context.Context, line func([]byte) error) error {
		return fmt.Errorf(`sink "collector": %w`, sinkquery.ErrFollowUnsupported)
	}}
	f := &fakeLaptop{sink: "collector", expiries: pictureEx(), follow: tries.follow}
	w := startWatch(t, watchHoard(t, f))
	e := w.next(t)
	if e.Type != EventDisconnected || !strings.Contains(e.Error, "the sink is too old to follow; upgrade it") {
		t.Fatalf("first event = %+v; want disconnected saying the sink is too old", e)
	}
	waitFor(t, "a second attempt", func() bool { return tries.count() >= 2 })
	at := tries.times()
	if gap := at[1].Sub(at[0]); gap < 500*time.Millisecond {
		t.Errorf("second attempt came %v after the first; want at least 500ms", gap)
	}
	w.quiet(t, 50*time.Millisecond) // the same words again are not sent again
}

func TestWatchSaysDisconnectedOncePerReason(t *testing.T) {
	tries := &followTries{try: func(n int, ctx context.Context, line func([]byte) error) error {
		switch {
		case n <= 5:
			return errors.New("same")
		case n == 6:
			return errors.New("other")
		}
		<-ctx.Done()
		return ctx.Err()
	}}
	f := &fakeLaptop{sink: "collector", expiries: pictureEx(), follow: tries.follow}
	h := watchHoard(t, f)
	recordedPauses(h)
	w := startWatch(t, h)
	got := []Event{w.next(t), w.next(t)}
	if got[0].Type != EventDisconnected || got[0].Error != "same" || got[1].Type != EventDisconnected || got[1].Error != "other" {
		t.Fatalf("events = %+v; want disconnected same, then disconnected other", got)
	}
	waitFor(t, "the seventh attempt", func() bool { return tries.count() >= 7 })
	w.quiet(t, 100*time.Millisecond)
}

func TestWatchWithNoSinkShowsLedgerRuns(t *testing.T) {
	f := &fakeLaptop{expiries: pictureEx()} // no sink, and FollowSink says so
	h := watchHoard(t, f)
	w := startWatch(t, h)
	e := w.next(t)
	if e.Type != EventDisconnected || e.Error != "the laptop has no sink" {
		t.Fatalf("first event = %+v; want disconnected: the laptop has no sink", e)
	}
	appendLines(t, h, submitLine("k1", "alpha", "repo-a", testNow))
	e = w.next(t)
	if !isRun("k1", ledger.StateNoReply)(e) {
		t.Fatalf("event = %q; want run k1 no_reply", eventsOf([]Event{e}))
	}
	w.quiet(t, 100*time.Millisecond)
}

func TestWatchDayKeyBusy(t *testing.T) {
	tries := &followTries{try: func(n int, ctx context.Context, line func([]byte) error) error {
		return fmt.Errorf("refreshing the client certificate: %w", laptopdir.ErrDayKeyBusy)
	}}
	f := &fakeLaptop{sink: "collector", expiries: pictureEx(), follow: tries.follow}
	w := startWatch(t, watchHoard(t, f))
	e := w.next(t)
	if e.Type != EventDisconnected || !strings.Contains(e.Error, laptopdir.ErrDayKeyBusy.Error()) {
		t.Fatalf("first event = %+v; want disconnected in the busy day key's words", e)
	}
	waitFor(t, "later attempts", func() bool { return tries.count() >= 3 })
}

// TestWatchNeverWritesWhatItReads: saving the sink's ending makes the
// ledger loop read it back, and that read writes nothing and sends nothing.
// It runs the real ledger and the real watcher in a temp directory.
func TestWatchNeverWritesWhatItReads(t *testing.T) {
	f := &fakeLaptop{sink: "collector", expiries: pictureEx()}
	h := watchHoard(t, f)
	appendLines(t, h, startedRun("k1", rid(1), testNow.Add(-time.Hour))...)
	f.follow = followWith(aSnapshot(hbRun(rid(1))), runEndLine(sinkEnd(rid(1), sinkNow.Add(-30*time.Minute))))
	w := startWatch(t, h)
	got := w.until(t, isRun("k1", ledger.StateEnded))
	if got[0].Type != EventSnapshot || !slices.ContainsFunc(got, isRun("k1", StateRunning)) {
		t.Fatalf("events = %q; want the snapshot, k1 running, then k1 ended", eventsOf(got))
	}
	if n := len(sinkLines(t, h)); n != 1 {
		t.Fatalf("the ledger holds %d sink endings; want 1", n)
	}

	// A line of the laptop's own after the saved ending: once it is read,
	// so has the saved ending been, which came before it in the file.
	appendLines(t, h, submitLine("k2", "alpha", "repo-a", testNow))
	got = w.until(t, isRun("k2", ledger.StateNoReply))
	for _, e := range got {
		if e.Type == EventRun && e.Run.Key == "k1" {
			t.Errorf("the saved ending, read back, sent %q; want nothing", eventsOf([]Event{e}))
		}
	}
	w.quiet(t, 2*time.Second)
	if n := len(sinkLines(t, h)); n != 1 {
		t.Errorf("the ledger holds %d sink endings after the read back; want 1", n)
	}
	if n := len(ledgerLines(t, h)); n != 4 {
		t.Errorf("the ledger holds %d lines; want 4: k1's two, its sink ending, k2's submit", n)
	}
}

// TestWatchSinkEndingBeforeTheStartedLine: the sink tells of the end of
// one of this laptop's runs before the ledger's started line is read. Once
// it is, the run is sent ended, never started, and the ending is saved
// once; the saved line read back sends nothing. Real ledger and watcher.
func TestWatchSinkEndingBeforeTheStartedLine(t *testing.T) {
	started := testNow.Add(-30 * time.Minute)
	f := &fakeLaptop{sink: "collector", expiries: pictureEx()}
	h := watchHoard(t, f)
	appendLines(t, h, submitLine("k1", "alpha", "repo-a", started.Add(-time.Minute)))
	f.follow = followWith(aSnapshot(), runEndLine(sinkEnd(rid(1), started)))
	w := startWatch(t, h)
	w.until(t, isRun(rid(1), ledger.StateEnded))

	appendLines(t, h, startedLine("k1", rid(1), "alpha", started))
	got := w.until(t, isRun("k1", ledger.StateEnded))
	for _, e := range got {
		if e.Type == EventRun && e.Run.Key == "k1" && e.Run.State != ledger.StateEnded {
			t.Errorf("k1 was sent %s; want only ended", e.Run.State)
		}
	}
	if n := len(sinkLines(t, h)); n != 1 {
		t.Fatalf("the ledger holds %d sink endings; want 1", n)
	}

	appendLines(t, h, submitLine("k2", "alpha", "repo-a", testNow))
	got = w.until(t, isRun("k2", ledger.StateNoReply))
	for _, e := range got {
		if e.Type == EventRun && e.Run.Key == "k1" {
			t.Errorf("the saved ending, read back, sent %q; want nothing", eventsOf([]Event{e}))
		}
	}
	w.quiet(t, time.Second)
	if n := len(sinkLines(t, h)); n != 1 {
		t.Errorf("the ledger holds %d sink endings after the read back; want 1", n)
	}
	if n := len(ledgerLines(t, h)); n != 4 {
		t.Errorf("the ledger holds %d lines; want 4: k1's two, its sink ending, k2's submit", n)
	}
}

func TestTwoWatchesShareALedger(t *testing.T) {
	// Both watches have read the ledger (each sends its snapshot after
	// its first read) before either is sent the ending: a watch that read
	// the other's saved ending first would rightly send nothing for it.
	both := make(chan struct{})
	follow := func(ctx context.Context, line func([]byte) error) error {
		if err := sendLines(line, aSnapshot(hbRun(rid(1)))); err != nil {
			return err
		}
		select {
		case <-both:
		case <-ctx.Done():
			return ctx.Err()
		}
		return followWith(runEndLine(sinkEnd(rid(1), sinkNow.Add(-30*time.Minute))))(ctx, line)
	}
	f1 := &fakeLaptop{sink: "collector", expiries: pictureEx(), follow: follow}
	f2 := &fakeLaptop{sink: "collector", expiries: pictureEx(), follow: follow}
	h1 := watchHoard(t, f1)
	appendLines(t, h1, startedRun("k1", rid(1), testNow.Add(-time.Hour))...)
	h2 := New(h1.dir, f2)
	h2.now = h1.now
	w1, w2 := startWatch(t, h1), startWatch(t, h2)
	w1.until(t, isType(EventSnapshot))
	w2.until(t, isType(EventSnapshot))
	close(both)
	w1.until(t, isRun("k1", ledger.StateEnded))
	w2.until(t, isRun("k1", ledger.StateEnded))
	appendLines(t, h1, submitLine("k2", "alpha", "repo-a", testNow))
	w1.until(t, isRun("k2", ledger.StateNoReply))
	w2.until(t, isRun("k2", ledger.StateNoReply))
	w1.quiet(t, 500*time.Millisecond)
	w2.quiet(t, 10*time.Millisecond)
	if n := len(sinkLines(t, h1)); n > 2 {
		t.Errorf("the ledger holds %d sink endings; want at most 2", n)
	}
	list := h1.Runs(context.Background(), RunsFilter{NoSink: true})
	var r1 []Run
	for _, r := range list.Runs {
		if r.RunID == rid(1) {
			r1 = append(r1, r)
		}
	}
	if len(r1) != 1 || r1[0].State != ledger.StateEnded {
		t.Errorf("Runs lists r1 as %+v; want once, ended", r1)
	}
}

func TestWatchGoesOnWithoutTheLedger(t *testing.T) {
	f := &fakeLaptop{sink: "collector", expiries: pictureEx(), follow: followWith(aSnapshot())}
	h := watchHoard(t, f)
	if err := os.WriteFile(h.dir.File("ledger"), []byte("not a directory\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	w := startWatch(t, h)
	if e := w.next(t); e.Type != EventSnapshot {
		t.Fatalf("event = %q; want the snapshot", eventsOf([]Event{e}))
	}
	w.stop(t)
	warn := w.warn.String()
	if strings.Count(warn, "\n") != 1 || !strings.HasSuffix(warn, "\n") || !strings.Contains(warn, "ledger") ||
		!strings.Contains(warn, "cannot watch it") || !strings.Contains(warn, "cannot read it") {
		t.Errorf("warn = %q; want one line naming the ledger, saying it can be neither watched nor read", warn)
	}
}

func TestWatchSaysOnceWhenTheLedgerCannotBeRead(t *testing.T) {
	skipAsRoot(t)
	f := &fakeLaptop{sink: "collector", expiries: pictureEx(), follow: followWith(aSnapshot(), heartbeatLine(beat("alpha", sinkNow.Add(time.Second))))}
	h := watchHoard(t, f)
	appendLines(t, h, submitLine("k1", "alpha", "repo-a", testNow))
	// The directory can be watched and listed; its week file cannot be read.
	week, err := filepath.Glob(filepath.Join(h.dir.File("ledger"), "*.jsonl"))
	if err != nil || len(week) != 1 {
		t.Fatalf("week files %v, %v; want one", week, err)
	}
	if err := os.Chmod(week[0], 0); err != nil {
		t.Fatal(err)
	}
	w := startWatch(t, h)
	checkEvents(t, []Event{w.next(t), w.next(t)}, EventSnapshot, "runner alpha up")
	w.stop(t)
	warn := w.warn.String()
	if strings.Count(warn, "\n") != 1 || !strings.Contains(warn, "ledger") || !strings.Contains(warn, filepath.Base(week[0])) {
		t.Errorf("warn = %q; want one line naming the ledger and the file it could not read", warn)
	}
}

func TestWatchSaysOnceWhenLedgerLinesAreSkipped(t *testing.T) {
	f := &fakeLaptop{sink: "collector", expiries: pictureEx(), follow: followWith(aSnapshot())}
	h := watchHoard(t, f)
	appendLines(t, h, submitLine("k1", "alpha", "repo-a", testNow))
	week, err := filepath.Glob(filepath.Join(h.dir.File("ledger"), "*.jsonl"))
	if err != nil || len(week) != 1 {
		t.Fatalf("week files %v, %v; want one", week, err)
	}
	file, err := os.OpenFile(week[0], os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteString("not a ledger line\n{\"kind\":\"\"}\n"); err != nil {
		t.Fatal(err)
	}
	file.Close()
	w := startWatch(t, h)
	if e := w.next(t); e.Type != EventSnapshot {
		t.Fatalf("event = %q; want the snapshot", eventsOf([]Event{e}))
	}
	w.stop(t)
	if warn := w.warn.String(); strings.Count(warn, "\n") != 1 || !strings.Contains(warn, "skipped 2 lines") {
		t.Errorf("warn = %q; want one line saying 2 lines were skipped", warn)
	}
}

func TestWatchSettlesAYoungSink(t *testing.T) {
	// A sink that started listening 300 ms short of QuietAfter ago.
	young := snapshotLine(sinkNow, sinkNow.Add(-sinkquery.QuietAfter+300*time.Millisecond))
	f := &fakeLaptop{sink: "collector", expiries: pictureEx(), follow: followWith(young)}
	h := watchHoard(t, f)
	start := time.Now()
	h.now = func() time.Time { return testNow.Add(time.Since(start)) }
	w := startWatch(t, h)
	e := w.next(t)
	if e.Type != EventSnapshot || e.Health.Runners[0].State != "" {
		t.Fatalf("event = %+v; want a snapshot with alpha's state null", e)
	}
	e = w.next(t)
	if e.Type != EventRunner || e.Runner.Name != "alpha" || e.Runner.State != RunnerQuiet {
		t.Fatalf("event = %q; want runner alpha quiet", eventsOf([]Event{e}))
	}
	if since := time.Since(start); since < 300*time.Millisecond {
		t.Errorf("alpha went quiet %v after the start; want no sooner than 300ms", since)
	}
	for range 3 { // bravo, charlie, delta
		if e := w.next(t); e.Type != EventRunner || e.Runner.State != RunnerQuiet {
			t.Fatalf("event = %q; want a runner quiet", eventsOf([]Event{e}))
		}
	}
	w.quiet(t, 200*time.Millisecond)
}

var errClosed = errors.New("output closed")

func TestWatchReturnsWhenOutputFails(t *testing.T) {
	followCtx := make(chan context.Context, 1)
	f := &fakeLaptop{sink: "collector", expiries: pictureEx(), follow: func(ctx context.Context, line func([]byte) error) error {
		followCtx <- ctx
		return followWith(aSnapshot())(ctx, line)
	}}
	h := watchHoard(t, f)
	done := make(chan error, 1)
	go func() { done <- h.Watch(context.Background(), func(Event) error { return errClosed }, &lockedBuffer{}) }()
	select {
	case err := <-done:
		if !errors.Is(err, errClosed) {
			t.Fatalf("Watch = %v; want errClosed", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Watch did not return within 1s of its output failing")
	}
	select {
	case ctx := <-followCtx:
		if ctx.Err() == nil {
			t.Error("the follow's context is still live after Watch returned")
		}
	default:
		t.Error("Watch never followed the sink")
	}
}

// TestWatchOutputFailingAfterItsContextEnds: an out that fails because
// the context ended, as a writer closed on interrupt does, is no failure.
func TestWatchOutputFailingAfterItsContextEnds(t *testing.T) {
	f := &fakeLaptop{sink: "collector", expiries: pictureEx(), follow: followWith(aSnapshot())}
	h := watchHoard(t, f)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var called atomic.Bool
	out := func(Event) error {
		called.Store(true)
		cancel()
		return errClosed
	}
	done := make(chan error, 1)
	go func() { done <- h.Watch(ctx, out, &lockedBuffer{}) }()
	select {
	case err := <-done:
		if err != nil || !called.Load() {
			t.Errorf("Watch = %v, out called %v; want nil after out was called", err, called.Load())
		}
	case <-time.After(5 * time.Second):
		cancel()
		t.Fatal("Watch did not return within 5s")
	}
}

func TestWatchStopsWithItsContext(t *testing.T) {
	warmUp(t)
	f := &fakeLaptop{sink: "collector", expiries: pictureEx(), follow: followWith(aSnapshot())}
	h := watchHoard(t, f)
	appendLines(t, h, startedRun("k1", rid(1), testNow.Add(-time.Hour))...)
	before := openDescriptors(t)
	w := startWatch(t, h)
	w.next(t)
	if err := w.stop(t); err != nil {
		t.Errorf("Watch = %v; want nil", err)
	}
	if after := settledDescriptors(t, before); after != before {
		t.Errorf("%d descriptors open after Watch; want %d, as before", after, before)
	}
}

// warmUp runs one Watch to its end, so what the process starts once and
// keeps (a timer's kqueue on macOS, the runtime's own goroutines) is there
// before a test counts.
func warmUp(t *testing.T) {
	t.Helper()
	f := &fakeLaptop{sink: "collector", expiries: pictureEx(), follow: followWith(aSnapshot())}
	w := startWatch(t, watchHoard(t, f))
	w.next(t)
	w.stop(t)
	time.Sleep(10 * time.Millisecond)
}

// TestWatchLeavesNothingBehind ends Watch's context at each moment it can
// be waiting: mid-stream, mid-backoff, mid-ask. Watch returns at once and
// leaves no goroutine, watcher or descriptor.
func TestWatchLeavesNothingBehind(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setUp func(h *Hoard, f *fakeLaptop, ready func())
	}{
		{"mid-stream", func(h *Hoard, f *fakeLaptop, ready func()) {
			f.follow = func(ctx context.Context, line func([]byte) error) error {
				if err := sendLines(line, aSnapshot()); err != nil {
					return err
				}
				ready()
				<-ctx.Done()
				return ctx.Err()
			}
		}},
		{"mid-backoff", func(h *Hoard, f *fakeLaptop, ready func()) {
			h.retryMin = time.Hour
			f.follow = func(context.Context, func([]byte) error) error { return errors.New("lost") }
			h.pause = func(ctx context.Context, d time.Duration) bool {
				ready()
				return pause(ctx, d)
			}
		}},
		{"mid-ask", func(h *Hoard, f *fakeLaptop, ready func()) {
			// k1 is not listed, so asked about; the heartbeat waits to be
			// handed over while the ask goes on.
			f.follow = followWith(aSnapshot(), heartbeatLine(beat("alpha", sinkNow.Add(time.Second))))
			f.answer = func(ctx context.Context, req sinkquery.Request) ([]byte, error) {
				ready()
				<-ctx.Done()
				return nil, ctx.Err()
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			warmUp(t)
			f := &fakeLaptop{sink: "collector", expiries: pictureEx()}
			h := watchHoard(t, f)
			appendLines(t, h, startedRun("k1", rid(1), testNow.Add(-time.Hour))...)
			reached := make(chan struct{})
			var once sync.Once
			tc.setUp(h, f, func() { once.Do(func() { close(reached) }) })

			goroutines, descriptors := runtime.NumGoroutine(), openDescriptors(t)
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan error, 1)
			go func() { done <- h.Watch(ctx, func(Event) error { return nil }, &lockedBuffer{}) }()
			select {
			case <-reached:
			case <-time.After(5 * time.Second):
				t.Fatalf("Watch never reached %s", tc.name)
			}
			cancel()
			select {
			case err := <-done:
				if err != nil {
					t.Errorf("Watch = %v; want nil", err)
				}
			case <-time.After(time.Second):
				t.Fatal("Watch did not return within 1s of its context ending")
			}
			if n := settledGoroutines(goroutines); n > goroutines {
				t.Errorf("%d goroutines after Watch; want %d, as before", n, goroutines)
			}
			if n := settledDescriptors(t, descriptors); n != descriptors {
				t.Errorf("%d descriptors open after Watch; want %d, as before", n, descriptors)
			}
		})
	}
}

// TestWatchWaitsForASlowConsumer: while out has not returned, Watch takes
// nothing more from the sink's stream or the ledger, and buffers nothing:
// the stream's next line waits, and the ledger's lines wait in the ledger.
// Once out returns, every ledger line written meanwhile is sent.
func TestWatchWaitsForASlowConsumer(t *testing.T) {
	var handed atomic.Int32
	f := &fakeLaptop{sink: "collector", expiries: pictureEx(), follow: func(ctx context.Context, line func([]byte) error) error {
		for i := 0; i < 1000; i++ {
			l := aSnapshot()
			if i > 0 {
				l = heartbeatLine(beat("alpha", sinkNow.Add(time.Duration(i)*time.Second)))
			}
			handed.Add(1)
			if err := sendLines(line, l); err != nil {
				return err
			}
		}
		<-ctx.Done()
		return ctx.Err()
	}}
	h := watchHoard(t, f)
	release := make(chan struct{})
	events := make(chan Event, 10000)
	var calls atomic.Int32
	out := func(e Event) error {
		if calls.Add(1) == 1 {
			<-release
		}
		events <- e
		return nil
	}
	var releaseOnce sync.Once
	letGo := func() { releaseOnce.Do(func() { close(release) }) }
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	stopped := make(chan struct{})
	go func() { done <- h.Watch(ctx, out, &lockedBuffer{}); close(stopped) }()
	// On any exit, a failure included: out let go, Watch ended and waited for.
	t.Cleanup(func() {
		letGo()
		cancel()
		select {
		case <-stopped:
		case <-time.After(time.Second):
			t.Error("Watch did not return within 1s of its context ending")
		}
	})

	waitFor(t, "the first event", func() bool { return calls.Load() == 1 })
	for i := range 20 {
		appendLines(t, h, submitLine(fmt.Sprintf("k%d", i), "alpha", "repo-a", testNow))
	}
	time.Sleep(300 * time.Millisecond)
	if n := handed.Load(); n > 2 {
		t.Errorf("the stream handed over %d lines while out was blocked; want at most 2, the one being sent and the next", n)
	}
	if n := calls.Load(); n != 1 {
		t.Errorf("out was called %d times while its first call was blocked", n)
	}

	letGo()
	seen := map[string]bool{}
	deadline := time.After(5 * time.Second)
	for len(seen) < 20 {
		select {
		case e := <-events:
			if e.Type == EventRun && e.Run.State == ledger.StateNoReply {
				seen[e.Run.Key] = true
			}
		case <-deadline:
			t.Fatalf("after out caught up, %d of the 20 ledger runs were sent", len(seen))
		}
	}
	waitFor(t, "the whole stream", func() bool { return handed.Load() == 1000 })
}

// TestWatchStopsAfterASlowOutReturns: a context that ends while out is
// blocked makes Watch return as soon as out does, sending nothing more.
func TestWatchStopsAfterASlowOutReturns(t *testing.T) {
	f := &fakeLaptop{sink: "collector", expiries: pictureEx(), follow: followWith(aSnapshot(), heartbeatLine(beat("alpha", sinkNow)))}
	h := watchHoard(t, f)
	release := make(chan struct{})
	var calls atomic.Int32
	out := func(Event) error {
		calls.Add(1)
		<-release
		return nil
	}
	var releaseOnce sync.Once
	letGo := func() { releaseOnce.Do(func() { close(release) }) }
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	stopped := make(chan struct{})
	go func() { done <- h.Watch(ctx, out, &lockedBuffer{}); close(stopped) }()
	t.Cleanup(func() {
		letGo()
		cancel()
		select {
		case <-stopped:
		case <-time.After(time.Second):
			t.Error("Watch did not return within 1s of its context ending")
		}
	})
	waitFor(t, "the first event", func() bool { return calls.Load() == 1 })
	cancel()
	time.Sleep(50 * time.Millisecond)
	letGo()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("Watch = %v; want nil", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Watch did not return within 1s of out returning")
	}
	if n := calls.Load(); n != 1 {
		t.Errorf("out was called %d times; want once, nothing after the context ended", n)
	}
}

func TestWatchAsksForEndingsMissedWhileDisconnected(t *testing.T) {
	end := sinkEnd(rid(1), sinkNow.Add(-30*time.Minute))
	f := &fakeLaptop{sink: "collector", expiries: pictureEx(), follow: followWith(aSnapshot())}
	f.answer = sinkWith(t, []sinkquery.RunEnd{end}, nil)
	h := watchHoard(t, f)
	appendLines(t, h, startedRun("k1", rid(1), testNow.Add(-time.Hour))...)
	w := startWatch(t, h)
	got := w.until(t, isRun("k1", ledger.StateEnded))
	if got[0].Type != EventSnapshot {
		t.Fatalf("events = %q; want the snapshot first", eventsOf(got))
	}
	reqs := f.requests()
	if len(reqs) != 1 || reqs[0].Name != sinkquery.Runs || !slices.Equal(reqs[0].RunIDs, []string{rid(1)}) || reqs[0].Hours != 2 {
		t.Errorf("requests = %+v; want one runs query for r1 over 2 hours", reqs)
	}
	w.quiet(t, 300*time.Millisecond)
	if n := len(sinkLines(t, h)); n != 1 {
		t.Errorf("the ledger holds %d sink endings; want the one asked for", n)
	}
}

func TestWatchAsksInBatchesOf500(t *testing.T) {
	f := &fakeLaptop{sink: "collector", expiries: pictureEx(), follow: followWith(aSnapshot())}
	h := watchHoard(t, f)
	var lines []ledger.Line
	for n := 1; n <= 501; n++ {
		lines = append(lines, startedRun(fmt.Sprintf("k%d", n), rid(n), testNow.Add(-time.Hour))...)
	}
	appendLines(t, h, lines...)
	w := startWatch(t, h)
	w.next(t)
	waitFor(t, "two requests", func() bool { return len(f.requests()) == 2 })
	reqs := f.requests()
	if len(reqs[0].RunIDs) != 500 || len(reqs[1].RunIDs) != 1 {
		t.Errorf("batches of %d and %d run IDs; want 500 and 1", len(reqs[0].RunIDs), len(reqs[1].RunIDs))
	}
	w.quiet(t, 100*time.Millisecond)
	if n := len(f.requests()); n != 2 {
		t.Errorf("%d requests; want 2", n)
	}
}

func TestWatchAskStaysWithinItsBudget(t *testing.T) {
	f := &fakeLaptop{sink: "collector", expiries: pictureEx()}
	f.follow = followWith(aSnapshot(), heartbeatLine(beat("alpha", sinkNow.Add(time.Second))))
	var deadlines []time.Time
	var mu sync.Mutex
	f.answer = func(ctx context.Context, req sinkquery.Request) ([]byte, error) {
		d, _ := ctx.Deadline()
		mu.Lock()
		deadlines = append(deadlines, d)
		first := len(deadlines) == 1
		mu.Unlock()
		if first {
			return nil, nil // answered, with no endings
		}
		<-ctx.Done()
		return nil, ctx.Err()
	}
	h := watchHoard(t, f)
	h.budget = 200 * time.Millisecond
	var lines []ledger.Line
	for n := 1; n <= 501; n++ {
		lines = append(lines, startedRun(fmt.Sprintf("k%d", n), rid(n), testNow.Add(-time.Hour))...)
	}
	appendLines(t, h, lines...)
	start := time.Now()
	w := startWatch(t, h)
	got := w.until(t, isType(EventRunner))
	if since := time.Since(start); since > 2*time.Second {
		t.Errorf("the heartbeat after the snapshot came %v after the start; want the ask to give up after 200ms", since)
	}
	if got[0].Type != EventSnapshot || len(got) != 2 {
		t.Errorf("events = %q; want the snapshot, then the heartbeat's runner event", eventsOf(got))
	}
	mu.Lock()
	defer mu.Unlock()
	if len(deadlines) != 2 || !deadlines[0].Equal(deadlines[1]) || deadlines[0].After(start.Add(200*time.Millisecond+time.Second)) {
		t.Errorf("the two batches' deadlines = %v; want one budget of 200ms for both", deadlines)
	}
}

func TestWatchMissedEndingsQueryFailureIsQuiet(t *testing.T) {
	f := &fakeLaptop{sink: "collector", expiries: pictureEx()}
	f.follow = followWith(aSnapshot(), heartbeatLine(beat("alpha", sinkNow.Add(time.Second))))
	f.answer = func(context.Context, sinkquery.Request) ([]byte, error) {
		return nil, fmt.Errorf(`sink "collector": %w`, sinkquery.ErrUnsupported)
	}
	h := watchHoard(t, f)
	appendLines(t, h, startedRun("k1", rid(1), testNow.Add(-time.Hour))...)
	w := startWatch(t, h)
	got := w.until(t, isType(EventRunner))
	checkEvents(t, got, EventSnapshot, "runner alpha up")
	w.quiet(t, 100*time.Millisecond)
	if warn := w.warn.String(); warn != "" {
		t.Errorf("warn = %q; want nothing", warn)
	}
}

func TestWatchFailsWhenTheLaptopsFilesCannotBeRead(t *testing.T) {
	var followed atomic.Bool
	f := &fakeLaptop{sink: "collector", expiriesErr: errors.New("client.json: unreadable"),
		follow: func(context.Context, func([]byte) error) error { followed.Store(true); return errors.New("lost") }}
	h := watchHoard(t, f)
	err := h.Watch(context.Background(), func(Event) error { return nil }, &lockedBuffer{})
	if err == nil || !strings.Contains(err.Error(), "unreadable") {
		t.Errorf("Watch = %v; want the laptop's files' error", err)
	}
	if followed.Load() {
		t.Error("Watch followed the sink")
	}
	if _, err := os.Stat(h.dir.File("ledger")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the ledger directory: %v; want it not made, as nothing was watched", err)
	}
}

func TestWatchRereadsExpiriesAtEachSnapshot(t *testing.T) {
	f := &fakeLaptop{sink: "collector", expiries: pictureEx()}
	later := testNow.Add(20 * time.Hour)
	tries := &followTries{try: func(n int, ctx context.Context, line func([]byte) error) error {
		switch n {
		case 2:
			// Read by Watch only after it has taken this attempt's line.
			f.expiries.DayKey = later
		case 3:
			f.expiriesErr = errors.New("client.json: unreadable")
		}
		if err := sendLines(line, aSnapshot()); err != nil {
			return err
		}
		if n == 3 {
			<-ctx.Done()
			return ctx.Err()
		}
		return errors.New("lost")
	}}
	f.follow = tries.follow
	h := watchHoard(t, f)
	recordedPauses(h)
	w := startWatch(t, h)
	var snapshots []Event
	for len(snapshots) < 3 {
		if e := w.next(t); e.Type == EventSnapshot {
			snapshots = append(snapshots, e)
		}
	}
	for i, want := range []time.Time{testNow.Add(10 * time.Hour), later, later} {
		if got := snapshots[i].Health.Laptop.DayKey.Expires; got == nil || !got.Equal(want) {
			t.Errorf("snapshot %d's day key ends %v; want %v", i+1, got, want)
		}
	}
}

func TestWatchWarnsWhenAnEndingCannotBeSaved(t *testing.T) {
	skipAsRoot(t)
	f := &fakeLaptop{sink: "collector", expiries: pictureEx()}
	f.follow = followWith(aSnapshot(hbRun(rid(1))), runEndLine(sinkEnd(rid(1), sinkNow.Add(-30*time.Minute))))
	h := watchHoard(t, f)
	appendLines(t, h, startedRun("k1", rid(1), testNow.Add(-time.Hour))...)
	// The ending goes to the week file that already holds k1's lines.
	week, err := filepath.Glob(filepath.Join(h.dir.File("ledger"), "*.jsonl"))
	if err != nil || len(week) != 1 {
		t.Fatalf("week files %v, %v; want one", week, err)
	}
	if err := os.Chmod(week[0], 0o400); err != nil {
		t.Fatal(err)
	}
	w := startWatch(t, h)
	w.until(t, isRun("k1", ledger.StateEnded))
	w.stop(t)
	warn := w.warn.String()
	if strings.Count(warn, "\n") != 1 || !strings.Contains(warn, rid(1)) {
		t.Errorf("warn = %q; want one line naming the run whose ending was not saved", warn)
	}
}

// A line that cannot be decoded is skipped and said once a connection on
// warn, naming the sink and not echoing the line; the stream goes on.
func TestWatchSkipsALineItCannotDecode(t *testing.T) {
	bad := [][]byte{[]byte("not json secret-one"), []byte(`{"type":"heartbeat","heartbeat":"secret-two"}`)}
	tries := &followTries{try: func(n int, ctx context.Context, line func([]byte) error) error {
		if n == 1 {
			if err := sendLines(line, aSnapshot()); err != nil {
				return err
			}
			for _, b := range bad {
				if err := line(b); err != nil {
					return err
				}
			}
			if err := sendLines(line, heartbeatLine(beat("alpha", sinkNow.Add(30*time.Second)))); err != nil {
				return err
			}
			return errors.New("lost")
		}
		if err := line(bad[0]); err != nil {
			return err
		}
		return followWith(aSnapshot())(ctx, line)
	}}
	f := &fakeLaptop{sink: "collector", expiries: pictureEx(), follow: tries.follow}
	h := watchHoard(t, f)
	recordedPauses(h)
	w := startWatch(t, h)
	got := w.until(t, isType(EventConnected))
	got = append(got, w.next(t))
	checkEvents(t, got, EventSnapshot, "runner alpha up", EventDisconnected, EventConnected, EventSnapshot)
	if got[2].Error != "lost" {
		t.Errorf("disconnected error = %q; want lost, the attempt's own end", got[2].Error)
	}
	warn := w.warn.String()
	if strings.Count(warn, "\n") != 2 || strings.Count(warn, `"collector"`) != 2 || strings.Contains(warn, "secret") {
		t.Errorf("warn = %q; want one line a connection, naming the sink, without the line's bytes", warn)
	}
}

// rereadStep is one step of a healthy stream: change the laptop's files,
// move the laptop's clock, then send a heartbeat from each of beats.
type rereadStep struct {
	change func(*owner.Expiries)
	after  time.Duration
	beats  []string
}

// watchRereads runs Watch over a stream that sends aSnapshot and then each
// of steps, with the laptop's files first ex and the laptop's clock moving
// tick at each reading, and returns the events of the steps: want of them,
// and fails if more come.
func watchRereads(t *testing.T, ex owner.Expiries, tick time.Duration, steps []rereadStep, want int) []Event {
	t.Helper()
	clock := &steppedClock{t: testNow, tick: tick}
	f := &fakeLaptop{sink: "collector", expiries: ex}
	sent := sinkNow
	f.follow = func(ctx context.Context, line func([]byte) error) error {
		if err := sendLines(line, aSnapshot()); err != nil {
			return err
		}
		for _, s := range steps {
			// A line of a type watch does not know: its handing over waits
			// until the loop is done with the line before, so the files
			// change while the loop does not read them.
			if err := line([]byte(`{"type":"later"}`)); err != nil {
				return err
			}
			if s.change != nil {
				s.change(&f.expiries)
			}
			clock.add(s.after)
			sent = sent.Add(s.after)
			for _, r := range s.beats {
				if err := sendLines(line, heartbeatLine(beat(r, sent))); err != nil {
					return err
				}
			}
		}
		<-ctx.Done()
		return ctx.Err()
	}
	h := watchHoard(t, f)
	h.now = clock.now
	w := startWatch(t, h)
	if e := w.next(t); e.Type != EventSnapshot {
		t.Fatalf("first event %q; want the snapshot", eventsOf([]Event{e}))
	}
	var got []Event
	for range want {
		got = append(got, w.next(t))
	}
	w.quiet(t, 100*time.Millisecond)
	return got
}

// without is ex without the runner name.
func without(ex owner.Expiries, name string) owner.Expiries {
	ex.Runners = slices.DeleteFunc(slices.Clone(ex.Runners), func(m owner.MemberInfo) bool { return m.Name == name })
	return ex
}

func TestWatchRereadsTheLaptopsFilesForANewRunner(t *testing.T) {
	added := func(ex *owner.Expiries) { *ex = pictureEx() }
	got := watchRereads(t, without(pictureEx(), "charlie"), 0, []rereadStep{{change: added, after: time.Second, beats: []string{"charlie"}}}, 1)
	checkEvents(t, got, EventSnapshot)
	// The snapshot is the picture's whole health, as the first one is.
	if c := runnerByName(t, *got[0].Health, "charlie"); c.State != RunnerUp {
		t.Errorf("charlie is %q; want up", c.State)
	}
	if !got[0].Time.Equal(testNow.Add(time.Second)) || !got[0].Health.Time.Equal(testNow.Add(time.Second)) {
		t.Errorf("snapshot at %v, health at %v; want the laptop's clock, %v", got[0].Time, got[0].Health.Time, testNow.Add(time.Second))
	}
}

func TestWatchRereadsTheLaptopsFilesAtMostOnceAMinute(t *testing.T) {
	removed := func(ex *owner.Expiries) { *ex = without(pictureEx(), "bravo") }
	got := watchRereads(t, pictureEx(), 0, []rereadStep{
		{change: removed, after: 30 * time.Second, beats: []string{"alpha"}},
		{after: 30 * time.Second, beats: []string{"alpha"}},
	}, 3)
	checkEvents(t, got, "runner alpha up", "runner alpha up", EventSnapshot)
	for _, r := range got[2].Health.Runners {
		if r.Name == "bravo" {
			t.Errorf("bravo is still in the snapshot")
		}
	}
}

// A time JSON cannot give, as a cached expiry written in the wrong unit
// can be, does not hide a change elsewhere in the files.
func TestWatchRereadWithATimeJSONCannotGive(t *testing.T) {
	ex := pictureEx()
	ex.Sinks[1].HostCertExpires = time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)
	removed := func(ex *owner.Expiries) { *ex = without(*ex, "bravo") }
	got := watchRereads(t, ex, 0, []rereadStep{{change: removed, after: 61 * time.Second, beats: []string{"alpha"}}}, 2)
	checkEvents(t, got, "runner alpha up", EventSnapshot)
}

func TestWatchRereadsARenewedCertificate(t *testing.T) {
	renewed := testNow.Add(90 * 24 * time.Hour)
	renew := func(ex *owner.Expiries) {
		*ex = pictureEx()
		ex.Runners[0].HostCertExpires = renewed
		ex.DayKey = renewed
	}
	got := watchRereads(t, pictureEx(), 0, []rereadStep{
		{change: renew, after: 30 * time.Second, beats: []string{"alpha"}},
		{after: 31 * time.Second, beats: []string{"alpha"}},
	}, 3)
	checkEvents(t, got, "runner alpha up", "runner alpha up", EventSnapshot)
	hl := got[2].Health
	if a := runnerByName(t, *hl, "alpha"); a.HostCert.Expires == nil || !a.HostCert.Expires.Equal(renewed) {
		t.Errorf("alpha's host cert ends %v; want %v", a.HostCert.Expires, renewed)
	}
	if e := hl.Laptop.DayKey.Expires; e == nil || !e.Equal(renewed) {
		t.Errorf("the day key ends %v; want %v", e, renewed)
	}
}

func TestWatchUnchangedFilesSendNothing(t *testing.T) {
	// The laptop's clock moves between any two readings, so a runner's age
	// does too.
	got := watchRereads(t, without(pictureEx(), "charlie"), time.Millisecond, []rereadStep{
		{after: 61 * time.Second, beats: []string{"alpha", "charlie"}},
		{after: time.Second, beats: []string{"charlie"}},
	}, 1)
	checkEvents(t, got, "runner alpha up")
}

// Reading the files again while following one sink does not give the
// picture the name of another the laptop has since chosen: the stream is
// still the first one's. The next connection's snapshot takes the new name.
func TestWatchRereadKeepsTheFollowedSinksName(t *testing.T) {
	clock := &steppedClock{t: testNow}
	f := &fakeLaptop{sink: "collector", expiries: pictureEx()}
	f.follow = func(ctx context.Context, line func([]byte) error) error {
		if err := sendLines(line, aSnapshot()); err != nil {
			return err
		}
		if err := line([]byte(`{"type":"later"}`)); err != nil {
			return err
		}
		clock.add(61 * time.Second)
		f.sink = "yankee"
		f.expiries.DayKey = testNow.Add(20 * time.Hour)
		if err := sendLines(line, heartbeatLine(beat("alpha", sinkNow.Add(61*time.Second)))); err != nil {
			return err
		}
		<-ctx.Done()
		return ctx.Err()
	}
	h := watchHoard(t, f)
	h.now = clock.now
	w := startWatch(t, h)
	w.next(t)
	got := w.until(t, isType(EventSnapshot))
	if name := got[len(got)-1].Health.Sink.Name; name != "collector" {
		t.Errorf("the snapshot's sink is %q; want collector, the one followed", name)
	}
}

// A disconnected event's sink is the SinkStatus Health gives for the same
// failure, so a viewer can tell the causes apart without reading words.
func TestWatchDisconnectedCarriesTheSinkStatus(t *testing.T) {
	for _, c := range []struct {
		name string
		sink string
		err  error
		want SinkStatus
	}{
		{"day key in use", "collector", fmt.Errorf("refreshing the client certificate: %w", laptopdir.ErrDayKeyBusy),
			SinkStatus{Name: "collector", Asked: true, DayKeyBusy: true}},
		{"no sink", "", ErrNoSink, SinkStatus{Skipped: ErrNoSink.Error()}},
		{"too old", "collector", fmt.Errorf(`sink "collector": %w`, sinkquery.ErrFollowUnsupported),
			SinkStatus{Name: "collector", Asked: true, TooOld: true}},
		{"unreachable", "collector", errors.New(`lost the connection to sink "collector"`),
			SinkStatus{Name: "collector", Asked: true}},
		// The laptop's errors for these, as owner.Laptop gives them from
		// FollowSink and QuerySink (TestFollowSinkNeverAsksTheAgent).
		{"day key ended", "collector", fmt.Errorf("%w (or run `allmyram renew-day-key`)", laptopdir.DayKeyError(laptopdir.DayKeyEnded, "the day key has expired; run an allmyram command at a terminal to renew it")),
			SinkStatus{Name: "collector", Asked: true, DayKeyProblem: laptopdir.DayKeyEnded}},
		{"no day key", "collector", fmt.Errorf("%w (or run `allmyram renew-day-key`)", laptopdir.DayKeyError(laptopdir.NoDayKey, "the laptop has no day key yet; run an allmyram command at a terminal to make one")),
			SinkStatus{Name: "collector", Asked: true, DayKeyProblem: laptopdir.NoDayKey}},
		{"day key broken", "collector", fmt.Errorf("%w (or run `allmyram renew-day-key`)", laptopdir.DayKeyError(laptopdir.DayKeyBroken, "day-key-cert.pub is missing; run `allmyram renew-day-key` to replace the day key")),
			SinkStatus{Name: "collector", Asked: true, DayKeyProblem: laptopdir.DayKeyBroken}},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := &fakeLaptop{sink: c.sink, expiries: pictureEx(),
				answer: func(context.Context, sinkquery.Request) ([]byte, error) { return nil, c.err },
				follow: func(ctx context.Context, line func([]byte) error) error { return c.err },
			}
			hl, err := newTestHoard(t, f, testNow).Health(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			w := startWatch(t, watchHoard(t, f))
			e := w.next(t)
			if e.Type != EventDisconnected || e.Sink == nil {
				t.Fatalf("event = %+v; want disconnected with the sink's status", e)
			}
			if got, want := mustJSON(t, e.Sink), mustJSON(t, hl.Sink.SinkStatus); got != want {
				t.Errorf("disconnected's sink = %s; want Health's, %s", got, want)
			}
			// What tells the causes apart is in the status itself.
			if e.Sink.DayKeyBusy != c.want.DayKeyBusy || e.Sink.DayKeyProblem != c.want.DayKeyProblem || e.Sink.TooOld != c.want.TooOld ||
				e.Sink.Skipped != c.want.Skipped || e.Sink.Name != c.want.Name ||
				e.Sink.Asked != c.want.Asked || e.Sink.Answered {
				t.Errorf("disconnected's sink = %+v; want %+v", *e.Sink, c.want)
			}
			if c.want.Skipped == "" && e.Sink.Error != c.err.Error() {
				t.Errorf("disconnected's sink error = %q; want %q", e.Sink.Error, c.err.Error())
			}
		})
	}
}

// countingLaptop is a fakeLaptop that counts reads of the laptop's files.
type countingLaptop struct {
	*fakeLaptop
	reads atomic.Int32
}

func (c *countingLaptop) Expiries() (owner.Expiries, error) {
	c.reads.Add(1)
	return c.fakeLaptop.Expiries()
}

// A runner the sink hears that this laptop's roster lacks has the files
// read again at most once a minute, like any other; one added to the
// roster later still shows within a minute of its heartbeats.
func TestWatchStrangerHeartbeatsRereadAtMostOnceAMinute(t *testing.T) {
	clock := &steppedClock{t: testNow}
	f := &fakeLaptop{sink: "collector", expiries: without(pictureEx(), "charlie")}
	counted := &countingLaptop{fakeLaptop: f}
	var readsBefore int32
	f.follow = func(ctx context.Context, line func([]byte) error) error {
		if err := sendLines(line, aSnapshot()); err != nil {
			return err
		}
		sent := sinkNow
		// Ten minutes of two strangers heartbeating every 30 s, 15 s apart:
		// charlie, and echo, which no roster here names.
		for range 20 {
			for _, r := range []string{"charlie", "echo"} {
				clock.add(15 * time.Second)
				sent = sent.Add(15 * time.Second)
				if err := sendLines(line, heartbeatLine(beat(r, sent))); err != nil {
					return err
				}
			}
		}
		// Handed over only once the loop is done with the last heartbeat.
		if err := line([]byte(`{"type":"later"}`)); err != nil {
			return err
		}
		readsBefore = counted.reads.Load()
		f.expiries = pictureEx()
		for range 2 {
			clock.add(30 * time.Second)
			sent = sent.Add(30 * time.Second)
			if err := sendLines(line, heartbeatLine(beat("charlie", sent))); err != nil {
				return err
			}
		}
		<-ctx.Done()
		return ctx.Err()
	}
	h := watchHoard(t, f)
	h.laptop = counted
	h.now = clock.now
	w := startWatch(t, h)
	w.next(t)
	got := w.until(t, isType(EventSnapshot))
	if c := runnerByName(t, *got[len(got)-1].Health, "charlie"); c.State != RunnerUp {
		t.Errorf("charlie is %q in the snapshot; want up", c.State)
	}
	// Watch's start and the connection's snapshot read once each, and each
	// stranger's first heartbeat once; then at most one read a minute over
	// the ten minutes.
	if n := readsBefore; n > 2+2+10 {
		t.Errorf("%d reads of the laptop's files in ten minutes of strangers' heartbeats; want at most %d", n, 2+2+10)
	}
}

// A runner event that changes the verdict or its problems is followed by a
// snapshot, so a viewer that replaces runners by name does not keep a stale
// verdict; one that changes neither is not.
func TestWatchSendsASnapshotWhenTheVerdictChanges(t *testing.T) {
	hb := beat("alpha", sinkNow, hbRun(rid(1)))
	f := &fakeLaptop{sink: "collector", expiries: pictureEx(), follow: followWith(
		snapshotLine(sinkNow, sinkNow.Add(-time.Hour), hb),
		heartbeatLine(beat("alpha", sinkNow.Add(30*time.Second), hbRun(rid(1)))),
		quietLine(hb, rowTimep(sinkNow.Add(100*time.Second))),
		heartbeatLine(beat("alpha", sinkNow.Add(2*time.Minute))),
	)}
	w := startWatch(t, watchHoard(t, f))
	first := w.next(t)
	if first.Type != EventSnapshot || first.Health.Verdict != VerdictOK {
		t.Fatalf("first event = %+v; want a snapshot, ok", first)
	}
	got := w.until(t, func(e Event) bool { return e.Type == EventSnapshot })
	checkEvents(t, got, "run "+rid(1)+" running", "runner alpha up", "runner alpha lost", "run "+rid(1)+" unknown", EventSnapshot)
	if hl := got[len(got)-1].Health; hl.Verdict != VerdictWrong || len(hl.Problems) != 1 || hl.Problems[0].Level != VerdictWrong || !strings.HasPrefix(hl.Problems[0].Text, "alpha is lost") {
		t.Errorf("snapshot verdict %q, problems %q; want wrong, alpha lost", hl.Verdict, hl.Problems)
	}
	got = w.until(t, func(e Event) bool { return e.Type == EventSnapshot })
	checkEvents(t, got, "runner alpha up", "run "+rid(1)+" ended", EventSnapshot)
	if hl := got[len(got)-1].Health; hl.Verdict != VerdictOK || len(hl.Problems) != 0 {
		t.Errorf("snapshot verdict %q, problems %q; want ok, none", hl.Verdict, hl.Problems)
	}
	w.quiet(t, 100*time.Millisecond)
}

// A viewer drops every run from elsewhere that no runner of a snapshot
// lists, and a snapshot lists only the laptop's runners: a run on a runner
// the laptop's files lack is sent again after every snapshot, so the viewer
// keeps it while it runs.
func TestWatchSnapshotsKeepRunsOnARunnerTheLaptopLacks(t *testing.T) {
	hb := beat("alpha", sinkNow, hbRun(rid(1)))
	zulu := beat("zulu", sinkNow, hbRun(rid(5)))
	f := &fakeLaptop{sink: "collector", expiries: pictureEx(), follow: followWith(
		snapshotLine(sinkNow, sinkNow.Add(-time.Hour), hb, zulu),
		quietLine(hb, rowTimep(sinkNow.Add(100*time.Second))),
	)}
	w := startWatch(t, watchHoard(t, f))
	got := w.until(t, func(e Event) bool { return e.Type == EventSnapshot })
	checkEvents(t, got, EventSnapshot)
	got = w.until(t, isRun(rid(5), StateRunning))
	checkEvents(t, got, "run "+rid(1)+" running", "run "+rid(5)+" running")
	got = w.until(t, isRun(rid(5), StateRunning))
	checkEvents(t, got, "runner alpha lost", "run "+rid(1)+" unknown", EventSnapshot, "run "+rid(5)+" running")
	w.quiet(t, 100*time.Millisecond)
}

// A new connection's snapshot still lists a run on a runner the laptop's
// files lack, and that run is sent again after it: the viewer drops the
// runs no snapshot runner lists, so it would drop this one.
func TestWatchReconnectResendsRunsOnARunnerTheLaptopLacks(t *testing.T) {
	first := snapshotLine(sinkNow, sinkNow.Add(-time.Hour), beat("alpha", sinkNow, hbRun(rid(1))), beat("zulu", sinkNow, hbRun(rid(5))))
	tries := &followTries{try: func(n int, ctx context.Context, line func([]byte) error) error {
		if n == 1 {
			if err := sendLines(line, first); err != nil {
				return err
			}
			return errors.New("lost")
		}
		return followWith(first)(ctx, line)
	}}
	f := &fakeLaptop{sink: "collector", expiries: pictureEx(), follow: tries.follow}
	h := watchHoard(t, f)
	recordedPauses(h)
	w := startWatch(t, h)
	got := w.until(t, isRun(rid(5), StateRunning))
	checkEvents(t, got, EventSnapshot, "run "+rid(1)+" running", "run "+rid(5)+" running")
	got = w.until(t, isRun(rid(5), StateRunning))
	checkEvents(t, got, EventDisconnected, EventConnected, EventSnapshot, "run "+rid(5)+" running")
	w.quiet(t, 100*time.Millisecond)
}

// A heartbeat whose reread finds the laptop's files changed sends a
// snapshot, and after it the runs on runners those files lack.
func TestWatchRereadResendsRunsOnARunnerTheLaptopLacks(t *testing.T) {
	f := &fakeLaptop{sink: "collector", expiries: without(pictureEx(), "charlie")}
	f.follow = func(ctx context.Context, line func([]byte) error) error {
		err := sendLines(line, snapshotLine(sinkNow, sinkNow.Add(-time.Hour), beat("alpha", sinkNow), beat("zulu", sinkNow, hbRun(rid(5)))))
		if err != nil {
			return err
		}
		// A line of a type watch does not know: its handing over waits
		// until the loop is done with the snapshot, so the files change
		// while the loop does not read them.
		if err := line([]byte(`{"type":"later"}`)); err != nil {
			return err
		}
		f.expiries = pictureEx()
		if err := sendLines(line, heartbeatLine(beat("charlie", sinkNow.Add(time.Second)))); err != nil {
			return err
		}
		<-ctx.Done()
		return ctx.Err()
	}
	w := startWatch(t, watchHoard(t, f))
	got := w.until(t, isRun(rid(5), StateRunning))
	checkEvents(t, got, EventSnapshot, "run "+rid(5)+" running")
	got = w.until(t, isRun(rid(5), StateRunning))
	checkEvents(t, got, EventSnapshot, "run "+rid(5)+" running")
	if c := runnerByName(t, *got[0].Health, "charlie"); c.State != RunnerUp {
		t.Errorf("charlie is %q; want up", c.State)
	}
	w.quiet(t, 100*time.Millisecond)
}

func TestWatchFindsHistoryOlderThanItsPicture(t *testing.T) {
	// The five runs that make the usual time are older than the picture's
	// lines; Watch's first read of the ledger finds them.
	f := &fakeLaptop{expiries: pictureEx()}
	h := watchHoard(t, f)
	for n := 1; n <= 5; n++ {
		appendLines(t, h, pastRun(n, testNow.Add(-pictureSpan-time.Duration(n)*24*time.Hour), 2*time.Minute)...)
	}
	w := startWatch(t, h)
	if e := w.next(t); e.Type != EventDisconnected {
		t.Fatalf("first event = %q; want disconnected", eventsOf([]Event{e}))
	}
	started := testNow.Add(-36 * time.Minute)
	appendLines(t, h, currentRun(100, started)...)
	e := w.until(t, isRun("h100", ledger.StateStarted))
	if got, want := usualText(*e[len(e)-1].Run), usualAt2m(started); got != want {
		t.Errorf("%s; want %s", got, want)
	}
}
