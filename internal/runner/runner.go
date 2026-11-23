// Package runner is the network-facing, unprivileged half of an allmyram
// runner. It keeps each run's record on disk, stages workspaces from the
// snapshots clients push, asks the helper to start and stop sandboxes,
// enforces time limits, and stops what it no longer tracks after a restart.
package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"allmyram/internal/helper"
	"allmyram/internal/job"
	"allmyram/internal/snapshot"
)

var (
	runIDPattern = regexp.MustCompile(`^r-[0-9a-f]{16}$`)
	// shaPattern matches a commit SHA in a SHA-1 or a SHA-256 repo. A repo key
	// is the repo's root commit SHA, so it has the same form.
	shaPattern = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)
)

// Backend starts, inspects and stops sandboxes. helper.Client is the real one.
type Backend interface {
	Create(ctx context.Context, r helper.CreateRequest) (helper.CreateResponse, error)
	Stop(ctx context.Context, runID string) error
	Status(ctx context.Context, runID string) (helper.StatusResponse, error)
}

var _ Backend = helper.Client{}

// Config is the runner's configuration, read by LoadConfig from a JSON file
// (by default /etc/allmyram/runner.json). JSON names are in parentheses.
type Config struct {
	// Name (name) is the runner's name: the principal on its SSH host certificate.
	Name string
	// StateDir (state_dir) holds the run records, in <StateDir>/runs, and the
	// tailcat identity, in <StateDir>/tailcat-key.json.
	StateDir string
	// RepoDir (repo_dir) holds one bare repo per client repo, <RepoDir>/<repo key>.git.
	RepoDir string
	// StagingRoot (staging_root) is where the runner prepares each run's
	// workspace, <StagingRoot>/<runID>, for the helper to move into place. It
	// must be the helper's staging_root.
	StagingRoot string
	// HelperSocket (helper_socket) is the helper's unix socket.
	HelperSocket string
	// DefaultTimeLimit (default_time_limit, a Go duration such as "2h") bounds
	// jobs that set no time limit of their own. Default 2h.
	DefaultTimeLimit time.Duration
	// ProxyListen (proxy_listen) is the egress proxy's address. Default 10.78.0.1:3128.
	ProxyListen string
	// EgressCheckTailnetPeer (egress_check_tailnet_peer) is the tailnet address
	// of another machine, such as the laptop. The egress self-check proves a
	// job can reach neither it nor anything else but through the proxy. It
	// should be a machine that is up: a down host drops packets whether or not
	// egress is blocked, which weakens the check.
	// Optional here; `allmyram runner` refuses to start without it.
	EgressCheckTailnetPeer string
	// Allowed (allowed) lists the tailcat node keys ("nodekey:...") of the
	// clients that may connect. It must not be empty.
	Allowed []string
	// CAPublicKey (ca_public_key) is the CA's public key file (ca.pub);
	// clients must hold a certificate it signed.
	CAPublicKey string
	// HostKey (host_key) is the runner's SSH host private key file, and
	// HostCert (host_cert) its certificate from `allmyram ca sign-host`.
	HostKey  string
	HostCert string
}

const (
	defaultTimeLimit   = 2 * time.Hour
	defaultProxyListen = "10.78.0.1:3128"
)

// configFile is Config's JSON form.
type configFile struct {
	Name                   string   `json:"name"`
	StateDir               string   `json:"state_dir"`
	RepoDir                string   `json:"repo_dir"`
	StagingRoot            string   `json:"staging_root"`
	HelperSocket           string   `json:"helper_socket"`
	DefaultTimeLimit       string   `json:"default_time_limit"`
	ProxyListen            string   `json:"proxy_listen"`
	EgressCheckTailnetPeer string   `json:"egress_check_tailnet_peer"`
	Allowed                []string `json:"allowed"`
	CAPublicKey            string   `json:"ca_public_key"`
	HostKey                string   `json:"host_key"`
	HostCert               string   `json:"host_cert"`
}

// LoadConfig reads the runner's JSON config, fills in defaults and refuses
// unknown fields and missing required ones.
func LoadConfig(path string) (Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return Config{}, err
	}
	var f configFile
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&f); err != nil {
		return Config{}, fmt.Errorf("%s: %w", path, err)
	}
	cfg := Config{
		Name: f.Name, StateDir: f.StateDir, RepoDir: f.RepoDir, StagingRoot: f.StagingRoot,
		HelperSocket: f.HelperSocket, ProxyListen: f.ProxyListen, Allowed: f.Allowed,
		CAPublicKey: f.CAPublicKey, HostKey: f.HostKey, HostCert: f.HostCert,
		EgressCheckTailnetPeer: f.EgressCheckTailnetPeer,
		DefaultTimeLimit:       defaultTimeLimit,
	}
	if f.DefaultTimeLimit != "" {
		d, err := time.ParseDuration(f.DefaultTimeLimit)
		if err != nil || d <= 0 {
			return Config{}, fmt.Errorf("%s: default_time_limit %q must be a positive duration such as \"2h\"", path, f.DefaultTimeLimit)
		}
		cfg.DefaultTimeLimit = d
	}
	if cfg.ProxyListen == "" {
		cfg.ProxyListen = defaultProxyListen
	}
	if _, err := netip.ParseAddrPort(cfg.ProxyListen); err != nil {
		return Config{}, fmt.Errorf("%s: proxy_listen: %w", path, err)
	}
	if cfg.EgressCheckTailnetPeer != "" {
		if _, err := netip.ParseAddr(cfg.EgressCheckTailnetPeer); err != nil {
			return Config{}, fmt.Errorf("%s: egress_check_tailnet_peer: %w", path, err)
		}
	}
	for _, req := range []struct{ name, value string }{
		{"name", cfg.Name}, {"state_dir", cfg.StateDir}, {"repo_dir", cfg.RepoDir},
		{"staging_root", cfg.StagingRoot}, {"helper_socket", cfg.HelperSocket},
		{"ca_public_key", cfg.CAPublicKey}, {"host_key", cfg.HostKey}, {"host_cert", cfg.HostCert},
	} {
		if req.value == "" {
			return Config{}, fmt.Errorf("%s: %s is required", path, req.name)
		}
	}
	if len(cfg.Allowed) == 0 || slices.Contains(cfg.Allowed, "") {
		return Config{}, fmt.Errorf("%s: allowed must list at least one client node key, and no empty ones", path)
	}
	return cfg, nil
}

// TailcatKeyFile is where the runner's tailcat identity lives.
func (c Config) TailcatKeyFile() string { return filepath.Join(c.StateDir, "tailcat-key.json") }

// SubmitRequest asks for one run of Job against a snapshot already pushed to
// the runner. Submits that share a non-empty IdempotencyKey are one run.
type SubmitRequest struct {
	Job            job.Job `json:"job"`
	Repo           string  `json:"repo"`     // the repo key: the repo's root commit SHA
	Snapshot       string  `json:"snapshot"` // the snapshot commit's SHA
	IdempotencyKey string  `json:"idempotency_key,omitempty"`
}

// Runner runs jobs through a Backend and remembers them in a Store.
type Runner struct {
	cfg     Config
	backend Backend
	store   *Store
	log     *slog.Logger
	poll    time.Duration // how often a running job's status is checked

	egressReady atomic.Bool

	// submitMu makes an idempotency-key lookup and the new record it may
	// lead to one step, so concurrent duplicates find each other.
	submitMu sync.Mutex
	// runLocks holds a *sync.Mutex per run ID that serialises that run's
	// record updates: the store's temp file is named by run ID.
	runLocks sync.Map
	repoMu   sync.Mutex // serialises creating bare repos

	podMu sync.Mutex
	pods  map[netip.Addr]string // pod IP → run ID, for running runs

	// ctx outlives any one request: helper calls and run monitors use it.
	ctx      context.Context
	cancel   context.CancelFunc
	closeMu  sync.Mutex
	closed   bool
	monitors sync.WaitGroup
}

// New returns a runner. Its egress gate starts closed: Submit refuses until
// SetEgressReady(true).
func New(cfg Config, b Backend) *Runner {
	ctx, cancel := context.WithCancel(context.Background())
	return &Runner{
		cfg:     cfg,
		backend: b,
		store:   &Store{Dir: filepath.Join(cfg.StateDir, "runs")},
		log:     slog.Default(),
		poll:    time.Second,
		pods:    map[netip.Addr]string{},
		ctx:     ctx,
		cancel:  cancel,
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

// RunIDFor names the running run whose pod has address ip, or "".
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
}

// finish records how an active run ended. It reports false, writing nothing,
// if the run had already ended.
func (r *Runner) finish(runID string, o outcome) (bool, error) {
	return r.update(runID, func(rec *Record) bool {
		if !active(rec.State) {
			return false
		}
		rec.State, rec.Reason, rec.ExitCode = o.state, o.reason, o.exitCode
		if o.logPath != "" {
			rec.LogPath = o.logPath
		}
		rec.Finished = time.Now().UTC()
		return true
	})
}

// Submit starts a run, or returns the existing run for a repeated idempotency
// key. A run that fails to start keeps its record (Stopped, StartFailed), and
// Submit returns its ID along with the error.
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
	r.submitMu.Lock()
	prev, found, err := r.store.FindByIdempotencyKey(req.IdempotencyKey)
	if err == nil && !found {
		// Recorded before anything is started, so a crash from here on
		// leaves a record for Reconcile to clean up after.
		err = r.store.Put(rec)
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
	return rec.RunID, r.start(ctx, rec)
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
	return nil
}

// start stages the workspace and asks the backend for a sandbox.
func (r *Runner) start(ctx context.Context, rec Record) error {
	id := rec.RunID
	if _, err := r.prepareWorkspace(ctx, r.repoPath(rec.Repo), rec.Snapshot, id); err != nil {
		r.log.Error("prepare workspace", "run_id", id, "err", err)
		r.startFailed(id, false)
		return fmt.Errorf("failed to start: could not prepare the workspace (run %s)", id)
	}
	if cur, err := r.store.Get(id); err == nil && cur.State != Starting {
		r.cleanup(id, "") // cancelled while the workspace was staged
		return nil
	}
	// The runner's context, not the request's: a client that hangs up must
	// not abandon a sandbox half made.
	resp, err := r.backend.Create(r.ctx, helper.CreateRequest{RunID: id, Job: rec.Job})
	if err != nil {
		r.log.Error("create sandbox", "run_id", id, "err", err)
		r.startFailed(id, true)
		return fmt.Errorf("failed to start: the helper could not create the sandbox (run %s; details in the runner's log)", id)
	}
	running, err := r.update(id, func(cur *Record) bool {
		if cur.State != Starting {
			return false
		}
		cur.State, cur.PodIP = Running, resp.PodIP
		return true
	})
	if err != nil {
		// The sandbox exists but isn't recorded as running. Stop it; if that
		// fails too, the Starting record leads Reconcile to it.
		r.log.Error("record running run", "run_id", id, "err", err)
		if serr := r.backend.Stop(r.ctx, id); serr != nil {
			r.log.Error("stop unrecorded sandbox", "run_id", id, "err", serr)
		}
		return fmt.Errorf("failed to start: could not record the run (run %s)", id)
	}
	if !running {
		// Cancelled while the sandbox was being made: Cancel's Stop may have
		// reached the helper first, so stop again.
		if err := r.backend.Stop(r.ctx, id); err != nil {
			r.log.Error("stop sandbox of cancelled run", "run_id", id, "err", err)
			return nil
		}
		r.cleanup(id, "")
		return nil
	}
	r.registerPod(resp.PodIP, id)
	r.closeMu.Lock()
	defer r.closeMu.Unlock()
	if r.closed {
		return nil // shutting down; Reconcile stops it at the next start
	}
	r.monitors.Add(1)
	go r.monitor(id, resp.PodIP, rec.Job.TimeLimit)
	return nil
}

// startFailed records a run that never started and removes what it left.
func (r *Runner) startFailed(runID string, createCalled bool) {
	if createCalled {
		// A failed Create undoes itself, but not if the helper died part way.
		if err := r.backend.Stop(r.ctx, runID); err != nil {
			r.log.Error("clean up after failed create", "run_id", runID, "err", err)
		}
	}
	if _, err := r.finish(runID, outcome{state: Stopped, reason: "StartFailed", exitCode: -1}); err != nil {
		r.log.Error("record failed start", "run_id", runID, "err", err)
	}
	r.cleanup(runID, "")
}

// cleanup removes a finished run's staged workspace and forgets its pod.
func (r *Runner) cleanup(runID, podIP string) {
	if err := os.RemoveAll(r.stagingDir(runID)); err != nil {
		r.log.Error("remove staged workspace", "run_id", runID, "err", err)
	}
	r.unregisterPod(podIP, runID)
}

// monitor watches a running run until it exits, is lost, runs out of time or
// is cancelled, then stops its sandbox and records how it ended.
func (r *Runner) monitor(runID, podIP string, limit time.Duration) {
	defer r.monitors.Done()
	deadline := time.NewTimer(limit)
	defer deadline.Stop()
	tick := time.NewTicker(r.poll)
	defer tick.Stop()

	var end *outcome
	statusFailing := false
	for {
		select {
		case <-r.ctx.Done():
			return
		case <-deadline.C:
			if end == nil {
				end = &outcome{state: Exited, reason: "TimedOut", exitCode: -1}
			}
		case <-tick.C:
		}
		rec, err := r.store.Get(runID)
		if err != nil {
			r.log.Error("read run record", "run_id", runID, "err", err)
			continue
		}
		if !active(rec.State) {
			r.cleanup(runID, podIP) // cancelled
			return
		}
		if end == nil {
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
				if _, err := r.update(runID, func(cur *Record) bool {
					if cur.LogPath != "" {
						return false
					}
					cur.LogPath = st.LogPath
					return true
				}); err != nil {
					r.log.Error("record log path", "run_id", runID, "err", err)
				}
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
		if end == nil {
			continue
		}
		if err := r.backend.Stop(r.ctx, runID); err != nil {
			r.log.Error("stop sandbox; retrying", "run_id", runID, "reason", end.reason, "err", err)
			continue
		}
		if _, err := r.finish(runID, *end); err != nil {
			r.log.Error("record run end; retrying", "run_id", runID, "err", err)
			continue
		}
		r.cleanup(runID, podIP)
		return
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

// Cancel stops a run. Cancelling a run that has already ended does nothing.
func (r *Runner) Cancel(ctx context.Context, runID string) error {
	rec, err := r.getRun(runID)
	if err != nil {
		return err
	}
	if !active(rec.State) {
		return nil
	}
	if err := r.backend.Stop(r.ctx, runID); err != nil {
		r.log.Error("stop sandbox for cancel", "run_id", runID, "err", err)
		return fmt.Errorf("failed to cancel run %s: the helper could not stop it (details in the runner's log)", runID)
	}
	if _, err := r.finish(runID, outcome{state: Stopped, reason: "Cancelled", exitCode: -1}); err != nil {
		r.log.Error("record cancel", "run_id", runID, "err", err)
		return fmt.Errorf("run %s was stopped but the runner could not record it", runID)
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

// runGit runs git and returns its stdout; the error carries its stderr.
func runGit(ctx context.Context, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return stdout.Bytes(), nil
}
