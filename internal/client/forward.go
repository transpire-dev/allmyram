// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package client

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/crypto/ssh"

	"allmyram.org/internal/runner"
	"allmyram.org/internal/version"
)

const (
	// forwardSays begins every line Forward prints on stderr.
	forwardSays = "allmyram forward"
	// forwardNotReady is the exit status of the runner's forward command
	// while the run can't take a connection yet but may later.
	forwardNotReady = 75
	// forwardReady is what the runner's forward command writes once the run
	// has accepted the connection; only the run's bytes follow it.
	forwardReady = "ok\n"
	// forwardProbeTimeout bounds one try of the run's port before the URL is
	// printed. The runner gives up on the run's pod after 5s, and what it then
	// says must arrive.
	forwardProbeTimeout = 20 * time.Second
)

// Forward makes a port the run serves reachable on this laptop: it listens on
// localPort of the loopback addresses, 127.0.0.1 and ::1 (0 picks a free
// port), and carries each connection to the run. Once the run's port answers it
// prints the URL alone on stdout, and it goes on until the run ends or ctx
// does.
//
// It returns 0 when ctx is done, which leaves the run alone; as Attach does
// when the run ends or the runner stays unreachable; and 1 when it is refused
// or can't listen.
func (c *Client) Forward(ctx context.Context, runID string, port, localPort int, stdout, stderr io.Writer) int {
	w := &forwarder{
		c: c, runID: runID, port: port,
		stderr: &lockedWriter{mu: new(sync.Mutex), w: stderr},
		held:   newHeldConn(), check: make(chan struct{}, 1),
	}
	lns, err := listenLoopback(localPort, freePort)
	if err != nil {
		if localPort == 0 {
			w.say("can't listen on this laptop: %v", err)
		} else {
			w.say("can't listen on local port %d: %v", localPort, err)
		}
		return 1
	}

	// Whatever ends the forward, everything it started has ended on return.
	running, stop := context.WithCancel(ctx)
	defer w.tasks.Wait()
	defer stop()
	for _, ln := range lns {
		defer ln.Close()
	}

	lost := make(chan error, 1)
	w.tasks.Go(func() {
		if err := w.keepConnected(running); running.Err() == nil {
			lost <- err
		}
	})
	ended := make(chan int, 1)
	w.tasks.Go(func() {
		if code := w.serve(running, lns, stdout); running.Err() == nil {
			ended <- code
		}
	})
	select {
	case <-ctx.Done():
		return 0
	case code := <-ended:
		return code
	case err := <-lost:
		if errors.As(err, new(gaveUpError)) {
			w.say("gave up on runner %q after %v without contact (%v); run %s may still be running there", c.name, c.giveUp, err, runID)
			return ExitRunnerLost
		}
		w.say("%v", err)
		return 1
	}
}

// errPortTaken is a port that another program has on a loopback address.
var errPortTaken = errors.New("another program is using it")

// listenLoopback listens on port of both loopback addresses, since localhost
// may name either: with one of them another program's, the URL could open that
// program. When port is 0 it tries ports from pick until one is free.
func listenLoopback(port int, pick func() (int, error)) ([]net.Listener, error) {
	if port != 0 {
		return holdLoopback(port)
	}
	for range 10 {
		port, err := pick()
		if err != nil {
			return nil, err
		}
		lns, err := holdLoopback(port)
		if !errors.Is(err, errPortTaken) {
			return lns, err
		}
	}
	return nil, errors.New("no free port was found")
}

// holdLoopback listens on port of 127.0.0.1 and, on a machine that has it,
// of ::1. The error is errPortTaken when another program has either.
func holdLoopback(port int) ([]net.Listener, error) {
	v4 := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	v6 := net.JoinHostPort("::1", strconv.Itoa(port))
	// Binding a loopback address can succeed while another program listens
	// on the wildcard address, so ask whether anything answers first.
	if answers(v4) || answers(v6) {
		return nil, errPortTaken
	}
	ln4, err := net.Listen("tcp4", v4)
	if errors.Is(err, syscall.EADDRINUSE) {
		return nil, errPortTaken
	}
	if err != nil {
		return nil, err
	}
	ln6, err := net.Listen("tcp6", v6)
	if errors.Is(err, syscall.EADDRINUSE) {
		ln4.Close()
		return nil, errPortTaken
	}
	if err != nil {
		return []net.Listener{ln4}, nil // no IPv6 loopback here
	}
	return []net.Listener{ln4, ln6}, nil
}

// answers reports whether a program accepts connections on addr.
func answers(addr string) bool {
	conn, err := net.DialTimeout("tcp", addr, time.Second)
	if err != nil {
		return false
	}
	defer conn.Close()
	// A dial that was given the very port it dials connects to itself.
	return conn.LocalAddr().String() != conn.RemoteAddr().String()
}

// freePort is a port of 127.0.0.1 that was free a moment ago.
func freePort() (int, error) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port, nil
}

// forwarder is one Forward under way.
type forwarder struct {
	c      *Client
	runID  string
	port   int
	stderr io.Writer
	tasks  sync.WaitGroup
	// check asks watch to look at the run now rather than at its next tick.
	check chan struct{}

	mu   sync.Mutex
	held *heldConn // the connection to use, which may not be up yet
}

// heldConn is one connection to the runner. client may be read once up is
// closed; gone is closed once the connection has been lost.
type heldConn struct {
	up, gone chan struct{}
	client   *ssh.Client
}

func newHeldConn() *heldConn {
	return &heldConn{up: make(chan struct{}), gone: make(chan struct{})}
}

func (w *forwarder) say(format string, a ...any) {
	fmt.Fprintf(w.stderr, forwardSays+": "+format+"\n", a...)
}

// checkSoon has watch ask how the run stands.
func (w *forwarder) checkSoon() {
	select {
	case w.check <- struct{}{}:
	default: // one is already due
	}
}

// keepConnected holds a connection to the runner, making a new one whenever
// it is lost, until ctx is done or the retry rules give up.
func (w *forwarder) keepConnected(ctx context.Context) error {
	f := &follower{c: w.c, runID: w.runID, stderr: w.stderr, says: forwardSays}
	return f.retry(ctx, func() error {
		client, err := w.c.connect(ctx, nil)
		if err != nil {
			return err
		}
		defer client.Close()
		defer context.AfterFunc(ctx, func() { client.Close() })()
		f.heardNow()

		w.mu.Lock()
		h := w.held
		w.mu.Unlock()
		h.client = client
		close(h.up)
		w.checkSoon() // the run may have ended while there was no connection

		err = client.Wait()
		// The silence that counts toward giving up starts now, not at the
		// last answer: a laptop may have slept in between.
		f.heardNow()
		w.mu.Lock()
		w.held = newHeldConn()
		w.mu.Unlock()
		close(h.gone)
		return fmt.Errorf("lost the connection to %s: %w", w.c.member(), err)
	})
}

// connection waits for a connection to the runner.
func (w *forwarder) connection(ctx context.Context) (*heldConn, error) {
	w.mu.Lock()
	h := w.held
	w.mu.Unlock()
	select {
	case <-h.up:
		return h, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// serve waits for the run's port, prints the URL and carries connections
// until the run ends, and returns the exit status. When ctx is done it
// returns early, and the status means nothing.
func (w *forwarder) serve(ctx context.Context, lns []net.Listener, stdout io.Writer) int {
	if code, ready := w.awaitPort(ctx); !ready {
		return code
	}
	if _, err := fmt.Fprintf(stdout, "http://localhost:%d\n", lns[0].Addr().(*net.TCPAddr).Port); err != nil {
		w.say("could not print the URL: %v", err)
		return 1
	}
	for _, ln := range lns {
		w.tasks.Go(func() { w.accept(ctx, ln) })
	}
	return w.watch(ctx)
}

// awaitPort tries the run's port until it takes a connection, saying what it
// waits for. When there is nothing to wait for, ready is false and code is
// the exit status.
func (w *forwarder) awaitPort(ctx context.Context) (code int, ready bool) {
	said := ""
	waitingFor := func(why string) {
		if why != said {
			w.say("%s", why)
			said = why
		}
	}
	for {
		s, err := w.open(ctx, forwardProbeTimeout)
		if err == nil {
			s.sess.Close()
			return 0, true
		}
		if ctx.Err() != nil {
			return 0, false
		}
		var no forwardRefusal
		switch {
		case !errors.As(err, &no):
			// With no connection, keepConnected says so.
			if errors.Is(err, errNoAnswer) {
				waitingFor(err.Error())
			}
		case no.status == forwardNotReady:
			waitingFor(no.reason)
		case no.reason == w.endedReason():
			final, over, err := w.runStatus(ctx)
			if over {
				return w.reportEnd(final), false
			}
			if errors.As(err, new(refusalError)) {
				w.say("%v", err)
				return 1, false
			}
			// The connection was lost, or the run's end is not on record
			// yet: ask again.
		default:
			w.say("%s", no.reason)
			return 1, false
		}
		select {
		case <-ctx.Done():
			return 0, false
		case <-time.After(w.c.forwardProbeEvery):
		}
	}
}

// endedReason is the runner's refusal to forward to a run that has ended.
func (w *forwarder) endedReason() string { return fmt.Sprintf("run %s has ended", w.runID) }

// watch asks how the run stands, regularly and when checkSoon says to, until
// it has ended, and returns the exit status for that.
func (w *forwarder) watch(ctx context.Context) int {
	tick := time.NewTicker(w.c.forwardStatusEvery)
	defer tick.Stop()
	refused := false
	for {
		select {
		case <-ctx.Done():
			return 0
		case <-tick.C:
		case <-w.check:
		}
		final, over, err := w.runStatus(ctx)
		if over {
			return w.reportEnd(final)
		}
		// A runner that no longer knows the run will not serve it either.
		// One refusal may be the runner shutting down.
		wasRefused := refused
		refused = errors.As(err, new(refusalError))
		if refused && wasRefused {
			w.say("%v", err)
			return 1
		}
	}
}

// runStatus asks the runner for the run's state; over says that it has ended,
// and final how. A refusalError is the runner's answer; any other error is the
// connection's.
func (w *forwarder) runStatus(ctx context.Context) (final finalLine, over bool, err error) {
	h, err := w.connection(ctx)
	if err != nil {
		return finalLine{}, false, err
	}
	// A question left unanswered must not keep the next from being asked.
	ctx, cancel := context.WithTimeout(ctx, w.c.forwardOpenTimeout)
	defer cancel()
	out, err := w.c.callOn(ctx, h.client, "status "+w.runID, nil)
	if err != nil {
		return finalLine{}, false, err
	}
	if err := json.Unmarshal(out, &final); err != nil {
		return finalLine{}, false, refusalError{err: fmt.Errorf("%s sent an unreadable status: %w", w.c.member(), err)}
	}
	return final, final.State == runner.Exited || final.State == runner.Stopped, nil
}

// reportEnd says how the run ended, in the words status uses, and returns the
// exit status Attach would.
func (w *forwarder) reportEnd(final finalLine) int {
	how := cmp.Or(final.Reason, string(final.State))
	if final.Detail != "" {
		how += " (" + final.Detail + ")"
	}
	w.say("run %s ended: %s", w.runID, how)
	return final.exitStatus()
}

// accept carries each connection made to ln, until ln is closed.
func (w *forwarder) accept(ctx context.Context, ln net.Listener) {
	for {
		local, err := ln.Accept()
		if err == nil {
			w.tasks.Go(func() { w.carry(ctx, local.(*net.TCPConn)) })
			continue
		}
		if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
			return
		}
		w.say("could not accept a connection: %v", err) // such as too many open files
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
}

// carry copies both ways between local and the run until the run's server has
// sent everything, either side breaks, or ctx is done. Local's end of stream
// is passed on, and the reply still flows. Only carry closes local, and
// resets it unless the runner said the reply is complete, so that one cut
// short doesn't look so.
func (w *forwarder) carry(ctx context.Context, local *net.TCPConn) {
	complete := false
	defer func() {
		if !complete {
			_ = local.SetLinger(0) // so that Close resets the connection
		}
		local.Close()
	}()
	s, err := w.open(ctx, w.c.forwardOpenTimeout)
	if err != nil {
		w.closing(err)
		return
	}
	defer s.sess.Close()
	defer context.AfterFunc(ctx, func() {
		_ = local.SetDeadline(time.Now()) // ends the copies
		s.sess.Close()
	})()
	w.tasks.Go(func() {
		if _, err := io.Copy(s.in, local); err != nil {
			s.sess.Close() // local broke off, so nobody is left to read the reply
			return
		}
		s.in.Close()
	})
	if _, err := io.Copy(local, s.out); err != nil {
		return // local broke off
	}
	// However the stream was cut short it ends like this; only the forward's
	// exit status says that the reply is complete.
	if err := w.wait(s); err != nil {
		w.closing(err)
		return
	}
	complete = true
}

// closing says why a connection is closed, if that is news, and has watch ask
// how the run stands.
func (w *forwarder) closing(err error) {
	var no forwardRefusal
	if errors.As(err, &no) && no.status != forwardNotReady && no.reason != w.endedReason() {
		w.say("closed a connection: %s", no.reason)
	}
	w.checkSoon()
}

// forwardRefusal is the runner's answer to a forward it did not make, or
// could not carry to its end.
type forwardRefusal struct {
	status int
	reason string
}

func (r forwardRefusal) Error() string { return r.reason }

// errNoAnswer is a runner that is connected but did not answer a forward in
// time.
var errNoAnswer = errors.New("the runner did not answer in time")

// forwardStream is a connection to the run's port: a session whose stdin and
// stdout carry it.
type forwardStream struct {
	sess   *ssh.Session
	in     io.WriteCloser
	out    io.Reader
	stderr *bytes.Buffer // may be read once wait has returned
}

// wait returns how the runner's forward command ended: nil for exit status 0,
// a forwardRefusal for any other, or an error saying the connection was lost.
func (w *forwarder) wait(s *forwardStream) error {
	err := s.sess.Wait()
	if err == nil {
		return nil
	}
	var exit *ssh.ExitError
	if errors.As(err, &exit) {
		reason := cmp.Or(strings.TrimSpace(s.stderr.String()), fmt.Sprintf("exit status %d", exit.ExitStatus()))
		return forwardRefusal{status: exit.ExitStatus(), reason: version.AddLocal(reason)}
	}
	return fmt.Errorf("lost the connection to %s: %w", w.c.member(), err)
}

// open connects to the run's port over the held connection. It waits up to
// timeout in all, trying again when the connection is lost meanwhile. The
// runner's refusal is a forwardRefusal.
func (w *forwarder) open(ctx context.Context, timeout time.Duration) (*forwardStream, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	for {
		h, err := w.connection(ctx)
		if err != nil {
			return nil, err
		}
		s, err := w.openOn(ctx, h.client)
		if err == nil || errors.Is(err, errNoAnswer) || errors.As(err, new(forwardRefusal)) {
			return s, err
		}
		select {
		case <-h.gone:
		case <-ctx.Done():
			return nil, err
		}
	}
}

// openOn is open over client. It returns once ctx is done even when client's
// connection has gone silent; what is left then ends with the connection.
func (w *forwarder) openOn(ctx context.Context, client *ssh.Client) (*forwardStream, error) {
	type result struct {
		s   *forwardStream
		err error
	}
	opened := make(chan result)
	w.tasks.Go(func() {
		s, err := w.startStream(ctx, client)
		select {
		case opened <- result{s, err}:
		case <-ctx.Done():
			if s != nil {
				s.sess.Close()
			}
		}
	})
	select {
	case r := <-opened:
		return r.s, r.err
	case <-ctx.Done():
		return nil, errNoAnswer
	}
}

// startStream runs the runner's forward command on client and reads its
// answer, and not a byte past it: a server may wait for the client to speak.
func (w *forwarder) startStream(ctx context.Context, client *ssh.Client) (_ *forwardStream, err error) {
	sess, err := client.NewSession()
	if err != nil {
		// Also a runner about to close the connection, as it does once the
		// client certificate has expired; the next one presents a new one.
		return nil, err
	}
	defer func() {
		if err != nil {
			sess.Close()
		}
	}()
	stop := context.AfterFunc(ctx, func() { sess.Close() })
	defer stop()
	s := &forwardStream{sess: sess, stderr: new(bytes.Buffer)}
	if s.in, err = sess.StdinPipe(); err != nil {
		return nil, err
	}
	if s.out, err = sess.StdoutPipe(); err != nil {
		return nil, err
	}
	sess.Stderr = &limitedBuffer{buf: s.stderr, max: 64 << 10}
	if err := sess.Start(fmt.Sprintf("forward %s %d", w.runID, w.port)); err != nil {
		return nil, err
	}
	answer := make([]byte, len(forwardReady))
	n, err := io.ReadFull(s.out, answer)
	if err == nil && string(answer) == forwardReady {
		return s, nil
	}
	if n > 0 {
		return nil, forwardRefusal{status: 1, reason: fmt.Sprintf("%s sent an unrecognised answer %q", w.c.member(), answer[:n])}
	}
	if err := w.wait(s); err != nil {
		return nil, err
	}
	return nil, forwardRefusal{status: 1, reason: fmt.Sprintf("%s ended the forward without an answer", w.c.member())}
}
