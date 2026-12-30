// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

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
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/crypto/ssh"

	"allmyram.org/internal/snapshot"
	"allmyram.org/internal/telemetry"
	"allmyram.org/internal/warden"
	"allmyram.org/job"
)

// Runner runs jobs through a Backend and remembers them in a Store.
//
// How a run ended is recorded as soon as it is known, so the client never
// waits on cleanup to learn it. Whether the run's sandbox is gone is tracked
// apart from that: a run whose Stop has not yet succeeded keeps
// TeardownPending set, and either a monitor in this process keeps retrying
// the Stop or, after a restart, Reconcile does.
type Runner struct {
	native     NativeBackend
	linuxVM    linuxMachine
	nativeBusy atomic.Bool
	cfg        Config
	backend    Backend
	store      *Store
	log        *slog.Logger
	// localLog is for lines the sink must not get: a backend's words about
	// a run's artifacts can name the job's files. log also goes to the
	// sink once telemetry wraps it (SetLog); localLog stays the default
	// logger, which nothing ships.
	localLog *slog.Logger
	now      func() time.Time // the clock uses of forwards are stamped by
	poll     time.Duration    // how often a running job's status is checked
	// probeEvery is how often a running job's /tmp and root filesystem
	// totals are read, and walkEvery the least time between walks that name
	// the largest directories (see discarded.go).
	probeEvery, walkEvery time.Duration
	// stopTimeout bounds one Stop call; stopWait is how long Cancel and a
	// failed start wait for the run to be stopped before answering. One
	// ending attempt's calls to the warden take at most a Status
	// (logPathWait) and two Stops, so stopWait covers them with a margin once
	// the monitor reaches the teardown (a status poll it is still blocked in
	// delays that). Cancel then re-reads the run's record and, if it still
	// shows the run active or its teardown pending (which includes cleanup
	// after a Stop that worked), says the run is not stopped yet; the
	// runner keeps going.
	stopTimeout time.Duration
	stopWait    time.Duration
	// teardownReminder is how often a run whose sandbox can't be stopped is
	// logged again.
	teardownReminder time.Duration
	// outputWait bounds how long attach keeps reading a stopped run's output
	// while its sandbox, which may still be writing it, is not torn down.
	outputWait time.Duration
	// padResultWait bounds how long attach waits, after a run's output, for
	// the results of publishing its pads.
	padResultWait time.Duration
	// logPathWait bounds the Status call that ending a run makes for a log
	// path the monitor never saw.
	logPathWait time.Duration
	// artifactsTimeout bounds one Artifacts call.
	artifactsTimeout time.Duration
	// artifactsWait bounds how long attach waits, after a run's output,
	// for what became of its artifacts.
	artifactsWait time.Duration
	// artifactSweepEvery is how often archives past their expiry are
	// deleted.
	artifactSweepEvery time.Duration
	// archiving holds the IDs of runs whose artifacts are being archived,
	// each with whether the run is native (see keepArtifacts).
	archiving sync.Map
	// stopFailed holds the IDs of runs whose last Stop failed, so attach
	// does not wait for an archive that comes only after a Stop that works.
	stopFailed sync.Map
	// noArtifacts holds the IDs of runs whose ending has found they left
	// no artifacts, until their teardown is done. None is recorded as
	// nothing, so without it attach would wait for the whole teardown to
	// learn there is nothing to wait for.
	noArtifacts sync.Map

	egressReady atomic.Bool

	// submitMu makes an idempotency-key lookup and the new record it may
	// lead to one step, so concurrent duplicates find each other. The new
	// run's owner, and with it its memory reservation, is made in the same
	// step.
	submitMu sync.Mutex
	// runLocks holds a *sync.Mutex per run ID that serialises that run's
	// record updates: the store's temp file is named by run ID.
	runLocks sync.Map
	repoMu   sync.Mutex // serialises creating bare repos
	receives sync.Map   // repo key -> chan struct{} holding a token while a push is received into the repo

	podMu sync.Mutex
	pods  map[netip.Addr]string // pod IP → run ID, for runs with a sandbox

	ctlMu sync.Mutex
	ctls  map[string]*runCtl // runs this process owns

	usage     usageBook
	onRunEnd  func(telemetry.RunEnd)
	onLogPath func(runID, logPath string)
	// onLogsRemoving is called before a run's logs are deleted for disk
	// space (see OnLogsRemoving).
	onLogsRemoving func(ctx context.Context, runID string)
	// removeLogsBudget bounds one pass of freeLogsForFloor's deletions.
	removeLogsBudget time.Duration

	// ctx outlives any one request: Create, Status and monitors use it. Stop
	// calls do not, so that shutting down cannot abandon a sandbox half
	// stopped.
	ctx      context.Context
	cancel   context.CancelFunc
	closeMu  sync.Mutex
	closed   bool
	monitors sync.WaitGroup
	// starts counts Submits under way, so Close can wait for a start whose
	// Create is in flight: its sandbox must not outlive the runner unseen.
	starts sync.WaitGroup

	// dataFloor is the free space the staging root's filesystem must keep.
	// guardOnce starts the goroutine that watches it for the runs this
	// process owns.
	dataFloor func() (uint64, error)
	guardOnce sync.Once
	// floorMu makes one caller at a time free archives for the floor, so
	// the guard and a Submit don't both delete for one shortfall.
	floorMu sync.Mutex
	// sameFilesystem reports whether two directories are on one
	// filesystem: archives elsewhere than the floor measures free nothing.
	sameFilesystem func(a, b string) bool
	// revoked holds the fingerprints of the client keys the runner has
	// been told are revoked, so a run that ends after keeps nothing.
	revoked sync.Map

	// pads keeps the scratch pads; nil when the config names no pads_root
	// or the store could not be opened. padsCopied is set when its
	// filesystem can't clone files, so pads are plain copies.
	pads       *padStore
	padsCopied bool

	// testHookFreeing, if set, runs as freeArtifactsForFloor begins, under
	// floorMu.
	testHookFreeing func()
	// testHookStaging, if set, runs as a start begins staging the run.
	testHookStaging func(runID string)
	// testHookCreated, if set, runs once a start's sandbox is created,
	// before the run is recorded Running or WaitingForServices.
	testHookCreated func(runID string)
	// testHookAttachFollow, if set, runs each time attach checks whether a
	// run's output (or its log path) may still come, with the record it
	// checked.
	testHookAttachFollow func(rec Record)
}

// runCtl is this process's handle on a run it owns, from Submit until the run
// is stopped and recorded (or the runner shuts down).
type runCtl struct {
	native bool
	// reserved is the run's memory limit while it is reserved: from Submit
	// until its sandbox is stopped or this process lets go of the run, then
	// 0 (see ReservedMemory).
	reserved     atomic.Int64
	createCtx    context.Context
	cancelCreate context.CancelFunc
	cancelOnce   sync.Once
	cancelReq    chan struct{} // closed when a client asks to cancel
	diskFull     chan struct{} // closed when the data filesystem fell under its floor
	diskOnce     sync.Once
	releaseOnce  sync.Once
	done         chan struct{} // closed when this process lets go of the run
	// created is set once the backend's Create has succeeded: before that
	// no job ran, so there are no artifacts to keep. Only the goroutine
	// that owns the run sets or reads it.
	created bool
	// forwards counts the forwards open to the run.
	forwards atomic.Int64
	// lastUsed is when a forward of the run was last used, guarded by the
	// Runner's ctlMu (see used). It keeps its monotonic reading.
	lastUsed time.Time
	// idle is a serving run's idle length, and idleFrom when its idle clock
	// started; both zero until then, and for a batch run. They are set once,
	// before the run's monitor starts, under the Runner's ctlMu (see
	// startIdleClock).
	idle     time.Duration
	idleFrom time.Time
}

// requestCancel asks the run's owner to stop it, abandoning a Create in
// flight. The warden requires the Create call to be cancelled before Stop.
func (c *runCtl) requestCancel() {
	c.cancelOnce.Do(func() {
		close(c.cancelReq)
		c.cancelCreate()
	})
}

// signalDiskFull tells the run's owner to stop it for want of disk, and says
// whether this call was the first to.
func (c *runCtl) signalDiskFull() (first bool) {
	c.diskOnce.Do(func() {
		close(c.diskFull)
		first = true
	})
	return first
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
	defaultLogPathWait = 5 * time.Second
	// A Stop may be tried twice (see stopSandbox), and may come after a
	// Status call for the log path (see learnLogPath), so Cancel and a failed
	// start wait for all three.
	defaultStopWait         = defaultLogPathWait + 2*defaultStopTimeout + 5*time.Second
	defaultTeardownReminder = 10 * time.Minute
)

// New returns a runner. Its egress gate starts closed: Submit refuses until
// SetEgressReady(true). Size limits left at zero in cfg take their defaults.
func New(cfg Config, b Backend) *Runner {
	cfg.applyLimitDefaults()
	if cfg.ArtifactsRoot == "" {
		cfg.ArtifactsRoot = defaultArtifactsRoot(cfg.StateDir)
	}
	ctx, cancel := context.WithCancel(context.Background())
	r := &Runner{
		cfg:                cfg,
		backend:            b,
		store:              &Store{Dir: filepath.Join(cfg.StateDir, "runs")},
		log:                slog.Default(),
		localLog:           slog.Default(),
		now:                time.Now,
		poll:               time.Second,
		probeEvery:         defaultProbeEvery,
		walkEvery:          defaultWalkEvery,
		stopTimeout:        defaultStopTimeout,
		stopWait:           defaultStopWait,
		teardownReminder:   defaultTeardownReminder,
		outputWait:         defaultStopWait,
		padResultWait:      defaultPadResultWait,
		logPathWait:        defaultLogPathWait,
		removeLogsBudget:   defaultRemoveLogsBudget,
		artifactsTimeout:   defaultArtifactsTimeout,
		artifactsWait:      defaultArtifactsWait,
		artifactSweepEvery: defaultArtifactSweepEvery,
		pods:               map[netip.Addr]string{},
		ctls:               map[string]*runCtl{},
		ctx:                ctx,
		cancel:             cancel,
		dataFloor:          func() (uint64, error) { return floorFor(cfg.StagingRoot, uint64(cfg.DataFreeFloorBytes)) },
		sameFilesystem:     onSameFilesystem,
	}
	// Without the store each run that kept files records that they could
	// not be stored; jobs still run.
	if err := os.MkdirAll(cfg.ArtifactsRoot, 0o700); err != nil {
		r.log.Error("the artifacts store is unavailable; runs' artifacts can't be kept", "artifacts_root", cfg.ArtifactsRoot, "err", err)
	}
	if cfg.PadsRoot != "" {
		if err := r.openPads(); err != nil {
			r.log.Error("scratch pads are unavailable; jobs that ask for them are refused", "pads_root", cfg.PadsRoot, "err", err)
		}
	}
	return r
}

// SetPollInterval overrides how often running jobs' status is polled. Non-positive
// values are ignored, preserving the default. Set it before Reconcile. Intended
// for tests.
func (r *Runner) SetPollInterval(d time.Duration) {
	if d <= 0 {
		return
	}
	r.poll = d
}

// SetLogger overrides the runner's loggers (including the run store's logger).
// A nil logger is ignored. Set it before Reconcile. Intended for tests that
// isolate runner logs per rig.
func (r *Runner) SetLogger(l *slog.Logger) {
	if l == nil {
		return
	}
	r.log = l
	r.localLog = l
	r.store.Log = l
}

// openPads opens the pads store at cfg.PadsRoot and checks, once, whether
// its filesystem clones files or pads are plain copies, and whether runs'
// clones can be moved into it to publish them.
func (r *Runner) openPads() error {
	p, err := newPadStore(r.cfg.PadsRoot, r.log, uint64(r.cfg.PadsFreeFloorBytes))
	if err != nil {
		return err
	}
	r.pads, r.padsCopied = p, !canReflink(p.root)
	if r.padsCopied {
		r.log.Warn("pads are plain copies on this filesystem ("+fsTypeName(p.root)+"): slower and full-size", "pads_root", p.root)
	} else {
		r.log.Info("pads are cloned", "pads_root", p.root)
	}
	// Pads still clone and mount when this fails; each publish then fails
	// with its own per-run warning.
	if err := p.checkRenameFrom(r.cfg.StagingRoot); err != nil {
		r.log.Error("scratch pads can't be published: a directory can't be moved from the staging root into the pads root; "+
			"they must be on one filesystem and, under systemd, in one bind mount",
			"staging_root", r.cfg.StagingRoot, "pads_root", p.root, "err", err)
	}
	return nil
}

// Close stops every active run, recording it as RunnerRestarted, and waits
// for that to finish, including a start whose Create it abandons; Submit
// refuses from then on. Each run gets one attempt, all runs at once: its
// calls to the warden take at most a Status for its log path (logPathWait)
// and two Stops (stopTimeout each), about 65 s with the defaults. Cleaning up
// its files takes more, and the unit's TimeoutStopSec is 150 s. A
// run whose Stop fails keeps TeardownPending, and Reconcile stops it at the
// next start.
func (r *Runner) Close() {
	r.closeMu.Lock()
	r.closed = true
	r.cancel() // abandons any Create in flight
	r.closeMu.Unlock()
	r.starts.Wait()
	r.monitors.Wait()
}

// SetLog makes l the runner's logger in place of the slog.Default() New
// took. Set it before Reconcile.
func (r *Runner) SetLog(l *slog.Logger) { r.log = l }

// Active reports whether the run's record says it is starting, waiting for
// its services or running.
// A run without a readable record is not active.
func (r *Runner) Active(runID string) bool {
	rec, err := r.store.Get(runID)
	return err == nil && active(rec.State)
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
		r.log.Warn("warden reported an unparseable pod IP", "run_id", runID, "pod_ip", podIP)
		return
	}
	r.podMu.Lock()
	defer r.podMu.Unlock()
	r.pods[ip] = runID
	if r.cfg.PodMapDir == "" {
		return
	}
	// The file only names the run in the proxy's log; the proxy's policy
	// doesn't depend on it, so a run goes ahead without it.
	if err := writePodFile(r.cfg.PodMapDir, ip, runID); err != nil {
		r.log.Error("record the pod's run for the VM's proxy", "run_id", runID, "pod_ip", podIP, "err", err)
	}
}

func (r *Runner) unregisterPod(podIP, runID string) {
	ip, err := netip.ParseAddr(podIP)
	if err != nil {
		return
	}
	r.podMu.Lock()
	defer r.podMu.Unlock()
	if r.pods[ip] != runID {
		return
	}
	delete(r.pods, ip)
	if r.cfg.PodMapDir == "" {
		return
	}
	if err := os.Remove(podFile(r.cfg.PodMapDir, ip)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		r.log.Error("remove the pod's file for the VM's proxy", "run_id", runID, "pod_ip", podIP, "err", err)
	}
}

// podFile is where the VM's proxy looks up the run of the pod at ip.
func podFile(dir string, ip netip.Addr) string { return filepath.Join(dir, ip.Unmap().String()) }

// writePodFile writes runID to ip's pod file. The proxy reads the file at
// any time, so it is written whole under another name and renamed into place.
func writePodFile(dir string, ip netip.Addr, runID string) error {
	f, err := os.CreateTemp(dir, ".pod-*")
	if err != nil {
		return err
	}
	_, werr := f.WriteString(runID)
	// The proxy reads it as another user.
	cherr := f.Chmod(0o644)
	if err := errors.Join(werr, cherr, f.Close()); err != nil {
		os.Remove(f.Name())
		return err
	}
	if err := os.Rename(f.Name(), podFile(dir, ip)); err != nil {
		os.Remove(f.Name())
		return err
	}
	return nil
}

// clearPodMap removes every pod file. It runs before any run of this
// process has a pod, so each file is one a previous process left; its pod
// is gone, and a new pod given the same address would be logged under the
// old run.
func (r *Runner) clearPodMap() {
	if r.cfg.PodMapDir == "" {
		return
	}
	entries, err := os.ReadDir(r.cfg.PodMapDir)
	if err != nil {
		r.log.Error("clear the VM's pod map", "err", err)
		return
	}
	for _, e := range entries {
		if err := os.Remove(filepath.Join(r.cfg.PodMapDir, e.Name())); err != nil {
			r.log.Error("clear the VM's pod map", "err", err)
		}
	}
}

func (r *Runner) newCtl(runID string, native bool, memoryLimit int64) *runCtl {
	ctx, cancel := context.WithCancel(r.ctx)
	c := &runCtl{native: native, createCtx: ctx, cancelCreate: cancel, cancelReq: make(chan struct{}), diskFull: make(chan struct{}), done: make(chan struct{})}
	c.reserved.Store(memoryLimit)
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

func active(s State) bool { return s == Starting || s == WaitingForServices || s == Running }

func (r *Runner) stagingDir(runID string) string {
	if ctl := r.ctl(runID); ctl != nil && ctl.native {
		return filepath.Join(r.nativeRoot(), runID)
	}
	return filepath.Join(r.cfg.StagingRoot, runID)
}

// padsDir is where a run's pads are staged, one directory per pad, beside
// its workspace so pads never appear inside /workspace.
func (r *Runner) padsDir(runID string) string {
	return filepath.Join(r.cfg.StagingRoot, runID+job.PadsStagingSuffix)
}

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
	detail   string // FailureDetail, for StartFailed and Idle
}

var (
	outcomeCancelled   = outcome{state: Stopped, reason: "Cancelled", exitCode: -1}
	outcomeStartFailed = outcome{state: Stopped, reason: "StartFailed", exitCode: -1}
	outcomeTimedOut    = outcome{state: Exited, reason: "TimedOut", exitCode: -1}
	// outcomeIdle ends a serving run that nothing has used a forward to for
	// its idle length (see ranOut, which adds the detail).
	outcomeIdle = outcome{state: Stopped, reason: "Idle", exitCode: -1}
	// outcomeDiskFull ends a run because the data filesystem fell under its
	// free-space floor.
	outcomeDiskFull = outcome{state: Stopped, reason: "DiskFull", exitCode: -1}
	// outcomeRunnerRestarted ends a run the runner stopped because it was
	// shutting down, or found left over at start.
	outcomeRunnerRestarted = outcome{state: Stopped, reason: "RunnerRestarted", exitCode: -1}
)

// recordEnd records how an active run ended (a run that has already ended
// keeps its outcome) and that its sandbox may still exist.
func (r *Runner) recordEnd(runID string, o outcome) error {
	_, err := r.update(runID, func(rec *Record) bool {
		wasActive := active(rec.State)
		changed := applyEnd(rec, o, true)
		// Written with the outcome, before the sandbox is stopped, so what
		// attach and status show does not wait on the teardown.
		if wasActive {
			rec.Usage = r.usage.report(runID)
		}
		return changed
	})
	return err
}

// recordFinalEnd records how an active run ended, that its sandbox is gone,
// whether its job started and, if pads is not nil, what became of its pads,
// and if artifacts is not nil, of its artifacts. The write that first
// records both reports the run's end, so a run is reported once however
// many times its ending is retried: the pads and the artifacts are written
// only when the record has none yet, so a retry with the same ones changes
// nothing, and a write that only adds them does not report the end again.
func (r *Runner) recordFinalEnd(runID string, o outcome, pads []PadResult, artifacts *ArtifactsResult, jobStarted bool) error {
	var rec Record
	var ended bool
	wrote, err := r.update(runID, func(cur *Record) bool {
		ended = applyEnd(cur, o, false)
		changed := ended
		if cur.JobStarted != jobStarted {
			cur.JobStarted = jobStarted
			changed = true
		}
		// The Stop may have read more than the last poll did. A retry finds
		// the usage already taken and leaves what is recorded.
		if final := r.usage.report(runID); final != nil && !reflect.DeepEqual(cur.Usage, final) {
			cur.Usage = final
			changed = true
		}
		if pads != nil && cur.PadResults == nil {
			cur.PadResults = pads
			changed = true
		}
		if artifacts != nil && cur.Artifacts == nil {
			cur.Artifacts = artifacts
			changed = true
		}
		rec = *cur
		return changed
	})
	if err != nil || !wrote || !ended {
		return err
	}
	u := r.usage.take(runID)
	if r.onRunEnd != nil {
		r.onRunEnd(runEnd(rec, u))
	}
	return nil
}

// applyEnd sets an active run's outcome and the record's TeardownPending,
// and reports whether it changed anything. A run that has ended with its
// teardown done stays that way: marking it pending again would let a later
// final write report its end a second time.
func applyEnd(rec *Record, o outcome, teardownPending bool) bool {
	teardownPending = teardownPending && (active(rec.State) || rec.TeardownPending)
	changed := false
	if active(rec.State) {
		rec.State, rec.Reason, rec.ExitCode, rec.FailureDetail = o.state, o.reason, o.exitCode, o.detail
		rec.WaitingFor = nil
		if o.logPath != "" {
			rec.LogPath = o.logPath
		}
		rec.Finished = time.Now().UTC()
		changed = true
	}
	if rec.TeardownPending != teardownPending {
		rec.TeardownPending = teardownPending
		changed = true
	}
	return changed
}

// Submit starts a run, or returns the existing run for a repeated idempotency
// key. It answers once the warden's Create has returned: a job that waits on
// its services' health is then WaitingForServices, and the runner starts the
// rest in the background (see awaitServices). A run that fails to start keeps
// its record (Stopped, StartFailed, once its sandbox is stopped), and Submit
// returns its ID along with the error.
func (r *Runner) Submit(ctx context.Context, req SubmitRequest) (string, error) {
	native := req.Job.Target == job.TargetMacOS
	if native && req.Serve != nil {
		return "", errNativeServe
	}
	if !native && r.cfg.Backend == BackendMacOS {
		return "", errors.New("this runner accepts only native macOS jobs")
	}
	if native && r.native == nil {
		return "", errors.New("native macOS jobs are not enabled on this runner")
	}
	if !native && !r.egressReady.Load() {
		return "", errors.New("egress self-check has not passed")
	}
	r.closeMu.Lock()
	if r.closed {
		r.closeMu.Unlock()
		return "", errors.New("the runner is shutting down")
	}
	r.starts.Add(1)
	r.closeMu.Unlock()
	defer r.starts.Done()
	if err := req.Job.Validate(); err != nil {
		return "", err
	}
	if req.Serve != nil {
		if err := req.Serve.Validate(); err != nil {
			return "", err
		}
	}
	if len(req.Job.Pads) > 0 && r.pads == nil {
		if r.cfg.PadsRoot == "" {
			return "", errors.New("this runner has no scratch pads (no pads_root in its config)")
		}
		return "", errors.New("this runner's scratch pads are unavailable (details in the runner's log)")
	}
	if err := job.ValidBranch(req.Branch); err != nil {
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
	hash, err := req.contentHash()
	if err != nil {
		return "", err
	}
	rec := Record{
		RunID:          job.NewRunID(),
		ContentHash:    hash,
		IdempotencyKey: req.IdempotencyKey,
		Repo:           req.Repo,
		Snapshot:       req.Snapshot,
		Job:            j,
		Serve:          req.Serve,
		Branch:         req.Branch,
		State:          Starting,
		Created:        time.Now().UTC(),
	}
	// A client key is ssh-ed25519 (trust.Revocations.Merge accepts no
	// other); a run with any other keeps no artifacts.
	if k := req.ClientKey; k != nil && k.Type() == ssh.KeyAlgoED25519 {
		rec.ClientKey = strings.TrimSpace(string(ssh.MarshalAuthorizedKey(k)))
		rec.ClientKeyID = ssh.FingerprintSHA256(k)
	}
	var ctl *runCtl
	r.submitMu.Lock()
	prev, found, err := r.store.FindByIdempotencyKey(rec.ClientKeyID, req.IdempotencyKey)
	if err == nil && !found {
		// Only a new run is refused for the disk: a repeated key finds the
		// run it already has.
		if err := r.checkDiskFloor(); err != nil {
			r.submitMu.Unlock()
			return "", err
		}
		// Owned and recorded before anything is started, so a cancel always
		// finds an owner and a crash from here on leaves a record for
		// Reconcile.
		ctl = r.newCtl(rec.RunID, native, j.Limits.MemoryBytes)
		if err = r.store.Create(rec); err != nil {
			r.releaseCtl(ctl, rec.RunID)
		}
	}
	r.submitMu.Unlock()
	var unreadable *UnreadableRecordsError
	if errors.As(err, &unreadable) {
		return "", err
	}
	if err != nil {
		r.log.Error("store run record", "err", err)
		return "", errors.New("failed to record the run")
	}
	if found {
		if prev.ContentHash != rec.ContentHash {
			return "", fmt.Errorf("idempotency key %q was already used for a different job, snapshot, or ports or idle length to serve (run %s)", req.IdempotencyKey, prev.RunID)
		}
		return prev.RunID, nil
	}
	return rec.RunID, r.start(rec, ctl)
}

// guardDisk reads the data filesystem once a poll while this process owns
// runs, and when it is under its floor tells every one of them to stop. One
// reading signals them all, so that stopping the first, which frees its
// space, cannot spare the rest; and it needs no answer from the warden, so a
// stuck status call cannot hide a filling disk. Unfetched artifacts go
// first: runs are stopped only if deleting them was not enough. It ends
// with the runner.
func (r *Runner) guardDisk() {
	defer r.monitors.Done()
	tick := time.NewTicker(r.poll)
	defer tick.Stop()
	for {
		select {
		case <-r.ctx.Done():
			return
		case <-tick.C:
		}
		r.ctlMu.Lock()
		owned := make([]*runCtl, 0, len(r.ctls))
		for _, c := range r.ctls {
			owned = append(owned, c)
		}
		r.ctlMu.Unlock()
		if len(owned) == 0 {
			continue
		}
		low, free, floor := r.relieveFloor()
		if !low {
			continue
		}
		stopped := 0
		for _, c := range owned {
			if c.signalDiskFull() {
				stopped++
			}
		}
		if stopped > 0 {
			r.log.Warn("the data disk is nearly full: stopping its runs", "runs", stopped, "free_bytes", free, "floor_bytes", floor)
		}
	}
}

// logFloor says which free-space floor the runner keeps, so an owner who
// cannot read runner.json can see it in the log.
func (r *Runner) logFloor() {
	floor, err := r.dataFloor()
	if err != nil {
		r.log.Error("free-space floor: cannot read the data filesystem", "err", err)
		return
	}
	r.log.Info("free-space floor", "floor_bytes", floor, "configured", r.cfg.DataFreeFloorBytes > 0)
}

// diskNearlyFullError is the refusal the client sees when the data filesystem
// is under its floor. It names sizes only: no host paths.
func diskNearlyFullError(free, floor uint64) error {
	return fmt.Errorf("the runner's disk is nearly full (%s free; the runner keeps %s free for its own use); try again when space has been freed",
		humanBytes(free), humanBytes(floor))
}

// humanBytes writes n in GiB, or in MiB when that would round to zero.
func humanBytes(n uint64) string {
	const mib, gib = 1 << 20, 1 << 30
	if n < gib {
		return fmt.Sprintf("%d MiB", n/mib)
	}
	return fmt.Sprintf("%.1f GiB", float64(n)/gib)
}

// diskLow reports whether the staging root's filesystem has less free space
// than the floor, and how much of each. A reading that fails is logged and
// counts as not low: the runner's own trouble is not a reason to refuse or
// stop a job.
func (r *Runner) diskLow() (low bool, free, floor uint64) {
	floor, err := r.dataFloor()
	if err == nil {
		free, err = freeBytesOn(r.cfg.StagingRoot)
	}
	if err != nil {
		r.log.Error("free-space floor: cannot read the data filesystem", "err", err)
		return false, 0, 0
	}
	return free < floor, free, floor
}

// relieveFloor reads the data filesystem and, when it is under its floor,
// deletes unfetched artifacts, then finished runs' logs if that was not
// enough, and reads it again. Its answer is always the last reading, taken
// after any freeing, its own or another caller's, so a run is refused or
// stopped only for a shortfall that freeing did not mend.
func (r *Runner) relieveFloor() (low bool, free, floor uint64) {
	if low, free, floor = r.diskLow(); !low {
		return low, free, floor
	}
	r.freeArtifactsForFloor()
	r.freeLogsForFloor()
	return r.diskLow()
}

// checkDiskFloor refuses a new run while the data filesystem is under its
// floor, once deleting unfetched artifacts and finished runs' logs has not
// lifted it above.
func (r *Runner) checkDiskFloor() error {
	if low, free, floor := r.relieveFloor(); low {
		return diskNearlyFullError(free, floor)
	}
	return nil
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
func (r *Runner) start(rec Record, ctl *runCtl) error {
	id := rec.RunID
	// startFailed reports detail to the client now and keeps it on the
	// record for a client that asks again.
	startFailed := func(detail string) (outcome, error) {
		o := outcomeStartFailed
		o.detail = detail
		return o, fmt.Errorf("failed to start: %s (run %s)", detail, id)
	}
	// Asked before the workspace is staged, and here rather than in Submit's
	// checks: on a Mac it may start the VM, which a cancel must be able to
	// interrupt, and a repeated submit finds its run without asking.
	if rec.Serve != nil {
		if err := r.backend.DialCheck(ctl.createCtx); err != nil {
			switch {
			case ctl.cancelRequested():
				r.endUnstarted(ctl, id, outcomeCancelled)
				return nil
			case r.ctx.Err() != nil:
				r.endUnstarted(ctl, id, outcomeRunnerRestarted)
				return fmt.Errorf("failed to start: the runner is shutting down (run %s)", id)
			}
			r.log.Error("check that the run's ports can be reached", "run_id", id, "err", err)
			detail := "the warden could not check that the run's ports can be reached (details in the runner's log)"
			var werr *warden.Error
			if errors.As(err, &werr) && werr.Detail != "" {
				detail = werr.Detail
			}
			o, err := startFailed(detail)
			r.endUnstarted(ctl, id, o)
			return err
		}
	}
	if r.testHookStaging != nil {
		r.testHookStaging(id)
	}
	// Staged under the run's own context, not the request's: a client that
	// hangs up mid-extraction still gets its run, and Cancel or Close can
	// still interrupt it.
	dir, err := r.prepareWorkspace(ctl.createCtx, r.repoPath(rec.Repo), rec.Snapshot, rec.Branch, id)
	if err == nil {
		err = checkWorkdir(dir, rec.Job.WorkingDir) // endUnstarted removes dir
	}
	if err != nil && ctl.cancelRequested() {
		r.endUnstarted(ctl, id, outcomeCancelled)
		return nil
	}
	if err != nil && r.ctx.Err() != nil {
		r.endUnstarted(ctl, id, outcomeRunnerRestarted)
		return fmt.Errorf("failed to start: the runner is shutting down (run %s)", id)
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
	// Under the run's context too, so Cancel or Close interrupts a clone as
	// it does extraction.
	if pad, err := r.stagePads(ctl.createCtx, rec); err != nil {
		switch {
		case ctl.cancelRequested():
			r.endUnstarted(ctl, id, outcomeCancelled)
			return nil
		case r.ctx.Err() != nil:
			r.endUnstarted(ctl, id, outcomeRunnerRestarted)
			return fmt.Errorf("failed to start: the runner is shutting down (run %s)", id)
		}
		r.log.Error("prepare scratch pad", "run_id", id, "pad", pad, "err", err)
		o, err := startFailed(fmt.Sprintf("could not prepare scratch pad %q", pad))
		r.endUnstarted(ctl, id, o)
		return err
	}
	// A native guest makes its own artifacts directory. A Linux run's is
	// staged here; one that can't be is logged and the job runs without
	// it, so it keeps no artifacts.
	artifactsDir := ctl.native
	if !ctl.native && rec.ClientKey != "" {
		if err := r.stageArtifactsDir(id); err != nil {
			r.log.Error("prepare the artifacts directory; the run keeps no artifacts", "run_id", id, "err", err)
		} else {
			artifactsDir = true
		}
	}
	if ctl.cancelRequested() {
		r.endUnstarted(ctl, id, outcomeCancelled)
		return nil
	}
	// Create started only the containers that wait on no healthcheck. If the
	// job's own is not among them, the run waits for its services.
	waits := !slices.Contains(rec.Job.InitialStarts(), job.MainContainer)
	if ctl.native {
		if err := r.reserveNative(ctl.createCtx); err != nil {
			if ctl.cancelRequested() {
				r.endUnstarted(ctl, id, outcomeCancelled)
				return nil
			}
			r.log.Warn("could not reserve the Mac", "run_id", id, "err", err)
			o, failure := startFailed("could not reserve this Mac for a native job (see the runner log)")
			r.endUnstarted(ctl, id, o)
			return failure
		}
	}
	resp, err := r.sandbox(ctl.native).Create(ctl.createCtx, warden.CreateRequest{RunID: id, Job: rec.Job, Artifacts: artifactsDir})
	ctl.created = err == nil
	// From here a sandbox may exist, so every way out goes through a Stop.
	// The Create call has returned, so no Stop below can be overtaken by it.
	if ctl.cancelRequested() {
		r.stopAndWait(ctl, id, resp.PodIP, outcomeCancelled)
		return nil
	}
	if err != nil && r.ctx.Err() != nil {
		// The runner is shutting down and abandoned the Create.
		r.log.Error("create sandbox", "run_id", id, "err", err)
		r.stopAndWait(ctl, id, "", outcomeRunnerRestarted)
		return fmt.Errorf("failed to start: the runner is shutting down (run %s)", id)
	}
	if err != nil {
		r.log.Error("create sandbox", "run_id", id, "err", err)
		detail := resp.Detail
		if detail == "" {
			detail = "the warden could not create the sandbox (details in the runner's log)"
		}
		o, err := startFailed(detail)
		r.stopAndWait(ctl, id, "", o)
		return err
	}
	if r.testHookCreated != nil {
		r.testHookCreated(id)
	}
	// Registered first, so the proxy's log names the run from the pod's first connection.
	if !ctl.native {
		r.registerPod(resp.PodIP, id)
	}
	recorded, err := r.update(id, func(cur *Record) bool {
		if cur.State != Starting {
			return false
		}
		cur.State, cur.PodIP = Running, resp.PodIP
		if waits {
			cur.State, cur.WaitingFor = WaitingForServices, healthWaitedOn(cur.Job, nil)
		}
		// The stored job has no environments (see Record.Job); the
		// containers still to start need them, so the job held here stays.
		j := rec.Job
		rec = *cur
		rec.Job = j
		return true
	})
	if err == nil && !recorded && ctl.cancelRequested() {
		// Cancel recorded the run's end after the check above.
		r.stopAndWait(ctl, id, resp.PodIP, outcomeCancelled)
		return nil
	}
	if err != nil || !recorded {
		r.log.Error("record started run", "run_id", id, "err", err, "recorded", recorded)
		o, err := startFailed("could not record the run (details in the runner's log)")
		r.stopAndWait(ctl, id, resp.PodIP, o)
		return err
	}
	var waiting *Record
	if waits {
		waiting = &rec
	}
	if rec.Serve != nil {
		r.startIdleClock(id, rec.Serve.Idle)
	}
	r.launch(ctl, id, resp.PodIP, rec.Job.TimeLimit, nil, waiting)
	return nil
}

// stagePads clones each of the run's pads into padsDir(runID)/<name>. The
// top of each, and padsDir itself, get the staging root's group and
// workspaceDirMode, as the workspace does, so the warden can move them. It
// returns the name of the pad it failed on; endUnstarted removes what it
// leaves.
func (r *Runner) stagePads(ctx context.Context, rec Record) (string, error) {
	pads := rec.Job.Pads
	if len(pads) == 0 {
		return "", nil
	}
	staging, err := os.Stat(r.cfg.StagingRoot)
	if err != nil {
		return pads[0].Name, err
	}
	gid := staging.Sys().(*syscall.Stat_t).Gid
	dir := r.padsDir(rec.RunID)
	if err := os.Mkdir(dir, 0o700); err != nil {
		return pads[0].Name, err
	}
	if _, err := restoreDirAccess(dir, gid); err != nil {
		return pads[0].Name, err
	}
	for _, p := range pads {
		dst := filepath.Join(dir, p.Name)
		if err := r.pads.cloneOut(ctx, padRefFor(rec, p), p.Fresh, dst); err != nil {
			return p.Name, err
		}
		if _, err := restoreDirAccess(dst, gid); err != nil {
			return p.Name, err
		}
	}
	return "", nil
}

// padRefFor names the pad p of the run rec: a repo pad on the run's repo
// and branch, or a global pad.
func padRefFor(rec Record, p job.Pad) padRef {
	ref := padRef{Scope: p.Scope, Name: p.Name}
	if p.Scope == job.PadRepo {
		ref.Repo, ref.Branch = rec.Repo, rec.Branch
	}
	return ref
}

// publishingReasons are the outcomes whose writable pads are published: the
// job ran, and what it wrote is likely worth keeping, even when it failed or
// ran out of time. A Cancelled run's work was not wanted, a StartFailed one
// did none, and a RunnerRestarted one is ended by Reconcile, which must not
// publish (see sweepUnfinished).
var publishingReasons = map[string]bool{"Completed": true, "Error": true, "OOMKilled": true, "TimedOut": true}

// publishes reports whether a run that ended in state, for reason, and
// whose job started or not, publishes its writable pads. A run whose job
// never started wrote nothing: publishing its pads would only replace their
// last versions, with an empty one for a :fresh pad. An Error run publishes
// only if its job exited; Stopped/Error is a run whose sandbox vanished
// under it.
func publishes(state State, reason string, jobStarted bool) bool {
	if !jobStarted || !publishingReasons[reason] {
		return false
	}
	return reason != "Error" || state == Exited
}

// publishPads publishes the run's writable pads, if its outcome publishes,
// and returns what became of each of its pads. It must run only after the
// run's sandbox is stopped, when its pads are back in staging and no job
// process can change them. jobStarted is what the warden's Stop said of the
// job's container (see ending.stopSaid): a run publishes only when it said
// the job started. When no Stop could tell, nothing is published: a job
// that never ran would let a :fresh pad's empty clone replace the pad's
// last version, while skipping loses only this run's changes. A pad that
// fails to publish is logged and reported; the run's outcome stands.
func (r *Runner) publishPads(e *ending, jobStarted *bool) []PadResult {
	rec, err := r.store.Get(e.runID)
	if err != nil {
		r.log.Error("read run record to publish its pads", "run_id", e.runID, "err", err)
		return nil
	}
	if len(rec.Job.Pads) == 0 {
		return nil
	}
	// The record's outcome must be this ending's: a run that had ended
	// before Reconcile ends it again as RunnerRestarted keeps its old
	// outcome, and is not published. A record still active is one whose
	// first write failed; it will end with this ending's outcome.
	state, reason := rec.State, rec.Reason
	if active(rec.State) {
		state, reason = e.o.state, e.o.reason
	}
	started := jobStarted != nil && *jobStarted
	publish := r.pads != nil && reason == e.o.reason && publishes(e.o.state, e.o.reason, started)
	// Why a writable pad of a run whose outcome publishes was not published.
	// A run whose outcome doesn't publish (Cancelled, say), or whose job
	// never started, needs no reason.
	var unpublished string
	switch {
	case publish || !publishes(state, reason, true):
	case jobStarted != nil && !started:
	// Unavailable pads and a restart stop publishing whatever Stop says, so
	// they are the reason even when the warden can't tell whether the job ran.
	case r.pads == nil:
		unpublished = "this runner's scratch pads are unavailable"
	case e.o.reason == outcomeRunnerRestarted.reason:
		unpublished = "the runner restarted before publishing"
	case jobStarted == nil:
		unpublished = "not published: the runner could not confirm the job's container ran"
	}
	results := make([]PadResult, 0, len(rec.Job.Pads))
	for _, p := range rec.Job.Pads {
		res := PadResult{Name: p.Name, Scope: p.Scope, SoftMaxBytes: p.SoftMaxBytes, Copied: r.padsCopied}
		if !publish && !p.ReadOnly {
			res.Error = unpublished
		}
		if publish && !p.ReadOnly {
			version, n, err := r.pads.publish(padRefFor(rec, p), filepath.Join(r.padsDir(e.runID), p.Name), p.SoftMaxBytes)
			if err != nil {
				r.log.Error("publish scratch pad", "run_id", e.runID, "pad", p.Name, "err", err)
				res.Error = "could not publish the pad (details in the runner's log)"
			} else {
				res.Published, res.Bytes = true, n
				res.OverSoftMax = p.SoftMaxBytes > 0 && n > p.SoftMaxBytes
				if res.OverSoftMax {
					r.log.Warn("published scratch pad is over its soft maximum; it is first in line for clean-up",
						"run_id", e.runID, "pad", p.Name, "bytes", n, "soft_max_bytes", p.SoftMaxBytes)
				}
				r.pads.enforceFloor(version)
			}
		}
		results = append(results, res)
	}
	return results
}

// endUnstarted records a run that never asked for a sandbox and removes its
// staged workspace. If the record can't be written it stays Starting, and
// Reconcile finishes it after a restart.
func (r *Runner) endUnstarted(ctl *runCtl, runID string, o outcome) {
	if err := r.recordFinalEnd(runID, o, nil, nil, false); err != nil {
		r.log.Error("record run that did not start", "run_id", runID, "err", err)
	}
	r.cleanup(runID, "")
	r.releaseCtl(ctl, runID)
}

// stopAndWait records o, hands the run to a monitor that stops it, and waits
// up to stopWait for that to happen. The outcome is recorded here rather than
// left to the monitor so it is on the record when the caller answers, even if
// the wait runs out first; the monitor's own write of it then changes nothing.
func (r *Runner) stopAndWait(ctl *runCtl, runID, podIP string, o outcome) {
	if err := r.recordEnd(runID, o); err != nil {
		r.log.Error("record run end", "run_id", runID, "err", err)
	}
	r.launch(ctl, runID, podIP, 0, &o, nil)
	select {
	case <-ctl.done:
	case <-time.After(r.stopWait):
	}
}

// launch starts the run's monitor; with end set, the monitor only ends the
// run as end says. waiting is the record of a run WaitingForServices, whose
// monitor first waits for them, or nil. After Close no monitor starts: a run
// to be ended gets one attempt here, and Reconcile handles anything left at
// the next start.
func (r *Runner) launch(ctl *runCtl, runID, podIP string, limit time.Duration, end *outcome, waiting *Record) {
	r.closeMu.Lock()
	if r.closed {
		r.closeMu.Unlock()
		o := outcomeRunnerRestarted
		if end != nil {
			o = *end
		}
		if err := r.endStep(&ending{native: ctl.native, runID: runID, podIP: podIP, o: o, unstarted: !ctl.created}); err != nil {
			r.log.Error("could not end run while shutting down; Reconcile will stop it", "run_id", runID, "err", err)
		}
		r.releaseCtl(ctl, runID)
		return
	}
	r.monitors.Add(1)
	r.guardOnce.Do(func() {
		r.monitors.Add(1)
		go r.guardDisk()
	})
	r.closeMu.Unlock()
	go r.monitor(ctl, runID, podIP, limit, end, waiting)
}

// stopCtx bounds one Stop. It is not derived from r.ctx: shutting down must
// not cut a Stop short.
func (r *Runner) stopCtx() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), r.stopTimeout)
}

// ending is the work of ending one run: stopping its sandbox and recording
// its outcome. Each is retried until it is done; the outcome is recorded on
// the first attempt whether or not the Stop worked.
type ending struct {
	native       bool
	runID, podIP string
	o            outcome
	stopped      bool // the warden's Stop has succeeded
	logPathAsked bool // learnLogPath has run
	// unrecordedLogPath is a log path the warden gave that the record does
	// not hold yet, because writing it failed; each attempt retries it.
	unrecordedLogPath string
	// probe marks an egress self-check probe: it has a marker (see
	// TrackProbe) instead of a run record.
	probe bool
	// damaged marks a run whose record can't be read: its sandbox is
	// stopped, and nothing is recorded.
	damaged bool
	// pads is what became of the run's pads, once its sandbox is stopped.
	pads []PadResult
	// stopSaid is what the warden's Stops have said of whether the job's
	// container started, nil while none could tell (see warden.StopResponse).
	stopSaid *bool
	// unstarted marks a run whose sandbox the backend never made (its
	// Create failed or was abandoned): no job ran, so it has no artifacts.
	unstarted bool
	// artifactsDone is set once keepArtifacts has settled the run's
	// artifacts, and artifacts is what became of them.
	artifactsDone bool
	artifacts     *ArtifactsResult
	// cleaned is set once the run's pads are published and its staged
	// files removed.
	cleaned bool
	// ctx, if set, is the context of whoever drives the ending besides
	// the runner (Reconcile's): archiving its artifacts ends with it too.
	ctx context.Context
}

// heard merges what a Stop said of whether the job's container started
// into what earlier ones said. Once one has seen it started, it did.
func (e *ending) heard(jobStarted *bool) {
	switch {
	case jobStarted == nil:
	case e.stopSaid == nil || *jobStarted:
		said := *jobStarted
		e.stopSaid = &said
	}
}

// endStep makes one attempt at what is left of ending the run. The outcome
// is recorded first, so attach never waits on a slow teardown to learn it;
// then the run's artifacts are archived (a native run's before its Stop,
// which deletes its guest; any other's after it, once its job can no longer
// write them), the sandbox is stopped, the run's pads published, the staged
// workspace removed, and the record told the teardown is done, along with
// what became of the pads and the artifacts.
func (r *Runner) endStep(e *ending) error {
	if e.probe || e.damaged {
		if !e.stopped {
			if _, err := r.stopSandbox(e); err != nil {
				return fmt.Errorf("stop sandbox: %w", err)
			}
			e.stopped = true
			// A damaged record holds no client key to archive to. A probe
			// asked for no artifacts directory.
			if e.damaged {
				r.discardArtifacts(e.runID, false)
			}
			r.cleanup(e.runID, e.podIP)
		}
		if e.probe {
			return r.UntrackProbe(e.runID)
		}
		return nil
	}
	var errs []error
	if !e.stopped {
		if err := r.recordEnd(e.runID, e.o); err != nil {
			errs = append(errs, fmt.Errorf("record run end: %w", err))
		}
		r.learnLogPath(e)
		if e.native && !e.artifactsDone {
			_ = r.keepArtifacts(e) // a native run's never fails: its guest goes next
		}
		use, err := r.stopSandbox(e)
		r.usage.stopped(e.runID, use) // a failed Stop may still have read the usage
		if err != nil {
			r.stopFailed.Store(e.runID, struct{}{})
			return errors.Join(append(errs, fmt.Errorf("stop sandbox: %w", err))...)
		}
		r.stopFailed.Delete(e.runID)
		e.stopped = true
		// The sandbox is gone, and the memory it could take with it.
		if c := r.ctl(e.runID); c != nil {
			c.reserved.Store(0)
		}
	}
	// Retried on every attempt until done: the staged directory it needs
	// is removed only below.
	if !e.native && !e.artifactsDone {
		if err := r.keepArtifacts(e); err != nil {
			return errors.Join(append(errs, fmt.Errorf("keep artifacts: %w", err))...)
		}
	}
	if !e.cleaned {
		e.pads = r.publishPads(e, e.stopSaid)
		r.cleanup(e.runID, e.podIP)
		e.cleaned = true
	}
	r.recordPendingLogPath(e)
	if e.unrecordedLogPath != "" {
		// The final end is recorded only after the path, so attach never
		// sees an ended run that is missing its output.
		return errors.Join(append(errs, errors.New("record log path: not written yet"))...)
	}
	if err := r.recordFinalEnd(e.runID, e.o, e.pads, e.artifacts, e.stopSaid != nil && *e.stopSaid); err != nil {
		errs = append(errs, fmt.Errorf("record run end: %w", err))
	} else {
		r.noArtifacts.Delete(e.runID) // the record says the teardown is done
	}
	return errors.Join(errs...)
}

// learnLogPath records the log path of a run that had a sandbox but whose
// monitor never learned it (the run ended before a status poll worked), so
// attach can still show its output. It asks the warden once, before the
// Stop removes the sandbox. Attach waits for the path while the teardown is
// pending. The Stop, and so Cancel's answer, waits on this call, so it is
// bounded by logPathWait; like a Stop it is not cut short by shutting down,
// so a run the runner stops on its way out keeps its log too.
func (r *Runner) learnLogPath(e *ending) {
	r.recordPendingLogPath(e)
	if e.logPathAsked || (!e.native && e.podIP == "") {
		return
	}
	e.logPathAsked = true
	rec, err := r.store.Get(e.runID)
	if err != nil || rec.LogPath != "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), r.logPathWait)
	defer cancel()
	st, err := r.sandbox(e.native).Status(ctx, e.runID)
	if err != nil {
		r.log.Warn("could not learn the log path of a run being ended", "run_id", e.runID, "err", err)
		return
	}
	if st.LogPath != "" {
		e.unrecordedLogPath = st.LogPath
		r.recordPendingLogPath(e)
	}
}

// recordPendingLogPath writes the log path learnLogPath was given, if the
// record does not hold it yet. A failed write is left for the next attempt,
// whether or not the Stop has succeeded by then.
func (r *Runner) recordPendingLogPath(e *ending) {
	if e.unrecordedLogPath != "" && r.recordLogPath(e.runID, e.unrecordedLogPath) {
		e.unrecordedLogPath = ""
	}
}

// stopSandbox asks the warden to stop the run's sandbox and returns the
// job's final usage, which a failed Stop may still have read. What each
// Stop says of whether the job's container started goes to e, failed or
// not: a Stop retried after removing the pod can no longer tell. The
// warden's Stop ends by moving the workspace back to staging, which a job
// can prevent by changing its /workspace's mode or group (see
// restoreWorkspaceAccess): when the runner had to restore them, it asks
// once more.
func (r *Runner) stopSandbox(e *ending) (warden.Usage, error) {
	if e.native {
		ctx, cancel := r.stopCtx()
		defer cancel()
		resp, err := r.native.Stop(ctx, e.runID)
		e.heard(resp.JobStarted)
		if err == nil && r.ctl(e.runID) != nil {
			r.releaseNative()
		}
		return resp.Usage, err
	}
	runID := e.runID
	resp, err := r.stopOnce(runID)
	e.heard(resp.JobStarted)
	use := resp.Usage
	if err == nil {
		return use, nil
	}
	restored, rerr := r.restoreWorkspaceAccess(runID)
	if rerr != nil {
		return use, errors.Join(err, fmt.Errorf("restore the workspace's permissions: %w", rerr))
	}
	if !restored {
		return use, err
	}
	r.log.Warn("the job changed its workspace's permissions; restored them and stopping again", "run_id", runID, "err", err)
	again, err := r.stopOnce(runID)
	e.heard(again.JobStarted)
	return maxUsage(use, again.Usage), err
}

// maxUsage keeps the larger of each figure: a Stop that failed part way may
// have read less than another.
func maxUsage(a, b warden.Usage) warden.Usage {
	return warden.Usage{
		MemoryPeak:    max(a.MemoryPeak, b.MemoryPeak),
		MemoryCurrent: max(a.MemoryCurrent, b.MemoryCurrent),
		CPUUsec:       max(a.CPUUsec, b.CPUUsec),
	}
}

// stopOnce makes one Stop call, bounded by stopTimeout, and returns the
// warden's answer.
func (r *Runner) stopOnce(runID string) (warden.StopResponse, error) {
	ctx, cancel := r.stopCtx()
	defer cancel()
	resp, err := r.backend.Stop(ctx, runID)
	if err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return warden.StopResponse{}, fmt.Errorf("the warden did not finish stopping the run within %v: %w", r.stopTimeout, err)
	}
	return resp, err
}

// restoreWorkspaceAccess gives the warden back what it needs to move the
// run's workspace, <WorkspaceRoot>/<runID>, back to staging. A job runs as
// the runner's user, so it owns that directory as its /workspace and can
// chmod or chgrp it. Moving a directory to a new parent needs write
// permission on the directory itself, and the warden has that only through
// the staging root's group (allmyram-stage on an installed host, which only
// the runner and the warden are in). The warden can't restore it: it is neither the
// directory's owner nor privileged. The runner is the owner. The
// directory is reached without following symlinks (the entry is in the
// warden's root, which the runner and jobs can't change), and without
// needing read permission on it, which a job can take away too. The run's
// pads, each at <WorkspaceRoot>/<runID>.pad-<name> while its sandbox
// exists, are owned and moved the same way, so each is restored too, as is
// its artifacts directory, <WorkspaceRoot>/<runID>.artifacts. It reports
// whether it changed anything.
// A Mac runner has no WorkspaceRoot: its warden removes the VM's copy of a
// workspace at Stop, and nothing comes back.
func (r *Runner) restoreWorkspaceAccess(runID string) (bool, error) {
	if r.cfg.WorkspaceRoot == "" {
		return false, nil
	}
	staging, err := os.Stat(r.cfg.StagingRoot)
	if err != nil {
		return false, err
	}
	gid := staging.Sys().(*syscall.Stat_t).Gid
	dirs := []string{filepath.Join(r.cfg.WorkspaceRoot, runID), filepath.Join(r.cfg.WorkspaceRoot, runID+job.ArtifactsStagingSuffix)}
	rec, err := r.store.Get(runID)
	switch {
	case err == nil:
		for _, p := range rec.Job.Pads {
			dirs = append(dirs, filepath.Join(r.cfg.WorkspaceRoot, runID+job.PadEntrySeparator+p.Name))
		}
	case !errors.Is(err, fs.ErrNotExist): // a probe has no record, and no pads
		r.log.Error("read run record to restore its pads' permissions", "run_id", runID, "err", err)
	}
	changed := false
	for _, dir := range dirs {
		c, err := restoreDirAccess(dir, gid)
		if errors.Is(err, fs.ErrNotExist) {
			continue // already moved back, or never moved
		}
		if err != nil {
			return changed, err
		}
		changed = changed || c
	}
	return changed, nil
}

// workspaceDirMode is what a workspace's top directory must have for the
// warden to move it: group write, and setgid so entries keep the group.
const workspaceDirMode = 0o2770

// cleanup removes an ended run's staged workspace and forgets its pod.
func (r *Runner) cleanup(runID, podIP string) {
	r.removeStaged(runID)
	r.unregisterPod(podIP, runID)
}

// removeStaged removes the run's staged workspace, pads (those not
// published) and artifacts directory, and any artifacts archive its backend
// left in staging: one keepArtifacts stored is gone from there, so what is
// left was never recorded finished, and is never served. A job may have
// left directories it can't be removed from, so each gets u+rwx first. A
// failure is logged: it leaves only files behind.
func (r *Runner) removeStaged(runID string) {
	dirs := []string{filepath.Join(r.cfg.StagingRoot, runID), r.padsDir(runID), r.artifactsDir(runID)}
	r.removeStagedArchive(runID, false)
	if r.cfg.Backend == BackendLima {
		// Native support may have been disabled since the last run. Avoid
		// following a replacement symlink while cleaning an old workspace.
		if info, err := os.Lstat(r.nativeRoot()); err == nil && info.IsDir() {
			dirs = append(dirs, filepath.Join(r.nativeRoot(), runID))
			r.removeStagedArchive(runID, true)
		}
	}
	for _, dir := range dirs {
		if err := makeRemovable(dir); err != nil {
			r.log.Error("remove staged workspace", "run_id", runID, "dir", dir, "err", err)
		}
		if err := os.RemoveAll(dir); err != nil {
			r.log.Error("remove staged workspace", "run_id", runID, "dir", dir, "err", err)
		}
	}
}

// makeRemovable gives dir and every directory beneath it u+rwx, so RemoveAll
// can list and empty them. Everything in a workspace belongs to the runner's
// user, since jobs run as it. Symlinks are never followed.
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
	// WalkDir calls fn for a directory before reading it, so the chmod
	// comes in time for the read.
	fs.WalkDir(root.FS(), ".", func(p string, d fs.DirEntry, err error) error {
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

// monitor waits for a waiting run's services and starts its job, then
// watches the run until it exits, is lost, runs out of time, goes unused for
// its idle length or is cancelled (or, with end already set, just ends it),
// then ends it. The time limit and the idle clock cover the wait: they run
// from here, as Submit answers.
func (r *Runner) monitor(ctl *runCtl, runID, podIP string, limit time.Duration, end *outcome, waiting *Record) {
	defer r.monitors.Done()
	defer r.releaseCtl(ctl, runID)
	if end == nil {
		deadline := r.newTimeLimit(limit)
		defer deadline.timer.Stop()
		idle := r.newIdleTimer(ctl, runID)
		defer idle.stop()
		if waiting != nil {
			end = r.awaitServices(ctl, *waiting, deadline, idle)
		}
		if end == nil {
			end = r.watch(ctl, runID, deadline, idle)
		}
	}
	r.retryEnd(&ending{native: ctl.native, runID: runID, podIP: podIP, o: *end, unstarted: !ctl.created})
}

// watch polls a running run's status until it ends, runs out of time (when
// deadline fires), goes unused for its idle length, is cancelled or the
// runner shuts down, and returns how it ended.
func (r *Runner) watch(ctl *runCtl, runID string, deadline *timeLimit, idle *idleTimer) *outcome {
	tick := time.NewTicker(r.poll)
	defer tick.Stop()
	// Probes of the job run beside the polls and end with the watch: they
	// must not write to the run's usage once it is ended and reported.
	probes := sync.WaitGroup{}
	ctx, cancelProbes := context.WithCancel(r.ctx)
	defer probes.Wait()
	defer cancelProbes()
	statusFailing := false
	for {
		select {
		case <-r.ctx.Done():
			return &outcomeRunnerRestarted
		case <-deadline.timer.C:
			return r.ranOut(deadline, idle)
		case <-idle.fired():
			if o := r.ranOut(deadline, idle); o != nil {
				return o
			}
			continue
		case <-ctl.cancelReq:
			return &outcomeCancelled
		case <-ctl.diskFull:
			return &outcomeDiskFull
		case <-tick.C:
		}
		rec, err := r.store.Get(runID)
		if err != nil {
			r.log.Error("read run record", "run_id", runID, "err", err)
			continue
		}
		if !active(rec.State) {
			// Ended by someone else; its sandbox may still exist.
			return &outcome{state: rec.State, reason: rec.Reason, exitCode: rec.ExitCode}
		}
		st, err := r.sandbox(ctl.native).Status(r.ctx, runID)
		if err != nil {
			if !statusFailing {
				r.log.Warn("run status unavailable; retrying", "run_id", runID, "err", err)
			}
			statusFailing = true
			continue
		}
		statusFailing = false
		r.usage.polled(runID, st.Usage, time.Now())
		if st.LogPath != "" && rec.LogPath == "" {
			r.recordLogPath(runID, st.LogPath)
		}
		switch st.State {
		case warden.StateRunning:
			if !ctl.native {
				r.sampleDiscarded(ctx, &probes, runID)
			}
		case warden.StateExited:
			return &outcome{state: Exited, reason: exitReason(st), exitCode: st.ExitCode, logPath: st.LogPath}
		default:
			r.log.Error("run's sandbox is gone", "run_id", runID, "state", st.State)
			return &outcome{state: Stopped, reason: "Error", exitCode: -1}
		}
	}
}

// retryEnd ends the run, trying again every poll until it is done or the
// runner shuts down. The first failure is logged, then a reminder every
// teardownReminder while it keeps failing.
func (r *Runner) retryEnd(e *ending) {
	tick := time.NewTicker(r.poll)
	defer tick.Stop()
	var failingSince, lastLogged time.Time
	for {
		err := r.endStep(e)
		if err == nil {
			if !failingSince.IsZero() {
				r.log.Info("ended run after retrying", "run_id", e.runID, "reason", e.o.reason)
			}
			return
		}
		switch now := time.Now(); {
		case failingSince.IsZero():
			failingSince, lastLogged = now, now
			r.log.Error("could not end run; retrying", "run_id", e.runID, "reason", e.o.reason, "err", err)
		case now.Sub(lastLogged) >= r.teardownReminder:
			lastLogged = now
			r.log.Error("run's sandbox is still not stopped; retrying", "run_id", e.runID,
				"failing_for", now.Sub(failingSince).Round(time.Second), "err", err)
		}
		// At most one attempt overlaps a shutdown: one already under way
		// when it began, or else one made at once. The unit's stop timeout
		// leaves room for one; Reconcile takes over at the next start.
		if r.ctx.Err() != nil {
			return
		}
		select {
		case <-r.ctx.Done(): // one final attempt
		case <-tick.C:
		}
	}
}

// recordLogPath records the run's log path, unless it has one, and the
// first time reports it. It returns whether the record could be written.
func (r *Runner) recordLogPath(runID, logPath string) bool {
	wrote, err := r.update(runID, func(cur *Record) bool {
		if cur.LogPath != "" {
			return false
		}
		cur.LogPath = logPath
		return true
	})
	if err != nil {
		r.log.Error("record log path", "run_id", runID, "err", err)
		return false
	}
	if wrote && r.onLogPath != nil {
		r.onLogPath(runID, logPath)
	}
	return true
}

// exitReason names how a job that exited on its own ended.
func exitReason(st warden.StatusResponse) string {
	switch st.Reason {
	case "Completed", "Error", "OOMKilled":
		return st.Reason
	}
	if st.ExitCode == 0 {
		return "Completed"
	}
	return "Error"
}

// StillStopping is in the words of every Cancel refusal for a run whose
// sandbox is not stopped yet, and in no other: the laptop tells that refusal
// apart by it, as it reaches the laptop as words alone. Older runners say
// the same.
const StillStopping = "the runner keeps trying"

// Cancel stops a run and waits (up to stopWait) for it to be stopped.
// Cancelling a run that has already ended does nothing. A run whose job is
// stopped and whose artifacts are being archived counts as stopped: the
// archive, bounded by artifactsTimeout, is all that is left. If the sandbox
// cannot be stopped yet, Cancel says so, with StillStopping, and the runner
// keeps trying.
func (r *Runner) Cancel(ctx context.Context, runID string) error {
	rec, err := r.getRun(runID)
	if err != nil {
		return err
	}
	if !active(rec.State) {
		if rec.TeardownPending && !r.isArchiving(runID) {
			return fmt.Errorf("run %s has ended (%s), but its sandbox is not stopped yet; %s (details in the runner's log)", runID, rec.Reason, StillStopping)
		}
		return nil
	}
	ctl := r.ctl(runID)
	if ctl == nil {
		// Nothing in this process owns the run (it outlived a Close).
		if rec.Job.Target != job.TargetMacOS && r.cfg.Backend == BackendMacOS {
			return errors.New("cannot cancel a Linux job without Lima")
		}
		if rec.Job.Target == job.TargetMacOS && r.native == nil {
			return errors.New("native macOS backend unavailable for cancellation")
		}
		e := &ending{native: rec.Job.Target == job.TargetMacOS, runID: runID, podIP: rec.PodIP, o: outcomeCancelled, unstarted: jobNeverRan(rec)}
		if err := r.endStep(e); err != nil {
			r.log.Error("cancel run", "run_id", runID, "err", err)
			return fmt.Errorf("failed to cancel run %s: the warden could not stop it (details in the runner's log)", runID)
		}
		return nil
	}
	ctl.requestCancel()
	// Recorded here rather than left to the owner, so a client that asks
	// right after Cancel answers sees Cancelled even if the wait below runs
	// out first. The owner's own write of its outcome then changes nothing.
	if err := r.recordEnd(runID, outcomeCancelled); err != nil {
		r.log.Error("record run end", "run_id", runID, "err", err)
	}
	select {
	case <-ctl.done:
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(r.stopWait):
	}
	if rec, err = r.getRun(runID); err != nil {
		return err
	}
	if active(rec.State) || (rec.TeardownPending && !r.isArchiving(runID)) {
		return fmt.Errorf("run %s is not stopped yet: the warden could not stop it, and %s (details in the runner's log)", runID, StillStopping)
	}
	return nil
}

// isArchiving reports whether the run's artifacts are being archived.
func (r *Runner) isArchiving(runID string) bool {
	_, ok := r.archiving.Load(runID)
	return ok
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
		return Record{}, unreadableRunError(runID)
	}
	return rec, nil
}

// unreadableRunError is a run, by its ID, whose record is there but could not
// be read; the log says why.
type unreadableRunError string

func (e unreadableRunError) Error() string { return fmt.Sprintf("could not read run %s", string(e)) }

// Reconcile runs at start-up, before any request. Runs recorded as starting,
// waiting for their services or running have nobody watching them any more,
// so it stops them and records them Stopped/RunnerRestarted; runs whose
// teardown was still pending get another Stop, as do egress probes still
// tracked (see TrackProbe); and it
// removes staged workspaces and pads of runs that have ended, repos left
// half-made, what unfinished pad publishes left, artifacts archives no
// record keeps (see removeOrphanArchives), and any pod files (see
// Config.PodMapDir) left from before. It then starts deleting archives as
// they expire. A run it cannot stop is recorded all
// the same, logged, and retried in the background, and a leftover file is
// logged: neither keeps the runner from starting. Only a store it cannot
// list is an error.
func (r *Runner) Reconcile(ctx context.Context) error {
	r.logFloor()
	r.clearPodMap()
	recs, unreadable, err := r.store.ListAll()
	if err != nil {
		return err
	}
	if err := r.store.IndexKeys(recs); err != nil {
		// A key left out is found by no repeat of its submit, which starts
		// a new run; refusing to start would stop every run instead.
		r.log.Error("could not index the idempotency keys of earlier runs", "err", err)
	}
	if r.cfg.Backend == BackendMacOS {
		if err := r.checkNativeState(recs, unreadable); err != nil {
			return err
		}
	}
	// A record that can't be read may belong to a run whose sandbox still
	// exists; its file's name is the run ID, so the sandbox can be stopped.
	for _, id := range unreadable {
		if !runIDPattern.MatchString(id) {
			continue // logged by ListAll; no run ID to stop
		}
		e := &ending{runID: id, damaged: true}
		if err := r.endStep(e); err != nil {
			r.log.Error("could not stop the sandbox of a run whose record can't be read; retrying in the background", "run_id", id, "err", err)
			r.retryInBackground(e)
			continue
		}
		r.log.Warn("stopped any sandbox of a run whose record can't be read; the record is left for the owner", "run_id", id)
	}
	for _, rec := range recs {
		if ctx.Err() != nil {
			r.log.Warn("shut down while reconciling; the next start stops the runs left", "err", ctx.Err())
			return nil
		}
		// A runner from before records kept environments; writing the
		// record again leaves them out (see Record.Job).
		if holdsEnvironment(rec.Job) {
			if _, err := r.update(rec.RunID, func(*Record) bool { return true }); err != nil {
				r.log.Error("rewrite a run record without its job's environments", "run_id", rec.RunID, "err", err)
			}
		}
		if !active(rec.State) && !rec.TeardownPending {
			r.removeStaged(rec.RunID)
			continue
		}
		e := &ending{runID: rec.RunID, podIP: rec.PodIP, o: outcomeRunnerRestarted, unstarted: jobNeverRan(rec), ctx: ctx}
		if rec.Job.Target == job.TargetMacOS {
			// The Mac runner reaps all native clones before Reconcile.
			if rec.LogPath == "" {
				path := filepath.Join(r.cfg.StateDir, "macos-logs", rec.RunID+".log")
				if info, err := os.Lstat(path); err == nil && info.Mode().IsRegular() {
					e.unrecordedLogPath = path
				} else if err != nil && !os.IsNotExist(err) {
					return fmt.Errorf("recover native log: %w", err)
				}
			}
			e.stopped = true
			// Its guest went with the reaping, and any artifacts with it.
			e.artifactsDone = true
			if !e.unstarted && rec.ClientKey != "" {
				e.artifacts = &ArtifactsResult{NotKept: notKeptRestarted}
			}
			r.removeStaged(rec.RunID)
			e.cleaned = true
		}
		if err := r.endStep(e); errors.Is(err, errArtifactsShutdown) {
			// Its sandbox is stopped and the runner is shutting down, so
			// no retry here could archive its artifacts (see keepArtifacts).
			r.log.Warn("shut down while archiving a run's artifacts; its ending is left for the next start", "run_id", rec.RunID)
			continue
		} else if err != nil {
			r.log.Error("could not stop run left from before the restart; retrying in the background", "run_id", rec.RunID, "err", err)
			e.ctx = nil // the retries are the runner's, bounded by its own context
			r.retryInBackground(e)
			continue
		}
		r.log.Info("stopped run left from before the restart", "run_id", rec.RunID)
	}
	if r.cfg.Backend != BackendMacOS {
		r.reconcileProbes()
	}
	r.removeUnfinishedRepos()
	// Nothing publishes during Reconcile (it ends runs as RunnerRestarted)
	// and no request has been served yet, so no publish is under way.
	if r.pads != nil {
		if err := r.pads.sweepUnfinished(); err != nil {
			r.log.Error("remove what unfinished pad publishes left", "err", err)
		}
	}
	r.removeOrphanArchives()
	r.startArtifactSweeper()
	return nil
}

// holdsEnvironment reports whether j, or any of its services, sets an
// environment variable.
func holdsEnvironment(j job.Job) bool {
	return len(j.Env) > 0 || slices.ContainsFunc(j.Services, func(s job.Service) bool { return len(s.Env) > 0 })
}

// jobNeverRan reports whether a run's record says its job never ran: its
// start failed. A run still Starting may have had its sandbox made before
// the runner stopped, so it is not taken to have no artifacts.
func jobNeverRan(rec Record) bool { return rec.Reason == outcomeStartFailed.reason }

// reconcileProbes stops the egress probes a runner that died mid-check left
// behind, as Reconcile does runs.
func (r *Runner) reconcileProbes() {
	entries, err := os.ReadDir(r.probeDir())
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			r.log.Error("list egress probes left from before the restart", "err", err)
		}
		return
	}
	for _, ent := range entries {
		id := ent.Name()
		if !runIDPattern.MatchString(id) {
			r.log.Warn("ignoring a stray file among the probe markers", "file", filepath.Join(r.probeDir(), id))
			continue
		}
		e := &ending{runID: id, o: outcomeRunnerRestarted, probe: true}
		if err := r.endStep(e); err != nil {
			r.log.Error("could not stop the egress probe left from before the restart; retrying in the background", "run_id", id, "err", err)
			r.retryInBackground(e)
			continue
		}
		r.log.Info("stopped the egress probe left from before the restart", "run_id", id)
	}
}

// retryInBackground keeps trying to end e until it works or the runner
// shuts down.
func (r *Runner) retryInBackground(e *ending) {
	r.closeMu.Lock()
	defer r.closeMu.Unlock()
	if r.closed {
		return
	}
	r.monitors.Add(1)
	go func() {
		defer r.monitors.Done()
		r.retryEnd(e)
	}()
}

func (r *Runner) probeDir() string { return filepath.Join(r.cfg.StateDir, "probes") }

// TrackProbe records an egress self-check probe before its Create, so that
// Reconcile stops it if the runner dies before the probe's own Stop. The
// warden can't list sandboxes, so nothing else would find it.
func (r *Runner) TrackProbe(runID string) error {
	if !runIDPattern.MatchString(runID) {
		return fmt.Errorf("%q is not a run ID", runID)
	}
	if err := os.MkdirAll(r.probeDir(), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(r.probeDir(), runID), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// UntrackProbe forgets a probe whose sandbox is gone.
func (r *Runner) UntrackProbe(runID string) error {
	if !runIDPattern.MatchString(runID) {
		return fmt.Errorf("%q is not a run ID", runID)
	}
	if err := os.Remove(filepath.Join(r.probeDir(), runID)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}
