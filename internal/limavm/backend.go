// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package limavm

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"allmyram.org/internal/warden"
)

// Machine is the VM as the Backend drives it. *VM is the real one.
type Machine interface {
	State(ctx context.Context) (State, error)
	Start(ctx context.Context) error
	Stop(ctx context.Context) error
	Rebuild(ctx context.Context) error
}

// Checker runs the egress self-check against the VM. A nil return means the
// VM may take runs.
type Checker func(ctx context.Context) error

// checkFailedDetail is the client's Detail for a run refused because the VM
// failed its egress self-check twice.
const checkFailedDetail = "the runner's VM failed its egress self-check (details in the runner's log)"

// idleStopTimeout bounds one idle stop of the VM.
const idleStopTimeout = 2 * time.Minute

// runIDPattern is the runner's run ID form.
var runIDPattern = regexp.MustCompile(`^r-[0-9a-f]{16}$`)

// Backend is the Mac runner's sandbox backend: the warden inside the VM,
// reached through its forwarded socket. It starts the VM for work, admits
// runs only into a VM that has passed the egress self-check since its last
// start, and stops the VM once no run has had a sandbox for idleStop.
type Backend struct {
	m        Machine
	h        WardenView
	check    Checker
	idleStop time.Duration

	// mu serialises the VM's transitions: starting and checking it for a
	// Create, and stopping it when idle or at the runner's start.
	mu sync.Mutex
	// checked says the VM has passed the check since its last start. Guarded by mu.
	checked bool
	paused  bool // a native macOS job holds the machine; guarded by mu

	// runsMu guards runs, idle and idleGen. It is never held while waiting on
	// the VM.
	runsMu sync.Mutex
	// runs holds the runs that may have a sandbox: counted from before the
	// warden's Create until a Stop of the run succeeds.
	runs map[string]struct{}
	idle *time.Timer
	// idleGen tells an idle timer that fired whether it is still the current
	// one: arming or disarming the timer changes it.
	idleGen uint64
}

// NewBackend returns a Backend for the VM m, whose warden h answers on the
// Mac. check is the egress self-check. idleStop is how long the VM stays up
// with no runs. shareMac and shareVM are where the share is on the Mac and in
// the VM.
func NewBackend(m Machine, h warden.Client, check Checker, idleStop time.Duration, shareMac, shareVM string) *Backend {
	return &Backend{
		m: m, h: NewWardenView(h, shareMac, shareVM), check: check, idleStop: idleStop,
		runs: map[string]struct{}{},
	}
}

// Create makes sure the VM is running and checked, then asks the warden to
// start the run.
func (b *Backend) Create(ctx context.Context, r warden.CreateRequest) (warden.CreateResponse, error) {
	if err := b.admit(ctx, r.RunID); err != nil {
		if errors.Is(err, errCheckFailed) {
			return warden.CreateResponse{Detail: checkFailedDetail}, err
		}
		return warden.CreateResponse{}, err
	}
	return b.h.Create(ctx, r)
}

// Warm starts the VM and runs the egress self-check with no run waiting,
// rebuilding the VM once if the check fails, as a Create would. Every runner
// runs the check when it starts, before it takes work; on a Mac the VM's
// first build takes over a minute, which Warm spends before the first job
// arrives. It then arms the idle timer, so a VM no run comes
// for stops after idleStop, even when the check failed. A Create that
// arrives meanwhile waits and is admitted on Warm's check.
func (b *Backend) Warm(ctx context.Context) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.paused {
		return errPaused
	}
	b.disarmIdle()
	err := b.ready(ctx)
	b.armIdleIfUnused()
	return err
}

var errCheckFailed = errors.New("limavm: the VM failed its egress self-check after a rebuild")

// admit readies the VM for a run and counts the run. The run is counted
// before the transition mutex is released, so an idle stop waiting on it
// finds a run and leaves the VM up.
func (b *Backend) admit(ctx context.Context, runID string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.paused {
		return errPaused
	}
	b.disarmIdle()
	if err := b.ready(ctx); err != nil {
		b.armIdleIfUnused()
		return err
	}
	b.runsMu.Lock()
	b.runs[runID] = struct{}{}
	b.runsMu.Unlock()
	return nil
}

// ready makes the VM running and checked since its last start, rebuilding it
// once if the check fails while ctx is live. b.mu must be held.
func (b *Backend) ready(ctx context.Context) error {
	state, err := b.m.State(ctx)
	if err != nil {
		return err
	}
	if state == Running && b.checked {
		return nil
	}
	b.checked = false
	if err := b.m.Start(ctx); err != nil {
		return err
	}
	err = b.check(ctx)
	if err == nil {
		b.checked = true
		return nil
	}
	// A check cut short by ctx ending says nothing about the VM, and the
	// caller has gone: the next ready checks it again.
	if ctx.Err() != nil {
		return err
	}
	slog.Error("limavm: the VM failed its egress self-check; rebuilding it", "err", err)
	if err := b.m.Rebuild(ctx); err != nil {
		return err
	}
	if err := b.check(ctx); err != nil {
		slog.Error("limavm: the rebuilt VM failed its egress self-check too; refusing runs until it passes", "err", err)
		return fmt.Errorf("%w: %w", errCheckFailed, err)
	}
	b.checked = true
	return nil
}

// Stop ends a run's sandbox. A VM that isn't running has no sandboxes, so
// there is nothing to stop; a workspace the run left on the VM's disk goes
// when the warden next starts. Once the sandbox is gone the run stops being
// counted; a failed Stop leaves it counted, since its sandbox may still exist.
// The response is the VM warden's, as on Linux: the usage of the job's
// cgroup in the VM and whether the job's container started. With the VM
// down both are unknown, since nothing is left to read: the usage is zero
// and JobStarted nil.
func (b *Backend) Stop(ctx context.Context, runID string) (warden.StopResponse, error) {
	// Refused whatever the VM's state, as the warden would refuse it.
	if !runIDPattern.MatchString(runID) {
		return warden.StopResponse{}, fmt.Errorf("limavm: refusing to stop %q: not a run ID", runID)
	}
	state, err := b.m.State(ctx)
	if err != nil {
		return warden.StopResponse{}, err
	}
	var resp warden.StopResponse
	if state == Running {
		if resp, err = b.h.Stop(ctx, runID); err != nil {
			return resp, err
		}
	}
	b.runsMu.Lock()
	_, counted := b.runs[runID]
	delete(b.runs, runID)
	b.runsMu.Unlock()
	if counted {
		b.armIdleIfUnused()
	}
	return resp, nil
}

// Status reports a run's state, with LogPath as the Mac sees it. A VM that
// isn't running has no sandboxes, so the run's state is unknown.
func (b *Backend) Status(ctx context.Context, runID string) (warden.StatusResponse, error) {
	state, err := b.m.State(ctx)
	if err != nil {
		return warden.StatusResponse{}, err
	}
	if state != Running {
		return warden.StatusResponse{State: warden.StateUnknown}, nil
	}
	return b.h.Status(ctx, runID)
}

// Start starts one more container in a run's pod. A VM that isn't running
// has no sandboxes, so there is nothing to start a container in.
func (b *Backend) Start(ctx context.Context, r warden.StartRequest) error {
	if err := b.needRunning(ctx, r.RunID); err != nil {
		return err
	}
	return b.h.Start(ctx, r)
}

// Healthcheck runs a service's healthcheck once. A VM that isn't running has
// no sandboxes, so there is no service to check.
func (b *Backend) Healthcheck(ctx context.Context, r warden.HealthcheckRequest) (warden.HealthcheckResponse, error) {
	if err := b.needRunning(ctx, r.RunID); err != nil {
		return warden.HealthcheckResponse{}, err
	}
	return b.h.Healthcheck(ctx, r)
}

// Probe measures what the run's job holds in /tmp and has written to its
// root filesystem. A VM that isn't running has no sandboxes, so there is
// nothing to measure.
func (b *Backend) Probe(ctx context.Context, r warden.ProbeRequest) (warden.ProbeResponse, error) {
	if err := b.needRunning(ctx, r.RunID); err != nil {
		return warden.ProbeResponse{}, err
	}
	return b.h.Probe(ctx, r)
}

// Artifacts asks the warden to archive a stopped run's artifacts
// directory. A VM that isn't running holds no run's files, so there is
// nothing to archive. A transport error is returned as it is, never
// retried: a second call finds the first one's archive and answers
// "already archived". It comes after the run's Stop, which stopped
// counting the run, so the call counts as a run of its own while it runs:
// neither the idle stop nor a native job's Pause takes the VM, and the
// run's files, from under it.
func (b *Backend) Artifacts(ctx context.Context, r warden.ArtifactsRequest) (warden.ArtifactsResponse, error) {
	defer b.hold("artifacts " + r.RunID)()
	if err := b.needRunning(ctx, r.RunID); err != nil {
		return warden.ArtifactsResponse{}, err
	}
	return b.h.Artifacts(ctx, r)
}

// Dial connects to a TCP port of the run's pod. A VM that isn't running has
// no sandboxes, so there is nothing to connect to.
func (b *Backend) Dial(ctx context.Context, runID string, port int) (net.Conn, error) {
	if err := b.needRunning(ctx, runID); err != nil {
		return nil, err
	}
	return b.h.Dial(ctx, runID, port)
}

// DialCheck asks the VM's warden whether it would connect to pods. It comes
// before the run it is for has a sandbox, so it readies the VM as Create
// does, and like Warm holds the transition lock while it asks and then arms
// the idle timer.
func (b *Backend) DialCheck(ctx context.Context) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.paused {
		return &warden.Error{Message: errPaused.Error(), Detail: errPaused.Error()}
	}
	b.disarmIdle()
	defer b.armIdleIfUnused()
	if err := b.ready(ctx); err != nil {
		if errors.Is(err, errCheckFailed) {
			return &warden.Error{Message: err.Error(), Detail: checkFailedDetail}
		}
		return err
	}
	return b.h.DialCheck(ctx)
}

// RemoveLogs deletes a stopped run's logs, which the VM's warden keeps in
// the share (its log root is <share>/logs; see vmpayload). It deletes them
// on the Mac, where the runner reads them, so a VM stopped for being idle
// need not start for it. A run that may still have a sandbox is refused.
func (b *Backend) RemoveLogs(ctx context.Context, runID string) error {
	if !runIDPattern.MatchString(runID) {
		return fmt.Errorf("limavm: run id %q is not of the form r-<16 hex digits>", runID)
	}
	b.runsMu.Lock()
	_, live := b.runs[runID]
	b.runsMu.Unlock()
	if live {
		return fmt.Errorf("limavm: run %s may still have a sandbox", runID)
	}
	// The VM can write the share, links included, so the delete goes
	// through a Root: no link can take it outside the share.
	root, err := os.OpenRoot(b.h.shareMac)
	if err != nil {
		return fmt.Errorf("limavm: open the share: %w", err)
	}
	defer root.Close()
	if err := root.RemoveAll(filepath.Join("logs", runID)); err != nil {
		return fmt.Errorf("limavm: remove the run's logs: %w", err)
	}
	return nil
}

// hold counts key as a run until the function it returns is called, which
// arms the idle timer if nothing else is counted. It takes the transition
// mutex, so an idle stop or a Pause already under way finishes first, and
// one that comes after finds the VM in use. key must not be a run ID: a
// run's own count belongs to its Create and Stop.
func (b *Backend) hold(key string) (release func()) {
	b.mu.Lock()
	b.disarmIdle()
	b.runsMu.Lock()
	b.runs[key] = struct{}{}
	b.runsMu.Unlock()
	b.mu.Unlock()
	return func() {
		b.runsMu.Lock()
		delete(b.runs, key)
		b.runsMu.Unlock()
		b.armIdleIfUnused()
	}
}

// needRunning refuses a call that needs the run's sandbox while the VM is not
// running. It never starts the VM: a run's sandbox can't outlive it, so the
// refusal is the warden's own for a run whose sandbox is gone.
func (b *Backend) needRunning(ctx context.Context, runID string) error {
	state, err := b.m.State(ctx)
	if err != nil {
		return err
	}
	if state != Running {
		return &warden.Error{
			Message: fmt.Sprintf("limavm: the VM is not running (%s), so run %s has no sandbox", state, runID),
			Detail:  warden.SandboxGoneDetail,
		}
	}
	return nil
}

// WardenView is the VM's warden as seen from the Mac: Create, Stop, Status,
// Start, Healthcheck, Probe, Artifacts, Dial, DialCheck and RemoveLogs go
// straight to the warden, and Status's LogPath is rewritten from the VM's
// share path to the Mac's. It does nothing to the VM and counts no runs.
//
// It is for callers that already hold the VM up. The egress self-check is
// one: Backend's Create runs the check while holding its transition lock, so
// the check's probe must not go through Backend.
type WardenView struct {
	h warden.Client
	// shareMac and shareVM are the share's path on the Mac and in the VM.
	shareMac, shareVM string
}

// NewWardenView returns a WardenView of the warden h, with the share at
// shareMac on the Mac and at shareVM in the VM.
func NewWardenView(h warden.Client, shareMac, shareVM string) WardenView {
	return WardenView{h: h, shareMac: filepath.Clean(shareMac), shareVM: filepath.Clean(shareVM)}
}

// Create asks the warden to start a run.
func (v WardenView) Create(ctx context.Context, r warden.CreateRequest) (warden.CreateResponse, error) {
	return v.h.Create(ctx, r)
}

// Stop asks the warden to stop a run, and returns its answer.
func (v WardenView) Stop(ctx context.Context, runID string) (warden.StopResponse, error) {
	return v.h.Stop(ctx, runID)
}

// Status asks the warden for a run's state, with LogPath as the Mac sees it.
// A log path outside the share is an error and is never passed on.
func (v WardenView) Status(ctx context.Context, runID string) (warden.StatusResponse, error) {
	st, err := v.h.Status(ctx, runID)
	logPath, terr := v.translateLogPath(st.LogPath)
	st.LogPath = logPath
	if err != nil {
		return st, err
	}
	if terr != nil {
		return warden.StatusResponse{}, terr
	}
	return st, nil
}

// Start asks the warden to start one more container in a run's pod.
func (v WardenView) Start(ctx context.Context, r warden.StartRequest) error {
	return v.h.Start(ctx, r)
}

// Healthcheck asks the warden to run a service's healthcheck once.
func (v WardenView) Healthcheck(ctx context.Context, r warden.HealthcheckRequest) (warden.HealthcheckResponse, error) {
	return v.h.Healthcheck(ctx, r)
}

// Probe asks the warden to measure what the run's job holds in /tmp and has
// written to its root filesystem.
func (v WardenView) Probe(ctx context.Context, r warden.ProbeRequest) (warden.ProbeResponse, error) {
	return v.h.Probe(ctx, r)
}

// Artifacts asks the warden to archive a stopped run's artifacts directory.
func (v WardenView) Artifacts(ctx context.Context, r warden.ArtifactsRequest) (warden.ArtifactsResponse, error) {
	return v.h.Artifacts(ctx, r)
}

// Dial asks the warden to connect to a TCP port of the run's pod.
func (v WardenView) Dial(ctx context.Context, runID string, port int) (net.Conn, error) {
	return v.h.Dial(ctx, runID, port)
}

// DialCheck asks the warden whether it would connect to pods.
func (v WardenView) DialCheck(ctx context.Context) error {
	return v.h.DialCheck(ctx)
}

// RemoveLogs asks the warden to delete a stopped run's logs: the egress
// self-check's probe, whose log nothing reads after the check.
func (v WardenView) RemoveLogs(ctx context.Context, runID string) error {
	return v.h.RemoveLogs(ctx, runID)
}

// translateLogPath maps a path under the share in the VM to the same file on
// the Mac. Anything else is refused: the runner reads the file it is given.
func (v WardenView) translateLogPath(p string) (string, error) {
	if p == "" {
		return "", nil
	}
	if !filepath.IsAbs(p) {
		return "", fmt.Errorf("limavm: the warden's log path %q is not absolute", p)
	}
	rel, err := filepath.Rel(v.shareVM, p)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, "../") {
		return "", fmt.Errorf("limavm: the warden's log path %q is outside the share %s", p, v.shareVM)
	}
	return filepath.Join(v.shareMac, rel), nil
}

// StopIfRunning stops the VM, and with it every sandbox. The runner calls it
// at start, before Reconcile, so no run from before is left running.
func (b *Backend) StopIfRunning(ctx context.Context) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.disarmIdle()
	b.checked = false
	return b.m.Stop(ctx)
}

// armIdleIfUnused starts the idle timer if no run is counted.
func (b *Backend) armIdleIfUnused() {
	b.runsMu.Lock()
	defer b.runsMu.Unlock()
	if len(b.runs) > 0 {
		return
	}
	b.stopTimerLocked()
	gen := b.idleGen
	b.idle = time.AfterFunc(b.idleStop, func() { b.stopIdle(gen) })
}

// disarmIdle cancels the idle timer, including one that has fired and is
// waiting for b.mu.
func (b *Backend) disarmIdle() {
	b.runsMu.Lock()
	defer b.runsMu.Unlock()
	b.stopTimerLocked()
}

// stopTimerLocked stops the idle timer and makes any that already fired
// stale. b.runsMu must be held.
func (b *Backend) stopTimerLocked() {
	b.idleGen++
	if b.idle != nil {
		b.idle.Stop()
		b.idle = nil
	}
}

// stopIdle is the idle timer's work: stop the VM, unless a run arrived or
// the timer was replaced while it waited for b.mu.
func (b *Backend) stopIdle(gen uint64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.runsMu.Lock()
	current := gen == b.idleGen && len(b.runs) == 0
	b.runsMu.Unlock()
	if !current {
		return
	}
	b.checked = false
	slog.Info("limavm: no runs for a while; stopping the VM", "idle", b.idleStop)
	// Bounded: every Create waits on b.mu while this runs.
	ctx, cancel := context.WithTimeout(context.Background(), idleStopTimeout)
	defer cancel()
	if err := b.m.Stop(ctx); err != nil {
		slog.Error("limavm: stop the idle VM; trying again after the idle time", "err", err)
		b.armIdleIfUnused()
	}
}

var errPaused = errors.New("a native macOS job is using this Mac")

// Pause releases idle VM memory and excludes Warm and Create until Resume.
// Counted runs include jobs still starting or awaiting a successful Stop.
func (b *Backend) Pause(ctx context.Context) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.paused {
		return errPaused
	}
	b.runsMu.Lock()
	busy := len(b.runs) > 0
	b.runsMu.Unlock()
	if busy {
		return errors.New("Linux jobs are using this Mac")
	}
	b.disarmIdle()
	b.checked = false
	if err := b.m.Stop(ctx); err != nil {
		b.armIdleIfUnused()
		return err
	}
	b.paused = true
	return nil
}

// Resume permits the next Linux job to start the VM on demand.
func (b *Backend) Resume() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.paused = false
}
