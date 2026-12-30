// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

//go:build linux

package warden

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/unix"
	"google.golang.org/protobuf/proto"
	runtimeapi "k8s.io/cri-api/pkg/apis/runtime/v1"

	"allmyram.org/internal/cri"
	"allmyram.org/internal/jobslice"
	"allmyram.org/job"
)

// socketPair returns the two ends of a connected unix socket pair.
func socketPair(t *testing.T) (*net.UnixConn, *net.UnixConn) {
	t.Helper()
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	conns := make([]*net.UnixConn, 2)
	for i, fd := range fds {
		f := os.NewFile(uintptr(fd), "socketpair")
		c, err := net.FileConn(f)
		f.Close()
		if err != nil {
			t.Fatal(err)
		}
		conns[i] = c.(*net.UnixConn)
		t.Cleanup(func() { c.Close() })
	}
	return conns[0], conns[1]
}

func TestPeerUIDRefused(t *testing.T) {
	a, _ := socketPair(t)
	me := uint32(os.Getuid())
	if err := checkPeer(a, me); err != nil {
		t.Errorf("own uid refused: %v", err)
	}
	err := checkPeer(a, me+1)
	if err == nil || !strings.Contains(err.Error(), "not allowed") {
		t.Errorf("other uid: err = %v, want a refusal", err)
	}
}

// startServer runs Serve against a CRI socket that does not exist, so any
// request that got as far as calling CRI would fail with a dial error.
// logBuffer collects the server's log lines; handlers log from their own goroutines.
type logBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *logBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *logBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// testGPU is a complete gpu section for a runner on driver 620.70.06.
func testGPU() *GPUConfig {
	return &GPUConfig{RuntimeHandler: "runsc-gpu", CDIDevice: "nvidia.com/gpu=all", Driver: "620.70.06"}
}

// testConfig returns a config over fresh temp dirs, with CRISocket pointing
// at a path that does not exist, and the buffer its log goes to.
func testConfig(t *testing.T) (ServerConfig, *logBuffer) {
	t.Helper()
	dir := t.TempDir()
	logs := &logBuffer{}
	cfg := ServerConfig{
		Socket:        filepath.Join(dir, "warden.sock"),
		CRISocket:     filepath.Join(dir, "no-such-containerd.sock"),
		JobSlice:      "allmyram-jobs.slice",
		StagingRoot:   filepath.Join(dir, "staging"),
		WorkspaceRoot: filepath.Join(dir, "workspaces"),
		LogRoot:       filepath.Join(dir, "logs"),
		AllowedUID:    uint32(os.Getuid()),
		RunnerUID:     int64(os.Getuid()),
		RunnerGID:     int64(os.Getgid()),
		Logger:        slog.New(slog.NewTextHandler(logs, nil)),
	}
	for _, d := range []string{cfg.StagingRoot, cfg.WorkspaceRoot, cfg.LogRoot} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return cfg, logs
}

// dirSlices stands in for systemd's job slices as the fake CRI stands in
// for containerd: a run's slice is a directory under the test config's temp
// dir, which Start makes and Stop removes, and every call is recorded in
// order. startErr, if set, fails Start after the directory is made, as a
// Start does whose wait for systemd fails once systemd has made the slice.
type dirSlices struct {
	parent, root string
	startErr     error

	mu    sync.Mutex
	calls []string
}

// newDirSlices returns the slices of cfg's runs. Every dirSlices of one
// config puts a run's slice in the same directory.
func newDirSlices(cfg ServerConfig) *dirSlices {
	return &dirSlices{parent: cfg.JobSlice, root: filepath.Join(filepath.Dir(cfg.Socket), "slices")}
}

func (d *dirSlices) Name(runID string) string { return jobslice.Name(d.parent, runID) }

func (d *dirSlices) Dir(runID string) string { return filepath.Join(d.root, d.Name(runID)) }

func (d *dirSlices) Start(_ context.Context, runID string, _ job.Limits) error {
	d.record("start " + runID)
	if err := os.MkdirAll(d.Dir(runID), 0o755); err != nil {
		return err
	}
	return d.startErr
}

func (d *dirSlices) Stop(_ context.Context, runID string) error {
	d.record("stop " + runID)
	return os.RemoveAll(d.Dir(runID))
}

func (d *dirSlices) record(call string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls = append(d.calls, call)
}

func (d *dirSlices) recorded() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.calls)
}

// withSlices is a startFakeServer tweak that gives the server ds.
func withSlices(ds *dirSlices) func(*server) {
	return func(s *server) { s.slices = ds }
}

// startServer runs the warden on a test config with a real CRI client, so
// any request that got as far as calling CRI would fail with a dial error.
// Serve itself would also connect to systemd; dirSlices stands in for it.
func startServer(t *testing.T) (Client, ServerConfig, *logBuffer) {
	t.Helper()
	cfg, logs := testConfig(t)
	runServer(t, &cfg, func(ctx context.Context) error { return serveCRI(ctx, cfg, newDirSlices(cfg)) })
	return Client{Socket: cfg.Socket}, cfg, logs
}

// runServer runs serve until the test ends and returns once its socket
// accepts connections. The socket's file appears when it is bound, before
// it listens, so a client that dials as soon as it sees the file can be
// refused; Ready, which serve calls once it listens, is what is waited
// for. runServer sets cfg.Ready before it calls serve, keeping and calling
// first any Ready cfg already has, so serve must take its config from *cfg
// when it is called.
func runServer(t *testing.T, cfg *ServerConfig, serve func(context.Context) error) {
	t.Helper()
	listening := make(chan struct{})
	var once sync.Once
	ready := cfg.Ready
	cfg.Ready = func() {
		if ready != nil {
			ready()
		}
		once.Do(func() { close(listening) })
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- serve(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Serve: %v", err)
		}
	})
	select {
	case <-listening:
	case err := <-done:
		done <- err // for the cleanup, which reports it
		t.Fatal("Serve returned before it listened")
	case <-time.After(5 * time.Second):
		t.Fatal("the warden never listened")
	}
}

// Ready must come only once a client can connect: systemd starts the runner
// on it.
func TestReadyCalledOnceListening(t *testing.T) {
	cfg, _ := testConfig(t)
	ready := make(chan error, 2)
	cfg.Ready = func() {
		fi, err := os.Stat(cfg.Socket)
		if err == nil && fi.Mode().Perm() != 0o666 {
			err = errors.New("socket mode " + fi.Mode().Perm().String() + ", want 0666")
		}
		if err == nil {
			var c net.Conn
			if c, err = net.Dial("unix", cfg.Socket); err == nil {
				c.Close()
			}
		}
		ready <- err
	}
	runServer(t, &cfg, func(ctx context.Context) error { return serveCRI(ctx, cfg, newDirSlices(cfg)) })
	select {
	case err := <-ready:
		if err != nil {
			t.Fatalf("Ready came before the socket was usable: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Ready was never called")
	}
	select {
	case <-ready:
		t.Fatal("Ready was called twice")
	case <-time.After(50 * time.Millisecond):
	}
}

func TestRequestValidation(t *testing.T) {
	client, cfg, logs := startServer(t)
	good := job.Job{Image: "docker.io/library/alpine:3.20", Command: []string{"true"},
		Limits: job.Limits{MemoryBytes: 256 << 20, CPUMillis: 1000, Pids: 512}}
	const run = "r-0123456789abcdef"
	if err := os.Mkdir(filepath.Join(cfg.StagingRoot, run), 0o755); err != nil {
		t.Fatal(err)
	}
	withImage := func(ref string) job.Job { j := good; j.Image = ref; return j }
	withServiceImage := func(ref string) job.Job {
		j := good
		j.Services = []job.Service{{Name: "db", Image: ref}}
		return j
	}
	noCPU := good
	noCPU.Limits.CPUMillis = 0

	cases := []struct {
		name string
		req  CreateRequest
		want string
	}{
		{"bad run id", CreateRequest{RunID: "r-XYZ", Job: good}, "not of the form"},
		{"path in run id", CreateRequest{RunID: "../r-0123456789abcdef", Job: good}, "not of the form"},
		{"invalid job", CreateRequest{RunID: run, Job: noCPU}, "limits must all be positive"},
		{"localhost registry", CreateRequest{RunID: run, Job: withImage("localhost:5000/x:1")}, `registry "localhost:5000" is not in`},
		{"lan registry", CreateRequest{RunID: run, Job: withImage("10.1.2.3/x:1")}, `registry "10.1.2.3" is not in`},
		{"service from unlisted registry", CreateRequest{RunID: run, Job: withServiceImage("registry.example.com/db:1")}, `registry "registry.example.com" is not in`},
	}
	ctx := context.Background()
	for _, c := range cases {
		_, err := client.Create(ctx, c.req)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want one containing %q", c.name, err, c.want)
		}
	}
	if _, err := os.Stat(filepath.Join(cfg.StagingRoot, run)); err != nil {
		t.Errorf("a refused request moved the staged workspace: %v", err)
	}
	if _, err := client.Stop(ctx, "r-../../etc"); err == nil || !strings.Contains(err.Error(), "not of the form") {
		t.Errorf("Stop with a bad run id: err = %v", err)
	}
	if _, err := client.Status(ctx, "r-../../etc"); err == nil || !strings.Contains(err.Error(), "not of the form") {
		t.Errorf("Status with a bad run id: err = %v", err)
	}
	// Each refused Create and Stop is logged once, and nothing reached CRI.
	got := logs.String()
	if n := strings.Count(got, "create failed"); n != len(cases) {
		t.Errorf("%d 'create failed' log lines, want %d:\n%s", n, len(cases), got)
	}
	if n := strings.Count(got, "stop failed"); n != 1 {
		t.Errorf("%d 'stop failed' log lines, want 1:\n%s", n, got)
	}
	if strings.Contains(got, "no-such-containerd.sock") {
		t.Errorf("a refused request reached CRI:\n%s", got)
	}
}

func TestImageRegistry(t *testing.T) {
	cases := map[string]string{
		"alpine":                             "docker.io",
		"alpine:3.20":                        "docker.io",
		"library/alpine:3.20":                "docker.io",
		"docker.io/library/alpine:3.20":      "docker.io",
		"index.docker.io/library/alpine:3.2": "docker.io",
		"INDEX.DOCKER.IO/library/alpine":     "docker.io",
		"ghcr.io/owner/img@sha256:abcd":      "ghcr.io",
		"localhost/img":                      "localhost",
		"localhost:5000/img":                 "localhost:5000",
		"registry.lan:5000/a/b:1":            "registry.lan:5000",
		"10.0.0.5:5000/img":                  "10.0.0.5:5000",
		"[fd00::1]:5000/img":                 "[fd00::1]:5000",
		"Upper/img":                          "upper",
	}
	for ref, want := range cases {
		if got := imageRegistry(ref); got != want {
			t.Errorf("imageRegistry(%q) = %q, want %q", ref, got, want)
		}
	}
}

func TestRegistryAllowlist(t *testing.T) {
	defaults := newServer(ServerConfig{}, nil, nil).registries
	for _, ref := range []string{
		"alpine:3.20", "index.docker.io/library/alpine:3.20", "ghcr.io/o/i:1", "gcr.io/p/i:1",
		"quay.io/o/i:1", "registry.k8s.io/pause:3.10",
		"us-docker.pkg.dev/spanner-omni/images/spanner-omni:2026.r1-beta",
	} {
		if err := checkRegistry(ref, defaults); err != nil {
			t.Errorf("default list refused %s: %v", ref, err)
		}
	}
	for _, ref := range []string{"localhost:5000/x", "localhost/x", "registry.example.com/x", "10.0.0.5/x", "mcr.microsoft.com/x", "europe-docker.pkg.dev/p/r/i:1"} {
		if err := checkRegistry(ref, defaults); err == nil {
			t.Errorf("default list allowed %s", ref)
		}
	}
	if len(newServer(ServerConfig{Registries: []string{}}, nil, nil).registries) != 0 {
		t.Error("an empty registries list is not empty")
	}

	// Through the server: an owner list naming localhost:5000 allows it for
	// the job and its services, and refuses Docker Hub, which it omits.
	cfg, _ := testConfig(t)
	cfg.Registries = []string{"localhost:5000", "Index.Docker.IO"}
	client := startFakeServer(t, cfg, newFakeCRI(false), nil)
	withServiceImage := func(ref string) job.Job {
		j := simpleJob()
		j.Image = "localhost:5000/main:1"
		j.Services = []job.Service{{Name: "db", Image: ref}}
		return j
	}
	ctx := context.Background()
	_, err := client.Create(ctx, CreateRequest{RunID: stageRun(t, cfg), Job: withServiceImage("localhost:5000/db:1")})
	if err == nil || strings.Contains(err.Error(), "registries list") {
		t.Errorf("listed registry: err = %v, want it past the registry check", err)
	}
	_, err = client.Create(ctx, CreateRequest{RunID: stageRun(t, cfg), Job: withServiceImage("alpine:3.20")})
	if err != nil && strings.Contains(err.Error(), "registries list") {
		t.Errorf("docker.io listed as index.docker.io was refused: %v", err)
	}
	_, err = client.Create(ctx, CreateRequest{RunID: stageRun(t, cfg), Job: withServiceImage("ghcr.io/o/db:1")})
	if err == nil || !strings.Contains(err.Error(), `registry "ghcr.io" is not in`) {
		t.Errorf("unlisted service registry: err = %v", err)
	}
	j := simpleJob()
	j.Image = "ghcr.io/o/main:1"
	_, err = client.Create(ctx, CreateRequest{RunID: stageRun(t, cfg), Job: j})
	if err == nil || !strings.Contains(err.Error(), `registry "ghcr.io" is not in`) {
		t.Errorf("unlisted main registry: err = %v", err)
	}
}

func TestParseConfig(t *testing.T) {
	const base = `"socket": "/s"`
	cfg, err := ParseConfig([]byte(`{` + base + `, "registries": ["ghcr.io"]}`))
	if err != nil || cfg.Socket != "/s" || len(cfg.Registries) != 1 || cfg.Registries[0] != "ghcr.io" {
		t.Errorf("valid config: cfg = %+v, err = %v", cfg, err)
	}
	cfg, err = ParseConfig([]byte(`{` + base + `}`))
	if err != nil || cfg.Registries != nil {
		t.Errorf("absent registries: cfg.Registries = %v, err = %v; want nil so the defaults apply", cfg.Registries, err)
	}
	cfg, err = ParseConfig([]byte(`{` + base + `, "registries": []}`))
	if err != nil || cfg.Registries == nil || len(cfg.Registries) != 0 {
		t.Errorf("empty registries: cfg.Registries = %#v, err = %v; want an empty non-nil list", cfg.Registries, err)
	}
	// encoding/json reads null as absent, which would silently give the
	// default registries to an owner who meant to restrict them.
	// encoding/json matches keys case-insensitively, so the refusal must too.
	for _, key := range []string{"registries", "Registries", "REGISTRIES"} {
		if _, err = ParseConfig([]byte(`{` + base + `, "` + key + `": null}`)); err == nil || !strings.Contains(err.Error(), "registries") {
			t.Errorf("null %s: err = %v, want a refusal naming registries", key, err)
		}
	}
	if _, err = ParseConfig([]byte(`{` + base + `, "nope": 1}`)); err == nil {
		t.Error("an unknown field was accepted")
	}
	cfg, err = ParseConfig([]byte(`{` + base + `, "gpu": {"runtime_handler": "runsc-gpu", "cdi_device": "nvidia.com/gpu=all", "driver": "620.70.06"}}`))
	want := GPUConfig{RuntimeHandler: "runsc-gpu", CDIDevice: "nvidia.com/gpu=all", Driver: "620.70.06"}
	if err != nil || cfg.GPU == nil || *cfg.GPU != want {
		t.Errorf("gpu section: cfg.GPU = %+v, err = %v; want %+v", cfg.GPU, err, want)
	}
}

func TestValidateConfig(t *testing.T) {
	base, _ := testConfig(t)
	if err := validateConfig(base); err != nil {
		t.Fatalf("test config refused: %v", err)
	}
	cases := []struct {
		name   string
		mutate func(*ServerConfig)
		want   string
	}{
		{"no socket", func(c *ServerConfig) { c.Socket = "" }, "socket is not configured"},
		{"no log root", func(c *ServerConfig) { c.LogRoot = "" }, "log_root is not configured"},
		{"no job slice", func(c *ServerConfig) { c.JobSlice = "" }, "job_slice is not configured"},
		{"job slice not a slice name", func(c *ServerConfig) { c.JobSlice = "x" }, `job_slice: jobslice: parent "x" is not a slice name`},
		{"root allowed uid", func(c *ServerConfig) { c.AllowedUID = 0 }, "allowed_uid"},
		{"root runner uid", func(c *ServerConfig) { c.RunnerUID = 0 }, "runner_uid"},
		{"root runner gid", func(c *ServerConfig) { c.RunnerGID = 0 }, "runner_gid"},
		{"negative runner uid", func(c *ServerConfig) { c.RunnerUID = -1 }, "runner_uid"},
		{"negative create timeout", func(c *ServerConfig) { c.CreateTimeout = -1 }, "create_timeout"},
		{"empty registry", func(c *ServerConfig) { c.Registries = []string{"docker.io", ""} }, "registries entry"},
		{"registry with a path", func(c *ServerConfig) { c.Registries = []string{"ghcr.io/owner"} }, "registries entry"},
		{"gpu without a handler", func(c *ServerConfig) { c.GPU = testGPU(); c.GPU.RuntimeHandler = "" }, "gpu.runtime_handler"},
		{"gpu without a CDI device", func(c *ServerConfig) { c.GPU = testGPU(); c.GPU.CDIDevice = "" }, "gpu.cdi_device"},
		{"gpu without a driver", func(c *ServerConfig) { c.GPU = testGPU(); c.GPU.Driver = "" }, "gpu.driver"},
		{"gpu on runc", func(c *ServerConfig) { c.GPU = testGPU(); c.GPU.RuntimeHandler = "runc" }, "not runc"},
		{"gpu driver with spaces", func(c *ServerConfig) { c.GPU = testGPU(); c.GPU.Driver = "620.70.06 " }, "gpu.driver"},
	}
	for _, c := range cases {
		cfg := base
		c.mutate(&cfg)
		if err := validateConfig(cfg); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want one containing %q", c.name, err, c.want)
		}
	}
	withGPU := base
	withGPU.GPU = testGPU()
	if err := validateConfig(withGPU); err != nil {
		t.Errorf("complete gpu section refused: %v", err)
	}
	// Inside the runner's VM the one caller is Lima's guest agent, root.
	vm := base
	vm.InRunnerVM, vm.AllowedUID = true, 0
	if err := validateConfig(vm); err != nil {
		t.Errorf("allowed_uid 0 refused in the runner's VM: %v", err)
	}
	vm.RunnerUID = 0
	if err := validateConfig(vm); err == nil || !strings.Contains(err.Error(), "runner_uid") {
		t.Errorf("runner_uid 0 in the runner's VM: err = %v", err)
	}
	vm.RunnerUID, vm.RunnerGID = base.RunnerUID, 0
	if err := validateConfig(vm); err == nil || !strings.Contains(err.Error(), "runner_gid") {
		t.Errorf("runner_gid 0 in the runner's VM: err = %v", err)
	}
	// Serve refuses before listening.
	bad := base
	bad.RunnerUID = 0
	if err := Serve(context.Background(), bad); err == nil || !strings.Contains(err.Error(), "runner_uid") {
		t.Errorf("Serve with runner_uid 0: err = %v", err)
	}
	if _, err := os.Stat(bad.Socket); err == nil {
		t.Error("Serve listened despite a bad config")
	}
}

func TestConfigCreateTimeoutJSON(t *testing.T) {
	var cfg ServerConfig
	if err := json.Unmarshal([]byte(`{"create_timeout":"90s"}`), &cfg); err != nil {
		t.Fatal(err)
	}
	if time.Duration(cfg.CreateTimeout) != 90*time.Second {
		t.Errorf("create_timeout = %v, want 90s", time.Duration(cfg.CreateTimeout))
	}
	if newServer(ServerConfig{}, nil, nil).createTimeout != DefaultCreateTimeout {
		t.Error("an unset create_timeout does not default")
	}
}

// fakeCRI stands in for containerd. With blockPulls, EnsureImage reports on
// pullStarted, waits for its context to end, and reports on pullEnded.
type fakeCRI struct {
	blockPulls bool
	pullErr    error // what EnsureImage returns when it doesn't block
	// pods is what PodsLabelled finds, and mainStatus what ContainerStatus
	// reports for each.
	pods       []string
	mainStatus *runtimeapi.ContainerStatus
	// sandboxes, if set, are the pod sandboxes Pods lists, PodsLabelled
	// finds by label instead of pods, and RemovePod removes; removed records
	// what RemovePod removed. listErr, if set, fails Pods and PodsLabelled.
	sandboxMu   sync.Mutex
	sandboxes   []cri.Pod
	removed     []string
	listErr     error
	runPods     atomic.Int32 // RunPod calls
	pullStarted chan struct{}
	pullEnded   chan error
	// runtimeTypes is what RuntimeType reports per handler; absent ones
	// are unknown to the fake containerd.
	runtimeTypes map[string]string

	// onRunPod, if set, sees each RunPod's sandbox config first.
	onRunPod func(*runtimeapi.PodSandboxConfig)
	// podID, if set, makes RunPod succeed with that ID, add it to sandboxes, and
	// let StartContainer succeed, recording each container in started and
	// containers. pulled records EnsureImage's references.
	podID   string
	started []*runtimeapi.ContainerConfig
	pulled  []string
	// containers is what ContainerStatus reports per container name; a name
	// it lacks falls back to mainStatus.
	containers map[string]*runtimeapi.ContainerStatus
	// accountsOut is what allmyram-probe's accounts command prints when the
	// warden starts its accounts container; nil stands for a container that
	// cannot start. accounts is the last such container's config. It is not
	// in started.
	accountsOut []byte
	accounts    *runtimeapi.ContainerConfig
	// afterAccounts, if set, runs under sandboxMu once that container has run.
	afterAccounts func()
	// statusErr, if set, fails ContainerStatus.
	statusErr error
	// startErr, if set, fails StartContainer.
	startErr error
	// ExecSync reports execResult and records each call in execs.
	execResult fakeExec
	execs      []fakeExecCall
	// afterExec, if set, runs under sandboxMu once ExecSync has recorded
	// its call.
	afterExec func()
	// With blockExec or blockStarts set, ExecSync or StartContainer reports
	// on blocked, waits for its context to end, and reports the context's
	// error on unblocked.
	blockExec, blockStarts atomic.Bool
	// blockStatus makes ContainerStatus wait for its context to end.
	blockStatus atomic.Bool
	blocked     chan struct{}
	unblocked   chan error
}

type fakeExec struct {
	exit           int32
	stdout, stderr []byte
	err            error
}

type fakeExecCall struct {
	containerID string
	cmd         []string
	timeout     time.Duration
}

func newFakeCRI(block bool) *fakeCRI {
	return &fakeCRI{blockPulls: block, pullStarted: make(chan struct{}, 10), pullEnded: make(chan error, 10),
		blocked: make(chan struct{}, 10), unblocked: make(chan error, 10)}
}

func (f *fakeCRI) EnsureImage(ctx context.Context, ref string) error {
	if !f.blockPulls {
		f.sandboxMu.Lock()
		f.pulled = append(f.pulled, ref)
		f.sandboxMu.Unlock()
		return f.pullErr
	}
	f.pullStarted <- struct{}{}
	<-ctx.Done()
	f.pullEnded <- ctx.Err()
	return ctx.Err()
}

var errFake = errors.New("fake cri: not available")

func (f *fakeCRI) RunPod(_ context.Context, cfg *runtimeapi.PodSandboxConfig, _ string) (string, error) {
	f.runPods.Add(1)
	if f.onRunPod != nil {
		f.onRunPod(cfg)
	}
	f.sandboxMu.Lock()
	defer f.sandboxMu.Unlock()
	if f.podID == "" {
		return "", errFake
	}
	f.sandboxes = append(f.sandboxes, cri.Pod{ID: f.podID, Labels: cfg.Labels, Ready: true})
	return f.podID, nil
}

// block waits for ctx to end, reporting on blocked and unblocked.
func (f *fakeCRI) block(ctx context.Context) error {
	f.blocked <- struct{}{}
	<-ctx.Done()
	f.unblocked <- ctx.Err()
	return ctx.Err()
}

func (f *fakeCRI) StartContainer(ctx context.Context, podID string, cfg *runtimeapi.ContainerConfig, podCfg *runtimeapi.PodSandboxConfig) (string, error) {
	if f.blockStarts.Load() {
		return "", f.block(ctx)
	}
	f.sandboxMu.Lock()
	defer f.sandboxMu.Unlock()
	if f.startErr != nil {
		return "", f.startErr
	}
	if f.podID == "" || podID != f.podID {
		return "", errFake
	}
	if name := cfg.GetMetadata().GetName(); name == accountsContainer {
		f.accounts = cfg
		if f.accountsOut == nil {
			return "", errors.New("fake cri: cannot start the container")
		}
		// The container's log, as containerd writes it: a line that ended in
		// a newline is F, one that did not is P.
		var log strings.Builder
		for _, line := range strings.SplitAfter(string(f.accountsOut), "\n") {
			if line == "" {
				continue
			}
			tag := "F"
			if !strings.HasSuffix(line, "\n") {
				tag = "P"
			}
			fmt.Fprintf(&log, "2026-12-07T16:23:02.361198572-08:00 stdout %s %s\n", tag, strings.TrimSuffix(line, "\n"))
		}
		if err := os.WriteFile(filepath.Join(podCfg.LogDirectory, cfg.LogPath), []byte(log.String()), 0o644); err != nil {
			return "", err
		}
		if f.containers == nil {
			f.containers = map[string]*runtimeapi.ContainerStatus{}
		}
		f.containers[name] = &runtimeapi.ContainerStatus{Id: "ctr-" + name, State: runtimeapi.ContainerState_CONTAINER_EXITED}
		if f.afterAccounts != nil {
			f.afterAccounts()
		}
		return "ctr-" + name, nil
	}
	f.started = append(f.started, cfg)
	name := cfg.GetMetadata().GetName()
	if f.containers == nil {
		f.containers = map[string]*runtimeapi.ContainerStatus{}
	}
	f.containers[name] = &runtimeapi.ContainerStatus{Id: "ctr-" + name, State: runtimeapi.ContainerState_CONTAINER_RUNNING}
	return "ctr-" + name, nil
}
func (f *fakeCRI) PodIP(_ context.Context, podID string) (string, error) {
	if f.podID == "" || podID != f.podID {
		return "", errFake
	}
	return "10.78.0.9", nil
}
func (f *fakeCRI) PodsLabelled(_ context.Context, labels map[string]string) ([]string, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	f.sandboxMu.Lock()
	defer f.sandboxMu.Unlock()
	if f.sandboxes == nil {
		return f.pods, nil
	}
	var ids []string
	for _, p := range f.sandboxes {
		match := true
		for k, v := range labels {
			match = match && p.Labels[k] == v
		}
		if match {
			ids = append(ids, p.ID)
		}
	}
	return ids, nil
}
func (f *fakeCRI) Pods(context.Context) ([]cri.Pod, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	f.sandboxMu.Lock()
	defer f.sandboxMu.Unlock()
	return slices.Clone(f.sandboxes), nil
}
func (f *fakeCRI) RemovePod(_ context.Context, id string) error {
	f.sandboxMu.Lock()
	defer f.sandboxMu.Unlock()
	f.sandboxes = slices.DeleteFunc(f.sandboxes, func(p cri.Pod) bool { return p.ID == id })
	f.removed = append(f.removed, id)
	return nil
}
func (f *fakeCRI) removedPods() []string {
	f.sandboxMu.Lock()
	defer f.sandboxMu.Unlock()
	return slices.Clone(f.removed)
}
func (f *fakeCRI) RuntimeType(_ context.Context, handler string) (string, error) {
	if t, ok := f.runtimeTypes[handler]; ok {
		return t, nil
	}
	return "", fmt.Errorf("fake cri: no runtime handler %q", handler)
}
func (f *fakeCRI) ContainerStatus(ctx context.Context, _, name string) (*runtimeapi.ContainerStatus, error) {
	if f.blockStatus.Load() {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	f.sandboxMu.Lock()
	defer f.sandboxMu.Unlock()
	if f.statusErr != nil {
		return nil, f.statusErr
	}
	if st, ok := f.containers[name]; ok {
		return st, nil
	}
	return f.mainStatus, nil
}
func (f *fakeCRI) ExecSync(ctx context.Context, containerID string, cmd []string, timeout time.Duration) (int32, []byte, []byte, error) {
	if f.blockExec.Load() {
		return 0, nil, nil, f.block(ctx)
	}
	f.sandboxMu.Lock()
	defer f.sandboxMu.Unlock()
	f.execs = append(f.execs, fakeExecCall{containerID, cmd, timeout})
	if f.afterExec != nil {
		f.afterExec()
	}
	r := f.execResult
	return r.exit, r.stdout, r.stderr, r.err
}

// startedNames lists the containers StartContainer started, in order.
func (f *fakeCRI) startedNames() []string {
	f.sandboxMu.Lock()
	defer f.sandboxMu.Unlock()
	var names []string
	for _, c := range f.started {
		names = append(names, c.GetMetadata().GetName())
	}
	return names
}

func (f *fakeCRI) execCalls() []fakeExecCall {
	f.sandboxMu.Lock()
	defer f.sandboxMu.Unlock()
	return slices.Clone(f.execs)
}

// startFakeServer serves cfg against fake; tweak may adjust the server first.
func startFakeServer(t *testing.T, cfg ServerConfig, fake *fakeCRI, tweak func(*server)) Client {
	t.Helper()
	s := newServer(cfg, fake, newDirSlices(cfg))
	if tweak != nil {
		tweak(s)
	}
	runServer(t, &s.cfg, s.serve)
	return Client{Socket: cfg.Socket}
}

func stageRun(t *testing.T, cfg ServerConfig) string {
	t.Helper()
	runID := job.NewRunID()
	if err := os.Mkdir(filepath.Join(cfg.StagingRoot, runID), 0o755); err != nil {
		t.Fatal(err)
	}
	return runID
}

func simpleJob() job.Job {
	return job.Job{Image: "docker.io/library/alpine:3.20", Command: []string{"true"},
		Limits: job.Limits{MemoryBytes: 256 << 20, CPUMillis: 1000, Pids: 512}}
}

func waitSignal[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
	var zero T
	return zero
}

func TestSlowPullBlocksNeitherStopNorStatus(t *testing.T) {
	cfg, logs := testConfig(t)
	fake := newFakeCRI(true)
	client := startFakeServer(t, cfg, fake, nil)
	slow, other := stageRun(t, cfg), stageRun(t, cfg)

	ctx, hangUp := context.WithCancel(context.Background())
	created := make(chan error, 1)
	go func() {
		_, err := client.Create(ctx, CreateRequest{RunID: slow, Job: simpleJob()})
		created <- err
	}()
	waitSignal(t, fake.pullStarted, "the pull to start")

	quick, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if st, err := client.Status(quick, slow); err != nil || st.State != StateRunning {
		t.Errorf("Status during the pull = %+v, %v; want running", st, err)
	}
	if _, err := client.Stop(quick, other); err != nil {
		t.Errorf("Stop of another run while a pull is stalled: %v", err)
	}

	hangUp() // the runner gives up: the client closes its connection
	if err := waitSignal(t, fake.pullEnded, "the pull to be cancelled"); !errors.Is(err, context.Canceled) {
		t.Errorf("pull ended with %v, want context.Canceled", err)
	}
	waitSignal(t, created, "Create to return")
	if _, err := os.Stat(filepath.Join(cfg.StagingRoot, slow)); err != nil {
		t.Errorf("cancelled Create moved the staged workspace: %v", err)
	}
	// The server logs the cancelled Create once it notices.
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(logs.String(), `msg="create failed" run_id=`+slow) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if !strings.Contains(logs.String(), "context canceled") {
		t.Errorf("log does not record the cancelled Create:\n%s", logs)
	}
}

func TestStopCancelsCreateOfSameRun(t *testing.T) {
	cfg, logs := testConfig(t)
	fake := newFakeCRI(true)
	client := startFakeServer(t, cfg, fake, nil)
	run := stageRun(t, cfg)

	created := make(chan error, 1)
	go func() {
		_, err := client.Create(context.Background(), CreateRequest{RunID: run, Job: simpleJob()})
		created <- err
	}()
	waitSignal(t, fake.pullStarted, "the pull to start")
	if _, err := client.Stop(context.Background(), run); err != nil {
		t.Fatal(err)
	}
	if err := waitSignal(t, created, "Create to return"); err == nil || !strings.Contains(err.Error(), "context canceled") {
		t.Errorf("Create after Stop: err = %v, want cancelled", err)
	}
	if st, err := client.Status(context.Background(), run); err != nil || st.State != StateUnknown {
		t.Errorf("Status after Stop = %+v, %v; want unknown", st, err)
	}
	if _, err := os.Stat(filepath.Join(cfg.StagingRoot, run)); err != nil {
		t.Errorf("staged workspace gone: %v", err)
	}
	if got := logs.String(); !strings.Contains(got, "msg=stopped run_id="+run) || !strings.Contains(got, `msg="create failed" run_id=`+run) {
		t.Errorf("log missing the stop or the failed create:\n%s", got)
	}
}

func TestCreateTimesOut(t *testing.T) {
	cfg, logs := testConfig(t)
	cfg.CreateTimeout = Duration(100 * time.Millisecond)
	fake := newFakeCRI(true)
	client := startFakeServer(t, cfg, fake, nil)
	run := stageRun(t, cfg)
	_, err := client.Create(context.Background(), CreateRequest{RunID: run, Job: simpleJob()})
	if err == nil || !strings.Contains(err.Error(), "deadline exceeded") {
		t.Errorf("Create with a stalled pull: err = %v, want a deadline error", err)
	}
	if !strings.Contains(logs.String(), "create failed") {
		t.Errorf("timeout not logged:\n%s", logs)
	}
}

func TestCreateRefusesStaleWorkspace(t *testing.T) {
	cfg, logs := testConfig(t)
	client := startFakeServer(t, cfg, newFakeCRI(false), nil)
	run := stageRun(t, cfg)
	stale := filepath.Join(cfg.WorkspaceRoot, run)
	if err := os.Mkdir(stale, 0o755); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(stale, "left-by-an-earlier-run")
	if err := os.WriteFile(marker, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := client.Create(context.Background(), CreateRequest{RunID: run, Job: simpleJob()})
	if err == nil || !strings.Contains(err.Error(), "file exists") {
		t.Errorf("Create over a stale workspace: err = %v, want 'file exists'", err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Errorf("stale workspace was replaced: %v", err)
	}
	if _, err := os.Stat(filepath.Join(cfg.StagingRoot, run)); err != nil {
		t.Errorf("staged workspace gone: %v", err)
	}
	if !strings.Contains(logs.String(), "create failed") {
		t.Errorf("refusal not logged:\n%s", logs)
	}
}

func TestSilentConnectionIsDropped(t *testing.T) {
	cfg, logs := testConfig(t)
	startFakeServer(t, cfg, newFakeCRI(false), func(s *server) { s.readTimeout = 100 * time.Millisecond })
	conn, err := net.Dial("unix", cfg.Socket)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := conn.Read(make([]byte, 1)); err == nil {
		t.Error("server sent something to a client that never asked")
	} else if ne, ok := err.(net.Error); ok && ne.Timeout() {
		t.Error("server kept a silent connection open")
	}
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(logs.String(), "unreadable request") && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if !strings.Contains(logs.String(), "i/o timeout") {
		t.Errorf("read timeout not logged:\n%s", logs)
	}
}

// paddedCreate returns a Create request whose JSON (without the encoder's
// trailing newline) is exactly size bytes.
func paddedCreate(t *testing.T, runID string, size int) CreateRequest {
	t.Helper()
	r := CreateRequest{RunID: runID, Job: simpleJob()}
	r.Job.Env = map[string]string{"PAD": ""}
	b, err := json.Marshal(request{Create: &r})
	if err != nil {
		t.Fatal(err)
	}
	if len(b) > size {
		t.Fatalf("an unpadded request is already %d bytes", len(b))
	}
	r.Job.Env["PAD"] = strings.Repeat("x", size-len(b))
	if b, _ = json.Marshal(request{Create: &r}); len(b) != size {
		t.Fatalf("padded request is %d bytes, want %d", len(b), size)
	}
	return r
}

// The decoder reads in 512-byte steps, so a 512-byte request leaves the
// encoder's newline unread; the hang-up watcher must not take it for a hang-up.
func TestRequestSizeDoesNotCancelCreate(t *testing.T) {
	for _, size := range []int{511, 512, 513, 1024, 1025} {
		t.Run(strconv.Itoa(size), func(t *testing.T) {
			cfg, _ := testConfig(t)
			fake := newFakeCRI(true)
			client := startFakeServer(t, cfg, fake, nil)
			req := paddedCreate(t, stageRun(t, cfg), size)
			ctx, hangUp := context.WithCancel(context.Background())
			created := make(chan error, 1)
			go func() {
				_, err := client.Create(ctx, req)
				created <- err
			}()
			waitSignal(t, fake.pullStarted, "the pull to start")
			select {
			case err := <-fake.pullEnded:
				t.Fatalf("Create cancelled while the client was still waiting: %v", err)
			case <-time.After(300 * time.Millisecond):
			}
			hangUp()
			if err := waitSignal(t, fake.pullEnded, "the pull to be cancelled"); !errors.Is(err, context.Canceled) {
				t.Errorf("pull ended with %v, want context.Canceled", err)
			}
			waitSignal(t, created, "Create to return")
		})
	}
}

func TestStopCancelsCreateBeforeItsChecks(t *testing.T) {
	cfg, logs := testConfig(t)
	fake := newFakeCRI(false)
	registered, release := make(chan struct{}), make(chan struct{})
	client := startFakeServer(t, cfg, fake, func(s *server) {
		s.testHookCreateRegistered = func(string) {
			registered <- struct{}{}
			<-release
		}
	})
	run := stageRun(t, cfg)
	created := make(chan error, 1)
	go func() {
		_, err := client.Create(context.Background(), CreateRequest{RunID: run, Job: simpleJob()})
		created <- err
	}()
	waitSignal(t, registered, "Create to register")
	quick, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if _, err := client.Stop(quick, run); err != nil {
		t.Fatal(err)
	}
	close(release)
	if err := waitSignal(t, created, "Create to return"); err == nil || !strings.Contains(err.Error(), "cancel") {
		t.Errorf("Create after Stop: err = %v, want cancelled", err)
	}
	if n := fake.runPods.Load(); n != 0 {
		t.Errorf("RunPod called %d times after Stop", n)
	}
	if _, err := os.Stat(filepath.Join(cfg.StagingRoot, run)); err != nil {
		t.Errorf("staged workspace moved: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(cfg.WorkspaceRoot, run)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("workspace root has an entry for the stopped run (lstat err %v)", err)
	}
	if !strings.Contains(logs.String(), `msg="create failed" run_id=`+run) {
		t.Errorf("cancelled Create not logged:\n%s", logs)
	}
}

// failingAcceptor fails with EMFILE a given number of times, then reports
// the listener closed.
type failingAcceptor struct {
	failures int
	calls    int
}

func (a *failingAcceptor) AcceptUnix() (*net.UnixConn, error) {
	a.calls++
	if a.calls <= a.failures {
		return nil, &net.OpError{Op: "accept", Net: "unix", Err: os.NewSyscallError("accept4", unix.EMFILE)}
	}
	return nil, net.ErrClosed
}

func TestAcceptRetriesWithBackoff(t *testing.T) {
	cfg, logs := testConfig(t)
	s := newServer(cfg, nil, nil)
	ln := &failingAcceptor{failures: 2}
	start := time.Now()
	if err := s.acceptLoop(context.Background(), ln); err != nil {
		t.Fatalf("acceptLoop: %v", err)
	}
	if ln.calls != 3 {
		t.Errorf("%d accepts, want 3", ln.calls)
	}
	if elapsed := time.Since(start); elapsed < 15*time.Millisecond {
		t.Errorf("returned after %v, want at least the 5 ms + 10 ms backoff", elapsed)
	}
	got := logs.String()
	if n := strings.Count(got, "accept failed; retrying"); n != 2 {
		t.Errorf("%d retry log lines, want 2:\n%s", n, got)
	}
	if !strings.Contains(got, "after=5ms") || !strings.Contains(got, "after=10ms") || !strings.Contains(got, "too many open files") {
		t.Errorf("retry log lines lack the error or the doubling backoff:\n%s", got)
	}
}

// A job slice without usage files (memory.peak is missing on kernels before
// 5.19, and the slice may be gone) must not hide the job's exit, and is not
// worth a warning.
func TestStatusWithoutUsageFiles(t *testing.T) {
	cfg, logs := testConfig(t)
	fake := newFakeCRI(false)
	fake.pods = []string{"pod-1"}
	fake.mainStatus = &runtimeapi.ContainerStatus{State: runtimeapi.ContainerState_CONTAINER_EXITED, ExitCode: 3, Reason: "Error"}
	client := startFakeServer(t, cfg, fake, nil)
	run := job.NewRunID()
	st, err := client.Status(context.Background(), run)
	if err != nil || st.State != StateExited || st.ExitCode != 3 || st.Usage != (Usage{}) {
		t.Fatalf("Status = %+v, %v; want exited 3 with no usage", st, err)
	}
	if strings.Contains(logs.String(), "usage unavailable") {
		t.Errorf("warned about missing usage files:\n%s", logs)
	}
}

// A usage file the kernel wrote but the warden cannot parse is worth one
// warning per run, and still must not hide the job's exit.
func TestStatusWithUnreadableUsage(t *testing.T) {
	cfg, logs := testConfig(t)
	fake := newFakeCRI(false)
	fake.pods = []string{"pod-1"}
	fake.mainStatus = &runtimeapi.ContainerStatus{State: runtimeapi.ContainerState_CONTAINER_EXITED, ExitCode: 3, Reason: "Error"}
	client := startFakeServer(t, cfg, fake, nil)
	run := job.NewRunID()
	writeUsageFiles(t, cfg, run, "lots\n", "500\n", "usage_usec 1\n")
	for range 2 {
		st, err := client.Status(context.Background(), run)
		if err != nil || st.State != StateExited || st.ExitCode != 3 || st.Usage != (Usage{}) {
			t.Fatalf("Status = %+v, %v; want exited 3 with no usage", st, err)
		}
	}
	if n := strings.Count(logs.String(), "usage unavailable"); n != 1 {
		t.Errorf("logged the unreadable usage %d times, want once per run:\n%s", n, logs)
	}
}

func TestStatusReportsUsage(t *testing.T) {
	cfg, _ := testConfig(t)
	fake := newFakeCRI(false)
	fake.pods = []string{"pod-1"}
	fake.mainStatus = &runtimeapi.ContainerStatus{State: runtimeapi.ContainerState_CONTAINER_RUNNING}
	client := startFakeServer(t, cfg, fake, nil)
	run := job.NewRunID()
	writeUsageFiles(t, cfg, run, "1000\n", "500\n", "usage_usec 1234\nuser_usec 1000\n")
	st, err := client.Status(context.Background(), run)
	if want := (Usage{MemoryPeak: 1000, MemoryCurrent: 500, CPUUsec: 1234}); err != nil || st.Usage != want {
		t.Fatalf("Status = %+v, %v; want usage %+v", st, err, want)
	}
}

// writeUsageFiles makes the run's slice directory (as dirSlices places it
// for cfg) hold the given memory.peak, memory.current and cpu.stat
// contents, making the directory unless the run's Create has.
func writeUsageFiles(t *testing.T, cfg ServerConfig, runID, peak, current, cpuStat string) string {
	t.Helper()
	dir := newDirSlices(cfg).Dir(runID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{"memory.peak": peak, "memory.current": current, "cpu.stat": cpuStat} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// Stop reads the usage from the run's slice directory before it stops the
// slice, which removes the directory, so the runner gets the final figures
// of a job it can no longer ask about.
func TestStopReturnsFinalUsage(t *testing.T) {
	cfg, _ := testConfig(t)
	ds := newDirSlices(cfg)
	client := startFakeServer(t, cfg, newFakeCRI(false), withSlices(ds))
	run := job.NewRunID()
	dir := writeUsageFiles(t, cfg, run, "1000\n", "500\n", "usage_usec 1234\nuser_usec 1000\n")
	resp, err := client.Stop(context.Background(), run)
	u := resp.Usage
	if want := (Usage{MemoryPeak: 1000, MemoryCurrent: 500, CPUUsec: 1234}); err != nil || u != want {
		t.Fatalf("Stop = %+v, %v; want %+v", u, err, want)
	}
	if got, want := ds.recorded(), []string{"stop " + run}; !slices.Equal(got, want) {
		t.Errorf("slice calls %q, want %q", got, want)
	}
	if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("slice directory still present after Stop: %v", err)
	}
}

// A Stop that fails after reading the usage still returns it: a retried Stop
// finds no slice.
func TestStopFailureKeepsUsage(t *testing.T) {
	cfg, _ := testConfig(t)
	client := startFakeServer(t, cfg, newFakeCRI(false), nil)
	run := job.NewRunID()
	writeUsageFiles(t, cfg, run, "1000\n", "500\n", "usage_usec 1234\n")
	// The workspace cannot move back while staging already holds the run.
	for _, root := range []string{cfg.WorkspaceRoot, cfg.StagingRoot} {
		if err := os.Mkdir(filepath.Join(root, run), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	resp, err := client.Stop(context.Background(), run)
	u := resp.Usage
	if err == nil || !strings.Contains(err.Error(), "move workspace back") {
		t.Fatalf("Stop err = %v, want the move-back failure", err)
	}
	if want := (Usage{MemoryPeak: 1000, MemoryCurrent: 500, CPUUsec: 1234}); u != want {
		t.Errorf("Stop usage = %+v, want %+v", u, want)
	}
}

// Stop reports whether the job's own container started, as containerd saw
// it before the pod went: the runner publishes a run's pads by it. It
// started only if CRI gives it a start time, whatever its state: one created
// whose start failed or was cancelled, one whose start failed (exited with
// StartError), and one in a state CRI doesn't name, all without a start
// time, did not. With no pod to look in, or containerd unable to say, the
// answer is unknown, and the Stop goes on.
func TestStopReportsWhetherTheJobStarted(t *testing.T) {
	yes, no := true, false
	for _, tc := range []struct {
		name      string
		noPod     bool
		main      *runtimeapi.ContainerStatus
		statusErr error
		want      *bool
	}{
		{name: "running", main: &runtimeapi.ContainerStatus{State: runtimeapi.ContainerState_CONTAINER_RUNNING, StartedAt: 1}, want: &yes},
		{name: "exited after running", main: &runtimeapi.ContainerStatus{State: runtimeapi.ContainerState_CONTAINER_EXITED, StartedAt: 1, FinishedAt: 2}, want: &yes},
		{name: "created, never started", main: &runtimeapi.ContainerStatus{State: runtimeapi.ContainerState_CONTAINER_CREATED}, want: &no},
		{name: "unknown state, never started", main: &runtimeapi.ContainerStatus{State: runtimeapi.ContainerState_CONTAINER_UNKNOWN}, want: &no},
		{name: "unknown state after starting", main: &runtimeapi.ContainerStatus{State: runtimeapi.ContainerState_CONTAINER_UNKNOWN, StartedAt: 1}, want: &yes},
		{name: "start failed", main: &runtimeapi.ContainerStatus{State: runtimeapi.ContainerState_CONTAINER_EXITED, FinishedAt: 2, Reason: "StartError"}, want: &no},
		{name: "never created", want: &no},
		{name: "no pod", noPod: true},
		{name: "containerd can't say", main: &runtimeapi.ContainerStatus{State: runtimeapi.ContainerState_CONTAINER_RUNNING, StartedAt: 1}, statusErr: errFake},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, _ := testConfig(t)
			fake := newFakeCRI(false)
			run := job.NewRunID()
			fake.sandboxes = []cri.Pod{}
			if !tc.noPod {
				fake.sandboxes = []cri.Pod{{ID: "pod-1", Labels: map[string]string{LabelRunID: run}}}
			}
			if tc.main != nil {
				fake.containers = map[string]*runtimeapi.ContainerStatus{mainName: tc.main}
			}
			fake.statusErr = tc.statusErr
			client := startFakeServer(t, cfg, fake, nil)
			resp, err := client.Stop(context.Background(), run)
			if err != nil {
				t.Fatalf("Stop: %v", err)
			}
			if got := resp.JobStarted; (got == nil) != (tc.want == nil) || got != nil && *got != *tc.want {
				t.Errorf("JobStarted = %s, want %s", showBool(got), showBool(tc.want))
			}
			if !tc.noPod && !slices.Equal(fake.removedPods(), []string{"pod-1"}) {
				t.Errorf("removed pods %v, want pod-1", fake.removedPods())
			}
		})
	}
}

// showBool shows an optional bool.
func showBool(b *bool) string {
	if b == nil {
		return "unknown"
	}
	return strconv.FormatBool(*b)
}

// Asking containerd whether the job started is a report: a ContainerStatus
// that never answers is given up after a short time, the answer is
// unknown, and the pod is still removed within the Stop's deadline.
func TestStopDoesNotWaitOnAStalledStatus(t *testing.T) {
	cfg, _ := testConfig(t)
	fake := newFakeCRI(false)
	fake.blockStatus.Store(true)
	run := job.NewRunID()
	fake.sandboxes = []cri.Pod{{ID: "pod-1", Labels: map[string]string{LabelRunID: run}}}
	client := startFakeServer(t, cfg, fake, func(s *server) { s.stopProbeTimeout = 100 * time.Millisecond })
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	began := time.Now()
	resp, err := client.Stop(ctx, run)
	if err != nil || resp.JobStarted != nil {
		t.Fatalf("Stop = %+v, %v; want JobStarted unknown and no error", resp, err)
	}
	if took := time.Since(began); took > time.Second {
		t.Errorf("Stop took %v, want it to give up on the status well within its deadline", took)
	}
	if !slices.Equal(fake.removedPods(), []string{"pod-1"}) {
		t.Errorf("removed pods %v, want pod-1", fake.removedPods())
	}
}

// A run with no slice directory has no usage to report, and Stop still
// stops its slice: systemd may hold a slice whose directory is gone.
func TestStopWithoutSlice(t *testing.T) {
	cfg, _ := testConfig(t)
	ds := newDirSlices(cfg)
	client := startFakeServer(t, cfg, newFakeCRI(false), withSlices(ds))
	run := job.NewRunID()
	resp, err := client.Stop(context.Background(), run)
	u := resp.Usage
	if err != nil || u != (Usage{}) {
		t.Fatalf("Stop = %+v, %v; want zero usage and no error", u, err)
	}
	if got, want := ds.recorded(), []string{"stop " + run}; !slices.Equal(got, want) {
		t.Errorf("slice calls %q, want %q", got, want)
	}
}

// Create starts the run's slice before it runs the pod, and gives the pod
// the slice's name as its cgroup parent, so runsc puts the sandbox in it.
func TestCreatePassesSliceAsCgroupParent(t *testing.T) {
	cfg, _ := testConfig(t)
	ds := newDirSlices(cfg)
	fake := newFakeCRI(false)
	fake.podID = "pod-1"
	run := stageRun(t, cfg)
	var parent string
	fake.onRunPod = func(sb *runtimeapi.PodSandboxConfig) {
		parent = sb.GetLinux().GetCgroupParent()
		if _, err := os.Stat(ds.Dir(run)); err != nil {
			t.Errorf("the run's slice is not there when its pod is run: %v", err)
		}
	}
	client := startFakeServer(t, cfg, fake, withSlices(ds))
	if _, err := client.Create(context.Background(), CreateRequest{RunID: run, Job: simpleJob()}); err != nil {
		t.Fatalf("Create: %v", err)
	}
	if want := ds.Name(run); parent != want || want != "allmyram-jobs-r_"+strings.TrimPrefix(run, "r-")+".slice" {
		t.Errorf("CgroupParent = %q, want the run's slice %q", parent, want)
	}
	if got, want := ds.recorded(), []string{"start " + run}; !slices.Equal(got, want) {
		t.Errorf("slice calls %q, want %q", got, want)
	}
}

// A Create that fails once the run's slice is started stops the slice.
func TestCreateFailureStopsSlice(t *testing.T) {
	cfg, _ := testConfig(t)
	ds := newDirSlices(cfg)
	fake := newFakeCRI(false) // RunPod fails
	client := startFakeServer(t, cfg, fake, withSlices(ds))
	run := stageRun(t, cfg)
	_, err := client.Create(context.Background(), CreateRequest{RunID: run, Job: simpleJob()})
	if err == nil || !strings.Contains(err.Error(), errFake.Error()) {
		t.Fatalf("Create: err = %v, want RunPod's failure", err)
	}
	if got, want := ds.recorded(), []string{"start " + run, "stop " + run}; !slices.Equal(got, want) {
		t.Errorf("slice calls %q, want %q", got, want)
	}
	if _, err := os.Stat(ds.Dir(run)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("failed Create left its slice (stat err %v)", err)
	}
}

// A slice Start that fails may have made the slice anyway (systemd made it,
// then the wait for its answer failed), so Create stops it, and runs no pod.
func TestCreateStopsSliceWhoseStartFailed(t *testing.T) {
	cfg, _ := testConfig(t)
	ds := newDirSlices(cfg)
	ds.startErr = errors.New("jobslice: start failed")
	fake := newFakeCRI(false)
	fake.podID = "pod-1"
	client := startFakeServer(t, cfg, fake, withSlices(ds))
	run := stageRun(t, cfg)
	_, err := client.Create(context.Background(), CreateRequest{RunID: run, Job: simpleJob()})
	if err == nil || !strings.Contains(err.Error(), "jobslice: start failed") {
		t.Fatalf("Create: err = %v, want the slice's failure", err)
	}
	if got, want := ds.recorded(), []string{"start " + run, "stop " + run}; !slices.Equal(got, want) {
		t.Errorf("slice calls %q, want %q", got, want)
	}
	if _, err := os.Stat(ds.Dir(run)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("failed Create left its slice (stat err %v)", err)
	}
	if n := fake.runPods.Load(); n != 0 {
		t.Errorf("RunPod called %d times after the slice failed", n)
	}
}

// A Create the warden refuses for a reason the client can act on carries
// that reason in Detail, with host paths taken out; one that fails for the
// host's own reasons carries none.
func TestCreateFailureDetail(t *testing.T) {
	cfg, _ := testConfig(t)
	cfg.Registries = []string{"docker.io"}
	fake := newFakeCRI(false)
	client := startFakeServer(t, cfg, fake, nil)
	ctx := context.Background()

	j := simpleJob()
	j.Image = "ghcr.io/o/main:1"
	resp, err := client.Create(ctx, CreateRequest{RunID: stageRun(t, cfg), Job: j})
	if err == nil || resp.Detail != `image "ghcr.io/o/main:1" is from registry "ghcr.io", which this runner does not allow` {
		t.Errorf("registry refusal: detail %q, err %v", resp.Detail, err)
	}

	fake.pullErr = errors.New(`failed to pull and unpack image "docker.io/library/alpine:3.20": write /var/lib/containerd/io.containerd.content.v1.content/ingest/abc/data: no space left on device`)
	resp, err = client.Create(ctx, CreateRequest{RunID: stageRun(t, cfg), Job: simpleJob()})
	if err == nil || !strings.Contains(resp.Detail, "could not pull image") || !strings.Contains(resp.Detail, "no space left on device") {
		t.Errorf("pull failure: detail %q, err %v", resp.Detail, err)
	}
	if strings.Contains(resp.Detail, "/var/lib") {
		t.Errorf("pull failure detail shows a host path: %q", resp.Detail)
	}

	fake.pullErr = nil
	resp, err = client.Create(ctx, CreateRequest{RunID: job.NewRunID(), Job: simpleJob()}) // nothing staged
	if err == nil || resp.Detail != "" {
		t.Errorf("internal failure: detail %q, err %v; want an error and no detail", resp.Detail, err)
	}
}

// Pull errors as containerd writes them. The detail names the image and
// gives the registry's short reason only when that carries no path; none
// of the host's paths, in any of the forms containerd and runsc use, may
// reach the client.
func TestPullFailureDetail(t *testing.T) {
	const ref = "docker.io/library/nope:1"
	for raw, want := range map[string]string{
		`failed to pull and unpack image "docker.io/library/nope:1": failed to resolve reference "docker.io/library/nope:1": docker.io/library/nope:1: not found`:                                                          `could not pull image "docker.io/library/nope:1": not found`,
		`rpc error: code = Unknown desc = failed to pull and unpack image "docker.io/library/nope:1": failed to copy: write /var/lib/containerd/io.containerd.content.v1.content/ingest/abc/data: no space left on device`: `could not pull image "docker.io/library/nope:1": no space left on device`,
		`failed to extract layer [/var/lib/containerd/tmpmounts/containerd-mount1 sha256:abc]: mount callback failed on {/var/lib/containerd/tmp mounts}`:                                                                  `could not pull image "docker.io/library/nope:1"`,
		`connection error: desc = "transport: Error while dialing: dial unix:///run/containerd/containerd.sock"`:                                                                                                           `could not pull image "docker.io/library/nope:1"`,
		`open /var/lib/my dir/with spaces, and commas`: `could not pull image "docker.io/library/nope:1"`,
	} {
		got := pullFailure(ref, errors.New(raw)).(*refusal).detail
		if got != want {
			t.Errorf("pullFailure(%q) = %q, want %q", raw, got, want)
		}
		for _, leak := range []string{"/var", "/run", "unix:", "[/", "{/", "tmpmounts", "ingest"} {
			if strings.Contains(got, leak) {
				t.Errorf("detail %q leaks %q", got, leak)
			}
		}
	}
}

func TestStartFailureDetail(t *testing.T) {
	for _, raw := range []string{
		"rpc error: code = Unknown desc = failed to create containerd task: OCI runtime create failed: chdir /var/lib/allmyram/warden/workspaces/r-1/src: no such file or directory",
	} {
		r := startFailure(errors.New(raw)).(*refusal)
		if r.detail != "the job's sandbox failed to start (details in the runner's log)" {
			t.Errorf("startFailure(%q) detail %q", raw, r.detail)
		}
		if r.Error() != raw {
			t.Errorf("the raw error, for the runner's log, became %q", r.Error())
		}
	}
}

// gpuServer serves cfg with its NVIDIA driver version file reading version
// ("" for no file: the driver isn't loaded). fake.pullErr is set, so a
// refusal that came after the pull would show as a pull failure instead.
func gpuServer(t *testing.T, cfg ServerConfig, version string) (Client, *fakeCRI) {
	t.Helper()
	versionFile := filepath.Join(t.TempDir(), "version")
	if version != "" {
		if err := os.WriteFile(versionFile, []byte(version), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	fake := newFakeCRI(false)
	fake.pullErr = errors.New("pulled before checking the GPU")
	fake.runtimeTypes = map[string]string{"runsc-gpu": gvisorRuntimeType}
	return startFakeServer(t, cfg, fake, func(s *server) { s.driverVersionFile = versionFile }), fake
}

func gpuJob() job.Job {
	j := simpleJob()
	j.GPU = true
	return j
}

func TestGPUJobRefusedWithoutGPU(t *testing.T) {
	cfg, _ := testConfig(t)
	client, fake := gpuServer(t, cfg, "620.70.06\n")
	resp, err := client.Create(context.Background(), CreateRequest{RunID: stageRun(t, cfg), Job: gpuJob()})
	if err == nil || resp.Detail != "this runner has no GPU" {
		t.Errorf("detail %q, err %v", resp.Detail, err)
	}
	if n := fake.runPods.Load(); n != 0 {
		t.Errorf("RunPod called %d times", n)
	}
}

func TestGPUJobRefusedOnDriverChange(t *testing.T) {
	cfg, _ := testConfig(t)
	cfg.GPU = testGPU()
	client, fake := gpuServer(t, cfg, "620.80.01\n")
	resp, err := client.Create(context.Background(), CreateRequest{RunID: stageRun(t, cfg), Job: gpuJob()})
	want := "this runner's GPU driver is 620.80.01, but its GPU setup was checked against 620.70.06; the runner's owner must check the GPU setup again"
	if err == nil || resp.Detail != want {
		t.Errorf("detail %q, err %v; want %q", resp.Detail, err, want)
	}
	if n := fake.runPods.Load(); n != 0 {
		t.Errorf("RunPod called %d times", n)
	}
}

func TestGPUJobRefusedWhenDriverNotLoaded(t *testing.T) {
	cfg, _ := testConfig(t)
	cfg.GPU = testGPU()
	client, fake := gpuServer(t, cfg, "")
	resp, err := client.Create(context.Background(), CreateRequest{RunID: stageRun(t, cfg), Job: gpuJob()})
	if err == nil || resp.Detail != "this runner's GPU driver is not loaded" {
		t.Errorf("detail %q, err %v", resp.Detail, err)
	}
	if n := fake.runPods.Load(); n != 0 {
		t.Errorf("RunPod called %d times", n)
	}
}

func TestGPUJobRefusedOnNonGVisorHandler(t *testing.T) {
	for _, types := range []map[string]string{
		{"runsc-gpu": "io.containerd.runc.v2"}, // NVIDIA's own "nvidia" runtime is runc's
		{},                                     // a handler containerd doesn't have
	} {
		cfg, _ := testConfig(t)
		cfg.GPU = testGPU()
		client, fake := gpuServer(t, cfg, "620.70.06\n")
		fake.runtimeTypes = types
		resp, err := client.Create(context.Background(), CreateRequest{RunID: stageRun(t, cfg), Job: gpuJob()})
		if err == nil || resp.Detail != "this runner's GPU handler does not run gVisor; the runner's owner must check the GPU setup again" {
			t.Errorf("types %v: detail %q, err %v", types, resp.Detail, err)
		}
		if n := fake.runPods.Load(); n != 0 {
			t.Errorf("types %v: RunPod called %d times", types, n)
		}
	}
}

func TestRuntimeFor(t *testing.T) {
	cfg, _ := testConfig(t)
	cfg.GPU = testGPU()
	fake := newFakeCRI(false)
	fake.runtimeTypes = map[string]string{"runsc-gpu": gvisorRuntimeType}
	s := newServer(cfg, fake, nil)
	s.driverVersionFile = filepath.Join(t.TempDir(), "version")
	if err := os.WriteFile(s.driverVersionFile, []byte("620.70.06\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	handler, device, err := s.runtimeFor(context.Background(), gpuJob())
	if err != nil || handler != "runsc-gpu" || device != "nvidia.com/gpu=all" {
		t.Errorf("GPU job: %q, %q, %v; want runsc-gpu, nvidia.com/gpu=all", handler, device, err)
	}
	handler, device, err = s.runtimeFor(context.Background(), simpleJob())
	if err != nil || handler != RuntimeHandler || device != "" {
		t.Errorf("non-GPU job on a GPU runner: %q, %q, %v; want %q and no device", handler, device, err, RuntimeHandler)
	}
}

func padsJob() job.Job {
	j := simpleJob()
	j.Pads = []job.Pad{{Name: "go", Scope: job.PadRepo, Path: "/root/go"}}
	return j
}

// stagePads makes the staged pads directory for run, holding one pad "go".
func stagePads(t *testing.T, cfg ServerConfig, run string) string {
	t.Helper()
	pads := filepath.Join(cfg.StagingRoot, run+".pads")
	if err := os.MkdirAll(filepath.Join(pads, "go"), 0o755); err != nil {
		t.Fatal(err)
	}
	return pads
}

// A failed Create puts each pad back in the staged pads directory.
func TestCreateMovesPadsAndUndoes(t *testing.T) {
	cfg, _ := testConfig(t)
	fake := newFakeCRI(false) // RunPod fails
	movedPad := ""
	placed := 0
	client := startFakeServer(t, cfg, fake, func(s *server) {
		s.testHookPadsPlaced = func() {
			placed++
			if fi, err := os.Lstat(movedPad); err != nil || !fi.IsDir() {
				t.Errorf("pad not in the workspace root once pads are placed: %v", err)
			}
			if _, err := os.Stat(filepath.Join(movedPad, "cached")); err != nil {
				t.Errorf("pad contents not in the workspace root: %v", err)
			}
		}
	})
	run := stageRun(t, cfg)
	staged := stagePads(t, cfg, run)
	if err := os.WriteFile(filepath.Join(staged, "go", "cached"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	movedPad = filepath.Join(cfg.WorkspaceRoot, run+".pad-go")
	if _, err := client.Create(context.Background(), CreateRequest{RunID: run, Job: padsJob()}); err == nil {
		t.Fatal("Create succeeded against a fake CRI that cannot run pods")
	}
	if placed != 1 {
		t.Errorf("pads placed hook ran %d times, want 1", placed)
	}
	if _, err := os.Stat(filepath.Join(staged, "go", "cached")); err != nil {
		t.Errorf("pad not back in staging: %v", err)
	}
	if _, err := os.Lstat(movedPad); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("pad left in the workspace root (lstat err %v)", err)
	}
	if _, err := os.Stat(filepath.Join(cfg.StagingRoot, run)); err != nil {
		t.Errorf("workspace not back in staging: %v", err)
	}
}

func TestCreateRefusesJobWithPadsNotStaged(t *testing.T) {
	cfg, _ := testConfig(t)
	client := startFakeServer(t, cfg, newFakeCRI(false), nil)
	run := stageRun(t, cfg)
	_, err := client.Create(context.Background(), CreateRequest{RunID: run, Job: padsJob()})
	if err == nil || !strings.Contains(err.Error(), "staged pads directory") {
		t.Errorf("Create without staged pads: err = %v, want a staged pads directory error", err)
	}
	if _, err := os.Stat(filepath.Join(cfg.StagingRoot, run)); err != nil {
		t.Errorf("workspace not back in staging: %v", err)
	}
}

// Stop moves the workspace and each pad back, each on its own, so one
// already being back does not strand the others.
func TestStopMovesPadsBackIndependently(t *testing.T) {
	for _, tc := range []struct{ name, inPlace string }{
		{"workspace already back", "pads"},
		{"pads already back", "workspace"},
		{"neither back", "both"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, _ := testConfig(t)
			client := startFakeServer(t, cfg, newFakeCRI(false), nil)
			run := job.NewRunID()
			wsDir := filepath.Join(cfg.WorkspaceRoot, run)
			padDir := filepath.Join(cfg.WorkspaceRoot, run+".pad-go")
			stagedWS := filepath.Join(cfg.StagingRoot, run)
			stagedPads := filepath.Join(cfg.StagingRoot, run+".pads")
			if err := os.Mkdir(stagedPads, 0o755); err != nil {
				t.Fatal(err)
			}
			stagedPad := filepath.Join(stagedPads, "go")
			for _, d := range []string{wsDir, padDir} {
				if err := os.Mkdir(d, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			switch tc.inPlace {
			case "pads": // workspace already back
				if err := os.Rename(wsDir, stagedWS); err != nil {
					t.Fatal(err)
				}
			case "workspace": // pad already back
				if err := os.Rename(padDir, stagedPad); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := client.Stop(context.Background(), run); err != nil {
				t.Fatal(err)
			}
			for _, d := range []string{stagedWS, stagedPad} {
				if _, err := os.Stat(d); err != nil {
					t.Errorf("%s not in staging: %v", filepath.Base(d), err)
				}
			}
			for _, d := range []string{wsDir, padDir} {
				if _, err := os.Lstat(d); !errors.Is(err, fs.ErrNotExist) {
					t.Errorf("%s left in the workspace root (lstat err %v)", filepath.Base(d), err)
				}
			}
		})
	}
}

// Stop moves back only entries that are this run's pads under a valid pad name.
func TestStopLeavesOtherEntriesInRoot(t *testing.T) {
	cfg, _ := testConfig(t)
	client := startFakeServer(t, cfg, newFakeCRI(false), nil)
	run, other := job.NewRunID(), job.NewRunID()
	if err := os.Mkdir(filepath.Join(cfg.StagingRoot, run+".pads"), 0o755); err != nil {
		t.Fatal(err)
	}
	keep := []string{run + ".pad-Bad_Name", run + ".pad-", other + ".pad-go", run + "x.pad-go"}
	for _, k := range keep {
		if err := os.Mkdir(filepath.Join(cfg.WorkspaceRoot, k), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := client.Stop(context.Background(), run); err != nil {
		t.Fatal(err)
	}
	for _, k := range keep {
		if _, err := os.Stat(filepath.Join(cfg.WorkspaceRoot, k)); err != nil {
			t.Errorf("%s was moved: %v", k, err)
		}
	}
}

// symlinkStagedPads makes run's staged pads directory a symlink, as a
// compromised runner could, to a directory outside staging, and returns it.
func symlinkStagedPads(t *testing.T, cfg ServerConfig, run string) string {
	t.Helper()
	target := filepath.Join(t.TempDir(), "victim")
	if err := os.Mkdir(target, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(cfg.StagingRoot, run+job.PadsStagingSuffix)); err != nil {
		t.Fatal(err)
	}
	return target
}

// A staged pads directory that is a symlink is refused, so the warden never
// moves a directory the runner chose by pointing it elsewhere.
func TestCreateRefusesSymlinkedStagedPads(t *testing.T) {
	cfg, _ := testConfig(t)
	fake := newFakeCRI(false)
	client := startFakeServer(t, cfg, fake, nil)
	run := stageRun(t, cfg)
	target := symlinkStagedPads(t, cfg, run)
	victim := filepath.Join(target, "go")
	if err := os.MkdirAll(victim, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(victim, "precious"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := client.Create(context.Background(), CreateRequest{RunID: run, Job: padsJob()})
	if err == nil || !strings.Contains(err.Error(), "staged pads directory") {
		t.Errorf("Create: err = %v, want a refusal of the staged pads directory", err)
	}
	if _, err := os.Stat(filepath.Join(victim, "precious")); err != nil {
		t.Errorf("target directory not untouched: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(cfg.WorkspaceRoot, run+job.PadEntrySeparator+"go")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("pad entry in the workspace root (lstat err %v)", err)
	}
	if _, err := os.Stat(filepath.Join(cfg.StagingRoot, run)); err != nil {
		t.Errorf("workspace not back in staging: %v", err)
	}
}

// Stop does not move a pad back through a staged pads directory that is a
// symlink: the pad stays in the workspace root and the target is untouched.
func TestStopRefusesSymlinkedStagedPads(t *testing.T) {
	cfg, _ := testConfig(t)
	client := startFakeServer(t, cfg, newFakeCRI(false), nil)
	run := job.NewRunID()
	target := symlinkStagedPads(t, cfg, run)
	if err := os.WriteFile(filepath.Join(target, "precious"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	pad := filepath.Join(cfg.WorkspaceRoot, run+job.PadEntrySeparator+"go")
	if err := os.Mkdir(pad, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Stop(context.Background(), run); err == nil {
		t.Error("Stop succeeded with a symlinked pads directory")
	}
	if fi, err := os.Lstat(pad); err != nil || !fi.IsDir() {
		t.Errorf("pad not left in the workspace root: %v", err)
	}
	entries, err := os.ReadDir(target)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "precious" {
		t.Errorf("target directory changed: %v", entries)
	}
}

// Create writes the run's hosts file before it builds the pod spec, which
// requires it, and a Create that fails after that removes it.
func TestCreateWritesHostsFileAndUndoes(t *testing.T) {
	cfg, _ := testConfig(t)
	run := stageRun(t, cfg)
	// A slice that fails to start fails the Create at the step after the
	// pod spec.
	ds := newDirSlices(cfg)
	ds.startErr = errors.New("jobslice: start failed")
	client := startFakeServer(t, cfg, newFakeCRI(false), withSlices(ds))
	_, err := client.Create(context.Background(), CreateRequest{RunID: run, Job: simpleJob()})
	if err == nil || !strings.Contains(err.Error(), "jobslice: start failed") || strings.Contains(err.Error(), "hosts file") {
		t.Fatalf("Create: err = %v, want the slice's failure and nothing about the hosts file", err)
	}
	if _, err := os.Lstat(HostsFile(cfg.WorkspaceRoot, run)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("failed Create left its hosts file (lstat err %v)", err)
	}
}

// A hosts file already in place is never replaced by a Create.
// A job container that fails to start, after its pod is running, leaves the
// pod removed as well as the slice and workspace undone.
func TestCreateRemovesThePodWhoseContainerFailedToStart(t *testing.T) {
	cfg, _ := testConfig(t)
	ds := newDirSlices(cfg)
	fake := newFakeCRI(false)
	fake.podID = "pod-1"
	fake.startErr = errors.New("fake cri: no such binary")
	client := startFakeServer(t, cfg, fake, withSlices(ds))
	run := stageRun(t, cfg)
	if _, err := client.Create(context.Background(), CreateRequest{RunID: run, Job: simpleJob()}); err == nil {
		t.Fatal("Create succeeded though the container could not start")
	}
	if got := fake.removedPods(); !slices.Equal(got, []string{"pod-1"}) {
		t.Errorf("removed pods %v, want pod-1", got)
	}
	if _, err := os.Stat(ds.Dir(run)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("failed Create left its slice (stat err %v)", err)
	}
	if _, err := os.Lstat(HostsFile(cfg.WorkspaceRoot, run)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("failed Create left its hosts file (lstat err %v)", err)
	}
	if _, err := os.Stat(filepath.Join(cfg.StagingRoot, run)); err != nil {
		t.Errorf("workspace not back in staging: %v", err)
	}
}

func TestCreateRefusesStaleHostsFile(t *testing.T) {
	cfg, _ := testConfig(t)
	client := startFakeServer(t, cfg, newFakeCRI(false), nil)
	run := stageRun(t, cfg)
	hosts := HostsFile(cfg.WorkspaceRoot, run)
	if err := os.WriteFile(hosts, []byte("stale"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := client.Create(context.Background(), CreateRequest{RunID: run, Job: simpleJob()})
	if err == nil || !strings.Contains(err.Error(), "hosts file") {
		t.Fatalf("Create over a stale hosts file: err = %v, want a hosts file error", err)
	}
	if got, err := os.ReadFile(hosts); err != nil || string(got) != "stale" {
		t.Errorf("stale hosts file = %q, %v; want it untouched", got, err)
	}
	if _, err := os.Stat(filepath.Join(cfg.StagingRoot, run)); err != nil {
		t.Errorf("workspace not back in staging: %v", err)
	}
}

// Stop removes the run's hosts file, whether or not the workspace is
// already gone, on Linux and in the runner's VM.
func TestStopRemovesHostsFile(t *testing.T) {
	for _, inVM := range []bool{false, true} {
		t.Run(fmt.Sprintf("in VM %v", inVM), func(t *testing.T) {
			cfg, _ := testConfig(t)
			cfg.InRunnerVM = inVM
			client := startFakeServer(t, cfg, newFakeCRI(false), nil)
			run, other := job.NewRunID(), job.NewRunID()
			for _, r := range []string{run, other} {
				if err := os.WriteFile(HostsFile(cfg.WorkspaceRoot, r), nil, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := client.Stop(context.Background(), run); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Lstat(HostsFile(cfg.WorkspaceRoot, run)); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("hosts file still there after Stop (lstat err %v)", err)
			}
			if _, err := os.Lstat(HostsFile(cfg.WorkspaceRoot, other)); err != nil {
				t.Errorf("another run's hosts file went too: %v", err)
			}
			if _, err := client.Stop(context.Background(), run); err != nil {
				t.Errorf("second Stop: %v", err)
			}
		})
	}
}

// servicesJob is a job whose own container waits for db to be healthy.
func servicesJob() job.Job {
	j := simpleJob()
	j.Services = []job.Service{{Name: "db", Image: "docker.io/library/postgres:18",
		Healthcheck: &job.Healthcheck{Test: []string{"CMD", "pg_isready", "-U", "t"},
			Interval: time.Second, Timeout: 3 * time.Second, StartInterval: time.Second, Retries: 3}}}
	j.DependsOn = []job.Dependency{{Service: "db", Condition: job.ServiceHealthy}}
	return j
}

// liveServer serves a fake containerd that runs pods, with dirSlices for
// the job slices.
func liveServer(t *testing.T) (Client, ServerConfig, *fakeCRI) {
	t.Helper()
	return liveServerWith(t, nil)
}

// liveServerWith is liveServer with tweak applied to the server too.
func liveServerWith(t *testing.T, tweak func(*server)) (Client, ServerConfig, *fakeCRI) {
	t.Helper()
	cfg, _ := testConfig(t)
	fake := newFakeCRI(false)
	fake.podID = "pod-1"
	client := startFakeServer(t, cfg, fake, tweak)
	return client, cfg, fake
}

// createRun creates a run of j on a live server.
func createRun(t *testing.T, client Client, cfg ServerConfig, j job.Job) string {
	t.Helper()
	run := stageRun(t, cfg)
	if _, err := client.Create(context.Background(), CreateRequest{RunID: run, Job: j}); err != nil {
		t.Fatalf("Create: %v", err)
	}
	return run
}

// Create starts only what needs no waiting, but pulls and checks every
// image, the job's own included.
func TestCreateStartsOnlyInitial(t *testing.T) {
	client, cfg, fake := liveServer(t)
	createRun(t, client, cfg, servicesJob())
	if got, want := fake.runPods.Load(), int32(1); got != want {
		t.Errorf("RunPod called %d times, want %d", got, want)
	}
	if got, want := fake.startedNames(), []string{"db"}; !slices.Equal(got, want) {
		t.Errorf("started %q, want %q", got, want)
	}
	if got, want := fake.pulled, []string{"docker.io/library/alpine:3.20", "docker.io/library/postgres:18"}; !slices.Equal(got, want) {
		t.Errorf("pulled %q, want %q", got, want)
	}

	// The job's own image is registry-checked before anything is pulled.
	fake.pulled = nil
	j := servicesJob()
	j.Image = "evil.example/x:1"
	run := stageRun(t, cfg)
	_, err := client.Create(context.Background(), CreateRequest{RunID: run, Job: j})
	if err == nil || !strings.Contains(err.Error(), "evil.example") {
		t.Errorf("Create of an image from an unlisted registry: err = %v", err)
	}
	if len(fake.pulled) != 0 || fake.runPods.Load() != 1 {
		t.Errorf("a refused Create pulled %q or ran a pod", fake.pulled)
	}
}

// A job with no waiting starts its services in dependency order and then its
// own container, all in Create.
func TestCreateStartsInDependencyOrder(t *testing.T) {
	client, cfg, fake := liveServer(t)
	j := simpleJob()
	j.Services = []job.Service{
		{Name: "app", Image: "docker.io/library/alpine:3.20", DependsOn: []job.Dependency{{Service: "db", Condition: job.ServiceStarted}}},
		{Name: "db", Image: "docker.io/library/postgres:18"},
	}
	createRun(t, client, cfg, j)
	if got, want := fake.startedNames(), []string{"db", "app", "main"}; !slices.Equal(got, want) {
		t.Errorf("started %q, want %q", got, want)
	}
}

// Start builds the container from the job, as Create would, and starts only
// that one in the run's pod.
func TestStartBuildsFromJob(t *testing.T) {
	client, cfg, fake := liveServer(t)
	j := servicesJob()
	run := createRun(t, client, cfg, j)
	if err := client.Start(context.Background(), StartRequest{RunID: run, Job: j, Container: job.MainContainer}); err != nil {
		t.Fatalf("Start main: %v", err)
	}
	if got, want := fake.startedNames(), []string{"db", "main"}; !slices.Equal(got, want) {
		t.Fatalf("started %q, want %q", got, want)
	}
	parent := jobslice.Name(cfg.JobSlice, run)
	want, err := BuildPodSpec(run, j, parent, cfg.WorkspaceRoot, filepath.Join(cfg.LogRoot, run), "", cfg.RunnerUID, cfg.RunnerGID)
	if err != nil {
		t.Fatal(err)
	}
	fake.sandboxMu.Lock()
	got := fake.started[1]
	fake.sandboxMu.Unlock()
	if !proto.Equal(got, want.Main) {
		t.Errorf("Start's main container:\n%v\nwant BuildPodSpec's:\n%v", got, want.Main)
	}

	refused := func(what string, r StartRequest, detail string) {
		t.Helper()
		before := len(fake.startedNames())
		err := client.Start(context.Background(), r)
		var werr *Error
		if !errors.As(err, &werr) {
			t.Errorf("%s: err = %v, want a refusal", what, err)
			return
		}
		if detail != "" && werr.Detail != detail {
			t.Errorf("%s: detail %q, want %q", what, werr.Detail, detail)
		}
		if len(fake.startedNames()) != before {
			t.Errorf("%s: a container was started", what)
		}
	}
	refused("a name not in the job", StartRequest{RunID: run, Job: j, Container: "cache"}, `the job has no container "cache"`)
	refused("a container already started", StartRequest{RunID: run, Job: j, Container: "db"}, `container "db" has already started`)
	invalid := j
	invalid.Command = nil
	refused("an invalid job", StartRequest{RunID: run, Job: invalid, Container: job.MainContainer}, "")
	refused("a run with no pod", StartRequest{RunID: job.NewRunID(), Job: j, Container: job.MainContainer}, "the run's sandbox is gone")
}

// healthRun creates a run of servicesJob with db's healthcheck test set to
// test, and returns it with its job.
func healthRun(t *testing.T, test ...string) (Client, ServerConfig, *fakeCRI, string, job.Job) {
	t.Helper()
	client, cfg, fake := liveServer(t)
	j := servicesJob()
	if test != nil {
		j.Services[0].Healthcheck.Test = test
	}
	return client, cfg, fake, createRun(t, client, cfg, j), j
}

func TestHealthcheckCMD(t *testing.T) {
	client, _, fake, run, j := healthRun(t)
	fake.execResult = fakeExec{exit: 0, stdout: []byte("accepting connections\n")}
	resp, err := client.Healthcheck(context.Background(), HealthcheckRequest{RunID: run, Job: j, Service: "db"})
	if err != nil || !resp.Healthy || resp.Exited {
		t.Fatalf("Healthcheck = %+v, %v; want healthy", resp, err)
	}
	calls := fake.execCalls()
	want := fakeExecCall{containerID: "ctr-db", cmd: []string{"pg_isready", "-U", "t"}, timeout: 3 * time.Second}
	if len(calls) != 1 || calls[0].containerID != want.containerID || !slices.Equal(calls[0].cmd, want.cmd) || calls[0].timeout != want.timeout {
		t.Errorf("ExecSync calls %+v, want one %+v", calls, want)
	}
	if resp.LogTail != "" {
		t.Errorf("a healthy check carries a log tail %q", resp.LogTail)
	}
}

func TestHealthcheckShell(t *testing.T) {
	client, _, fake, run, j := healthRun(t, "CMD-SHELL", "curl -f x")
	if _, err := client.Healthcheck(context.Background(), HealthcheckRequest{RunID: run, Job: j, Service: "db"}); err != nil {
		t.Fatal(err)
	}
	if calls := fake.execCalls(); len(calls) != 1 || !slices.Equal(calls[0].cmd, []string{"/bin/sh", "-c", "curl -f x"}) {
		t.Errorf("ExecSync calls %+v, want /bin/sh -c 'curl -f x'", calls)
	}
}

func TestHealthcheckFailOutputCapped(t *testing.T) {
	client, cfg, fake, run, j := healthRun(t)
	var log strings.Builder
	for i := range 500 {
		fmt.Fprintf(&log, "2026-11-30T12:00:00.000000000Z stderr F db line %d\n", i)
	}
	if err := os.WriteFile(filepath.Join(cfg.LogRoot, run, "db.log"), []byte(log.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	fake.execResult = fakeExec{exit: 1, stdout: bytes.Repeat([]byte("o"), 10<<10), stderr: []byte("e")}
	resp, err := client.Healthcheck(context.Background(), HealthcheckRequest{RunID: run, Job: j, Service: "db"})
	if err != nil || resp.Healthy || resp.Exited {
		t.Fatalf("Healthcheck = %+v, %v; want unhealthy", resp, err)
	}
	if len(resp.Output) > MaxReportBytes || !strings.HasPrefix(resp.Output, "ooo") {
		t.Errorf("output is %d bytes starting %q; want at most %d of the check's stdout", len(resp.Output), resp.Output[:min(3, len(resp.Output))], MaxReportBytes)
	}
	if resp.LogTail == "" || len(resp.LogTail) > MaxReportBytes || !strings.HasSuffix(resp.LogTail, "db line 499\n") {
		t.Errorf("log tail is %d bytes ending %q; want at most %d ending with the last line", len(resp.LogTail), resp.LogTail[max(0, len(resp.LogTail)-20):], MaxReportBytes)
	}
	if strings.Contains(resp.LogTail, "stderr F") {
		t.Errorf("log tail carries CRI framing: %q", resp.LogTail[:min(80, len(resp.LogTail))])
	}
}

// Output comes from stdout and stderr in that order.
func TestHealthcheckOutputOrder(t *testing.T) {
	client, _, fake, run, j := healthRun(t)
	fake.execResult = fakeExec{exit: 2, stdout: []byte("out\n"), stderr: []byte("err\n")}
	resp, _ := client.Healthcheck(context.Background(), HealthcheckRequest{RunID: run, Job: j, Service: "db"})
	if resp.Output != "out\nerr\n" {
		t.Errorf("output %q, want stdout then stderr", resp.Output)
	}
}

func TestHealthcheckExited(t *testing.T) {
	client, _, fake, run, j := healthRun(t)
	fake.sandboxMu.Lock()
	fake.containers["db"] = &runtimeapi.ContainerStatus{Id: "ctr-db", State: runtimeapi.ContainerState_CONTAINER_EXITED, ExitCode: 1}
	fake.sandboxMu.Unlock()
	resp, err := client.Healthcheck(context.Background(), HealthcheckRequest{RunID: run, Job: j, Service: "db"})
	if err != nil || !resp.Exited || resp.Healthy {
		t.Errorf("Healthcheck = %+v, %v; want exited", resp, err)
	}
	if calls := fake.execCalls(); len(calls) != 0 {
		t.Errorf("ran a check in an exited container: %+v", calls)
	}
}

// Every check's answer, healthy, not or exited, carries the run's usage so
// far, so a run waiting on its services is metered.
func TestHealthcheckReportsUsage(t *testing.T) {
	want := Usage{MemoryPeak: 1000, MemoryCurrent: 500, CPUUsec: 1234}
	for name, setup := range map[string]func(*fakeCRI){
		"healthy":   func(f *fakeCRI) { f.execResult = fakeExec{exit: 0} },
		"unhealthy": func(f *fakeCRI) { f.execResult = fakeExec{exit: 1} },
		"exited": func(f *fakeCRI) {
			f.sandboxMu.Lock()
			f.containers["db"] = &runtimeapi.ContainerStatus{Id: "ctr-db", State: runtimeapi.ContainerState_CONTAINER_EXITED, ExitCode: 1}
			f.sandboxMu.Unlock()
		},
	} {
		t.Run(name, func(t *testing.T) {
			client, cfg, fake, run, j := healthRun(t)
			setup(fake)
			writeUsageFiles(t, cfg, run, "1000\n", "500\n", "usage_usec 1234\nuser_usec 1000\n")
			resp, err := client.Healthcheck(context.Background(), HealthcheckRequest{RunID: run, Job: j, Service: "db"})
			if err != nil || resp.Usage != want {
				t.Errorf("Healthcheck = %+v, %v; want usage %+v", resp, err, want)
			}
		})
	}
}

// A check that runs past its timeout is a failed check, not an error.
func TestHealthcheckTimedOut(t *testing.T) {
	client, _, fake, run, j := healthRun(t)
	fake.execResult = fakeExec{err: fmt.Errorf("%w: rpc error: code = DeadlineExceeded desc = timeout 3s exceeded", cri.ErrExecTimedOut)}
	resp, err := client.Healthcheck(context.Background(), HealthcheckRequest{RunID: run, Job: j, Service: "db"})
	if err != nil || resp.Healthy || resp.Exited || resp.Output != "the healthcheck timed out after 3s" {
		t.Errorf("Healthcheck = %+v, %v; want unhealthy, saying it timed out", resp, err)
	}
}

func TestHealthcheckExecError(t *testing.T) {
	client, _, fake, run, j := healthRun(t)
	runsc := `rpc error: code = Unknown desc = failed to exec in container: OCI runtime exec failed: executing command "pg_isready" in sandbox: error finding executable "pg_isready" in PATH [/usr/local/sbin /usr/local/bin]: no such file or directory: unknown`
	fake.execResult = fakeExec{err: fmt.Errorf("%w: %s", cri.ErrExecCannotRun, runsc)}
	resp, err := client.Healthcheck(context.Background(), HealthcheckRequest{RunID: run, Job: j, Service: "db"})
	if err == nil || resp.Error == "" || resp.Healthy {
		t.Fatalf("Healthcheck = %+v, %v; want an error", resp, err)
	}
	if want := `service "db"'s healthcheck could not run in its image`; resp.Detail != want {
		t.Errorf("detail %q, want %q", resp.Detail, want)
	}
	if strings.Contains(resp.Detail, "runsc") || strings.Contains(resp.Detail, "/usr") || strings.Contains(resp.Detail, "OCI") {
		t.Errorf("detail %q passes on the runtime's text", resp.Detail)
	}
	if !strings.Contains(resp.Error, "pg_isready") {
		t.Errorf("error %q lost the runtime's text, which the runner logs", resp.Error)
	}
}

// A check that failed to start because its container exited meanwhile is
// reported as the exit.
func TestHealthcheckExitedDuringCheck(t *testing.T) {
	client, _, fake, run, j := healthRun(t)
	fake.execResult = fakeExec{err: fmt.Errorf("%w: container is not running", cri.ErrExecCannotRun)}
	// The container exits as the check starts.
	fake.afterExec = func() {
		fake.containers["db"] = &runtimeapi.ContainerStatus{Id: "ctr-db", State: runtimeapi.ContainerState_CONTAINER_EXITED}
	}
	resp, err := client.Healthcheck(context.Background(), HealthcheckRequest{RunID: run, Job: j, Service: "db"})
	if err != nil || !resp.Exited || resp.Healthy {
		t.Errorf("Healthcheck = %+v, %v; want exited", resp, err)
	}
}

// The warden runs only the check the job declares for that service.
func TestHealthcheckOnlyDeclared(t *testing.T) {
	client, _, fake, run, j := healthRun(t)
	j.Services = append(j.Services, job.Service{Name: "cache", Image: "docker.io/library/redis:8"})
	for _, name := range []string{"cache", "nope", job.MainContainer} {
		_, err := client.Healthcheck(context.Background(), HealthcheckRequest{RunID: run, Job: j, Service: name})
		var werr *Error
		if !errors.As(err, &werr) || werr.Detail == "" {
			t.Errorf("%s: err = %v, want a refusal with a detail", name, err)
		}
	}
	if calls := fake.execCalls(); len(calls) != 0 {
		t.Errorf("ran checks the job didn't declare: %+v", calls)
	}
	if _, err := client.Healthcheck(context.Background(), HealthcheckRequest{RunID: job.NewRunID(), Job: j, Service: "db"}); err == nil {
		t.Error("a healthcheck in a run with no pod was not refused")
	}
}

// A request naming two operations gets no answer, whichever two they are.
func TestRequestWithTwoOperationsRefused(t *testing.T) {
	client, cfg, fake := liveServer(t)
	run := createRun(t, client, cfg, servicesJob())
	before := len(fake.startedNames())
	var resp StartResponse
	err := client.call(context.Background(), request{
		Start:       &StartRequest{RunID: run, Job: servicesJob(), Container: job.MainContainer},
		Healthcheck: &HealthcheckRequest{RunID: run, Job: servicesJob(), Service: "db"},
	}, &resp)
	if err == nil {
		t.Errorf("a request naming Start and Healthcheck was answered: %+v", resp)
	}
	if len(fake.startedNames()) != before || len(fake.execCalls()) != 0 {
		t.Error("a request naming two operations ran one")
	}
}

// boundedCtx ends 8 s into the test, so a blocked call that nothing
// cancels fails the test instead of hanging it.
func boundedCtx(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// stopPromptly runs Stop, which must return well before a blocked call's
// own limits would end it, and checks the blocked call's context was
// cancelled.
func stopPromptly(t *testing.T, client Client, fake *fakeCRI, run string) {
	t.Helper()
	began := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := client.Stop(ctx, run); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if took := time.Since(began); took > 2*time.Second {
		t.Errorf("Stop took %v", took)
	}
	if err := waitSignal(t, fake.unblocked, "the blocked call to end"); !errors.Is(err, context.Canceled) {
		t.Errorf("the blocked call ended with %v, want it cancelled", err)
	}
}

// Stop cancels a Healthcheck in flight before it waits for the run's lock.
func TestStopCancelsHealthcheck(t *testing.T) {
	client, cfg, fake := liveServer(t)
	j := servicesJob()
	run := createRun(t, client, cfg, j)
	fake.blockExec.Store(true)
	done := make(chan error, 1)
	go func() {
		_, err := client.Healthcheck(boundedCtx(t), HealthcheckRequest{RunID: run, Job: j, Service: "db"})
		done <- err
	}()
	waitSignal(t, fake.blocked, "the healthcheck's exec")
	stopPromptly(t, client, fake, run)
	if err := waitSignal(t, done, "the healthcheck's answer"); err == nil {
		t.Error("a healthcheck cut short by Stop reported no error")
	}
}

// Stop cancels a Start in flight before it waits for the run's lock.
func TestStopCancelsStart(t *testing.T) {
	client, cfg, fake := liveServer(t)
	j := servicesJob()
	run := createRun(t, client, cfg, j)
	fake.blockStarts.Store(true)
	done := make(chan error, 1)
	go func() {
		done <- client.Start(boundedCtx(t), StartRequest{RunID: run, Job: j, Container: job.MainContainer})
	}()
	waitSignal(t, fake.blocked, "the start")
	stopPromptly(t, client, fake, run)
	if err := waitSignal(t, done, "Start's answer"); err == nil {
		t.Error("a Start cut short by Stop reported no error")
	}
}

// A Start runs under the warden's create timeout, as a Create does.
func TestStartTimesOut(t *testing.T) {
	client, cfg, fake := liveServerWith(t, func(s *server) { s.createTimeout = 300 * time.Millisecond })
	j := servicesJob()
	run := createRun(t, client, cfg, j)
	fake.blockStarts.Store(true)
	began := time.Now()
	err := client.Start(boundedCtx(t), StartRequest{RunID: run, Job: j, Container: job.MainContainer})
	if err == nil {
		t.Fatal("a Start past the create timeout succeeded")
	}
	if took := time.Since(began); took > 3*time.Second {
		t.Errorf("Start took %v with a 300ms timeout", took)
	}
	if err := waitSignal(t, fake.unblocked, "the blocked start to end"); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("the blocked start ended with %v, want its deadline", err)
	}
}

// While the job's own container waits to be started, the run is running
// and has no log yet: main.log doesn't exist until Start creates main.
func TestStatusWhileMainWaits(t *testing.T) {
	client, cfg, _ := liveServer(t)
	j := servicesJob()
	run := createRun(t, client, cfg, j)
	st, err := client.Status(context.Background(), run)
	if err != nil || st.State != StateRunning || st.LogPath != "" {
		t.Errorf("Status before main starts = %+v, %v; want running with no log path", st, err)
	}
	if err := client.Start(context.Background(), StartRequest{RunID: run, Job: j, Container: job.MainContainer}); err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(cfg.LogRoot, run, "main.log")
	if st, err := client.Status(context.Background(), run); err != nil || st.State != StateRunning || st.LogPath != want {
		t.Errorf("Status once main started = %+v, %v; want running with log path %s", st, err, want)
	}
}

func TestWardenRefusesNativeJob(t *testing.T) {
	s := newServer(ServerConfig{}, nil, nil)
	j := job.Job{Target: job.TargetMacOS, Command: []string{"true"}}
	_, create := s.doCreate(t.Context(), CreateRequest{RunID: testRun, Job: j})
	start := s.doStart(t.Context(), StartRequest{RunID: testRun, Job: j, Container: job.MainContainer})
	_, check := s.doHealthcheck(t.Context(), HealthcheckRequest{RunID: testRun, Job: j, Service: "db"})
	for op, err := range map[string]error{"create": create, "start": start, "healthcheck": check} {
		var ref *refusal
		if !errors.As(err, &ref) || !strings.Contains(ref.detail, "target \"macos\"") {
			t.Errorf("%s refusal: %v", op, err)
		}
	}
}

// stageArtifacts makes run's staged artifacts directory, as the runner
// does, holding one file, and returns its path.
func stageArtifacts(t *testing.T, cfg ServerConfig, run string) string {
	t.Helper()
	dir := filepath.Join(cfg.StagingRoot, run+job.ArtifactsStagingSuffix)
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "marker"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

// startedMain is the job's container as the fake CRI was asked to start it.
func startedMain(t *testing.T, fake *fakeCRI) *runtimeapi.ContainerConfig {
	t.Helper()
	fake.sandboxMu.Lock()
	defer fake.sandboxMu.Unlock()
	for _, c := range fake.started {
		if c.GetMetadata().GetName() == mainName {
			return c
		}
	}
	t.Fatal("the job's container was not started")
	return nil
}

// hasArtifactsMount reports whether c mounts hostPath at job.ArtifactsMount.
func hasArtifactsMount(c *runtimeapi.ContainerConfig, hostPath string) bool {
	for _, m := range c.Mounts {
		if m.ContainerPath == job.ArtifactsMount && m.HostPath == hostPath && !m.Readonly {
			return true
		}
	}
	return false
}

// On a Linux host, Create moves the staged artifacts directory into the
// workspace root, as it moves the workspace, and mounts it in the job's
// container.
func TestCreatePlacesArtifactsDir(t *testing.T) {
	client, cfg, fake := liveServer(t)
	run := stageRun(t, cfg)
	staged := stageArtifacts(t, cfg, run)
	if _, err := client.Create(context.Background(), CreateRequest{RunID: run, Job: simpleJob(), Artifacts: true}); err != nil {
		t.Fatalf("Create: %v", err)
	}
	placed := filepath.Join(cfg.WorkspaceRoot, run+job.ArtifactsStagingSuffix)
	if _, err := os.Stat(filepath.Join(placed, "marker")); err != nil {
		t.Errorf("artifacts directory not in the workspace root: %v", err)
	}
	if _, err := os.Lstat(staged); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("artifacts directory still in staging (lstat err %v)", err)
	}
	if !hasArtifactsMount(startedMain(t, fake), placed) {
		t.Errorf("job's container does not mount %s read-write at %s", placed, job.ArtifactsMount)
	}
}

// A Create that does not ask for artifacts (the egress self-check's probe)
// places no directory and mounts none, even if one is staged.
func TestCreateWithoutArtifactsPlacesNone(t *testing.T) {
	client, cfg, fake := liveServer(t)
	run := stageRun(t, cfg)
	staged := stageArtifacts(t, cfg, run)
	if _, err := client.Create(context.Background(), CreateRequest{RunID: run, Job: simpleJob()}); err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(cfg.WorkspaceRoot, run+job.ArtifactsStagingSuffix)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("an artifacts directory was placed (lstat err %v)", err)
	}
	if _, err := os.Stat(staged); err != nil {
		t.Errorf("staged artifacts directory moved: %v", err)
	}
	for _, m := range startedMain(t, fake).Mounts {
		if m.ContainerPath == job.ArtifactsMount {
			t.Errorf("job's container mounts %s: %v", job.ArtifactsMount, m)
		}
	}
}

// A failed Create puts the artifacts directory back in staging.
func TestCreateUndoReturnsArtifactsDir(t *testing.T) {
	cfg, _ := testConfig(t)
	client := startFakeServer(t, cfg, newFakeCRI(false), nil) // RunPod fails
	run := stageRun(t, cfg)
	staged := stageArtifacts(t, cfg, run)
	if _, err := client.Create(context.Background(), CreateRequest{RunID: run, Job: simpleJob(), Artifacts: true}); err == nil {
		t.Fatal("Create succeeded against a fake CRI that cannot run pods")
	}
	if _, err := os.Stat(filepath.Join(staged, "marker")); err != nil {
		t.Errorf("artifacts directory not back in staging: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(cfg.WorkspaceRoot, run+job.ArtifactsStagingSuffix)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("artifacts directory left in the workspace root (lstat err %v)", err)
	}
}

// On a Linux host, Stop moves the artifacts directory back to staging, where
// the Artifacts operation reads it, and a second Stop finds nothing to do.
func TestStopMovesArtifactsDirBack(t *testing.T) {
	cfg, _ := testConfig(t)
	client := startFakeServer(t, cfg, newFakeCRI(false), nil)
	run := job.NewRunID()
	placed := filepath.Join(cfg.WorkspaceRoot, run+job.ArtifactsStagingSuffix)
	if err := os.Mkdir(placed, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(placed, "out.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Stop(context.Background(), run); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(cfg.StagingRoot, run+job.ArtifactsStagingSuffix, "out.txt")); err != nil {
		t.Errorf("artifacts directory not back in staging: %v", err)
	}
	if _, err := os.Lstat(placed); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("artifacts directory left in the workspace root (lstat err %v)", err)
	}
	if _, err := client.Stop(context.Background(), run); err != nil {
		t.Errorf("second Stop: %v", err)
	}
}
