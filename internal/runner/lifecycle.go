package runner

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"allmyram/internal/helper"
	"allmyram/internal/job"
	"allmyram/internal/snapshot"
)

// Runner runs jobs through a Backend and remembers them in a Store.
//
// One rule holds throughout: a run is recorded as ended only after a Stop of
// its sandbox has succeeded (or no sandbox was ever asked for). Until then
// its record stays Starting or Running, and either a monitor in this process
// keeps retrying the Stop or, after a restart, Reconcile does.
type Runner struct {
	cfg     Config
	backend Backend
	store   *Store
	log     *slog.Logger
	poll    time.Duration // how often a running job's status is checked
	// stopTimeout bounds one Stop call; stopWait is how long Cancel and a
	// failed start wait for the run to be stopped before answering.
	stopTimeout time.Duration
	stopWait    time.Duration

	egressReady atomic.Bool

	// submitMu makes an idempotency-key lookup and the new record it may
	// lead to one step, so concurrent duplicates find each other.
	submitMu sync.Mutex
	// runLocks holds a *sync.Mutex per run ID that serialises that run's
	// record updates: the store's temp file is named by run ID.
	runLocks sync.Map
	repoMu   sync.Mutex // serialises creating bare repos

	podMu sync.Mutex
	pods  map[netip.Addr]string // pod IP → run ID, for runs with a sandbox

	ctlMu sync.Mutex
	ctls  map[string]*runCtl // runs this process owns

	// ctx outlives any one request: Create, Status and monitors use it. Stop
	// calls do not, so that shutting down cannot abandon a sandbox half
	// stopped.
	ctx      context.Context
	cancel   context.CancelFunc
	closeMu  sync.Mutex
	closed   bool
	monitors sync.WaitGroup
}

// runCtl is this process's handle on a run it owns, from Submit until the run
// is stopped and recorded (or the runner shuts down).
type runCtl struct {
	createCtx    context.Context
	cancelCreate context.CancelFunc
	cancelOnce   sync.Once
	cancelReq    chan struct{} // closed when a client asks to cancel
	releaseOnce  sync.Once
	done         chan struct{} // closed when this process lets go of the run
}

// requestCancel asks the run's owner to stop it, abandoning a Create in
// flight. The helper requires the Create call to be cancelled before Stop.
func (c *runCtl) requestCancel() {
	c.cancelOnce.Do(func() {
		close(c.cancelReq)
		c.cancelCreate()
	})
}

func (c *runCtl) cancelRequested() bool {
	select {
	case <-c.cancelReq:
		return true
	default:
		return false
	}
}

const (
	defaultStopTimeout = 30 * time.Second
	defaultStopWait    = defaultStopTimeout + 5*time.Second
)

// New returns a runner. Its egress gate starts closed: Submit refuses until
// SetEgressReady(true). Size limits left at zero in cfg take their defaults.
func New(cfg Config, b Backend) *Runner {
	cfg.applyLimitDefaults()
	ctx, cancel := context.WithCancel(context.Background())
	return &Runner{
		cfg:         cfg,
		backend:     b,
		store:       &Store{Dir: filepath.Join(cfg.StateDir, "runs")},
		log:         slog.Default(),
		poll:        time.Second,
		stopTimeout: defaultStopTimeout,
		stopWait:    defaultStopWait,
		pods:        map[netip.Addr]string{},
		ctls:        map[string]*runCtl{},
		ctx:         ctx,
		cancel:      cancel,
	}
}

// Close stops monitoring runs and waits for the monitors to return. Runs left
// going are stopped by Reconcile at the next start.
func (r *Runner) Close() {
	r.closeMu.Lock()
	r.closed = true
	r.cancel()
	r.closeMu.Unlock()
	r.monitors.Wait()
}

// SetEgressReady opens or closes the egress gate. Submit refuses while it is
// closed, so no job runs before the egress self-check has passed.
func (r *Runner) SetEgressReady(ok bool) { r.egressReady.Store(ok) }

// RunIDFor names the run whose pod has address ip, or "".
func (r *Runner) RunIDFor(ip netip.Addr) string {
	r.podMu.Lock()
	defer r.podMu.Unlock()
	return r.pods[ip]
}

func (r *Runner) registerPod(podIP, runID string) {
	ip, err := netip.ParseAddr(podIP)
	if err != nil {
		r.log.Warn("helper reported an unparseable pod IP", "run_id", runID, "pod_ip", podIP)
		return
	}
	r.podMu.Lock()
	defer r.podMu.Unlock()
	r.pods[ip] = runID
}

func (r *Runner) unregisterPod(podIP, runID string) {
	ip, err := netip.ParseAddr(podIP)
	if err != nil {
		return
	}
	r.podMu.Lock()
	defer r.podMu.Unlock()
	if r.pods[ip] == runID {
		delete(r.pods, ip)
	}
}

func (r *Runner) newCtl(runID string) *runCtl {
	ctx, cancel := context.WithCancel(r.ctx)
	c := &runCtl{createCtx: ctx, cancelCreate: cancel, cancelReq: make(chan struct{}), done: make(chan struct{})}
	r.ctlMu.Lock()
	defer r.ctlMu.Unlock()
	r.ctls[runID] = c
	return c
}

func (r *Runner) ctl(runID string) *runCtl {
	r.ctlMu.Lock()
	defer r.ctlMu.Unlock()
	return r.ctls[runID]
}

// releaseCtl lets go of a run and wakes anyone waiting on it.
func (r *Runner) releaseCtl(c *runCtl, runID string) {
	c.releaseOnce.Do(func() {
		r.ctlMu.Lock()
		if r.ctls[runID] == c {
			delete(r.ctls, runID)
		}
		r.ctlMu.Unlock()
		c.cancelCreate()
		close(c.done)
	})
}

func active(s State) bool { return s == Starting || s == Running }

func (r *Runner) stagingDir(runID string) string { return filepath.Join(r.cfg.StagingRoot, runID) }

func (r *Runner) repoPath(key string) string { return filepath.Join(r.cfg.RepoDir, key+".git") }

func (r *Runner) runLock(runID string) *sync.Mutex {
	mu, _ := r.runLocks.LoadOrStore(runID, &sync.Mutex{})
	return mu.(*sync.Mutex)
}

// update applies change to the run's record and stores it, unless change
// returns false. It reports whether the record was written.
func (r *Runner) update(runID string, change func(*Record) bool) (bool, error) {
	mu := r.runLock(runID)
	mu.Lock()
	defer mu.Unlock()
	rec, err := r.store.Get(runID)
	if err != nil {
		return false, err
	}
	if !change(&rec) {
		return false, nil
	}
	return true, r.store.Put(rec)
}

// outcome is how a run ended.
type outcome struct {
	state    State
	reason   string
	exitCode int
	logPath  string
	detail   string // FailureDetail, for StartFailed
}

var (
	outcomeCancelled   = outcome{state: Stopped, reason: "Cancelled", exitCode: -1}
	outcomeStartFailed = outcome{state: Stopped, reason: "StartFailed", exitCode: -1}
	outcomeTimedOut    = outcome{state: Exited, reason: "TimedOut", exitCode: -1}
)

// finish records how an active run ended. It reports false, writing nothing,
// if the run had already ended.
func (r *Runner) finish(runID string, o outcome) (bool, error) {
	return r.update(runID, func(rec *Record) bool {
		if !active(rec.State) {
			return false
		}
		rec.State, rec.Reason, rec.ExitCode, rec.FailureDetail = o.state, o.reason, o.exitCode, o.detail
		if o.logPath != "" {
			rec.LogPath = o.logPath
		}
		rec.Finished = time.Now().UTC()
		return true
	})
}

// Submit starts a run, or returns the existing run for a repeated idempotency
// key. A run that fails to start keeps its record (Stopped, StartFailed, once
// its sandbox is stopped), and Submit returns its ID along with the error.
func (r *Runner) Submit(ctx context.Context, req SubmitRequest) (string, error) {
	if !r.egressReady.Load() {
		return "", errors.New("egress self-check has not passed")
	}
	if err := req.Job.Validate(); err != nil {
		return "", err
	}
	if !shaPattern.MatchString(req.Repo) {
		return "", fmt.Errorf("repo %q is not a repo key (a root commit SHA)", req.Repo)
	}
	if !shaPattern.MatchString(req.Snapshot) {
		return "", fmt.Errorf("snapshot %q is not a commit SHA", req.Snapshot)
	}
	if err := r.checkSnapshot(ctx, req.Repo, req.Snapshot); err != nil {
		return "", err
	}

	j := req.Job
	if j.TimeLimit == 0 {
		j.TimeLimit = r.cfg.DefaultTimeLimit
	}
	rec := Record{
		RunID:          job.NewRunID(),
		ContentHash:    req.Job.ContentHash(req.Snapshot),
		IdempotencyKey: req.IdempotencyKey,
		Repo:           req.Repo,
		Snapshot:       req.Snapshot,
		Job:            j,
		State:          Starting,
		Created:        time.Now().UTC(),
	}
	var ctl *runCtl
	r.submitMu.Lock()
	prev, found, err := r.store.FindByIdempotencyKey(req.IdempotencyKey)
	if err == nil && !found {
		// Owned and recorded before anything is started, so a cancel always
		// finds an owner and a crash from here on leaves a record for
		// Reconcile.
		ctl = r.newCtl(rec.RunID)
		if err = r.store.Put(rec); err != nil {
			r.releaseCtl(ctl, rec.RunID)
		}
	}
	r.submitMu.Unlock()
	if err != nil {
		r.log.Error("store run record", "err", err)
		return "", errors.New("failed to record the run")
	}
	if found {
		if prev.ContentHash != rec.ContentHash {
			return "", fmt.Errorf("idempotency key %q was already used for a different job or snapshot (run %s)", req.IdempotencyKey, prev.RunID)
		}
		return prev.RunID, nil
	}
	return rec.RunID, r.start(ctx, rec, ctl)
}

// checkSnapshot refuses a snapshot the runner doesn't have or can't run.
func (r *Runner) checkSnapshot(ctx context.Context, repo, sha string) error {
	path := r.repoPath(repo)
	if _, err := os.Stat(path); err != nil {
		return fmt.Errorf("repo %s is not on this runner; send the snapshot first", repo)
	}
	if _, err := runGit(ctx, "--git-dir="+path, "cat-file", "-e", sha+"^{commit}"); err != nil {
		return fmt.Errorf("snapshot %s is not a commit in repo %s; send it first", sha, repo)
	}
	lfs, err := snapshot.LFSPaths(ctx, path, sha)
	if err != nil {
		r.log.Error("check snapshot for LFS paths", "repo", repo, "snapshot", sha, "err", err)
		return fmt.Errorf("could not check snapshot %s for Git LFS paths", sha)
	}
	if len(lfs) > 0 {
		return fmt.Errorf("snapshot %s has Git LFS paths, which runners cannot fetch: %s", sha, strings.Join(lfs, ", "))
	}
	subs, err := submodulePaths(ctx, path, sha)
	if err != nil {
		r.log.Error("check snapshot for submodules", "repo", repo, "snapshot", sha, "err", err)
		return fmt.Errorf("could not check snapshot %s for submodules", sha)
	}
	if len(subs) > 0 {
		return fmt.Errorf("snapshot %s has submodules or embedded repos, whose content is not in the snapshot and which runners cannot fetch: %s", sha, strings.Join(subs, ", "))
	}
	return nil
}

// start stages the workspace and asks the backend for a sandbox. It owns the
// run until it hands it to a monitor.
func (r *Runner) start(ctx context.Context, rec Record, ctl *runCtl) error {
	id := rec.RunID
	// startFailed reports detail to the client now and keeps it on the
	// record for a client that asks again.
	startFailed := func(detail string) (outcome, error) {
		o := outcomeStartFailed
		o.detail = detail
		return o, fmt.Errorf("failed to start: %s (run %s)", detail, id)
	}
	dir, err := r.prepareWorkspace(ctx, r.repoPath(rec.Repo), rec.Snapshot, id)
	if err == nil {
		if err = checkWorkdir(dir, rec.Job.WorkingDir); err != nil {
			os.RemoveAll(dir)
		}
	}
	if err != nil {
		r.log.Error("prepare workspace", "run_id", id, "err", err)
		detail := "could not prepare the workspace (details in the runner's log)"
		var ce *clientError
		if errors.As(err, &ce) {
			detail = ce.Error()
		}
		o, err := startFailed(detail)
		r.endUnstarted(ctl, id, o)
		return err
	}
	if ctl.cancelRequested() {
		r.endUnstarted(ctl, id, outcomeCancelled)
		return nil
	}
	resp, err := r.backend.Create(ctl.createCtx, helper.CreateRequest{RunID: id, Job: rec.Job})
	// From here a sandbox may exist, so every way out goes through a Stop.
	// The Create call has returned, so no Stop below can be overtaken by it.
	if ctl.cancelRequested() {
		r.stopAndWait(ctl, id, resp.PodIP, outcomeCancelled)
		return nil
	}
	if err != nil {
		r.log.Error("create sandbox", "run_id", id, "err", err)
		detail := resp.Detail
		if detail == "" {
			detail = "the helper could not create the sandbox (details in the runner's log)"
		}
		o, err := startFailed(detail)
		r.stopAndWait(ctl, id, "", o)
		return err
	}
	// Registered first, so the proxy's log names the run from the pod's first connection.
	r.registerPod(resp.PodIP, id)
	running, err := r.update(id, func(cur *Record) bool {
		if cur.State != Starting {
			return false
		}
		cur.State, cur.PodIP = Running, resp.PodIP
		return true
	})
	if err != nil || !running {
		r.log.Error("record running run", "run_id", id, "err", err, "recorded", running)
		o, err := startFailed("could not record the run (details in the runner's log)")
		r.stopAndWait(ctl, id, resp.PodIP, o)
		return err
	}
	r.launch(ctl, id, resp.PodIP, rec.Job.TimeLimit, nil)
	return nil
}

// endUnstarted records a run that never asked for a sandbox and removes its
// staged workspace. If the record can't be written it stays Starting, and
// Reconcile finishes it after a restart.
func (r *Runner) endUnstarted(ctl *runCtl, runID string, o outcome) {
	if _, err := r.finish(runID, o); err != nil {
		r.log.Error("record run that did not start", "run_id", runID, "err", err)
	}
	r.cleanup(runID, "")
	r.releaseCtl(ctl, runID)
}

// stopAndWait hands the run to a monitor that stops it and records o, and
// waits up to stopWait for that to happen.
func (r *Runner) stopAndWait(ctl *runCtl, runID, podIP string, o outcome) {
	r.launch(ctl, runID, podIP, 0, &o)
	select {
	case <-ctl.done:
	case <-time.After(r.stopWait):
	}
}

// launch starts the run's monitor; with end set, the monitor only stops the
// run and records end. After Close no monitor starts: a run to be ended gets
// one Stop attempt here, and Reconcile handles anything still recorded active.
func (r *Runner) launch(ctl *runCtl, runID, podIP string, limit time.Duration, end *outcome) {
	r.closeMu.Lock()
	if r.closed {
		r.closeMu.Unlock()
		if end != nil {
			if err := r.tryEnd(runID, podIP, *end); err != nil {
				r.log.Error("could not end run while shutting down; Reconcile will stop it", "run_id", runID, "err", err)
			}
		}
		r.releaseCtl(ctl, runID)
		return
	}
	r.monitors.Add(1)
	r.closeMu.Unlock()
	go r.monitor(ctl, runID, podIP, limit, end)
}

// stopCtx bounds one Stop. It is not derived from r.ctx: shutting down must
// not cut a Stop short.
func (r *Runner) stopCtx() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), r.stopTimeout)
}

// tryEnd stops the run's sandbox and, only if that worked, records o and
// cleans up.
func (r *Runner) tryEnd(runID, podIP string, o outcome) error {
	ctx, cancel := r.stopCtx()
	defer cancel()
	if err := r.backend.Stop(ctx, runID); err != nil {
		return fmt.Errorf("stop sandbox: %w", err)
	}
	if _, err := r.finish(runID, o); err != nil {
		return fmt.Errorf("record run end: %w", err)
	}
	r.cleanup(runID, podIP)
	return nil
}

// cleanup removes an ended run's staged workspace and forgets its pod.
func (r *Runner) cleanup(runID, podIP string) {
	if err := os.RemoveAll(r.stagingDir(runID)); err != nil {
		r.log.Error("remove staged workspace", "run_id", runID, "err", err)
	}
	r.unregisterPod(podIP, runID)
}

// monitor watches a run until it exits, is lost, runs out of time or is
// cancelled (or, with end already set, just ends it), then stops its sandbox
// and records how it ended, retrying every poll until both succeed.
func (r *Runner) monitor(ctl *runCtl, runID, podIP string, limit time.Duration, end *outcome) {
	defer r.monitors.Done()
	defer r.releaseCtl(ctl, runID)
	var deadline <-chan time.Time
	if end == nil {
		t := time.NewTimer(limit)
		defer t.Stop()
		deadline = t.C
	}
	tick := time.NewTicker(r.poll)
	defer tick.Stop()
	cancelReq := ctl.cancelReq

	statusFailing, endFailing := false, false
	for wait := end == nil; ; wait = true {
		if wait {
			select {
			case <-r.ctx.Done():
				return
			case <-deadline:
				if end == nil {
					end = &outcomeTimedOut
				}
			case <-cancelReq:
				cancelReq = nil // closed for good; don't spin on it
				if end == nil {
					end = &outcomeCancelled
				}
			case <-tick.C:
			}
		}
		if end == nil {
			rec, err := r.store.Get(runID)
			if err != nil {
				r.log.Error("read run record", "run_id", runID, "err", err)
				continue
			}
			if !active(rec.State) {
				// Ended by someone else; its sandbox may still exist.
				end = &outcome{state: rec.State, reason: rec.Reason, exitCode: rec.ExitCode}
			} else {
				st, err := r.backend.Status(r.ctx, runID)
				if err != nil {
					if !statusFailing {
						r.log.Warn("run status unavailable; retrying", "run_id", runID, "err", err)
					}
					statusFailing = true
					continue
				}
				statusFailing = false
				if st.LogPath != "" && rec.LogPath == "" {
					r.recordLogPath(runID, st.LogPath)
				}
				switch st.State {
				case helper.StateRunning:
				case helper.StateExited:
					end = &outcome{state: Exited, reason: exitReason(st), exitCode: st.ExitCode, logPath: st.LogPath}
				default:
					r.log.Error("run's sandbox is gone", "run_id", runID, "state", st.State)
					end = &outcome{state: Stopped, reason: "Error", exitCode: -1}
				}
			}
		}
		if end == nil {
			continue
		}
		if err := r.tryEnd(runID, podIP, *end); err != nil {
			if !endFailing {
				r.log.Error("could not end run; retrying", "run_id", runID, "reason", end.reason, "err", err)
			}
			endFailing = true
			continue
		}
		if endFailing {
			r.log.Info("ended run after retrying", "run_id", runID, "reason", end.reason)
		}
		return
	}
}

func (r *Runner) recordLogPath(runID, logPath string) {
	if _, err := r.update(runID, func(cur *Record) bool {
		if cur.LogPath != "" {
			return false
		}
		cur.LogPath = logPath
		return true
	}); err != nil {
		r.log.Error("record log path", "run_id", runID, "err", err)
	}
}

// exitReason names how a job that exited on its own ended.
func exitReason(st helper.StatusResponse) string {
	switch st.Reason {
	case "Completed", "Error", "OOMKilled":
		return st.Reason
	}
	if st.ExitCode == 0 {
		return "Completed"
	}
	return "Error"
}

// Cancel stops a run and waits (up to stopWait) for it to be stopped.
// Cancelling a run that has already ended does nothing. If the sandbox cannot
// be stopped yet, Cancel says so and the runner keeps trying.
func (r *Runner) Cancel(ctx context.Context, runID string) error {
	rec, err := r.getRun(runID)
	if err != nil {
		return err
	}
	if !active(rec.State) {
		return nil
	}
	ctl := r.ctl(runID)
	if ctl == nil {
		// Nothing in this process owns the run (it outlived a Close).
		if err := r.tryEnd(runID, rec.PodIP, outcomeCancelled); err != nil {
			r.log.Error("cancel run", "run_id", runID, "err", err)
			return fmt.Errorf("failed to cancel run %s: the helper could not stop it (details in the runner's log)", runID)
		}
		return nil
	}
	ctl.requestCancel()
	select {
	case <-ctl.done:
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(r.stopWait):
	}
	if rec, err = r.getRun(runID); err != nil {
		return err
	}
	if active(rec.State) {
		return fmt.Errorf("run %s is not stopped yet: the helper could not stop it, and the runner keeps trying (details in the runner's log)", runID)
	}
	return nil
}

// getRun returns a run's record, with errors fit for a client.
func (r *Runner) getRun(runID string) (Record, error) {
	if !runIDPattern.MatchString(runID) {
		return Record{}, fmt.Errorf("%q is not a run ID", runID)
	}
	rec, err := r.store.Get(runID)
	if errors.Is(err, fs.ErrNotExist) {
		return Record{}, fmt.Errorf("no run %s", runID)
	}
	if err != nil {
		r.log.Error("read run record", "run_id", runID, "err", err)
		return Record{}, fmt.Errorf("could not read run %s", runID)
	}
	return rec, nil
}

// Reconcile runs at start-up, before any request. Runs recorded as starting
// or running have nobody watching them any more, so it stops them and records
// them Stopped/RunnerRestarted, and it removes staged workspaces of runs that
// have ended. A run it cannot stop keeps its record, and the error says so.
func (r *Runner) Reconcile(ctx context.Context) error {
	recs, err := r.store.List()
	if err != nil {
		return err
	}
	var errs []error
	for _, rec := range recs {
		if active(rec.State) {
			if err := r.backend.Stop(ctx, rec.RunID); err != nil {
				errs = append(errs, fmt.Errorf("stop run %s: %w", rec.RunID, err))
				continue
			}
			if _, err := r.finish(rec.RunID, outcome{state: Stopped, reason: "RunnerRestarted", exitCode: -1}); err != nil {
				errs = append(errs, fmt.Errorf("record run %s: %w", rec.RunID, err))
				continue
			}
			r.log.Info("stopped run left from before the restart", "run_id", rec.RunID)
		}
		if err := os.RemoveAll(r.stagingDir(rec.RunID)); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
