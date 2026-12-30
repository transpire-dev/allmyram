// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package runner

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/netip"
	"slices"
	"strconv"
	"sync"
	"syscall"
	"time"

	"allmyram.org/internal/sshsrv"
	"allmyram.org/internal/warden"
)

const (
	// maxForwardsPerRun bounds the forwards open to one run at once, and so
	// the connections one client can hold.
	maxForwardsPerRun = 64
	// forwardNotReady is forward's exit status while the run can't take a
	// connection yet but may later (EX_TEMPFAIL).
	forwardNotReady = 75
	// useStampEvery is the least time between the uses one stream's bytes
	// record.
	useStampEvery = time.Second
)

// NothingListeningDetail is what a forward says of a port that refused the
// connection, a format for the port.
const NothingListeningDetail = "nothing is listening on port %d; a server must listen on 0.0.0.0, not 127.0.0.1"

// cmdForward makes the session's stdin and stdout a byte stream to a port the
// run serves, for the laptop that submitted the run. It writes the line "ok"
// once the pod has accepted the connection, and then only the pod's bytes.
func (r *Runner) cmdForward(ctx context.Context, s sshsrv.Session) error {
	errUsage := errors.New("usage: forward RUN PORT")
	if len(s.Args()) != 2 {
		return errUsage
	}
	port, err := strconv.Atoi(s.Args()[1])
	if err != nil {
		return errUsage
	}
	rec, err := r.getRun(s.Args()[0])
	if err != nil {
		return err
	}
	id := rec.RunID
	log := r.log.With("client", s.KeyID(), "run_id", id, "port", port)
	refuse := func(err error) error {
		log.Info("forward refused", "err", err)
		return err
	}
	ctl := r.ctl(id)
	// The order decides what a client learns: whether a run that isn't its
	// own serves a port, or has ended, is not for it to know.
	switch {
	case !ownsRun(rec, s):
		return refuse(fmt.Errorf("run %s is not yours", id))
	case rec.Serve == nil || !slices.Contains(rec.Serve.Ports, port):
		return refuse(fmt.Errorf("run %s does not serve port %d", id, port))
	case !active(rec.State) || ctl == nil:
		return refuse(r.checkGoing(id))
	}
	asked := r.now()
	r.used(id, asked)
	// A run still starting may have a service listening already, but not yet the
	// job that is to answer.
	if rec.State == Starting || rec.State == WaitingForServices {
		return &sshsrv.StatusError{Status: forwardNotReady, Msg: "waiting for services"}
	}
	defer ctl.forwards.Add(-1)
	if ctl.forwards.Add(1) > maxForwardsPerRun {
		return refuse(fmt.Errorf("too many forwards to run %s", id))
	}

	// The stream ends with the run, or when this process lets go of it.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		select {
		case <-ctl.done:
			cancel()
		case <-ctx.Done():
		}
	}()

	pod, err := r.dialRun(ctx, log, rec, port)
	if err != nil {
		return err
	}
	defer pod.Close()
	// The address may be another run's once this one has ended.
	if gone := r.checkGoing(id); errors.As(gone, new(runEndedError)) {
		return refuse(gone)
	}
	log.Info("forward started")
	defer log.Info("forward ended")
	if _, err := io.WriteString(s.Stdout(), "ok\n"); err != nil {
		return err // the client has gone
	}
	stamp := &useStamp{r: r, runID: id, last: asked}
	eof, podErr := relayForward(ctx, s, pod, stamp.moved)
	if err := r.cutShort(id, port, eof, podErr); err != nil {
		log.Info("forward cut short", "err", err, "pod_err", podErr)
		return err
	}
	if !eof {
		// The client has gone and never sees this, or the server closed its
		// connection, as when its certificate expires, and it may.
		err := fmt.Errorf("the forward to port %d of run %s was cut off", port, id)
		log.Debug("forward closed from the client's side", "err", err)
		return err
	}
	return nil
}

// cutShort returns why the pod or the run cut a forward's stream short, in
// words fit for the client; nil if neither did. eof says that the pod ended
// the stream, and podErr is how reading from it failed.
func (r *Runner) cutShort(runID string, port int, eof bool, podErr error) error {
	gone := r.checkGoing(runID)
	switch {
	case errors.As(gone, new(runEndedError)):
		// Stopping a run closes its streams as if the pod had ended them.
		return gone
	case podErr != nil:
		return fmt.Errorf("the connection to port %d of run %s broke", port, runID)
	case eof:
		return nil
	}
	return gone
}

// runEndedError is a run, by its ID, whose record says it has ended.
type runEndedError string

func (e runEndedError) Error() string { return fmt.Sprintf("run %s has ended", string(e)) }

// checkGoing returns nil while this process owns the run and its record says
// it is active, or else why not, in words fit for the client. Only a record
// that says so makes a run ended.
func (r *Runner) checkGoing(runID string) error {
	// Looked up first: a run's end is recorded before its owner lets go.
	owned := r.ctl(runID) != nil
	rec, err := r.getRun(runID)
	switch {
	case err != nil:
		return err
	case !active(rec.State):
		return runEndedError(runID)
	case !owned:
		return fmt.Errorf("this runner is not looking after run %s, and has no record of its end", runID)
	}
	return nil
}

// dialRun connects to a port of the run's pod. Its errors are fit for the
// client, and say when trying again later may work.
func (r *Runner) dialRun(ctx context.Context, log *slog.Logger, rec Record, port int) (io.ReadWriteCloser, error) {
	runID := rec.RunID
	addr, err := netip.ParseAddr(rec.PodIP)
	if err != nil {
		log.Error("forward: the run's pod address", "err", err)
		return nil, fmt.Errorf("the runner has no address for run %s", runID)
	}
	// If the pod has died and another run has its address already, this reaches
	// that run, until this one is recorded as ended.
	pod, err := r.backend.Dial(ctx, runID, netip.AddrPortFrom(addr, uint16(port)))
	if err == nil {
		return pod, nil
	}
	// A run that ended meanwhile is why, whatever the dial met.
	if gone := r.checkGoing(runID); gone != nil {
		log.Info("forward refused after its dial failed", "err", gone, "dial_err", err)
		if errors.As(gone, new(unreadableRunError)) {
			// The run was active when the command began, and may still be.
			return nil, &sshsrv.StatusError{Status: forwardNotReady, Msg: gone.Error()}
		}
		return nil, gone
	}
	if ctx.Err() != nil {
		return nil, ctx.Err() // the client has gone
	}
	notReady := ""
	switch {
	case errors.Is(err, syscall.ECONNREFUSED):
		notReady = fmt.Sprintf(NothingListeningDetail, port)
	case isSandboxGone(err), errors.Is(err, syscall.EHOSTUNREACH):
		// The run is about to be recorded as ended.
		notReady = warden.SandboxGoneDetail
	default:
		log.Error("forward: connect to the run's pod", "err", err)
		return nil, fmt.Errorf("could not connect to port %d of run %s (details in the runner's log)", port, runID)
	}
	log.Debug("forward not ready", "err", err)
	return nil, &sshsrv.StatusError{Status: forwardNotReady, Msg: notReady}
}

// relayForward copies both ways between the session and pod until the pod has
// sent everything or ctx ends. The client's end of stream is passed on, and
// the pod's reply still flows. moved is called after each write that carried
// bytes. eof says that the pod ended its side of the stream; podErr is how
// reading from it failed. With neither, the client has gone or ctx is done.
//
// It does not wait for a copy blocked on the client, which ends when the
// session's channel closes. That is once the command has returned and, if it
// failed, the server has written the reason to stderr: for a client that
// doesn't read, not before it reads again or its connection closes.
func relayForward(ctx context.Context, s sshsrv.Session, pod io.ReadWriteCloser, moved func()) (eof bool, podErr error) {
	go func() {
		if _, err := io.Copy(movingWriter{pod, moved}, s.Stdin()); err != nil {
			return // the pod takes no more, but may still be replying
		}
		if half, ok := pod.(interface{ CloseWrite() error }); ok {
			_ = half.CloseWrite()
		} else {
			_ = pod.Close() // the only way left to tell the pod
		}
	}()
	from := &endNotingReader{r: pod}
	replied := make(chan struct{})
	go func() {
		defer close(replied)
		_, _ = io.Copy(movingWriter{s.Stdout(), moved}, from)
	}()
	select {
	case <-replied:
	case <-ctx.Done():
		select {
		case <-replied: // both at once: the pod's end is the better answer
		default:
			return false, nil
		}
	}
	if from.end == io.EOF {
		return true, nil
	}
	return false, from.end
}

// endNotingReader keeps the error that ended its reads, which io.Copy does
// not tell from one of its writer's.
type endNotingReader struct {
	r   io.Reader
	end error
}

func (e *endNotingReader) Read(p []byte) (int, error) {
	n, err := e.r.Read(p)
	if err != nil {
		e.end = err
	}
	return n, err
}

// movingWriter calls moved after each write that carried bytes.
type movingWriter struct {
	w     io.Writer
	moved func()
}

func (m movingWriter) Write(p []byte) (int, error) {
	n, err := m.w.Write(p)
	if n > 0 {
		m.moved()
	}
	return n, err
}

// useStamp records one stream's moving bytes as use of its run, at most once
// every useStampEvery.
type useStamp struct {
	r     *Runner
	runID string
	mu    sync.Mutex
	last  time.Time
}

func (u *useStamp) moved() {
	now := u.r.now()
	u.mu.Lock()
	defer u.mu.Unlock()
	if now.Sub(u.last) < useStampEvery {
		return
	}
	u.last = now
	u.r.used(u.runID, now)
}

// used records that a forward of the run was used at the given time. A run
// this process does not own keeps nothing.
func (r *Runner) used(runID string, at time.Time) {
	r.ctlMu.Lock()
	defer r.ctlMu.Unlock()
	if c := r.ctls[runID]; c != nil && at.After(c.lastUsed) {
		c.lastUsed = at
	}
}

// lastUsed is when a forward of the run was last used, in UTC; zero if never,
// or if this process does not own the run.
func (r *Runner) lastUsed(runID string) time.Time {
	r.ctlMu.Lock()
	defer r.ctlMu.Unlock()
	if c := r.ctls[runID]; c != nil {
		return c.lastUsed.UTC()
	}
	return time.Time{}
}
