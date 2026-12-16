// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package serve

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"golang.org/x/net/http/httpguts"

	"allmyram.org/internal/hoard"
)

// The contract's numbers for GET /v1/events.
const (
	eventsPingEvery   = 15 * time.Second // how often serve pings a viewer
	eventsSilentAfter = 30 * time.Second // a ping not answered within this closes the viewer
	eventsMaxBehind   = 256              // events queued for a viewer before it is closed with 1013
	eventsMaxViewers  = 16               // the next viewer gets 503

	// A watch that returns is started again after this, doubling up to
	// watchRestartMax, and from watchRestartFirst again after a watch that
	// ran longer than watchRestartResetAfter.
	watchRestartFirst      = time.Second
	watchRestartMax        = 30 * time.Second
	watchRestartResetAfter = 30 * time.Second

	// stopGrace is how long stop gives the viewers to take their close
	// frames before their connections are cut, so serve is gone within 2 s
	// of its stdin closing.
	stopGrace = time.Second
)

var (
	errTooManyViewers = fmt.Errorf("too many viewers of /v1/events; at most %d", eventsMaxViewers)
	errStopping       = errors.New("allmyram serve is stopping")
)

// eventHub runs the one Backend.Watch every viewer of GET /v1/events shares,
// and keeps what a new viewer is sent first: the last snapshot, its runners
// replaced by later runner events, and the latest disconnected while the
// stream is down. The watch never waits on a viewer: each has a queue of
// eventsMaxBehind lines, and one whose queue is full is closed.
type eventHub struct {
	backend Backend
	warn    io.Writer // the watch's warnings and the hub's own, one a line

	// The contract's numbers, fields so tests can shrink them.
	pingEvery, silentAfter   time.Duration
	maxBehind, maxViewers    int
	restartFirst, restartMax time.Duration
	restartResetAfter        time.Duration
	stopGrace                time.Duration

	ctx    context.Context // ends at stop
	cancel context.CancelFunc
	// wg counts the watch goroutine and every viewer's handleEvents, so
	// stop returns only once they are gone.
	wg sync.WaitGroup

	// held is the snapshot as the hub keeps it, its runners patched. Only
	// the watch goroutine reads or writes it; heldLine is it as a line.
	held *hoard.Event

	mu       sync.Mutex
	watching bool // the watch goroutine has been started
	stopped  bool
	viewers  map[*eventViewer]struct{} // the viewers events are queued for
	// places counts the viewers whose connections are open or opening,
	// dropped ones still closing included: the limit is on connections.
	places   int
	heldLine []byte // nil until the first snapshot
	downLine []byte // the latest disconnected, until the stream is back
}

// eventViewer is one viewer's place in the hub.
type eventViewer struct {
	first [][]byte    // what the hub held when the viewer joined
	queue chan []byte // live lines, after first
	// dropped is closed, under the hub's lock, when the queue was full at a
	// send. The viewer's own goroutine closes the connection.
	dropped chan struct{}
}

// newEventHub returns a hub with the contract's numbers, its warnings to
// warn. Its watch starts with the first viewer.
func newEventHub(b Backend, warn io.Writer) *eventHub {
	ctx, cancel := context.WithCancel(context.Background())
	return &eventHub{
		backend: b, warn: warn,
		pingEvery: eventsPingEvery, silentAfter: eventsSilentAfter,
		maxBehind: eventsMaxBehind, maxViewers: eventsMaxViewers,
		restartFirst: watchRestartFirst, restartMax: watchRestartMax, restartResetAfter: watchRestartResetAfter,
		stopGrace: stopGrace,
		ctx:       ctx, cancel: cancel,
		viewers: map[*eventViewer]struct{}{},
	}
}

// stop ends the watch and closes every viewer as going away, and returns
// once their goroutines are gone. A viewer that comes after gets 503.
func (h *eventHub) stop() {
	h.mu.Lock()
	h.stopped = true
	h.mu.Unlock()
	h.cancel()
	h.wg.Wait()
}

// handleEvents is GET /v1/events: a WebSocket carrying the hoard's events.
// Its only answers are 101, and an ErrorBody with a status of the contract.
func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet { // a GET pattern takes HEAD too
		w.Header().Set("Allow", http.MethodGet)
		writeError(w, http.StatusMethodNotAllowed, fmt.Sprintf("/v1/events takes GET, not %s", r.Method))
		return
	}
	if !httpguts.HeaderValuesContainsToken(r.Header["Connection"], "upgrade") ||
		!httpguts.HeaderValuesContainsToken(r.Header["Upgrade"], "websocket") {
		writeError(w, http.StatusBadRequest, "/v1/events is a WebSocket: the request must ask to upgrade to one")
		return
	}
	h := s.events
	v, err := h.join()
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	defer h.wg.Done()
	defer h.leave(v)
	// No options: compression stays off, so each message is one frame, and
	// the library's Origin check passes the requests that reach here, which
	// carry no Origin.
	hw := &hijackRecorder{ResponseWriter: w}
	c, err := websocket.Accept(hw, r, nil)
	if err != nil {
		// Accept refused, as for a WebSocket version or key it cannot take,
		// and its answer in text was held back: answer in JSON instead.
		status := hw.refused
		if status == 0 {
			return // it failed after sending the 101: no answer can go
		}
		if !contractStatus(status) {
			status = http.StatusBadRequest
		}
		writeError(w, status, err.Error())
		return
	}
	h.startWatch()
	h.serve(c, hw.conn, v)
}

// hijackRecorder keeps the connection Accept hijacks, so that stop can cut
// it when a close handshake would outlast stopGrace: the library's own close
// waits up to 5 seconds to write its frame and 5 more for the answer, and
// cannot be cut short otherwise. It also holds back a refusal Accept writes,
// which is in text, recording its status in refused, so that handleEvents
// can answer in JSON.
type hijackRecorder struct {
	http.ResponseWriter
	conn    net.Conn
	sent    bool // a status went through: the 101
	refused int
}

func (w *hijackRecorder) WriteHeader(status int) {
	if status >= http.StatusBadRequest && !w.sent {
		w.refused = status
		return
	}
	w.sent = true
	w.ResponseWriter.WriteHeader(status)
}

func (w *hijackRecorder) Write(p []byte) (int, error) {
	if w.refused != 0 {
		return len(p), nil
	}
	return w.ResponseWriter.Write(p)
}

// contractStatus says whether status is one serve-api.md lists for an
// error.
func contractStatus(status int) bool {
	switch status {
	case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound,
		http.StatusMethodNotAllowed, http.StatusConflict, http.StatusInternalServerError,
		http.StatusBadGateway, http.StatusServiceUnavailable:
		return true
	}
	return false
}

func (w *hijackRecorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	c, brw, err := http.NewResponseController(w.ResponseWriter).Hijack()
	w.conn = c
	return c, brw, err
}

// Unwrap lets http.ResponseController reach the writer underneath.
func (w *hijackRecorder) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// join gives a new viewer its place, with what the hub holds to send
// first, before the upgrade, so the events from then on are queued for it.
// The viewer must call h.leave and then h.wg.Done when it has gone.
func (h *eventHub) join() (*eventViewer, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.stopped {
		return nil, errStopping
	}
	if h.places >= h.maxViewers {
		return nil, errTooManyViewers
	}
	v := &eventViewer{queue: make(chan []byte, h.maxBehind), dropped: make(chan struct{})}
	if h.heldLine != nil {
		v.first = append(v.first, h.heldLine)
	}
	if h.downLine != nil {
		v.first = append(v.first, h.downLine)
	}
	h.viewers[v] = struct{}{}
	h.places++
	h.wg.Add(1)
	return v, nil
}

// startWatch starts the watch for the first viewer whose upgrade
// succeeded. The caller holds a count in h.wg, so adding to it is safe
// even while stop waits.
func (h *eventHub) startWatch() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.watching || h.stopped {
		return
	}
	h.watching = true
	h.wg.Add(1)
	go h.watch()
}

// unfeed stops queuing events for v, if the hub has not already dropped it.
func (h *eventHub) unfeed(v *eventViewer) {
	h.mu.Lock()
	delete(h.viewers, v)
	h.mu.Unlock()
}

// leave gives up v's place once its connection is closed.
func (h *eventHub) leave(v *eventViewer) {
	h.mu.Lock()
	delete(h.viewers, v)
	h.places--
	h.mu.Unlock()
}

// watch runs Backend.Watch until stop, starting it again when it returns.
func (h *eventHub) watch() {
	defer h.wg.Done()
	wait := h.restartFirst
	for {
		began := time.Now()
		err := h.backend.Watch(h.ctx, h.publish, h.warn)
		if h.ctx.Err() != nil {
			return
		}
		if err == nil {
			err = errors.New("no error given")
		}
		if time.Since(began) > h.restartResetAfter {
			wait = h.restartFirst
		}
		fmt.Fprintf(h.warn, "allmyram serve: warning: the watch ended (%s); starting it again in %v\n", oneLine(err), wait)
		// A disconnected of the hub's own, so that viewers learn why and a
		// new one always gets a first event. The hub knows nothing of the
		// sink here, so it gives no sink.
		h.publish(hoard.Event{Type: hoard.EventDisconnected, Time: hoard.Time{Time: time.Now().UTC()},
			Error: "allmyram serve could not watch the hoard: " + oneLine(err)})
		t := time.NewTimer(wait)
		select {
		case <-h.ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
		wait = min(wait*2, h.restartMax)
	}
}

// oneLine is err's words on one line, for warn.
func oneLine(err error) string {
	return strings.Join(strings.Fields(err.Error()), " ")
}

// publish is the watch's out: it keeps what a new viewer needs from e and
// queues e for every viewer. It never blocks on a viewer.
func (h *eventHub) publish(e hoard.Event) error {
	line, err := json.Marshal(e)
	if err != nil { // cannot happen with the types hoard sends
		fmt.Fprintf(h.warn, "allmyram serve: warning: skipped a %s event that cannot be written as JSON: %v\n", e.Type, err)
		return nil
	}
	heldLine := h.heldLineAfter(e, line)

	h.mu.Lock()
	defer h.mu.Unlock()
	if heldLine != nil {
		h.heldLine = heldLine
	}
	switch e.Type {
	case hoard.EventDisconnected:
		h.downLine = line
	case hoard.EventConnected, hoard.EventSnapshot:
		h.downLine = nil
	}
	for v := range h.viewers {
		select {
		case v.queue <- line:
		default:
			delete(h.viewers, v)
			close(v.dropped)
		}
	}
	return nil
}

// heldLineAfter updates the held snapshot with e, whose line is line, and
// returns the held snapshot's new line, or nil when e did not change it. A
// snapshot replaces it whole, verdict and all, as watch resends one when a
// runner event changes the verdict; a runner event replaces or adds that
// runner. The held Health has its own runner slice, so patching it never
// touches what watch handed out.
func (h *eventHub) heldLineAfter(e hoard.Event, line []byte) []byte {
	switch {
	case e.Type == hoard.EventSnapshot && e.Health != nil:
		hl := *e.Health
		hl.Runners = slices.Clone(hl.Runners)
		h.held = &hoard.Event{Type: e.Type, Time: e.Time, Health: &hl}
		return line
	case e.Type == hoard.EventRunner && e.Runner != nil && h.held != nil:
		hl := *h.held.Health
		hl.Runners = slices.Clone(hl.Runners)
		i := slices.IndexFunc(hl.Runners, func(r hoard.RunnerHealth) bool { return r.Name == e.Runner.Name })
		if i < 0 {
			hl.Runners = append(hl.Runners, *e.Runner)
		} else {
			hl.Runners[i] = *e.Runner
		}
		held := &hoard.Event{Type: h.held.Type, Time: h.held.Time, Health: &hl}
		b, err := json.Marshal(held)
		if err != nil { // cannot happen: its parts each marshalled before
			fmt.Fprintf(h.warn, "allmyram serve: warning: kept the snapshot without a runner event that cannot be written as JSON: %v\n", err)
			return nil
		}
		h.held = held
		return b
	}
	return nil
}

// serve feeds one viewer until it leaves, falls behind, stops answering
// pings, or the hub stops, then closes it and returns once its goroutines
// are gone.
func (h *eventHub) serve(c *websocket.Conn, nc net.Conn, v *eventViewer) {
	// Messages from a viewer are ignored, whatever their size.
	c.SetReadLimit(-1)
	quit := make(chan struct{})
	writeFailed := make(chan struct{})
	readEnded := make(chan struct{})
	silent := make(chan struct{})
	var g sync.WaitGroup
	g.Go(func() {
		if v.write(c, quit) != nil {
			close(writeFailed)
		}
	})
	g.Go(func() {
		defer close(readEnded)
		discardMessages(c)
	})
	g.Go(func() {
		if !h.ping(c, quit) {
			close(silent)
		}
	})

	select {
	case <-h.ctx.Done():
	case <-v.dropped:
	case <-writeFailed:
	case <-readEnded:
	case <-silent:
	}
	h.unfeed(v)
	close(quit)
	select {
	case <-v.dropped:
		// The writer may be blocked on a full connection: the close frame
		// goes once the viewer reads up to it, or within the library's 5
		// seconds the connection is cut, or sooner if the hub stops.
		h.close(c, nc, websocket.StatusTryAgainLater, fmt.Sprintf("fell %d events behind; connect again", h.maxBehind))
	default:
		if h.ctx.Err() != nil {
			h.close(c, nc, websocket.StatusGoingAway, "allmyram serve is stopping")
		} else {
			// The viewer left, its connection broke, or it stopped
			// answering: there is no one to say goodbye to.
			c.CloseNow()
		}
	}
	g.Wait()
}

// close closes c with code and reason. Once the hub is stopping, the
// handshake gets stopGrace from then and nc, the connection under c, is
// cut after it, so stop is not held up by a viewer that does not read.
// Every viewer's close runs on its own goroutine, so the graces run
// together.
func (h *eventHub) close(c *websocket.Conn, nc net.Conn, code websocket.StatusCode, reason string) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		c.Close(code, reason)
	}()
	select {
	case <-done:
		return
	case <-h.ctx.Done():
	}
	t := time.NewTimer(h.stopGrace)
	defer t.Stop()
	select {
	case <-done:
	case <-t.C:
		nc.Close()
		<-done
	}
}

// write sends the viewer what the hub held when it joined, then each
// queued line, until quit or the viewer is dropped (nil), or a write fails.
// Its writes are not bound by a context: a blocked one ends when the
// connection is closed.
func (v *eventViewer) write(c *websocket.Conn, quit <-chan struct{}) error {
	for _, line := range v.first {
		if err := c.Write(context.Background(), websocket.MessageText, line); err != nil {
			return err
		}
	}
	for {
		select {
		case <-quit:
			return nil
		case <-v.dropped:
			return nil
		case line := <-v.queue:
			// A viewer dropped or leaving while this line waited is sent
			// nothing more.
			select {
			case <-quit:
				return nil
			case <-v.dropped:
				return nil
			default:
			}
			if err := c.Write(context.Background(), websocket.MessageText, line); err != nil {
				return err
			}
		}
	}
}

// discardMessages reads c until it ends, which also answers its pings and
// takes in the pongs to serve's, and throws away every message.
func discardMessages(c *websocket.Conn) {
	for {
		_, r, err := c.Reader(context.Background())
		if err != nil {
			return
		}
		if _, err := io.Copy(io.Discard, r); err != nil {
			return
		}
	}
}

// ping pings the viewer every pingEvery until quit (true), or until it has
// been silentAfter since the viewer connected or last answered (false). A
// ping waits for its answer, so one answered late is followed by the next
// at once.
func (h *eventHub) ping(c *websocket.Conn, quit <-chan struct{}) bool {
	answered := time.Now()
	t := time.NewTimer(h.pingEvery)
	defer t.Stop()
	for {
		select {
		case <-quit:
			return true
		case <-t.C:
		}
		sent := time.Now()
		ctx, cancel := context.WithDeadline(context.Background(), answered.Add(h.silentAfter))
		err := c.Ping(ctx)
		cancel()
		if err != nil {
			return false
		}
		answered = time.Now()
		t.Reset(max(0, sent.Add(h.pingEvery).Sub(answered)))
	}
}
