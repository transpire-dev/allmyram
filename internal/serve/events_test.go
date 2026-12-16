// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package serve

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"allmyram.org/internal/hoard"
)

// scriptedWatch is a Backend whose Watch hands out, one at a time, the
// events a test emits, as hoard.Watch calls out: from one goroutine, waiting
// for out each time. It stands in for the sink and the ledger only; the hub
// and the WebSocket under test are the real ones.
type scriptedWatch struct {
	Backend // nil: the event tests ask nothing else of it
	steps   chan watchStep
	calls   atomic.Int32
	ended   chan struct{} // gets a value each time Watch returns
}

// watchStep is one thing the watch does: out(e), or return fail.
type watchStep struct {
	e    hoard.Event
	fail error
	took chan time.Duration // how long out took
}

func newScriptedWatch() *scriptedWatch {
	return &scriptedWatch{steps: make(chan watchStep), ended: make(chan struct{}, 8)}
}

func (s *scriptedWatch) Watch(ctx context.Context, out func(hoard.Event) error, warn io.Writer) error {
	s.calls.Add(1)
	defer func() { s.ended <- struct{}{} }()
	for {
		select {
		case <-ctx.Done():
			return nil
		case st := <-s.steps:
			if st.fail != nil {
				st.took <- 0
				return st.fail
			}
			start := time.Now()
			err := out(st.e)
			st.took <- time.Since(start)
			if err != nil {
				return err
			}
		}
	}
}

// emit has the watch send e and returns once out has returned, with how
// long out took.
func (s *scriptedWatch) emit(t *testing.T, e hoard.Event) time.Duration {
	t.Helper()
	return s.step(t, watchStep{e: e})
}

// fail has Watch return err.
func (s *scriptedWatch) fail(t *testing.T, err error) {
	t.Helper()
	s.step(t, watchStep{fail: err})
}

func (s *scriptedWatch) step(t *testing.T, st watchStep) time.Duration {
	t.Helper()
	st.took = make(chan time.Duration, 1)
	select {
	case s.steps <- st:
	case <-time.After(5 * time.Second):
		t.Fatal("no watch took the event within 5s")
	}
	select {
	case took := <-st.took:
		return took
	case <-time.After(5 * time.Second):
		t.Fatal("out did not return within 5s")
		return 0
	}
}

// lockedBuffer is a warn writer the hub's goroutines and the test share.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

// eventsRig is a hub fed by a scripted watch, served by the real handler.
type eventsRig struct {
	t    *testing.T
	src  *scriptedWatch
	hub  *eventHub
	warn *lockedBuffer
	srv  *httptest.Server
	url  string
}

// newEventsRig starts a hub; tune, if given, changes its settings before
// any viewer connects.
func newEventsRig(t *testing.T, tune func(*eventHub)) *eventsRig {
	t.Helper()
	r := &eventsRig{t: t, src: newScriptedWatch(), warn: &lockedBuffer{}}
	r.hub = newEventHub(r.src, r.warn)
	if tune != nil {
		tune(r.hub)
	}
	r.srv = httptest.NewServer(http.HandlerFunc((&Server{events: r.hub}).handleEvents))
	r.url = "ws" + strings.TrimPrefix(r.srv.URL, "http")
	t.Cleanup(func() {
		r.hub.stop()
		r.srv.Close()
	})
	return r
}

// dial connects a viewer; the hub holds it once dial returns.
func (r *eventsRig) dial() *websocket.Conn {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, _, err := websocket.Dial(ctx, r.url, nil)
	if err != nil {
		r.t.Fatal(err)
	}
	c.SetReadLimit(-1)
	r.t.Cleanup(func() { c.CloseNow() })
	return c
}

// viewerCount is how many viewers hold a place, connections still closing
// included.
func (h *eventHub) viewerCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.places
}

// fedCount is how many viewers the watch's events are queued for.
func (h *eventHub) fedCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.viewers)
}

// waitFor fails the test unless cond holds within 5s.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("%s did not happen within 5s", what)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// readMessage is c's next message, which must be text.
func readMessage(t *testing.T, c *websocket.Conn) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	typ, msg, err := c.Read(ctx)
	if err != nil {
		t.Fatalf("reading a message: %v", err)
	}
	if typ != websocket.MessageText {
		t.Fatalf("message type %v; want text", typ)
	}
	return string(msg)
}

// readMessages reads n messages from c.
func readMessages(t *testing.T, c *websocket.Conn, n int) []string {
	t.Helper()
	var got []string
	for range n {
		got = append(got, readMessage(t, c))
	}
	return got
}

// readClose reads c until it ends and returns its close status, -1 when
// it ended without one.
func readClose(t *testing.T, c *websocket.Conn) websocket.StatusCode {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for {
		if _, _, err := c.Read(ctx); err != nil {
			if ctx.Err() != nil {
				t.Fatal("the viewer was not closed within 10s")
			}
			return websocket.CloseStatus(err)
		}
	}
}

// line is e as `allmyram watch` prints it, without the newline.
func line(t *testing.T, e hoard.Event) string {
	t.Helper()
	b, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

var eventsT0 = time.Date(2026, 12, 15, 14, 7, 30, 250000000, time.UTC)

func at(sec int) hoard.Time { return hoard.Time{Time: eventsT0.Add(time.Duration(sec) * time.Second)} }

func runnerHealth(name string, state hoard.RunnerState, hoardable int64) hoard.RunnerHealth {
	return hoard.RunnerHealth{Name: name, State: state, HoardableBytes: &hoardable, ActiveRuns: []hoard.ActiveRun{}}
}

func snapshotEvent(sec int, verdict string, runners ...hoard.RunnerHealth) hoard.Event {
	return hoard.Event{Type: hoard.EventSnapshot, Time: at(sec), Health: &hoard.Health{
		Time: at(sec), Verdict: verdict, Problems: []hoard.Problem{}, Runners: runners,
		Sink: hoard.SinkHealth{}, Laptop: hoard.LaptopHealth{}}}
}

func runnerEvent(sec int, r hoard.RunnerHealth) hoard.Event {
	return hoard.Event{Type: hoard.EventRunner, Time: at(sec), Runner: &r}
}

func disconnectedEvent(sec int, why string) hoard.Event {
	return hoard.Event{Type: hoard.EventDisconnected, Time: at(sec), Error: why,
		Sink: &hoard.SinkStatus{Name: "collector", Asked: true, Error: why}}
}

func connectedEvent(sec int) hoard.Event {
	return hoard.Event{Type: hoard.EventConnected, Time: at(sec)}
}

var nineDigits = regexp.MustCompile(`"time":"2026-12-15T14:07:3\d\.\d{9}Z"`)

// Each event is one text message holding exactly the line watch prints,
// times with nine fractional digits.
func TestEventsAreWatchLines(t *testing.T) {
	r := newEventsRig(t, nil)
	c := r.dial()
	events := []hoard.Event{
		disconnectedEvent(0, `sink "collector": connection refused`),
		connectedEvent(1),
		snapshotEvent(1, hoard.VerdictOK, runnerHealth("alpha", hoard.RunnerUp, 1<<33)),
		runnerEvent(2, runnerHealth("alpha", hoard.RunnerUp, 1<<32)),
	}
	for _, e := range events {
		r.src.emit(t, e)
	}
	for i, got := range readMessages(t, c, len(events)) {
		if want := line(t, events[i]); got != want {
			t.Errorf("message %d:\n %s\nwant\n %s", i, got, want)
		}
		if !nineDigits.MatchString(got) {
			t.Errorf("message %d has no time with nine fractional digits: %s", i, got)
		}
	}
}

// One watch serves every viewer: none runs before the first viewer, and
// later viewers share it.
func TestEventsOneWatchForAllViewers(t *testing.T) {
	r := newEventsRig(t, nil)
	time.Sleep(20 * time.Millisecond)
	if n := r.src.calls.Load(); n != 0 {
		t.Fatalf("%d watches before any viewer; want none", n)
	}
	viewers := []*websocket.Conn{r.dial(), r.dial(), r.dial()}
	e := runnerEvent(0, runnerHealth("alpha", hoard.RunnerUp, 1))
	r.src.emit(t, e)
	for i, c := range viewers {
		if got := readMessage(t, c); got != line(t, e) {
			t.Errorf("viewer %d got %s", i, got)
		}
	}
	// The watch stays when every viewer leaves, and serves the next.
	for _, c := range viewers {
		c.Close(websocket.StatusNormalClosure, "")
	}
	waitFor(t, "every viewer leaving", func() bool { return r.hub.viewerCount() == 0 })
	c := r.dial()
	r.src.emit(t, e)
	if got := readMessage(t, c); got != line(t, e) {
		t.Errorf("the next viewer got %s", got)
	}
	if n := r.src.calls.Load(); n != 1 {
		t.Errorf("%d watches; want 1", n)
	}
}

// A late viewer first gets the held snapshot, its runners as the latest
// runner events gave them, then live events.
func TestEventsLateViewerGetsHeldSnapshot(t *testing.T) {
	r := newEventsRig(t, nil)
	first := r.dial()
	alpha := runnerHealth("alpha", hoard.RunnerUp, 100)
	bravo := runnerHealth("bravo", hoard.RunnerUp, 200)
	r.src.emit(t, snapshotEvent(0, hoard.VerdictOK, alpha, bravo))
	bravoLost := runnerHealth("bravo", hoard.RunnerLost, 200)
	r.src.emit(t, runnerEvent(1, bravoLost))
	charlie := runnerHealth("charlie", hoard.RunnerQuiet, 300)
	r.src.emit(t, runnerEvent(2, charlie))
	readMessages(t, first, 3)

	late := r.dial()
	want := snapshotEvent(0, hoard.VerdictOK, alpha, bravoLost, charlie)
	if got := readMessage(t, late); got != line(t, want) {
		t.Errorf("the late viewer's first message:\n %s\nwant\n %s", got, line(t, want))
	}
	// A new snapshot, as watch sends when the verdict changes, replaces the
	// held one whole.
	verdict := snapshotEvent(3, hoard.VerdictWrong, alpha, bravoLost)
	r.src.emit(t, verdict)
	if got := readMessage(t, late); got != line(t, verdict) {
		t.Errorf("live after the snapshot: %s", got)
	}
	later := r.dial()
	if got := readMessage(t, later); got != line(t, verdict) {
		t.Errorf("a viewer after the new snapshot got %s; want it", got)
	}
}

// While the stream is down a new viewer gets the held snapshot and then the
// latest disconnected; once it is back, the snapshot alone.
func TestEventsLateViewerWhileDisconnected(t *testing.T) {
	r := newEventsRig(t, nil)
	first := r.dial()
	snap := snapshotEvent(0, hoard.VerdictOK, runnerHealth("alpha", hoard.RunnerUp, 1))
	r.src.emit(t, snap)
	r.src.emit(t, disconnectedEvent(1, "the stream ended"))
	latest := disconnectedEvent(2, "connection refused")
	r.src.emit(t, latest)
	readMessages(t, first, 3)

	down := r.dial()
	if got := readMessages(t, down, 2); got[0] != line(t, snap) || got[1] != line(t, latest) {
		t.Errorf("a viewer while down got\n %s\nwant\n %s\n %s", strings.Join(got, "\n "), line(t, snap), line(t, latest))
	}

	r.src.emit(t, connectedEvent(3))
	back := r.dial()
	live := runnerEvent(4, runnerHealth("bravo", hoard.RunnerUp, 2))
	r.src.emit(t, live)
	if got := readMessages(t, back, 2); got[0] != line(t, snap) || got[1] != line(t, live) {
		t.Errorf("a viewer once connected got\n %s\nwant the snapshot, then the live event", strings.Join(got, "\n "))
	}
}

// With no snapshot yet a viewer gets the latest disconnected, if any, and
// is never held back: live events follow at once.
func TestEventsViewerBeforeAnySnapshot(t *testing.T) {
	r := newEventsRig(t, nil)
	first := r.dial()
	live := runnerEvent(0, runnerHealth("alpha", hoard.RunnerUp, 1))
	r.src.emit(t, live)
	readMessage(t, first)

	second := r.dial()
	live2 := runnerEvent(1, runnerHealth("alpha", hoard.RunnerUp, 2))
	r.src.emit(t, live2)
	if got := readMessage(t, second); got != line(t, live2) {
		t.Errorf("with nothing held, the first message is %s; want the live event", got)
	}

	noSink := hoard.Event{Type: hoard.EventDisconnected, Time: at(2), Error: "the laptop has no sink",
		Sink: &hoard.SinkStatus{Skipped: "the laptop has no sink"}}
	r.src.emit(t, noSink)
	third := r.dial()
	if got := readMessage(t, third); got != line(t, noSink) {
		t.Errorf("with only a disconnected held, the first message is %s", got)
	}
}

// Messages from a viewer, of any size, are ignored.
func TestEventsViewerMessagesIgnored(t *testing.T) {
	r := newEventsRig(t, nil)
	c := r.dial()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := c.Write(ctx, websocket.MessageText, []byte(`{"type":"hello"}`)); err != nil {
		t.Fatal(err)
	}
	if err := c.Write(ctx, websocket.MessageBinary, bytes.Repeat([]byte("x"), 1<<20)); err != nil {
		t.Fatal(err)
	}
	e := runnerEvent(0, runnerHealth("alpha", hoard.RunnerUp, 1))
	r.src.emit(t, e)
	if got := readMessage(t, c); got != line(t, e) {
		t.Errorf("after the viewer's messages: %s", got)
	}
	if n := r.hub.viewerCount(); n != 1 {
		t.Errorf("%d viewers; want the one still held", n)
	}
}

// A viewer that answers pings is kept; one that does not is closed once it
// has been silent for silentAfter. silentAfter is wide enough for a pong
// under -race on a loaded machine.
func TestEventsPings(t *testing.T) {
	r := newEventsRig(t, func(h *eventHub) {
		h.pingEvery = 50 * time.Millisecond
		h.silentAfter = 500 * time.Millisecond
	})
	answering := r.dial()
	// Reading answers pings; the reader's context ends with the test.
	ctx, cancel := context.WithCancel(context.Background())
	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		for {
			if _, _, err := answering.Read(ctx); err != nil {
				return
			}
		}
	}()
	defer func() { cancel(); <-readerDone }()

	silent := r.dial() // never read, so never answers
	waitFor(t, "the silent viewer being closed", func() bool { return r.hub.viewerCount() == 1 })
	if st := readClose(t, silent); st != -1 && st != websocket.StatusPolicyViolation {
		t.Errorf("the silent viewer closed with %v", st)
	}
	time.Sleep(1500 * time.Millisecond) // 30 pings, three times silentAfter
	if n := r.hub.viewerCount(); n != 1 {
		t.Errorf("%d viewers after the pings; want the answering one kept", n)
	}
}

// A viewer that never answers is closed silentAfter after it connected,
// not a ping interval later. The ping interval is long, so the two differ
// by more than a loaded machine under -race is late.
func TestEventsSilentViewerClosedOnTime(t *testing.T) {
	const pingEvery, silentAfter = time.Second, 2 * time.Second
	r := newEventsRig(t, func(h *eventHub) {
		h.pingEvery = pingEvery
		h.silentAfter = silentAfter
	})
	start := time.Now()
	r.dial() // never read, so never answers
	waitFor(t, "the silent viewer being closed", func() bool { return r.hub.viewerCount() == 0 })
	// Closing at the ping after silentAfter would take silentAfter+pingEvery.
	if took := time.Since(start); took < silentAfter || took >= silentAfter+pingEvery*3/4 {
		t.Errorf("the silent viewer was closed after %v; want about %v", took, silentAfter)
	}
}

// A request that is no WebSocket starts no watch and holds no place.
func TestEventsPlainRequestStartsNoWatch(t *testing.T) {
	r := newEventsRig(t, nil)
	resp, err := http.Get(r.srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode < 400 {
		t.Errorf("a plain GET got %d; want refused", resp.StatusCode)
	}
	time.Sleep(20 * time.Millisecond)
	if n := r.src.calls.Load(); n != 0 {
		t.Errorf("%d watches after a plain GET; want none", n)
	}
	if n := r.hub.viewerCount(); n != 0 {
		t.Errorf("%d viewers after a plain GET; want none", n)
	}
}

// bigEvent is an event about 64 KiB long, so a few fill a socket's buffers.
func bigEvent(i int) hoard.Event {
	return disconnectedEvent(i%10, strings.Repeat("x", 64<<10))
}

// fillStuckViewer emits big events with a viewer that reads nothing until
// the hub drops it, and returns the longest any out took.
func fillStuckViewer(t *testing.T, r *eventsRig) time.Duration {
	t.Helper()
	var longest time.Duration
	for i := 0; r.hub.fedCount() > 0; i++ {
		if i == 5000 {
			t.Fatal("5000 events and the stuck viewer is still held")
		}
		longest = max(longest, r.src.emit(t, bigEvent(i)))
	}
	return longest
}

// A viewer that reads nothing never makes the watch wait.
func TestEventsStuckViewerNeverDelaysWatch(t *testing.T) {
	r := newEventsRig(t, nil)
	r.dial()
	if longest := fillStuckViewer(t, r); longest > time.Second {
		t.Errorf("out took up to %v with a stuck viewer; want it never to wait on one", longest)
	}
}

// A viewer that falls 256 events behind is closed with 1013.
func TestEventsViewerFallingBehindClosed(t *testing.T) {
	r := newEventsRig(t, nil)
	stuck := r.dial()
	fillStuckViewer(t, r)
	read := 0
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for {
		_, _, err := stuck.Read(ctx)
		if err != nil {
			if st := websocket.CloseStatus(err); st != websocket.StatusTryAgainLater {
				t.Fatalf("after %d messages: %v; want close status 1013", read, err)
			}
			return
		}
		read++
	}
}

// A dropped viewer keeps its place until its connection is closed, so no
// more than maxViewers connections are ever open.
func TestEventsDroppedViewerHoldsItsPlace(t *testing.T) {
	r := newEventsRig(t, func(h *eventHub) { h.maxViewers = 1 })
	stuck := r.dial()
	fillStuckViewer(t, r)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, resp, err := websocket.Dial(ctx, r.url, nil); err == nil || resp == nil || resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("a viewer while the dropped one closes: %v, %v; want 503", resp, err)
	}
	if st := readClose(t, stuck); st != websocket.StatusTryAgainLater {
		t.Errorf("the dropped viewer closed with %v", st)
	}
	waitFor(t, "the dropped viewer's place freed", func() bool { return r.hub.viewerCount() == 0 })
	r.dial()
}

// At most 16 viewers; the next is refused with 503 before any upgrade.
func TestEventsSeventeenthViewerRefused(t *testing.T) {
	r := newEventsRig(t, nil)
	var viewers []*websocket.Conn
	for range eventsMaxViewers {
		viewers = append(viewers, r.dial())
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, resp, err := websocket.Dial(ctx, r.url, nil)
	if err == nil {
		t.Fatal("the 17th viewer was accepted")
	}
	if resp == nil || resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("the 17th viewer got %v, %v; want 503", resp, err)
	}
	var body ErrorBody
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil || body.Error == "" {
		t.Errorf("503 body: %+v, %v; want an ErrorBody", body, err)
	}

	viewers[0].Close(websocket.StatusNormalClosure, "")
	waitFor(t, "a viewer leaving", func() bool { return r.hub.viewerCount() == eventsMaxViewers-1 })
	r.dial()
}

// When Watch returns, the hub says so once and starts it again after the
// backoff, and viewers go on getting its events.
func TestEventsWatchRestarted(t *testing.T) {
	r := newEventsRig(t, func(h *eventHub) {
		h.restartFirst = 5 * time.Millisecond
		h.restartMax = 20 * time.Millisecond
	})
	c := r.dial()
	r.src.fail(t, errors.New("reading client.json:\n\tpermission denied"))
	<-r.src.ended
	readMessage(t, c) // the hub's disconnected; TestEventsWatchFailureIsDisconnected
	e := runnerEvent(0, runnerHealth("alpha", hoard.RunnerUp, 1))
	r.src.emit(t, e) // waits for the second watch
	if got := readMessage(t, c); got != line(t, e) {
		t.Errorf("after the restart: %s", got)
	}
	if n := r.src.calls.Load(); n != 2 {
		t.Errorf("%d watches; want 2", n)
	}
	want := "allmyram serve: warning: the watch ended (reading client.json: permission denied); starting it again in 5ms\n"
	if got := r.warn.String(); got != want {
		t.Errorf("warn got %q; want %q", got, want)
	}
}

var hubDisconnected = regexp.MustCompile(`^\{"type":"disconnected","time":"\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{9}Z","error":"allmyram serve could not watch the hoard: reading client\.json: permission denied"\}$`)

// When the watch fails, the hub sends and holds a disconnected of its own,
// so a viewer always gets a first event; the stream coming back clears it.
func TestEventsWatchFailureIsDisconnected(t *testing.T) {
	r := newEventsRig(t, func(h *eventHub) { h.restartFirst = time.Millisecond })
	c := r.dial()
	r.src.fail(t, errors.New("reading client.json:\n\tpermission denied"))
	got := readMessage(t, c)
	if !hubDisconnected.MatchString(got) {
		t.Errorf("after the watch failed: %s; want the hub's disconnected", got)
	}
	late := r.dial()
	if first := readMessage(t, late); first != got {
		t.Errorf("a viewer after the failure first got %s; want %s", first, got)
	}

	r.src.emit(t, connectedEvent(0))
	back := r.dial()
	live := runnerEvent(1, runnerHealth("alpha", hoard.RunnerUp, 1))
	r.src.emit(t, live)
	if first := readMessage(t, back); first != line(t, live) {
		t.Errorf("a viewer once connected first got %s; want the live event", first)
	}
}

// The backoff starts again from restartFirst after a watch that ran longer
// than restartResetAfter.
func TestEventsRestartBackoffResets(t *testing.T) {
	r := newEventsRig(t, func(h *eventHub) {
		h.restartFirst = time.Millisecond
		h.restartMax = 4 * time.Millisecond
		h.restartResetAfter = 100 * time.Millisecond
	})
	r.dial()
	r.src.fail(t, errors.New("no"))
	r.src.fail(t, errors.New("no"))
	r.src.emit(t, connectedEvent(0)) // the third watch is running
	time.Sleep(150 * time.Millisecond)
	r.src.fail(t, errors.New("no"))
	r.src.emit(t, connectedEvent(1))
	var waits []string
	for _, l := range strings.Split(strings.TrimSpace(r.warn.String()), "\n") {
		waits = append(waits, l[strings.LastIndex(l, " ")+1:])
	}
	if got := strings.Join(waits, " "); got != "1ms 2ms 1ms" {
		t.Errorf("waits %s; want 1ms 2ms 1ms", got)
	}
}

// stop is done within about a second whatever the viewers do: one that
// reads nothing, and one dropped whose close frame cannot be written.
func TestEventsStopWithinASecond(t *testing.T) {
	r := newEventsRig(t, func(h *eventHub) { h.maxViewers = 2 })
	r.dial() // reads nothing; filled up and dropped
	fillStuckViewer(t, r)
	r.dial() // reads nothing either, so never answers the close
	if p, f := r.hub.viewerCount(), r.hub.fedCount(); p != 2 || f != 1 {
		t.Fatalf("%d places and %d fed; want both viewers holding places and one fed", p, f)
	}
	start := time.Now()
	r.hub.stop()
	if took := time.Since(start); took > 1500*time.Millisecond {
		t.Errorf("stop took %v; want about 1s at most", took)
	}
}

// The restart backoff doubles from restartFirst to restartMax.
func TestEventsRestartBackoff(t *testing.T) {
	r := newEventsRig(t, func(h *eventHub) {
		h.restartFirst = time.Millisecond
		h.restartMax = 4 * time.Millisecond
	})
	r.dial()
	for range 4 {
		r.src.fail(t, errors.New("no"))
	}
	r.src.emit(t, connectedEvent(0))
	var waits []string
	for _, l := range strings.Split(strings.TrimSpace(r.warn.String()), "\n") {
		waits = append(waits, l[strings.LastIndex(l, " ")+1:])
	}
	if got := strings.Join(waits, " "); got != "1ms 2ms 4ms 4ms" {
		t.Errorf("waits %s; want 1ms 2ms 4ms 4ms", got)
	}
}

// stop ends the watch and closes every viewer as going away.
func TestEventsStop(t *testing.T) {
	r := newEventsRig(t, nil)
	c := r.dial()
	r.src.emit(t, connectedEvent(0))
	readMessage(t, c)
	closed := make(chan websocket.StatusCode, 1)
	go func() { // reading answers the close handshake
		for {
			if _, _, err := c.Read(context.Background()); err != nil {
				closed <- websocket.CloseStatus(err)
				return
			}
		}
	}()
	r.hub.stop()
	select {
	case <-r.src.ended:
	default:
		t.Error("stop returned with the watch still running")
	}
	if st := <-closed; st != websocket.StatusGoingAway {
		t.Errorf("close status %v; want going away", st)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, resp, err := websocket.Dial(ctx, r.url, nil)
	if err == nil || resp == nil || resp.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("a viewer after stop: %v, %v; want 503", resp, err)
	}
}

// Nothing is left running once viewers leave and the hub stops.
func TestEventsNoGoroutinesLeak(t *testing.T) {
	before := runtime.NumGoroutine()
	func() {
		src := newScriptedWatch()
		h := newEventHub(src, &lockedBuffer{})
		h.pingEvery = 5 * time.Millisecond
		h.silentAfter = 5 * time.Second // pings go unanswered, and no viewer is closed for it
		srv := httptest.NewServer(http.HandlerFunc((&Server{events: h}).handleEvents))
		defer srv.Close()
		url := "ws" + strings.TrimPrefix(srv.URL, "http")
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		var viewers []*websocket.Conn
		for range 4 {
			c, _, err := websocket.Dial(ctx, url, nil)
			if err != nil {
				t.Fatal(err)
			}
			viewers = append(viewers, c)
		}
		src.emit(t, connectedEvent(0))
		for _, c := range viewers[:2] {
			readMessage(t, c)
		}
		viewers[0].Close(websocket.StatusNormalClosure, "") // leaves cleanly
		viewers[1].CloseNow()                               // drops its connection
		waitFor(t, "two viewers leaving", func() bool { return h.viewerCount() == 2 })
		var reading sync.WaitGroup
		for _, c := range viewers[2:] {
			reading.Go(func() { // reading answers the close handshake
				for {
					if _, _, err := c.Read(context.Background()); err != nil {
						return
					}
				}
			})
		}
		h.stop()
		reading.Wait()
		for _, c := range viewers {
			c.CloseNow()
		}
	}()
	deadline := time.Now().Add(5 * time.Second)
	for runtime.NumGoroutine() > before {
		if time.Now().After(deadline) {
			buf := make([]byte, 1<<20)
			t.Fatalf("%d goroutines before, %d after:\n%s", before, runtime.NumGoroutine(), buf[:runtime.Stack(buf, true)])
		}
		time.Sleep(5 * time.Millisecond)
	}
}
