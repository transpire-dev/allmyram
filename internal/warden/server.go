// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

//go:build linux

package warden

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"
	runtimeapi "k8s.io/cri-api/pkg/apis/runtime/v1"

	"allmyram.org/internal/cri"
	"allmyram.org/internal/jobslice"
	"allmyram.org/job"
)

const (
	// cleanupTimeout bounds undoing a failed Create, which runs even after the
	// request's context is cancelled.
	cleanupTimeout = 30 * time.Second
	// requestReadTimeout bounds reading a request; responseWriteTimeout bounds
	// writing the answer.
	requestReadTimeout   = 30 * time.Second
	responseWriteTimeout = 30 * time.Second
	// Accept retries a failing accept after a pause that starts here and
	// doubles up to the maximum.
	acceptBackoffMin = 5 * time.Millisecond
	acceptBackoffMax = time.Second
	// stopProbeTimeout bounds Stop's question to containerd of whether the
	// job's container started, leaving the rest of Stop's time to remove
	// the run.
	stopProbeTimeout = 5 * time.Second
)

// criAPI is what the server needs from containerd; *cri.Client provides it.
type criAPI interface {
	EnsureImage(ctx context.Context, ref string) error
	RunPod(ctx context.Context, cfg *runtimeapi.PodSandboxConfig, handler string) (string, error)
	StartContainer(ctx context.Context, podID string, cfg *runtimeapi.ContainerConfig, podCfg *runtimeapi.PodSandboxConfig) (string, error)
	PodIP(ctx context.Context, podID string) (string, error)
	PodsLabelled(ctx context.Context, labels map[string]string) ([]string, error)
	Pods(ctx context.Context) ([]cri.Pod, error)
	RemovePod(ctx context.Context, podID string) error
	ContainerStatus(ctx context.Context, podID, name string) (*runtimeapi.ContainerStatus, error)
	RuntimeType(ctx context.Context, handler string) (string, error)
	ExecSync(ctx context.Context, containerID string, cmd []string, timeout time.Duration) (exitCode int32, stdout, stderr []byte, err error)
}

// jobSlices is what the server needs from systemd: one slice per run,
// carrying the job's limits, that the run's pod sandbox goes in.
// *jobslice.Slices provides it.
type jobSlices interface {
	Start(ctx context.Context, runID string, l job.Limits) error
	Stop(ctx context.Context, runID string) error
	Name(runID string) string
	Dir(runID string) string
}

type server struct {
	cfg           ServerConfig
	cri           criAPI
	slices        jobSlices
	log           *slog.Logger
	createTimeout time.Duration
	// stopProbeTimeout bounds Stop's question to containerd of whether the
	// job's container started.
	stopProbeTimeout time.Duration
	readTimeout      time.Duration
	writeTimeout     time.Duration

	// mu guards runs, creating and operating.
	mu sync.Mutex
	// runs holds a lock per run, so Create and Stop of one run never
	// interleave and never wait on another run.
	runs map[string]*runLock
	// creating holds, per run, a cancel function for each Create in
	// progress. Stop cancels them; Status reports such a run as running.
	creating map[string]map[*int]context.CancelFunc
	// operating holds, per run, a cancel function for each Start,
	// Healthcheck or Dial in progress. Stop cancels them too, so it never
	// waits on one for the run's lock.
	operating map[string]map[*int]context.CancelFunc
	// registries is the set of registries images may come from.
	registries map[string]bool
	// driverVersionFile holds the loaded NVIDIA driver's version;
	// DriverVersionFile outside tests.
	driverVersionFile string
	// usageWarned holds the runs whose unreadable usage has been logged,
	// so a run polled every second logs it once. Guarded by mu.
	usageWarned map[string]bool
	// testHookCreateRegistered, if set, runs once a Create has registered
	// itself as in progress. Tests use it to land a Stop at that point.
	testHookCreateRegistered func(runID string)
	// bootTime reports when the host booted; tests replace it.
	bootTime func() (time.Time, error)
	// testHookPadsPlaced, if set, runs once a Create has moved the job's
	// pads into the workspace root. Tests use it to inspect them there.
	testHookPadsPlaced func()
	// connectPod connects to a pod's address and port, and probeConfinement
	// tries a connection the warden must be denied and returns its failure;
	// tests replace both. dialDrain is the constant of that name outside
	// tests.
	connectPod       func(ctx context.Context, addr string) (*net.TCPConn, error)
	probeConfinement func(ctx context.Context) error
	dialDrain        time.Duration
}

type runLock struct {
	mu   sync.Mutex
	refs int
}

// Serve answers requests on cfg.Socket until ctx is cancelled.
func Serve(ctx context.Context, cfg ServerConfig) error {
	if err := validateConfig(cfg); err != nil {
		return err
	}
	slices, err := jobslice.Open(ctx, cfg.JobSlice)
	if err != nil {
		return err
	}
	defer slices.Close()
	return serveCRI(ctx, cfg, slices)
}

// serveCRI connects to containerd and answers requests with slices for the
// runs' job slices.
func serveCRI(ctx context.Context, cfg ServerConfig, slices jobSlices) error {
	c, err := cri.New(cfg.CRISocket)
	if err != nil {
		return err
	}
	defer c.Close()
	return newServer(cfg, c, slices).serve(ctx)
}

// validateConfig refuses a configuration with a missing path, a root uid or
// gid (an absent field reads as 0), or a job_slice that is not a slice name.
func validateConfig(cfg ServerConfig) error {
	for _, f := range []struct{ name, v string }{
		{"socket", cfg.Socket}, {"cri_socket", cfg.CRISocket}, {"job_slice", cfg.JobSlice},
		{"staging_root", cfg.StagingRoot}, {"workspace_root", cfg.WorkspaceRoot}, {"log_root", cfg.LogRoot},
	} {
		if f.v == "" {
			return fmt.Errorf("warden: %s is not configured", f.name)
		}
	}
	for _, f := range []struct {
		name string
		v    int64
	}{
		{"allowed_uid", int64(cfg.AllowedUID)}, {"runner_uid", cfg.RunnerUID}, {"runner_gid", cfg.RunnerGID},
	} {
		if f.name == "allowed_uid" && cfg.InRunnerVM && f.v == 0 {
			continue
		}
		if f.v <= 0 {
			return fmt.Errorf("warden: %s must be set to a non-root id, got %d", f.name, f.v)
		}
	}
	for _, r := range cfg.Registries {
		if r == "" || strings.ContainsAny(r, "/ ") {
			return fmt.Errorf("warden: registries entry %q is not a registry host[:port]", r)
		}
	}
	if g := cfg.GPU; g != nil {
		for _, f := range []struct{ name, v string }{
			{"runtime_handler", g.RuntimeHandler}, {"cdi_device", g.CDIDevice}, {"driver", g.Driver},
		} {
			if f.v == "" {
				return fmt.Errorf("warden: gpu.%s is not configured", f.name)
			}
		}
		if g.RuntimeHandler == "runc" {
			return errors.New("warden: gpu.runtime_handler must be a gVisor handler, not runc")
		}
		if g.Driver != strings.TrimSpace(g.Driver) {
			return fmt.Errorf("warden: gpu.driver %q has spaces around it", g.Driver)
		}
	}
	if cfg.CreateTimeout < 0 {
		return fmt.Errorf("warden: create_timeout %v is negative", time.Duration(cfg.CreateTimeout))
	}
	if err := jobslice.ValidParent(cfg.JobSlice); err != nil {
		return fmt.Errorf("warden: job_slice: %w", err)
	}
	return nil
}

func newServer(cfg ServerConfig, api criAPI, slices jobSlices) *server {
	s := &server{
		cfg: cfg, cri: api, slices: slices, log: cfg.Logger,
		createTimeout: time.Duration(cfg.CreateTimeout),
		readTimeout:   requestReadTimeout,
		writeTimeout:  responseWriteTimeout,
		runs:          map[string]*runLock{},
		creating:      map[string]map[*int]context.CancelFunc{},
		operating:     map[string]map[*int]context.CancelFunc{},
		usageWarned:   map[string]bool{},

		driverVersionFile: DriverVersionFile,

		connectPod:       connectTCP,
		probeConfinement: connectToProxy,
		dialDrain:        dialDrain,
	}
	if s.log == nil {
		s.log = slog.Default()
	}
	s.bootTime = readBootTime
	if s.stopProbeTimeout == 0 {
		s.stopProbeTimeout = stopProbeTimeout
	}
	if s.createTimeout == 0 {
		s.createTimeout = DefaultCreateTimeout
	}
	registries := cfg.Registries
	if registries == nil {
		registries = defaultRegistries()
	}
	s.registries = map[string]bool{}
	for _, r := range registries {
		s.registries[normaliseRegistry(r)] = true
	}
	return s
}

func (s *server) serve(ctx context.Context) error {
	if s.cfg.InRunnerVM {
		s.removePodsFromBeforeBoot(ctx)
		s.sweepWorkspaces(ctx)
	}
	// After the sweep, which removes any entry that is not a run's.
	if err := installProbe(s.cfg.WorkspaceRoot, s.cfg.Probe); err != nil {
		return err
	}
	if len(s.cfg.Probe) == 0 {
		s.log.Warn("this warden was built without the probe; runs will report no figures for what a job left behind")
	}
	// A socket left by an earlier warden would make Listen fail.
	if fi, err := os.Lstat(s.cfg.Socket); err == nil && fi.Mode()&fs.ModeSocket != 0 {
		_ = os.Remove(s.cfg.Socket)
	}
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: s.cfg.Socket, Net: "unix"})
	if err != nil {
		return fmt.Errorf("warden: listen: %w", err)
	}
	// Anyone may connect; checkPeer then refuses every uid but AllowedUID.
	if err := os.Chmod(s.cfg.Socket, 0o666); err != nil {
		ln.Close()
		return fmt.Errorf("warden: %w", err)
	}
	stop := context.AfterFunc(ctx, func() { ln.Close() })
	defer stop()
	if s.cfg.Ready != nil {
		s.cfg.Ready()
	}
	return s.acceptLoop(ctx, ln)
}

// acceptor is the part of a listener acceptLoop uses.
type acceptor interface {
	AcceptUnix() (*net.UnixConn, error)
}

// acceptLoop handles connections until the listener closes or ctx ends,
// then waits for the handlers to finish.
func (s *server) acceptLoop(ctx context.Context, ln acceptor) error {
	var wg sync.WaitGroup
	defer wg.Wait()
	backoff := acceptBackoffMin
	for {
		conn, err := ln.AcceptUnix()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return nil
			}
			// Running out of file descriptors, say: wait and try again
			// rather than leave the runner with no warden.
			s.log.Warn("accept failed; retrying", "err", err, "after", backoff)
			select {
			case <-time.After(backoff):
			case <-ctx.Done():
				return nil
			}
			backoff = min(2*backoff, acceptBackoffMax)
			continue
		}
		backoff = acceptBackoffMin
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.handle(ctx, conn)
		}()
	}
}

func (s *server) handle(ctx context.Context, conn *net.UnixConn) {
	defer conn.Close()
	if err := checkPeer(conn, s.cfg.AllowedUID); err != nil {
		s.log.Warn("refused connection", "err", err)
		return
	}
	_ = conn.SetReadDeadline(time.Now().Add(s.readTimeout))
	var req request
	in := bufio.NewReader(conn)
	line, err := readRequestLine(in)
	if err == nil {
		err = json.Unmarshal(line, &req)
	}
	if err != nil {
		s.log.Warn("unreadable request", "err", err)
		return
	}
	_ = conn.SetReadDeadline(time.Time{})

	if req.count() != 1 {
		s.log.Warn("request names no single operation")
		return
	}
	// Before the goroutine below, which would read the stream away.
	if req.Dial != nil {
		s.dial(ctx, conn, in, *req.Dial)
		return
	}

	// The request's context ends when the runner hangs up: only a failed
	// read, EOF included, means the connection is gone.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		var b [64]byte
		for {
			if _, err := conn.Read(b[:]); err != nil {
				cancel()
				return
			}
		}
	}()

	var resp any
	switch {
	case req.Create != nil:
		resp = s.create(ctx, *req.Create)
	case req.Stop != nil:
		resp = s.stop(ctx, req.Stop.RunID)
	case req.Status != nil:
		resp = s.status(ctx, req.Status.RunID)
	case req.Start != nil:
		resp = s.start(ctx, *req.Start)
	case req.Healthcheck != nil:
		resp = s.healthcheck(ctx, *req.Healthcheck)
	case req.Probe != nil:
		resp = s.probe(ctx, *req.Probe)
	case req.Artifacts != nil:
		resp = s.artifacts(ctx, *req.Artifacts)
	case req.RemoveLogs != nil:
		resp = s.removeLogs(ctx, req.RemoveLogs.RunID)
	case req.DialCheck != nil:
		resp = s.dialCheck(ctx)
	}
	_ = conn.SetWriteDeadline(time.Now().Add(s.writeTimeout))
	if err := json.NewEncoder(conn).Encode(resp); err != nil {
		s.log.Warn("could not send response", "err", err)
	}
}

// lockRun takes runID's lock and returns the function that releases it.
func (s *server) lockRun(runID string) (unlock func()) {
	s.mu.Lock()
	l := s.runs[runID]
	if l == nil {
		l = &runLock{}
		s.runs[runID] = l
	}
	l.refs++
	s.mu.Unlock()
	l.mu.Lock()
	return func() {
		l.mu.Unlock()
		s.mu.Lock()
		if l.refs--; l.refs == 0 {
			delete(s.runs, runID)
		}
		s.mu.Unlock()
	}
}

// startCreating records a Create in progress for runID, cancellable by Stop.
func (s *server) startCreating(runID string, cancel context.CancelFunc) (done func()) {
	return s.register(s.creating, runID, cancel)
}

// startOperating records a Start, Healthcheck or Dial in progress for
// runID, cancellable by Stop.
func (s *server) startOperating(runID string, cancel context.CancelFunc) (done func()) {
	return s.register(s.operating, runID, cancel)
}

// register adds cancel to set under runID until done is called.
func (s *server) register(set map[string]map[*int]context.CancelFunc, runID string, cancel context.CancelFunc) (done func()) {
	key := new(int)
	s.mu.Lock()
	if set[runID] == nil {
		set[runID] = map[*int]context.CancelFunc{}
	}
	set[runID][key] = cancel
	s.mu.Unlock()
	return func() {
		s.mu.Lock()
		delete(set[runID], key)
		if len(set[runID]) == 0 {
			delete(set, runID)
		}
		s.mu.Unlock()
	}
}

func (s *server) isCreating(runID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.creating[runID]) > 0
}

// cancelInFlight cancels every operation on runID in progress that sets, of
// s.creating and s.operating, hold.
func (s *server) cancelInFlight(runID string, sets ...map[string]map[*int]context.CancelFunc) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, set := range sets {
		for _, cancel := range set[runID] {
			cancel()
		}
	}
}

// checkPeer refuses a connection unless the process at the other end runs as allowedUID.
func checkPeer(conn *net.UnixConn, allowedUID uint32) error {
	raw, err := conn.SyscallConn()
	if err != nil {
		return fmt.Errorf("warden: peer: %w", err)
	}
	var cred *unix.Ucred
	var credErr error
	if err := raw.Control(func(fd uintptr) {
		cred, credErr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
	}); err != nil {
		return fmt.Errorf("warden: peer: %w", err)
	}
	if credErr != nil {
		return fmt.Errorf("warden: peer credentials: %w", credErr)
	}
	if cred.Uid != allowedUID {
		return fmt.Errorf("warden: peer uid %d is not allowed (pid %d)", cred.Uid, cred.Pid)
	}
	return nil
}

func (s *server) create(ctx context.Context, r CreateRequest) CreateResponse {
	ip, err := s.doCreate(ctx, r)
	if err != nil {
		s.log.Warn("create failed", "run_id", r.RunID, "err", err)
		resp := CreateResponse{Error: err.Error()}
		var ref *refusal
		if errors.As(err, &ref) {
			resp.Detail = ref.detail
		}
		return resp
	}
	s.log.Info("created", "run_id", r.RunID, "pod_ip", ip)
	return CreateResponse{PodIP: ip}
}

func (s *server) doCreate(ctx context.Context, r CreateRequest) (ip string, err error) {
	if !runIDPattern.MatchString(r.RunID) {
		return "", fmt.Errorf("warden: run id %q is not of the form r-<16 hex digits>", r.RunID)
	}
	// Registered first, so a Stop arriving at any later point cancels this
	// Create.
	ctx, cancel := context.WithTimeout(ctx, s.createTimeout)
	defer cancel()
	defer s.startCreating(r.RunID, cancel)()
	if s.testHookCreateRegistered != nil {
		s.testHookCreateRegistered(r.RunID)
	}

	if err := validateContainerJob(r.Job); err != nil {
		return "", refuse(err.Error(), err)
	}
	// Before any pull: a GPU job this runner can't run is refused at once.
	handler, cdiDevice, err := s.runtimeFor(ctx, r.Job)
	if err != nil {
		return "", err
	}
	images := []string{r.Job.Image}
	for _, svc := range r.Job.Services {
		images = append(images, svc.Image)
	}
	for _, ref := range images {
		if err := checkRegistry(ref, s.registries); err != nil {
			return "", refuse(fmt.Sprintf("image %q is from registry %q, which this runner does not allow", ref, imageRegistry(ref)), err)
		}
	}

	// Pulling touches no run state, so it happens before the run's lock is
	// taken: a slow pull holds up nothing but this Create.
	for _, ref := range images {
		if err := s.cri.EnsureImage(ctx, ref); err != nil {
			if ctx.Err() != nil {
				return "", err // cancelled: nobody is waiting for a reason
			}
			return "", pullFailure(ref, err)
		}
	}

	defer s.lockRun(r.RunID)()
	if err := ctx.Err(); err != nil {
		return "", fmt.Errorf("warden: create cancelled: %w", err)
	}

	// Opened before the undo steps are deferred, so it is closed after they
	// have run.
	var pads *padMover
	if len(r.Job.Pads) > 0 && s.cfg.InRunnerVM {
		// Mac runners have no pads yet (the scratch pads design, "macOS"),
		// and their runner refuses jobs that ask for them before this.
		return "", errors.New("warden: scratch pads are not supported in the runner's VM")
	}
	if len(r.Job.Pads) > 0 {
		pads, err = openPadMover(s.cfg.StagingRoot, s.cfg.WorkspaceRoot, r.RunID)
		if err != nil {
			return "", err
		}
		defer pads.close()
	}

	// undo holds the steps that reverse what has been done so far, run in
	// reverse order if a later step fails.
	var undo []func(context.Context) error
	defer func() {
		if err == nil {
			return
		}
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
		defer cancel()
		for i := len(undo) - 1; i >= 0; i-- {
			if uerr := undo[i](cctx); uerr != nil {
				err = fmt.Errorf("%w (and undoing it: %v)", err, uerr)
			}
		}
	}()

	staging := filepath.Join(s.cfg.StagingRoot, r.RunID)
	workspace := filepath.Join(s.cfg.WorkspaceRoot, r.RunID)
	if s.cfg.InRunnerVM {
		if err := copyInWorkspace(ctx, s.cfg.StagingRoot, s.cfg.WorkspaceRoot, r.RunID, int(s.cfg.RunnerUID), int(s.cfg.RunnerGID)); err != nil {
			return "", fmt.Errorf("warden: copy workspace into place: %w", err)
		}
		undo = append(undo, func(context.Context) error { return removeWorkspace(s.cfg.WorkspaceRoot, r.RunID) })
	} else {
		if err := renameNoReplace(staging, workspace); err != nil {
			return "", fmt.Errorf("warden: move workspace into place: %w", err)
		}
		undo = append(undo, func(context.Context) error { return renameNoReplace(workspace, staging) })
	}
	// Each pad moves into the root on its own, so the mount source is an
	// entry directly in the warden-owned root that the runner cannot replace.
	for _, p := range r.Job.Pads {
		if err := pads.in(p.Name); err != nil {
			return "", fmt.Errorf("warden: move pad %q into place: %w", p.Name, err)
		}
		undo = append(undo, func(context.Context) error { return pads.out(p.Name) })
	}
	if s.testHookPadsPlaced != nil {
		s.testHookPadsPlaced()
	}
	if r.Artifacts {
		if err := s.placeArtifactsDir(r.RunID); err != nil {
			return "", err
		}
		undo = append(undo, func(context.Context) error { return s.unplaceArtifactsDir(r.RunID) })
	}
	if err := writeHostsFile(s.cfg.WorkspaceRoot, r.RunID, r.Job); err != nil {
		return "", err
	}
	undo = append(undo, func(context.Context) error { return removeHostsFile(s.cfg.WorkspaceRoot, r.RunID) })

	if err := os.MkdirAll(filepath.Join(s.cfg.LogRoot, r.RunID), 0o755); err != nil {
		return "", fmt.Errorf("warden: log dir: %w", err)
	}
	spec, err := s.podSpec(r.RunID, r.Job, cdiDevice)
	if err != nil {
		return "", err
	}
	// Registered before Start: a Start that fails, say while waiting for
	// systemd's answer, may have made the slice. Stopping an absent slice
	// succeeds.
	undo = append(undo, func(cctx context.Context) error { return s.slices.Stop(cctx, r.RunID) })
	if err := s.slices.Start(ctx, r.RunID, r.Job.Limits); err != nil {
		return "", err
	}

	// Registered before RunPod: a pod that failed half-way may still exist.
	undo = append(undo, func(cctx context.Context) error { return s.removePods(cctx, r.RunID) })
	podID, err := s.cri.RunPod(ctx, spec.Sandbox, handler)
	if err != nil {
		if ctx.Err() != nil {
			return "", err
		}
		return "", startFailure(err)
	}
	// The job's container needs its passwd and group before it starts, and the
	// probe needs the pod, so the spec is built again to mount them.
	undo = append(undo, func(context.Context) error { return removeAccountFiles(s.cfg.WorkspaceRoot, r.RunID) })
	if err := s.writeAccountFiles(ctx, r.RunID, podID, spec); err != nil {
		return "", err
	}
	if spec, err = s.podSpec(r.RunID, r.Job, cdiDevice); err != nil {
		return "", err
	}
	// Containers that wait for a service's health are left to Start, once
	// the runner has seen it healthy.
	for _, name := range r.Job.InitialStarts() {
		if _, err := s.cri.StartContainer(ctx, podID, spec.Container(name), spec.Sandbox); err != nil {
			if ctx.Err() != nil {
				return "", err
			}
			return "", startFailure(err)
		}
	}
	return s.cri.PodIP(ctx, podID)
}

// placeArtifactsDir puts the run's artifacts directory in the workspace
// root, at <WorkspaceRoot>/<runID>.artifacts. On a Linux host the runner
// staged it and it moves in, as the workspace does; in the runner's VM the
// warden makes it on the VM's own disk, owned by the job's uid, for the
// reason it copies the workspace there (see workspace_vm.go).
func (s *server) placeArtifactsDir(runID string) error {
	name := runID + job.ArtifactsStagingSuffix
	if !s.cfg.InRunnerVM {
		if err := renameNoReplace(filepath.Join(s.cfg.StagingRoot, name), filepath.Join(s.cfg.WorkspaceRoot, name)); err != nil {
			return fmt.Errorf("warden: move artifacts directory into place: %w", err)
		}
		return nil
	}
	root, err := os.OpenRoot(s.cfg.WorkspaceRoot)
	if err != nil {
		return fmt.Errorf("warden: make artifacts directory: %w", err)
	}
	defer root.Close()
	if err := root.Mkdir(name, 0o700); err != nil {
		return fmt.Errorf("warden: make artifacts directory: %w", err)
	}
	if err := root.Chown(name, int(s.cfg.RunnerUID), int(s.cfg.RunnerGID)); err != nil {
		if rerr := root.Remove(name); rerr != nil {
			err = fmt.Errorf("%w (and removing it: %v)", err, rerr)
		}
		return fmt.Errorf("warden: give the job its artifacts directory: %w", err)
	}
	return nil
}

// unplaceArtifactsDir undoes placeArtifactsDir for a Create that failed.
func (s *server) unplaceArtifactsDir(runID string) error {
	name := runID + job.ArtifactsStagingSuffix
	if s.cfg.InRunnerVM {
		return removeWorkspace(s.cfg.WorkspaceRoot, name)
	}
	return renameNoReplace(filepath.Join(s.cfg.WorkspaceRoot, name), filepath.Join(s.cfg.StagingRoot, name))
}

// podSpec builds the run's pod spec from the validated job, the run's job
// slice (its sandbox's cgroup parent) and the warden's own paths. Create
// and Start both build containers through it, so a container's config comes
// from nothing in a request but the job.
func (s *server) podSpec(runID string, j job.Job, cdiDevice string) (PodSpec, error) {
	parent := s.slices.Name(runID)
	logDir := filepath.Join(s.cfg.LogRoot, runID)
	return BuildPodSpec(runID, j, parent, s.cfg.WorkspaceRoot, logDir, cdiDevice, s.cfg.RunnerUID, s.cfg.RunnerGID)
}

// runPod returns the ID of the run's pod sandbox, or "" if it has none.
func (s *server) runPod(ctx context.Context, runID string) (string, error) {
	ids, err := s.cri.PodsLabelled(ctx, map[string]string{LabelRunID: runID})
	if err != nil {
		return "", err
	}
	switch len(ids) {
	case 0:
		return "", nil
	case 1:
		return ids[0], nil
	default:
		return "", fmt.Errorf("warden: %d pod sandboxes carry run id %s", len(ids), runID)
	}
}

// sandboxGone refuses an operation on a run whose pod is not there: never
// created, or already stopped.
func sandboxGone(runID string) error {
	return refuse(SandboxGoneDetail, fmt.Errorf("warden: run %s has no pod sandbox", runID))
}

func (s *server) start(ctx context.Context, r StartRequest) StartResponse {
	if err := s.doStart(ctx, r); err != nil {
		s.log.Warn("start failed", "run_id", r.RunID, "container", r.Container, "err", err)
		resp := StartResponse{Error: err.Error()}
		var ref *refusal
		if errors.As(err, &ref) {
			resp.Detail = ref.detail
		}
		return resp
	}
	s.log.Info("started", "run_id", r.RunID, "container", r.Container)
	return StartResponse{}
}

// doStart starts one container of the job, a service or the job's own, in
// the run's existing pod. It refuses a container that has already been
// created, so each starts at most once.
func (s *server) doStart(ctx context.Context, r StartRequest) error {
	if !runIDPattern.MatchString(r.RunID) {
		return fmt.Errorf("warden: run id %q is not of the form r-<16 hex digits>", r.RunID)
	}
	// Registered first, so a Stop arriving at any later point cancels this
	// Start; it gets as long as a Create would.
	ctx, cancel := context.WithTimeout(ctx, s.createTimeout)
	defer cancel()
	defer s.startOperating(r.RunID, cancel)()
	if err := validateContainerJob(r.Job); err != nil {
		return refuse(err.Error(), err)
	}
	image := ""
	if r.Container == job.MainContainer {
		image = r.Job.Image
	}
	for _, svc := range r.Job.Services {
		if svc.Name == r.Container {
			image = svc.Image
		}
	}
	if image == "" {
		detail := fmt.Sprintf("the job has no container %q", r.Container)
		return refuse(detail, errors.New("warden: "+detail))
	}
	// Create checked and pulled every image; the job given here is checked
	// again, since it is all Start goes by.
	if err := checkRegistry(image, s.registries); err != nil {
		return refuse(fmt.Sprintf("image %q is from registry %q, which this runner does not allow", image, imageRegistry(image)), err)
	}
	_, cdiDevice, err := s.runtimeFor(ctx, r.Job)
	if err != nil {
		return err
	}

	defer s.lockRun(r.RunID)()
	podID, err := s.runPod(ctx, r.RunID)
	if err != nil {
		return err
	}
	if podID == "" {
		return sandboxGone(r.RunID)
	}
	st, err := s.cri.ContainerStatus(ctx, podID, r.Container)
	if err != nil {
		return err
	}
	if st != nil {
		detail := fmt.Sprintf("container %q has already started", r.Container)
		return refuse(detail, errors.New("warden: "+detail))
	}
	spec, err := s.podSpec(r.RunID, r.Job, cdiDevice)
	if err != nil {
		return err
	}
	if _, err := s.cri.StartContainer(ctx, podID, spec.Container(r.Container), spec.Sandbox); err != nil {
		if ctx.Err() != nil {
			return err
		}
		return startFailure(err)
	}
	return nil
}

func (s *server) healthcheck(ctx context.Context, r HealthcheckRequest) HealthcheckResponse {
	resp, err := s.doHealthcheck(ctx, r)
	if err != nil {
		s.log.Warn("healthcheck failed to run", "run_id", r.RunID, "service", r.Service, "err", err)
		resp.Error = err.Error()
		var ref *refusal
		if errors.As(err, &ref) {
			resp.Detail = ref.detail
		}
	}
	return resp
}

// doHealthcheck runs the healthcheck the job declares for one service, once,
// in that service's running container. A check that ran and failed, or ran
// past its timeout, is a response that is not Healthy; an error means no
// check ran. Whenever the service is not healthy the response carries the
// end of its log, and every check that ran (or found the service exited)
// the run's usage so far.
func (s *server) doHealthcheck(ctx context.Context, r HealthcheckRequest) (resp HealthcheckResponse, err error) {
	if !runIDPattern.MatchString(r.RunID) {
		return resp, fmt.Errorf("warden: run id %q is not of the form r-<16 hex digits>", r.RunID)
	}
	// Registered first, so a Stop arriving at any later point cancels this
	// check. The check's own timeout bounds it otherwise.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer s.startOperating(r.RunID, cancel)()
	if err := validateContainerJob(r.Job); err != nil {
		return resp, refuse(err.Error(), err)
	}
	var check *job.Healthcheck
	found := false
	for _, svc := range r.Job.Services {
		if svc.Name == r.Service {
			check, found = svc.Healthcheck, true
		}
	}
	if !found {
		detail := fmt.Sprintf("the job has no service %q", r.Service)
		return resp, refuse(detail, errors.New("warden: "+detail))
	}
	if check == nil {
		detail := fmt.Sprintf("service %q has no healthcheck", r.Service)
		return resp, refuse(detail, errors.New("warden: "+detail))
	}

	defer s.lockRun(r.RunID)()
	podID, err := s.runPod(ctx, r.RunID)
	if err != nil {
		return resp, err
	}
	if podID == "" {
		return resp, sandboxGone(r.RunID)
	}
	st, err := s.cri.ContainerStatus(ctx, podID, r.Service)
	if err != nil {
		return resp, err
	}
	if st == nil {
		detail := fmt.Sprintf("service %q has not started", r.Service)
		return resp, refuse(detail, errors.New("warden: "+detail))
	}
	defer func() {
		if !resp.Healthy {
			resp.LogTail = s.serviceLogTail(r.RunID, r.Service)
		}
		if err == nil {
			resp.Usage = s.runUsage(r.RunID)
		}
	}()
	if st.State != runtimeapi.ContainerState_CONTAINER_RUNNING {
		resp.Exited = true
		return resp, nil
	}
	code, stdout, stderr, err := s.cri.ExecSync(ctx, st.Id, healthcheckArgv(*check), check.Timeout)
	switch {
	case err == nil:
		resp.Healthy = code == 0
		resp.Output = capText(append(stdout, stderr...), MaxReportBytes, false)
		return resp, nil
	case errors.Is(err, cri.ErrExecTimedOut):
		resp.Output = fmt.Sprintf("the healthcheck timed out after %v", check.Timeout)
		return resp, nil
	case ctx.Err() != nil:
		return resp, err
	}
	// A container that exited as the check began fails the exec too; that
	// is the service's exit, not a check that can't run.
	if st, serr := s.cri.ContainerStatus(ctx, podID, r.Service); serr == nil && st != nil && st.State != runtimeapi.ContainerState_CONTAINER_RUNNING {
		resp.Exited = true
		return resp, nil
	}
	if errors.Is(err, cri.ErrExecCannotRun) {
		return resp, refuse(fmt.Sprintf("service %q's healthcheck could not run in its image", r.Service), err)
	}
	return resp, err
}

// runUsage is the run's usage so far, or none if it can't be read: usage is
// a report, so failing to read it is warned about once per run and
// otherwise ignored.
func (s *server) runUsage(runID string) Usage {
	u, err := jobslice.ReadUsage(s.slices.Dir(runID))
	if err == nil {
		return Usage(u)
	}
	s.mu.Lock()
	first := !s.usageWarned[runID]
	s.usageWarned[runID] = true
	s.mu.Unlock()
	if first {
		s.log.Warn("usage unavailable; reporting none", "run_id", runID, "err", err)
	}
	return Usage{}
}

// serviceLogTail is the end of a service's log, or "" if it can't be read:
// the tail is a report and must not hide the check's result.
func (s *server) serviceLogTail(runID, service string) string {
	tail, err := logTail(filepath.Join(s.cfg.LogRoot, runID, service+".log"), MaxReportBytes)
	if err != nil {
		s.log.Warn("service log unreadable; reporting no tail", "run_id", runID, "service", service, "err", err)
	}
	return tail
}

// DriverVersionFile holds the loaded NVIDIA kernel module's version.
const DriverVersionFile = "/sys/module/nvidia/version"

// gvisorRuntimeType is containerd's runtime type for gVisor's shim.
const gvisorRuntimeType = "io.containerd.runsc.v1"

// runtimeFor picks the CRI handler for j and, for a GPU job, the CDI device to
// attach. A GPU job runs only on the driver the GPU setup was checked against:
// on another, nvproxy may misread the driver's ioctls, and a GPU sandbox that
// fails at boot is slow to fail and leaves a shim behind (experiment 19). The
// handler is written by hand for now, so containerd is asked that it really
// runs gVisor: NVIDIA's own containerd setup adds an "nvidia" handler that
// is runc.
func (s *server) runtimeFor(ctx context.Context, j job.Job) (handler, cdiDevice string, err error) {
	if !j.GPU {
		return RuntimeHandler, "", nil
	}
	g := s.cfg.GPU
	if g == nil {
		return "", "", refuse("this runner has no GPU", errors.New("warden: job asks for a GPU and none is configured"))
	}
	b, err := os.ReadFile(s.driverVersionFile)
	if err != nil {
		return "", "", refuse("this runner's GPU driver is not loaded", fmt.Errorf("warden: NVIDIA driver version: %w", err))
	}
	if live := strings.TrimSpace(string(b)); live != g.Driver {
		detail := fmt.Sprintf("this runner's GPU driver is %s, but its GPU setup was checked against %s; the runner's owner must check the GPU setup again", live, g.Driver)
		return "", "", refuse(detail, errors.New("warden: "+detail))
	}
	rt, err := s.cri.RuntimeType(ctx, g.RuntimeHandler)
	if err == nil && rt != gvisorRuntimeType {
		err = fmt.Errorf("warden: gpu.runtime_handler %q is runtime type %q, not %s", g.RuntimeHandler, rt, gvisorRuntimeType)
	}
	if err != nil {
		if ctx.Err() != nil {
			return "", "", err
		}
		return "", "", refuse("this runner's GPU handler does not run gVisor; the runner's owner must check the GPU setup again", err)
	}
	return g.RuntimeHandler, g.CDIDevice, nil
}

// refusal is a failure whose reason the client may see: detail says
// what went wrong without naming anything on the host.
type refusal struct {
	detail string
	err    error
}

func (e *refusal) Error() string { return e.err.Error() }
func (e *refusal) Unwrap() error { return e.err }

func refuse(detail string, err error) error { return &refusal{detail: detail, err: err} }

// The client sees a fixed sentence per failure class, never containerd's or
// runsc's own text, which names host paths in more forms than any filter
// would catch. The raw error still reaches the runner's log.

// startFailure is a refusal for a sandbox or container that would not start.
func startFailure(err error) error {
	return refuse("the job's sandbox failed to start (details in the runner's log)", err)
}

// pullFailure is a refusal for an image that could not be pulled. It adds
// the registry's short reason ("not found", "unauthorized") when the error
// ends with one that names nothing on the host.
func pullFailure(ref string, err error) error {
	detail := fmt.Sprintf("could not pull image %q", ref)
	if reason := shortReason(err.Error()); reason != "" {
		detail += ": " + reason
	}
	return refuse(detail, err)
}

// shortReason returns the last ": "-separated part of a containerd error if
// it is a short phrase with no path in it, and "" otherwise.
func shortReason(msg string) string {
	parts := strings.Split(msg, ": ")
	reason := strings.TrimSpace(parts[len(parts)-1])
	if len(parts) < 2 || reason == "" || len(reason) > 80 {
		return ""
	}
	for _, c := range reason {
		ok := c == ' ' || c == '_' || c == '-' || c == '\'' ||
			c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
		if !ok {
			return ""
		}
	}
	return reason
}

// renameNoReplace renames from to to, failing rather than replacing anything
// already at to.
func renameNoReplace(from, to string) error {
	if err := unix.Renameat2(unix.AT_FDCWD, from, unix.AT_FDCWD, to, unix.RENAME_NOREPLACE); err != nil {
		return &os.LinkError{Op: "rename", Old: from, New: to, Err: err}
	}
	return nil
}

func (s *server) stop(ctx context.Context, runID string) StopResponse {
	resp, err := s.doStop(ctx, runID)
	if err != nil {
		s.log.Warn("stop failed", "run_id", runID, "err", err)
		// resp holds whatever was learnt before the failure: a retried Stop
		// finds the pod and the slice gone and could not report them.
		resp.Error = err.Error()
		return resp
	}
	s.log.Info("stopped", "run_id", runID)
	return resp
}

// doStop cancels any Create or Start of the run still in progress, then
// removes whatever is left of the run; parts already gone are skipped. It
// reports whether the job's container started, as containerd saw it before
// the pods went, and the job slice's usage, read after the pods are gone
// and before the slice is stopped.
func (s *server) doStop(ctx context.Context, runID string) (StopResponse, error) {
	if !runIDPattern.MatchString(runID) {
		return StopResponse{}, fmt.Errorf("warden: run id %q is not of the form r-<16 hex digits>", runID)
	}
	s.cancelInFlight(runID, s.creating, s.operating)
	defer s.lockRun(runID)()
	s.mu.Lock()
	delete(s.usageWarned, runID)
	s.mu.Unlock()
	pods, err := s.cri.PodsLabelled(ctx, map[string]string{LabelRunID: runID})
	if err != nil {
		return StopResponse{}, err
	}
	// Under the run's lock no Create or Start of it is under way, so what
	// containerd says now is what the job's container came to.
	resp := StopResponse{JobStarted: s.jobStarted(ctx, runID, pods)}
	for _, id := range pods {
		if err = s.cri.RemovePod(ctx, id); err != nil {
			break
		}
	}
	// Again, for a Dial that came after the first time: it does not take the
	// run's lock, so it may have found a pod that is now gone. One that comes
	// later finds none.
	s.cancelInFlight(runID, s.operating)
	if err != nil {
		return resp, err
	}
	usage, err := s.stopRest(ctx, runID)
	resp.Usage = usage
	return resp, err
}

// jobStarted reports whether the job's own container started in any of the
// run's pods: it did only if CRI gives it a start time, whatever its state.
// One created whose start failed or was cancelled, one that exited with
// StartError, and one in a state CRI doesn't name have none. It is nil when
// there is no pod to look in, or containerd can't say within
// stopProbeTimeout; that is a report, so it neither fails the Stop nor
// takes the time the Stop needs to remove the pods.
func (s *server) jobStarted(ctx context.Context, runID string, pods []string) *bool {
	if len(pods) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, s.stopProbeTimeout)
	defer cancel()
	started := false
	for _, id := range pods {
		st, err := s.cri.ContainerStatus(ctx, id, mainName)
		if err != nil {
			s.log.Warn("could not tell whether the job's container started", "run_id", runID, "err", err)
			return nil
		}
		started = started || st != nil && st.StartedAt != 0
	}
	return &started
}

// stopRest removes what is left of a run once its pods are gone, and
// returns the job slice's usage, read before the slice stops (its directory
// goes with it).
func (s *server) stopRest(ctx context.Context, runID string) (Usage, error) {
	var usage Usage
	dir := s.slices.Dir(runID)
	if _, err := os.Lstat(dir); err == nil {
		// Usage is a report: failing to read it must not keep the run from
		// being torn down.
		if u, err := jobslice.ReadUsage(dir); err == nil {
			usage = Usage(u)
		} else {
			s.log.Warn("final usage unavailable; reporting none", "run_id", runID, "err", err)
		}
	}
	// Stopped whether or not its directory is there: stopping a slice
	// systemd doesn't have succeeds.
	if err := s.slices.Stop(ctx, runID); err != nil {
		return usage, err
	}
	if s.cfg.InRunnerVM {
		// Nothing reads a workspace after Stop, so the VM's copy goes. The
		// artifacts directory stays for the Artifacts operation.
		if err := removeWorkspace(s.cfg.WorkspaceRoot, runID); err != nil {
			return usage, fmt.Errorf("warden: remove workspace: %w", err)
		}
		return usage, errors.Join(removeHostsFile(s.cfg.WorkspaceRoot, runID), removeAccountFiles(s.cfg.WorkspaceRoot, runID))
	}
	// The workspace, the artifacts directory, the hosts and account files
	// and each pad go independently: one already gone must not strand the
	// others. The artifacts directory goes back to staging for the
	// Artifacts operation.
	workspace := filepath.Join(s.cfg.WorkspaceRoot, runID)
	staging := filepath.Join(s.cfg.StagingRoot, runID)
	artifacts := runID + job.ArtifactsStagingSuffix
	errs := []error{
		moveBackIfPresent(workspace, staging, "workspace"),
		moveBackIfPresent(filepath.Join(s.cfg.WorkspaceRoot, artifacts), filepath.Join(s.cfg.StagingRoot, artifacts), "artifacts directory"),
		removeHostsFile(s.cfg.WorkspaceRoot, runID), removeAccountFiles(s.cfg.WorkspaceRoot, runID),
	}
	entries, err := os.ReadDir(s.cfg.WorkspaceRoot)
	if err != nil {
		return usage, errors.Join(append(errs, fmt.Errorf("warden: list workspace root: %w", err))...)
	}
	var names []string
	for _, e := range entries {
		name, ok := strings.CutPrefix(e.Name(), runID+job.PadEntrySeparator)
		if ok && job.ValidPadName(name) {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return usage, errors.Join(errs...)
	}
	pads, err := openPadMover(s.cfg.StagingRoot, s.cfg.WorkspaceRoot, runID)
	if err != nil {
		return usage, errors.Join(append(errs, err)...)
	}
	defer pads.close()
	for _, name := range names {
		if err := pads.out(name); err != nil {
			errs = append(errs, fmt.Errorf("warden: move pad %s back: %w", name, err))
		}
	}
	return usage, errors.Join(errs...)
}

// padMover moves a run's pads between its staged pads directory,
// <stagingRoot>/<runID>.pads, and the workspace root. The runner owns the
// staged pads directory and could replace it with a symlink to any directory
// the warden can write, so it is opened once, refusing a symlink, and every
// move is relative to that open directory: no path the runner controls is
// resolved again.
type padMover struct {
	runID      string
	pads, root int // O_PATH directory fds
}

func openPadMover(stagingRoot, workspaceRoot, runID string) (*padMover, error) {
	pads, err := unix.Open(filepath.Join(stagingRoot, runID+job.PadsStagingSuffix),
		unix.O_PATH|unix.O_NOFOLLOW|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		// A symlink fails with ENOTDIR: O_NOFOLLOW with O_PATH opens the
		// link itself, which O_DIRECTORY then refuses.
		return nil, fmt.Errorf("warden: open the run's staged pads directory (it must be a real directory): %w", err)
	}
	root, err := unix.Open(workspaceRoot, unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		unix.Close(pads)
		return nil, fmt.Errorf("warden: open workspace root: %w", err)
	}
	return &padMover{runID: runID, pads: pads, root: root}, nil
}

// in moves pad name from the staged pads directory into the workspace root.
func (m *padMover) in(name string) error {
	return m.rename(m.pads, name, m.root, m.runID+job.PadEntrySeparator+name)
}

// out moves pad name from the workspace root back to the staged pads
// directory.
func (m *padMover) out(name string) error {
	return m.rename(m.root, m.runID+job.PadEntrySeparator+name, m.pads, name)
}

func (m *padMover) rename(fromDir int, from string, toDir int, to string) error {
	if err := unix.Renameat2(fromDir, from, toDir, to, unix.RENAME_NOREPLACE); err != nil {
		return &os.LinkError{Op: "rename", Old: from, New: to, Err: err}
	}
	return nil
}

func (m *padMover) close() {
	unix.Close(m.pads)
	unix.Close(m.root)
}

// moveBackIfPresent moves from back to staging unless it is already gone.
func moveBackIfPresent(from, to, what string) error {
	if _, err := os.Lstat(from); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err := renameNoReplace(from, to); err != nil {
		return fmt.Errorf("warden: move %s back: %w", what, err)
	}
	return nil
}

// removePods stops and removes every pod sandbox labelled with runID.
func (s *server) removePods(ctx context.Context, runID string) error {
	ids, err := s.cri.PodsLabelled(ctx, map[string]string{LabelRunID: runID})
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := s.cri.RemovePod(ctx, id); err != nil {
			return err
		}
	}
	return nil
}

func (s *server) status(ctx context.Context, runID string) StatusResponse {
	resp, err := s.doStatus(ctx, runID)
	if err != nil {
		return StatusResponse{State: StateUnknown, Error: err.Error()}
	}
	return resp
}

// doStatus reports a run as running while a Create for it is in progress or
// its pod exists without an exited main container; unknown when there is
// neither a Create nor a pod. While the pod waits for its main container to
// be started, LogPath is empty: the log doesn't exist yet.
func (s *server) doStatus(ctx context.Context, runID string) (StatusResponse, error) {
	if !runIDPattern.MatchString(runID) {
		return StatusResponse{}, fmt.Errorf("warden: run id %q is not of the form r-<16 hex digits>", runID)
	}
	logPath := filepath.Join(s.cfg.LogRoot, runID, mainName+".log")
	if s.isCreating(runID) {
		return StatusResponse{State: StateRunning, LogPath: logPath}, nil
	}
	podID, err := s.runPod(ctx, runID)
	if err != nil {
		return StatusResponse{}, err
	}
	if podID == "" {
		return StatusResponse{State: StateUnknown}, nil
	}
	st, err := s.cri.ContainerStatus(ctx, podID, mainName)
	if err != nil {
		return StatusResponse{}, err
	}
	resp := StatusResponse{State: StateRunning}
	if st != nil {
		resp.LogPath = logPath
		switch st.State {
		case runtimeapi.ContainerState_CONTAINER_CREATED, runtimeapi.ContainerState_CONTAINER_RUNNING:
		case runtimeapi.ContainerState_CONTAINER_EXITED:
			resp.State = StateExited
			resp.ExitCode = int(st.ExitCode)
			resp.Reason = st.Reason
		default:
			resp.State = StateUnknown
		}
	}
	// Usage is a report, not the run's state: an unreadable file must not
	// hide a job's exit.
	resp.Usage = s.runUsage(runID)
	return resp, nil
}

// defaultRegistries is the registry allowlist when the config names none.
func defaultRegistries() []string {
	return []string{"docker.io", "ghcr.io", "gcr.io", "quay.io", "registry.k8s.io", "us-docker.pkg.dev"}
}

// checkRegistry refuses an image whose registry is not in allowed.
// containerd pulls as root from the host's network, so which registries
// may be reached is the owner's policy, never the job's.
//
// Create checks every reference here before EnsureImage looks in the local
// store or pulls, so a cached image named for an unlisted registry is refused
// too. A reference with no registry part, such as a local image ID
// "sha256:<id>", reads as docker.io and so passes whenever docker.io is
// listed; EnsureImage then finds it locally and never pulls. So while
// docker.io is listed, any image the host already holds is usable by its ID,
// whichever registry it came from.
func checkRegistry(ref string, allowed map[string]bool) error {
	if reg := imageRegistry(ref); !allowed[reg] {
		return fmt.Errorf("warden: image %q: registry %q is not in this warden's registries list", ref, reg)
	}
	return nil
}

// imageRegistry returns an image reference's registry, port included,
// following Docker's rule: the first path component names a registry only
// if it is "localhost" or contains '.', ':' or an uppercase letter;
// otherwise the image is on Docker Hub.
func imageRegistry(ref string) string {
	if i := strings.IndexByte(ref, '/'); i >= 0 {
		first := ref[:i]
		if first == "localhost" || strings.ContainsAny(first, ".:") || strings.ToLower(first) != first {
			return normaliseRegistry(first)
		}
	}
	return "docker.io"
}

// normaliseRegistry lowercases a registry name and folds Docker Hub's
// legacy name into docker.io.
func normaliseRegistry(r string) string {
	r = strings.ToLower(r)
	if r == "index.docker.io" {
		return "docker.io"
	}
	return r
}
