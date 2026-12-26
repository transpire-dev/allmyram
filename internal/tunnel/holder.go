// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package tunnel

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tailscale/tailcat"

	"allmyram.org/internal/laptopdir"
	"allmyram.org/internal/transport"
)

// The holder's timings. Tests shorten them (see main_test.go); nothing else
// does, and none is a setting.
var (
	// clientIdle is how long a tailcat Client with no open stream is kept.
	clientIdle = time.Minute
	// minLife is how long after it is ready the holder stays whatever it
	// holds, so the command that started it can connect.
	minLife = 10 * time.Second
)

// dialTimeout bounds one DialTCPPort. A Client that has lost its server
// (restarted, or the path under it gone bad) does not answer; one that does
// answer does so in well under a second (over a relay, a few). Two attempts
// have to fit inside the SSH client's 30 s handshake budget, which starts when
// it connects to the socket.
var dialTimeout = 10 * time.Second

// localEndDrain is how long a stream whose local side has stopped sending
// waits for a byte from the server before it is ended. An SSH client never
// half-closes, so for one this is only the time the server gets to answer the
// close. A server that has gone (restarted, or the path to it lost) never
// answers, and without the bound its stream, and the destination's Client
// with it, would be held open indefinitely. It matches tailcat's own wait for
// a closing connection's FIN to be acknowledged.
var localEndDrain = 5 * time.Second

// writeStall is the time each write of the client's bytes to the server (up
// to 32 KiB) has to finish; one that takes longer ends the stream both ways.
// Bytes the server takes part way through a write do not restart it. It never
// caps the whole transfer, and time spent waiting for the client to send is
// not timed; in that it is like nginx's proxy_send_timeout, also 60 s by
// default. A server that has gone stops taking bytes, and once the buffers
// are full the write blocks until tailcat's network stack (gVisor: 15
// retries, backing off to 120 s apart) gives up retransmitting, about 18
// minutes by its constants; meanwhile the relay reads nothing from the
// client, so it would never see the client close.
var writeStall = 60 * time.Second

// deadSilence is how long a Client that a dial has failed through may go
// without a byte from its server before it is taken as dead and closed with
// its streams. Every SSH connection the client package makes sends a
// keepalive every 15 s, which the server answers, so a server that is there
// is heard from at least that often while any stream is open; a failed dial
// alone does not show the session is dead, and closing it would cut a
// healthy attach. A laptop waking from sleep has heard nothing since before
// it slept, so its dead Client is closed at the failed dial itself.
var deadSilence = 20 * time.Second

const (
	// exitGrace is how long a winding-down holder keeps accepting after it has
	// unlinked its sockets, so a connection that raced the exit is served.
	exitGrace = 100 * time.Millisecond
)

// holder serves one client key's directory: a Unix socket per member, and a
// tailcat Client per destination address, created on its first connection and
// closed after it has been idle.
type holder struct {
	s    *Setup
	lock *fileLock
	log  *log.Logger

	mu        sync.Mutex
	listeners []*memberListener
	dests     map[string]*dest

	// conns counts accepted local connections not yet finished, a dial in
	// flight included; accepted counts every one ever accepted.
	conns, accepted atomic.Int64
	ready           time.Time
	// stopped is set when the holder starts to stop; from then on no Client
	// is made, so the lock is never released with one alive.
	stopped atomic.Bool

	// Optional per-holder overrides for localEndDrain and writeStall (zero
	// uses the package defaults). Tests set these per holder so relay tests
	// can run in parallel without mutating package globals.
	localEndDrain time.Duration
	writeStall    time.Duration
}

func (h *holder) drainTimeout() time.Duration {
	if h != nil && h.localEndDrain > 0 {
		return h.localEndDrain
	}
	return localEndDrain
}

func (h *holder) stallTimeout() time.Duration {
	if h != nil && h.writeStall > 0 {
		return h.writeStall
	}
	return writeStall
}

type memberListener struct {
	m  Member
	ln *net.UnixListener
}

// session is a destination's tailcat Client and when its server was last
// heard from.
type session struct {
	*tailcat.Client
	// heardAt and heardMono are when bytes from the server last reached a
	// local connection: in Unix nanoseconds of the wall clock, 0 until the
	// first, and by the monotonic clock as time since monoEpoch. The wall
	// clock counts the time a laptop slept, which the monotonic one does not
	// (on macOS or Linux); the monotonic one is not moved when the wall clock
	// is set back. silentFor takes the longer of the two.
	heardAt   atomic.Int64
	heardMono atomic.Int64
}

// monoEpoch is what heardMono is measured from.
var monoEpoch = time.Now()

// hear records hearing from the server at now.
func (s *session) hear(now time.Time) {
	s.heardMono.Store(int64(now.Sub(monoEpoch)))
	s.heardAt.Store(now.UnixNano())
}

// silentFor is how long the server has not been heard from through s, at
// now (which must carry a monotonic reading, as time.Now's does); a server
// never heard from has been silent forever.
func (s *session) silentFor(now time.Time) time.Duration {
	at := s.heardAt.Load()
	if at == 0 {
		return time.Duration(math.MaxInt64)
	}
	wall := now.Round(0).Sub(time.Unix(0, at))
	mono := now.Sub(monoEpoch) - time.Duration(s.heardMono.Load())
	return max(wall, mono)
}

// dest is the tailcat Client for one destination address.
type dest struct {
	addr string
	tag  string // short hash of the address: names the destination in the log

	mu     sync.Mutex
	client *session // nil when none is open
	// streams counts local connections using client, a dial in flight
	// included. Streams of a Client already closed are not counted.
	streams   int
	idleSince time.Time
	// bad is set when a dial through client failed while the server had been
	// heard from within deadSilence. A Client that has lost its server
	// answers nothing and does not recover (experiment 38, and the prototype
	// in spike/tailcat_shared), so while it is bad no new dial goes to it.
	// Bytes arriving from the server show it is working and clear the mark;
	// deadSilence without any shows it is dead, and it is closed, cutting its
	// streams, so that the next dial makes a new Client. Two Clients with one
	// key must never overlap, so the old one is closed before the new one is
	// made.
	bad     bool
	badFlag atomic.Bool // bad, readable without mu
	// gen counts the times the bad mark was cleared. A dial that fails marks
	// the Client bad only if it was admitted in the current generation: one
	// that was already waiting when bytes proved the Client alive is stale.
	gen int
}

var errStopping = errors.New("the tunnel is stopping")

var errDestinationBad = errors.New("an earlier connection to it failed, and it has not answered since; its other connections show within seconds whether it is alive, and if it is not a new connection is made")

// serve listens on every member's socket and serves them until ctx is done or
// the holder has nothing left to hold, then returns with the lock still held:
// the caller releases it last.
func (h *holder) serve(ctx context.Context, ready func()) error {
	for _, m := range h.s.Members {
		ln, err := listenUnix(h.s.SocketPath(m))
		if err != nil {
			h.closeListeners()
			return fmt.Errorf("listen: %w", err)
		}
		h.mu.Lock()
		h.listeners = append(h.listeners, &memberListener{m: m, ln: ln})
		h.mu.Unlock()
		go h.accept(m, ln)
	}
	// Written last, so its presence says the sockets listen.
	if err := laptopdir.WriteSecret(h.s.ConfigFile(), []byte(h.s.ConfigPath)); err != nil {
		h.closeListeners()
		return err
	}
	h.ready = time.Now()
	h.log.Printf("tunnel ready, %d members, pid %d", len(h.s.Members), os.Getpid())
	ready()

	tick := time.Second
	if minLife < time.Second {
		tick = minLife/5 + time.Millisecond
	}
	t := time.NewTicker(tick)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			h.log.Printf("asked to stop; cutting every connection")
			h.stop()
			return nil
		case <-t.C:
			// The lock file this holder holds, and the config file it wrote,
			// say it is the directory's. If either is gone or replaced, the
			// directory was removed or cleared under us, a new holder may
			// already hold a new lock, and nothing can find our sockets: go,
			// rather than linger beside it.
			if err := h.stillOwnsDir(); err != nil {
				// The files in the directory are no longer ours to remove: a
				// replacement holder may have made them.
				h.log.Printf("%v; exiting", err)
				h.stopClients()
				return nil
			}
			h.reapIdle()
			if time.Since(h.ready) >= minLife && h.windDown() {
				h.log.Printf("nothing left to hold; exiting")
				h.stop()
				return nil
			}
		}
	}
}

// stillOwnsDir reports whether the lock file on disk is the one this process
// holds, and the config file is there.
func (h *holder) stillOwnsDir() error {
	held, err := h.lock.f.Stat()
	if err != nil {
		return err
	}
	onDisk, err := os.Stat(h.s.LockPath())
	if err != nil || !os.SameFile(held, onDisk) {
		return errors.New("the lock file was removed or replaced")
	}
	if _, err := os.Lstat(h.s.ConfigFile()); err != nil {
		return errors.New("the config file is gone")
	}
	return nil
}

// listenUnix listens on path, which a holder that holds the lock owns, so
// whatever is there is stale. Closing the listener leaves the path: the holder
// unlinks it itself, because a listener it replaces must not take the
// replacement's path with it.
func listenUnix(path string) (*net.UnixListener, error) {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, err
	}
	ln.SetUnlinkOnClose(false)
	// The 0700 directory is what keeps others out; the socket's own mode
	// follows the umask, so make it private too.
	if err := os.Chmod(path, 0o600); err != nil {
		ln.Close()
		return nil, err
	}
	return ln, nil
}

func (h *holder) accept(m Member, ln *net.UnixListener) {
	for {
		c, err := ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			h.log.Printf("accept: %v", err)
			time.Sleep(100 * time.Millisecond)
			continue
		}
		h.conns.Add(1)
		h.accepted.Add(1)
		go h.handle(c, m)
	}
}

// handle carries one local connection to the member's destination: it dials
// the destination's SSH port and copies the bytes both ways, nothing added.
// A failed dial closes the local connection, which the client sees as an end
// of stream before any byte.
func (h *holder) handle(local net.Conn, m Member) {
	defer h.conns.Add(-1)
	defer func() {
		if r := recover(); r != nil {
			h.log.Printf("panic serving a connection: %v", r)
			local.Close()
		}
	}()
	d := h.dest(m.Address)
	// A Client that lost its server (the runner restarted, the laptop slept)
	// answers nothing, so its dial times out. When no other stream holds it,
	// or none has heard from the server for deadSilence, it is closed at once,
	// and the second attempt makes a new one, which connects in a moment.
	var c *session
	var up net.Conn
	for attempt := 0; ; attempt++ {
		var err error
		var gen int
		if c, gen, err = d.acquire(h); err != nil {
			h.log.Printf("%s: %v", d.tag, err)
			local.Close()
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), dialTimeout)
		up, err = c.DialTCPPort(ctx, transport.SSHPort)
		cancel()
		if err == nil {
			break
		}
		h.log.Printf("%s: dial failed: %s", d.tag, transport.Redact(err.Error(), tailcat.Addr(d.addr)))
		if d.dialFailed(c, gen) {
			h.log.Printf("%s: nothing heard from the server for %v; closed the client and its streams", d.tag, deadSilence)
		}
		if attempt > 0 {
			local.Close()
			return
		}
	}
	d.carry(c, local, up, h.drainTimeout(), h.stallTimeout())
}

// carry relays one stream dialled through c, then ends it.
func (d *dest) carry(c *session, local, up net.Conn, drain, stall time.Duration) {
	defer d.release(c)
	relay(local, up, drain, stall, func() { d.heard(c) })
}

// relay copies bytes both ways between local and up until both directions
// have ended, then closes both. heard is called when bytes from up reach
// local. Once the local side has stopped sending, a read from up that waits
// longer than drain for a byte fails, which ends the relay; a server
// still sending to a client that only half-closed keeps its stream. When up
// ends first the relay waits for the local side however long it takes: the
// SSH client closes its end promptly once the server has.
//
// A write to up that takes longer than stall fails, and then the relay
// ends both ways.
//
// Both bounds are deadlines, not Close, so that ProxyConns still closes up
// the way it closes any other (it looks for tailcat's own conn type, so up is
// not wrapped). The lock keeps an earlier read deadline from landing after a
// later one, and keeps a cut stream cut.
func relay(local, up net.Conn, drain, stall time.Duration, heard func()) {
	var mu sync.Mutex
	cut := false
	extend := func() {
		mu.Lock()
		defer mu.Unlock()
		if !cut {
			up.SetReadDeadline(time.Now().Add(drain))
		}
	}
	stalled := func() {
		mu.Lock()
		defer mu.Unlock()
		cut = true
		up.SetReadDeadline(time.Now())
		// The other copy may be blocked writing to a client that has
		// stopped reading.
		local.SetWriteDeadline(time.Now())
	}
	tailcat.ProxyConns(&localConn{Conn: local, up: up, writeStall: stall, heard: heard, readEnded: extend, stalled: stalled}, up)
}

func (h *holder) dest(addr string) *dest {
	h.mu.Lock()
	defer h.mu.Unlock()
	d := h.dests[addr]
	if d == nil {
		d = &dest{addr: addr, tag: hash16(addr)[:6]}
		h.dests[addr] = d
	}
	return d
}

// acquire returns the destination's Client, making one if there is none, and
// counts a stream on it.
func (d *dest) acquire(h *holder) (*session, int, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if h.stopped.Load() {
		return nil, 0, errStopping
	}
	if d.bad {
		return nil, 0, errDestinationBad
	}
	if d.client == nil {
		c, err := transport.NewClient(tailcat.Addr(d.addr), h.s.Key, &tagWriter{log: h.log, tag: d.tag})
		if err != nil {
			return nil, 0, err
		}
		d.client = &session{Client: c}
		h.log.Printf("%s: new client", d.tag)
	}
	d.streams++
	return d.client, d.gen, nil
}

// release ends a stream that dialled.
func (d *dest) release(c *session) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.endStream(c)
}

// dialFailed ends a stream whose dial failed. If the server has not been
// heard from through c for deadSilence, c is dead: it is closed with its
// streams, and dialFailed reports true. Otherwise c is marked bad.
func (d *dest) dialFailed(c *session, gen int) (closed bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.client == c && d.gen == gen {
		if c.silentFor(time.Now()) >= deadSilence {
			d.closeLocked()
			return true
		}
		d.bad = true
		d.badFlag.Store(true)
	}
	d.endStream(c)
	return false
}

// endStream is called with d.mu held. A stream of a Client already closed
// was uncounted when it was closed.
func (d *dest) endStream(c *session) {
	if d.client != c {
		return
	}
	d.streams--
	if d.streams > 0 {
		return
	}
	d.idleSince = time.Now()
	if d.bad {
		d.closeLocked()
	}
}

// heard records that the server sent bytes on a stream made through c, and
// clears the bad mark.
func (d *dest) heard(c *session) {
	c.hear(time.Now())
	if !d.badFlag.Load() {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.client == c && d.bad {
		d.bad = false
		d.badFlag.Store(false)
		d.gen++
	}
}

// closeLocked closes the Client, which cuts any stream still on it, with d.mu
// held so that nothing makes a new one until this one is gone: two Clients
// with one key must never overlap. Close waits only for tailcat's own
// goroutines (its network stack and engine), never for a relay, so holding
// d.mu across it cannot deadlock with a relay that wants d.mu; the relays of
// the cut streams wait for it, then find their Client gone (endStream).
func (d *dest) closeLocked() {
	if d.client != nil {
		d.client.Close()
		d.client = nil
	}
	d.streams = 0
	d.idleSince = time.Now()
	d.bad = false
	d.badFlag.Store(false)
}

// reapIdle closes each Client that has had no stream for clientIdle, and each
// bad one whose server has been silent for deadSilence.
func (h *holder) reapIdle() {
	h.mu.Lock()
	dests := make([]*dest, 0, len(h.dests))
	for _, d := range h.dests {
		dests = append(dests, d)
	}
	h.mu.Unlock()
	for _, d := range dests {
		d.mu.Lock()
		switch {
		case d.client == nil:
		case d.bad && d.client.silentFor(time.Now()) >= deadSilence:
			h.log.Printf("%s: a dial failed and nothing has been heard from the server for %v; closing the client and its streams", d.tag, deadSilence)
			d.closeLocked()
		case d.streams == 0 && time.Since(d.idleSince) >= clientIdle:
			h.log.Printf("%s: idle, closing client", d.tag)
			d.closeLocked()
		}
		d.mu.Unlock()
	}
}

// holdsNothing reports that no connection is open and no Client is.
func (h *holder) holdsNothing() bool {
	if h.conns.Load() > 0 {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, d := range h.dests {
		d.mu.Lock()
		open := d.client != nil
		d.mu.Unlock()
		if open {
			return false
		}
	}
	return true
}

// windDown is called when the holder holds nothing and is past minLife. It
// unlinks the sockets, so no new client finds them and a starter makes a new
// holder, then accepts for exitGrace more. If anything arrived meanwhile it
// listens on the sockets again and reports false; otherwise true.
func (h *holder) windDown() bool {
	if !h.holdsNothing() {
		return false
	}
	before := h.accepted.Load()
	h.mu.Lock()
	for _, ml := range h.listeners {
		os.Remove(h.s.SocketPath(ml.m))
	}
	h.mu.Unlock()
	time.Sleep(exitGrace)
	if h.accepted.Load() == before && h.holdsNothing() {
		return true
	}
	h.log.Printf("a connection arrived while winding down; staying")
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, ml := range h.listeners {
		ln, err := listenUnix(h.s.SocketPath(ml.m))
		if err != nil {
			h.log.Printf("listen again: %v", err)
			continue
		}
		old := ml.ln
		ml.ln = ln
		go h.accept(ml.m, ln)
		old.Close()
	}
	return false
}

func (h *holder) closeListeners() {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, ml := range h.listeners {
		os.Remove(h.s.SocketPath(ml.m))
		ml.ln.Close()
	}
	h.listeners = nil
}

// stop takes the holder down: sockets and config file first, so no client
// finds a holder that is going, then every Client, which cuts its streams. The
// lock is released by the caller afterwards, so a holder started in its place
// never has a Client alive beside this one's.
func (h *holder) stop() {
	h.stopped.Store(true)
	h.closeListeners()
	os.Remove(h.s.ConfigFile())
	h.closeClients()
}

// stopClients is stop for a holder that no longer owns its directory: it
// closes its listeners and Clients and leaves the files alone.
func (h *holder) stopClients() {
	h.stopped.Store(true)
	h.mu.Lock()
	for _, ml := range h.listeners {
		ml.ln.Close()
	}
	h.listeners = nil
	h.mu.Unlock()
	h.closeClients()
}

func (h *holder) closeClients() {
	h.mu.Lock()
	dests := make([]*dest, 0, len(h.dests))
	for _, d := range h.dests {
		dests = append(dests, d)
	}
	h.mu.Unlock()
	for _, d := range dests {
		d.mu.Lock()
		d.closeLocked()
		d.mu.Unlock()
	}
}

// localConn is the local connection as relay sees it. It calls heard when
// bytes are written to it, which are bytes the server sent. It calls
// readEnded when a read from it ends the stream from the client, and again
// for every write to it after that.
type localConn struct {
	net.Conn
	up         net.Conn
	writeStall time.Duration
	heard      func()
	readEnded  func()
	stalled    func()
	ended      atomic.Bool
}

// WriteTo copies the client's bytes to w, the server, and is what
// ProxyConns's io.Copy uses in that direction. Each write to the server gets
// writeStall to finish, and one that runs out calls stalled.
func (c *localConn) WriteTo(w io.Writer) (int64, error) {
	buf := make([]byte, 32<<10)
	var total int64
	for {
		n, rerr := c.Conn.Read(buf)
		if n > 0 {
			c.up.SetWriteDeadline(time.Now().Add(c.writeStall))
			m, werr := w.Write(buf[:n])
			total += int64(m)
			if werr != nil {
				if ne := net.Error(nil); errors.As(werr, &ne) && ne.Timeout() {
					c.stalled()
				}
				return total, werr
			}
			if m < n {
				return total, io.ErrShortWrite
			}
		}
		if rerr != nil {
			c.ended.Store(true)
			c.readEnded()
			if rerr == io.EOF {
				return total, nil
			}
			return total, rerr
		}
	}
}

func (c *localConn) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	if n > 0 {
		c.heard()
	}
	if c.ended.Load() {
		c.readEnded()
	}
	return n, err
}

// CloseWrite passes half-close on, which ProxyConns relies on.
func (c *localConn) CloseWrite() error { return c.Conn.(*net.UnixConn).CloseWrite() }

// tagWriter receives tailcat's log lines for one destination and writes each
// to the holder's log, behind the destination's tag. Lines have been through
// transport's filter already.
type tagWriter struct {
	log  *log.Logger
	tag  string
	addr tailcat.Addr
}

func (w *tagWriter) Write(p []byte) (int, error) {
	w.log.Printf("%s: tailcat: %s", w.tag, strings.TrimRight(string(p), "\n"))
	return len(p), nil
}

var _ io.Writer = (*tagWriter)(nil)

// removeStale deletes the sockets and config file a holder that was killed
// left behind. Only the holder that holds the lock may call it.
func removeStale(dir string) {
	socks, _ := filepath.Glob(filepath.Join(dir, "*.sock"))
	for _, f := range socks {
		os.Remove(f)
	}
	os.Remove(filepath.Join(dir, "config"))
}
