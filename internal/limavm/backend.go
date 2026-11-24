package limavm

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"allmyram/internal/warden"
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
// first build takes over a minute, which Warm also spends before the first
// job instead of during it. It then arms the idle timer, so a VM no run comes
// for stops after idleStop, even when the check failed. A Create that
// arrives meanwhile waits and is admitted on Warm's check.
func (b *Backend) Warm(ctx context.Context) error {
	b.mu.Lock()
	defer b.mu.Unlock()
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
// once if the check fails. b.mu must be held.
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
// there is nothing to stop. Once the sandbox is gone the run stops being
// counted; a failed Stop leaves it counted, since its sandbox may still exist.
func (b *Backend) Stop(ctx context.Context, runID string) error {
	// The run ID names a directory Stop may remove.
	if !runIDPattern.MatchString(runID) {
		return fmt.Errorf("limavm: refusing to stop %q: not a run ID", runID)
	}
	state, err := b.m.State(ctx)
	if err != nil {
		return err
	}
	if state == Running {
		if err := b.h.Stop(ctx, runID); err != nil {
			return err
		}
	} else if err := b.removeWorkspace(runID); err != nil {
		return err
	}
	b.runsMu.Lock()
	_, counted := b.runs[runID]
	delete(b.runs, runID)
	b.runsMu.Unlock()
	if counted {
		b.armIdleIfUnused()
	}
	return nil
}

// removeWorkspace removes <share>/workspaces/<runID> on the Mac. The warden's
// Stop would have moved it back to staging, where the runner removes it, but
// a VM that went down under the run (a crash, a rebuild, the runner's start)
// left it in workspaces/, and no warden will move it now. Nothing reads a
// workspace after Stop, and the runner owns everything in the share.
func (b *Backend) removeWorkspace(runID string) error {
	dir := filepath.Join(b.h.shareMac, "workspaces", runID)
	if err := makeRemovable(dir); err != nil {
		return fmt.Errorf("limavm: make %s removable: %w", dir, err)
	}
	if err := os.RemoveAll(dir); err != nil {
		return fmt.Errorf("limavm: remove %s: %w", dir, err)
	}
	return nil
}

// makeRemovable gives dir and every directory beneath it u+rwx, so RemoveAll
// can list and empty them: a job can take those permissions away from its
// workspace. Symlinks are never followed. A missing dir is not an error.
func makeRemovable(dir string) error {
	fi, err := os.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return nil
	}
	if err := os.Chmod(dir, fi.Mode().Perm()|0o700); err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	var errs []error
	// WalkDir calls fn for a directory before reading it, so the chmod comes
	// in time for the read.
	_ = fs.WalkDir(root.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			errs = append(errs, err)
			return nil
		}
		if p == "." || !d.IsDir() {
			return nil
		}
		info, err := d.Info()
		if err == nil {
			err = root.Chmod(p, info.Mode().Perm()|0o700)
		}
		if err != nil {
			errs = append(errs, err)
			return fs.SkipDir
		}
		return nil
	})
	return errors.Join(errs...)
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

// WardenView is the VM's warden as seen from the Mac: Create, Stop and Status
// go straight to the warden, and Status's LogPath is rewritten from the VM's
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

// Stop asks the warden to stop a run.
func (v WardenView) Stop(ctx context.Context, runID string) error {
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
