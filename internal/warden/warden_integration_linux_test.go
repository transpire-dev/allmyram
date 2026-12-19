// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

//go:build integration

package warden

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"allmyram.org/internal/cri"
	"allmyram.org/internal/jobslice"
	"allmyram.org/internal/probebin"
	"allmyram.org/job"
)

// installedConfigPath is the config allmyram-warden install writes.
const installedConfigPath = "/etc/allmyram/warden.json"

// testWorkRoot is the warden-owned directory the tests make their staging,
// workspaces and logs under.
const testWorkRoot = "/var/lib/allmyram/warden"

// egressSubnet is the allmyram-egress CNI network every pod must land on.
var egressSubnet = netip.MustParsePrefix("10.78.0.0/24")

// installedConfig reads the config of the runner these tests run on and
// points it at a fresh scratch directory of the test's own: the tests run as
// allmyram-warden, so they are both the warden's caller and the job's uid.
func installedConfig(t *testing.T) ServerConfig {
	t.Helper()
	b, err := os.ReadFile(installedConfigPath)
	if err != nil {
		t.Fatalf("%v: run allmyram-warden install on this host first", err)
	}
	cfg, err := ParseConfig(b)
	if err != nil {
		t.Fatalf("%s: %v", installedConfigPath, err)
	}
	root, err := os.MkdirTemp(testWorkRoot, "test-")
	if err != nil {
		t.Fatalf("%v: run allmyram-warden install on this host first", err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(root); err != nil {
			t.Error(err)
		}
	})
	// containerd writes the CRI log files as root. Install gives the logs
	// directory a default ACL that keeps them readable by allmyram-warden,
	// so the test's log root lives inside it and inherits that ACL.
	logRoot, err := os.MkdirTemp(filepath.Join(testWorkRoot, "logs"), "test-")
	if err != nil {
		t.Fatalf("%v: run allmyram-warden install on this host first", err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(logRoot); err != nil {
			t.Error(err)
		}
	})
	cfg.Socket = filepath.Join(t.TempDir(), "warden.sock")
	cfg.StagingRoot = filepath.Join(root, "staging")
	cfg.WorkspaceRoot = filepath.Join(root, "workspaces")
	cfg.LogRoot = logRoot
	for _, d := range []string{cfg.StagingRoot, cfg.WorkspaceRoot} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// The probe the justfile built into the test binary, as the installed
	// warden carries its own.
	var perr error
	if cfg.Probe, perr = probebin.Binary(); perr != nil || len(cfg.Probe) == 0 {
		t.Fatalf("the test binary carries no probe (%v): run the tests through just test-linux", perr)
	}
	cfg.AllowedUID = uint32(os.Getuid())
	cfg.RunnerUID = int64(os.Getuid())
	cfg.RunnerGID = int64(os.Getgid())
	cfg.Logger = slog.New(slog.NewTextHandler(testLogWriter{t}, nil))
	return cfg
}

func startTestWarden(t *testing.T) (Client, ServerConfig) {
	t.Helper()
	cfg := installedConfig(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Serve(ctx, cfg) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Serve: %v", err)
		}
	})
	waitFor(t, 5*time.Second, func() bool { _, err := os.Stat(cfg.Socket); return err == nil })
	return Client{Socket: cfg.Socket}, cfg
}

// testLogWriter sends the warden's log lines to the test log, shown only
// for failing tests or with -test.v.
type testLogWriter struct{ t *testing.T }

func (w testLogWriter) Write(p []byte) (int, error) {
	w.t.Log(strings.TrimRight(string(p), "\n"))
	return len(p), nil
}

func waitFor(t *testing.T, limit time.Duration, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(limit)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("condition not met within %v", limit)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// stage makes a fresh run's staged workspace, and removes it (and whatever
// else of the run remains) when the test ends.
func stage(t *testing.T, client Client, cfg ServerConfig) string {
	t.Helper()
	runID := job.NewRunID()
	staging := filepath.Join(cfg.StagingRoot, runID)
	if err := os.Mkdir(staging, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		if _, err := client.Stop(ctx, runID); err != nil {
			t.Errorf("cleanup Stop: %v", err)
		}
		_ = os.RemoveAll(staging)
	})
	return runID
}

func limits(memMiB int64) job.Limits {
	return job.Limits{MemoryBytes: memMiB << 20, CPUMillis: 1000, Pids: 256}
}

// runToExit creates the run, waits for its main container to exit, and
// returns the final status and the main container's log.
func runToExit(t *testing.T, client Client, cfg ServerConfig, j job.Job) (StatusResponse, string) {
	t.Helper()
	return runStagedToExit(t, client, cfg, stage(t, client, cfg), j)
}

// runStagedToExit is runToExit for a run whose staged workspace the caller
// has already filled.
func runStagedToExit(t *testing.T, client Client, cfg ServerConfig, runID string, j job.Job) (StatusResponse, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	created, err := client.Create(ctx, CreateRequest{RunID: runID, Job: j})
	if err != nil {
		t.Fatal(err)
	}
	if ip, err := netip.ParseAddr(created.PodIP); err != nil || !egressSubnet.Contains(ip) {
		t.Errorf("pod IP %q is not on the egress network %v", created.PodIP, egressSubnet)
	}
	var st StatusResponse
	waitFor(t, 2*time.Minute, func() bool {
		st, err = client.Status(ctx, runID)
		if err != nil {
			t.Fatal(err)
		}
		return st.State == StateExited
	})
	if want := filepath.Join(cfg.LogRoot, runID, "main.log"); st.LogPath != want {
		t.Errorf("LogPath = %q, want %q", st.LogPath, want)
	}
	log, err := os.ReadFile(st.LogPath)
	if err != nil {
		t.Fatal(err)
	}
	return st, string(log)
}

func TestCreateRunsInGVisor(t *testing.T) {
	client, cfg := startTestWarden(t)
	st, log := runToExit(t, client, cfg, job.Job{
		Image: "docker.io/library/alpine:3.20", Command: []string{"dmesg"}, Limits: limits(256),
	})
	if st.ExitCode != 0 {
		t.Errorf("exit %d (%s), want 0; log:\n%s", st.ExitCode, st.Reason, log)
	}
	if !strings.Contains(log, "gVisor") {
		t.Errorf("log does not mention gVisor:\n%s", log)
	}
}

// A workspace the runner gave a repository answers git as the job's uid:
// status and diff are clean, the repository's top is /workspace, and git's
// ownership check passes with no safe.directory setting from the job.
func TestWorkspaceRepositoryAnswersGitInGVisor(t *testing.T) {
	client, cfg := startTestWarden(t)
	runID := stage(t, client, cfg)
	_, snap := stageSnapshotRepo(t, filepath.Join(cfg.StagingRoot, runID), "feature/x")
	entrypoint := []string{"sh", "-c"}
	script := `echo "uid=$(id -u)"
echo "status=[$(git status --porcelain 2>&1)]"
git diff --exit-code >/dev/null 2>&1 && echo diff=clean
echo "toplevel=$(git rev-parse --show-toplevel 2>&1)"
echo "head=$(git rev-parse HEAD 2>&1)"
echo "branch=$(git branch --show-current 2>&1)"
echo "files=$(git ls-files 2>&1 | tr '\n' ' ')"
echo "commits=$(git rev-list --count HEAD 2>&1)"
echo "edit" > f.txt
echo "status after edit=[$(git status --porcelain 2>&1)]"`
	st, log := runStagedToExit(t, client, cfg, runID, job.Job{
		Image: "docker.io/alpine/git:latest", Entrypoint: &entrypoint, Command: []string{script}, Limits: limits(256),
	})
	if st.ExitCode != 0 {
		t.Errorf("exit %d (%s); log:\n%s", st.ExitCode, st.Reason, log)
	}
	for _, want := range []string{
		fmt.Sprintf("uid=%d", os.Getuid()),
		"status=[]",
		"diff=clean",
		"toplevel=/workspace",
		"head=" + snap,
		"branch=feature/x",
		"files=f.txt old.txt rel run.sh sub/g.txt ",
		"commits=1",
		"status after edit=[ M f.txt]",
	} {
		if !strings.Contains(log, want+"\n") {
			t.Errorf("log lacks %q:\n%s", want, log)
		}
	}
}

func TestLimitEnforced(t *testing.T) {
	client, cfg := startTestWarden(t)
	allocate := func(mib int) job.Job {
		code := fmt.Sprintf("b = b'x' * (%d * 2**20); print('allocated', len(b) >> 20, 'MiB', flush=True)", mib)
		return job.Job{
			Image: "docker.io/library/python:3.13-alpine", Command: []string{"python3", "-c", code}, Limits: limits(256),
		}
	}
	st, log := runToExit(t, client, cfg, allocate(512))
	if st.ExitCode != 137 || st.Reason != "OOMKilled" {
		t.Errorf("512 MiB under a 256 MiB limit: exit %d (%s), want 137 (OOMKilled); log:\n%s", st.ExitCode, st.Reason, log)
	}
	st, log = runToExit(t, client, cfg, allocate(128))
	if st.ExitCode != 0 || !strings.Contains(log, "allocated 128 MiB") {
		t.Errorf("128 MiB control: exit %d (%s), want 0; log:\n%s", st.ExitCode, st.Reason, log)
	}
	if st.MemoryPeak < 128<<20 {
		t.Errorf("control's memory peak %d is below the 128 MiB it allocated", st.MemoryPeak)
	}
}

func TestStopRemovesSandboxAndJobSlice(t *testing.T) {
	client, cfg := startTestWarden(t)
	runID := stage(t, client, cfg)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	if _, err := client.Create(ctx, CreateRequest{RunID: runID, Job: job.Job{
		Image: "docker.io/library/alpine:3.20", Command: []string{"sleep", "300"}, Limits: limits(256),
	}}); err != nil {
		t.Fatal(err)
	}
	if st, err := client.Status(ctx, runID); err != nil || st.State != StateRunning {
		t.Fatalf("Status before Stop = %+v, %v; want running", st, err)
	}
	if _, err := client.Stop(ctx, runID); err != nil {
		t.Fatal(err)
	}
	assertRunGone(t, cfg, runID)
	if _, err := client.Stop(ctx, runID); err != nil {
		t.Errorf("second Stop: %v", err)
	}
	if _, err := client.Stop(ctx, job.NewRunID()); err != nil {
		t.Errorf("Stop of an unknown run: %v", err)
	}
	if st, err := client.Status(ctx, runID); err != nil || st.State != StateUnknown {
		t.Errorf("Status after Stop = %+v, %v; want unknown", st, err)
	}
}

func TestCreateWithAMissingImageChangesNothing(t *testing.T) {
	client, cfg := startTestWarden(t)
	runID := stage(t, client, cfg)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	_, err := client.Create(ctx, CreateRequest{RunID: runID, Job: job.Job{
		Image: "docker.io/library/allmyram-no-such-image:0", Command: []string{"true"}, Limits: limits(256),
	}})
	if err == nil || !strings.Contains(err.Error(), "pull") {
		t.Fatalf("Create with a missing image: err = %v, want a pull error", err)
	}
	assertRunGone(t, cfg, runID)
}

// assertRunGone checks that no pod carries the run's label, its job slice's cgroup
// is gone, and its workspace is back in staging.
func assertRunGone(t *testing.T, cfg ServerConfig, runID string) {
	t.Helper()
	c, err := cri.New(cfg.CRISocket)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	pods, err := c.PodsLabelled(context.Background(), map[string]string{LabelRunID: runID})
	if err != nil {
		t.Fatal(err)
	}
	if len(pods) != 0 {
		t.Errorf("pods still labelled %s: %v", runID, pods)
	}
	if _, err := os.Stat(jobslice.Dir(cfg.JobSlice, runID)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("job slice's cgroup still present (stat err %v)", err)
	}
	if _, err := os.Stat(filepath.Join(cfg.WorkspaceRoot, runID)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("workspace still in the workspace root (stat err %v)", err)
	}
	if fi, err := os.Stat(filepath.Join(cfg.StagingRoot, runID)); err != nil || !fi.IsDir() {
		t.Errorf("workspace not back in staging: %v", err)
	}
}

func TestCreateRefusesUnsafeStagedWorkspace(t *testing.T) {
	client, cfg := startTestWarden(t)
	target := t.TempDir()
	cases := map[string]func(path string) error{
		"symlink to a directory": func(path string) error { return os.Symlink(target, path) },
		"regular file":           func(path string) error { return os.WriteFile(path, []byte("x"), 0o644) },
	}
	for name, place := range cases {
		t.Run(name, func(t *testing.T) {
			runID := job.NewRunID()
			staging := filepath.Join(cfg.StagingRoot, runID)
			if err := place(staging); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Remove(staging) })
			want, err := os.Lstat(staging)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
			defer cancel()
			_, err = client.Create(ctx, CreateRequest{RunID: runID, Job: job.Job{
				Image: "docker.io/library/alpine:3.20", Command: []string{"true"}, Limits: limits(256),
			}})
			if err == nil || !strings.Contains(err.Error(), "not a real directory") {
				t.Fatalf("Create: err = %v, want a workspace refusal", err)
			}
			got, err := os.Lstat(staging)
			if err != nil || got.Mode().Type() != want.Mode().Type() {
				t.Errorf("staged entry not back as it was: %v, %v", got, err)
			}
			if _, err := os.Lstat(filepath.Join(cfg.WorkspaceRoot, runID)); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("entry left in the workspace root (lstat err %v)", err)
			}
			if _, err := os.Stat(jobslice.Dir(cfg.JobSlice, runID)); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("job slice's cgroup left behind (stat err %v)", err)
			}
		})
	}
}

// A pad staged beside the workspace is mounted into the main container,
// readable and writable there, and comes back to staging at Stop with what the
// job wrote.
func TestPadMountedInGVisor(t *testing.T) {
	client, cfg := startTestWarden(t)
	runID := stage(t, client, cfg)
	pads := filepath.Join(cfg.StagingRoot, runID+".pads")
	t.Cleanup(func() { _ = os.RemoveAll(pads) })
	for _, name := range []string{"p", "ro"} {
		if err := os.MkdirAll(filepath.Join(pads, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(pads, "p", "in"), []byte("from the host\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	if _, err := client.Create(ctx, CreateRequest{RunID: runID, Job: job.Job{
		Image:   "docker.io/library/alpine:3.20",
		Command: []string{"sh", "-c", "cat /pad/in && echo out > /pad/out && { echo x > /ro/f && echo WROTE-READ-ONLY; true; }"},
		Pads: []job.Pad{
			{Name: "p", Scope: job.PadRepo, Path: "/pad"},
			{Name: "ro", Scope: job.PadGlobal, Path: "/ro", ReadOnly: true},
		},
		Limits: limits(256),
	}}); err != nil {
		t.Fatal(err)
	}
	var st StatusResponse
	waitFor(t, 2*time.Minute, func() bool {
		var err error
		if st, err = client.Status(ctx, runID); err != nil {
			t.Fatal(err)
		}
		return st.State == StateExited
	})
	log, err := os.ReadFile(st.LogPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(log), "WROTE-READ-ONLY") {
		t.Errorf("a write to the read-only pad succeeded; log:\n%s", log)
	}
	if st.ExitCode != 0 || !strings.Contains(string(log), "from the host") {
		t.Errorf("exit %d (%s); log:\n%s", st.ExitCode, st.Reason, log)
	}
	if _, err := client.Stop(ctx, runID); err != nil {
		t.Fatal(err)
	}
	out, err := os.ReadFile(filepath.Join(pads, "p", "out"))
	if err != nil || string(out) != "out\n" {
		t.Errorf("pad file after Stop = %q, %v; want %q", out, err, "out\n")
	}
	if _, err := os.Stat(filepath.Join(pads, "ro", "f")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("read-only pad gained a file (stat err %v)", err)
	}
	for _, name := range []string{"p", "ro"} {
		if _, err := os.Lstat(filepath.Join(cfg.WorkspaceRoot, runID+".pad-"+name)); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("pad %s left in the workspace root (lstat err %v)", name, err)
		}
	}
}

// A service's healthcheck runs in its own container, and the job's own
// container starts only when asked, once the service is healthy.
func TestComposeServicesIntegration(t *testing.T) {
	client, cfg := startTestWarden(t)
	j := job.Job{
		Image: "docker.io/library/postgres:18",
		// main runs as a uid with no passwd entry, so libpq needs the user
		// named (experiment 29).
		Command: []string{"psql", "-h", "db", "-U", "postgres", "-c", "select 1"},
		Env:     map[string]string{"PGPASSWORD": "t"},
		Limits:  limits(1024),
		Services: []job.Service{{
			Name: "db", Image: "docker.io/library/postgres:18",
			Env: map[string]string{"POSTGRES_PASSWORD": "t"},
			// -h localhost checks over TCP: the image's init runs a
			// temporary server on the unix socket alone, which a socket
			// check would pass before the real server listens.
			Healthcheck: &job.Healthcheck{Test: []string{"CMD", "pg_isready", "-h", "localhost", "-U", "postgres"},
				Interval: time.Second, Timeout: 5 * time.Second, StartInterval: time.Second, Retries: 3},
		}},
		DependsOn: []job.Dependency{{Service: "db", Condition: job.ServiceHealthy}},
	}
	runID := stage(t, client, cfg)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	if _, err := client.Create(ctx, CreateRequest{RunID: runID, Job: j}); err != nil {
		t.Fatal(err)
	}
	if st, err := client.Status(ctx, runID); err != nil || st.State != StateRunning {
		t.Fatalf("Status before main starts = %+v, %v; want running", st, err)
	}
	check := HealthcheckRequest{RunID: runID, Job: j, Service: "db"}
	var last HealthcheckResponse
	waitFor(t, 2*time.Minute, func() bool {
		var err error
		if last, err = client.Healthcheck(ctx, check); err != nil {
			t.Fatalf("Healthcheck: %v (%+v)", err, last)
		}
		if last.Exited {
			t.Fatalf("db exited; its log ends:\n%s", last.LogTail)
		}
		return last.Healthy
	})
	if err := client.Start(ctx, StartRequest{RunID: runID, Job: j, Container: job.MainContainer}); err != nil {
		t.Fatalf("Start main: %v", err)
	}
	var st StatusResponse
	waitFor(t, 2*time.Minute, func() bool {
		var err error
		if st, err = client.Status(ctx, runID); err != nil {
			t.Fatal(err)
		}
		return st.State == StateExited
	})
	if st.ExitCode != 0 {
		log, _ := os.ReadFile(st.LogPath)
		t.Errorf("main exited %d (%s); log:\n%s", st.ExitCode, st.Reason, log)
	}

	// A check that outlives its timeout is unhealthy, and the warden answers
	// soon after the timeout.
	slow := j
	slow.Services = []job.Service{j.Services[0]}
	slow.Services[0].Healthcheck = &job.Healthcheck{Test: []string{"CMD", "sleep", "60"},
		Interval: time.Second, Timeout: 2 * time.Second, StartInterval: time.Second, Retries: 1}
	began := time.Now()
	resp, err := client.Healthcheck(ctx, HealthcheckRequest{RunID: runID, Job: slow, Service: "db"})
	if took := time.Since(began); err != nil || resp.Healthy || resp.Exited || took > 5*time.Second {
		t.Errorf("slow check = %+v, %v after %v; want unhealthy within 5s", resp, err, took)
	}

	// A check whose program isn't in the image can't run, and says so in
	// allmyram's words.
	missing := j
	missing.Services = []job.Service{j.Services[0]}
	missing.Services[0].Healthcheck = &job.Healthcheck{Test: []string{"CMD", "no-such-binary"},
		Interval: time.Second, Timeout: 2 * time.Second, StartInterval: time.Second, Retries: 1}
	resp, err = client.Healthcheck(ctx, HealthcheckRequest{RunID: runID, Job: missing, Service: "db"})
	if want := `service "db"'s healthcheck could not run in its image`; err == nil || resp.Detail != want {
		t.Errorf("missing binary = %+v, %v; want detail %q", resp, err, want)
	}
}

// proxySelfDial serves HTTP on every address of the pod (a dual-stack
// wildcard socket), prints the proxy variables it was given, then fetches
// itself through urllib, which honours them, at each address a process dials
// its own pod by, so the script exits non-zero if the variables send one of
// them to the proxy. It leaves out the bracketed IPv6 addresses: urllib
// matches them only against bracketed NO_PROXY entries, which NO_PROXY can't
// hold (see TestNoProxyEntriesAreAcceptedByHTTPX).
const proxySelfDial = `
import os, socket, threading, urllib.request
from http.server import HTTPServer, SimpleHTTPRequestHandler

class DualStack(HTTPServer):
    address_family = socket.AF_INET6
    def server_bind(self):
        self.socket.setsockopt(socket.IPPROTO_IPV6, socket.IPV6_V6ONLY, 0)
        super().server_bind()

srv = DualStack(("::", 0), SimpleHTTPRequestHandler)
threading.Thread(target=srv.serve_forever, daemon=True).start()
for k in sorted(os.environ):
    if k.lower().endswith("_proxy"):
        print(k + "=" + os.environ[k], flush=True)
for host in ["0.0.0.0", "127.0.0.1", "localhost"]:
    urllib.request.urlopen("http://%s:%d/" % (host, srv.server_address[1]), timeout=10)
    print("direct", host, flush=True)
`

// Every container sees each proxy variable in both spellings, and a
// process that dials its own pod, even at a wildcard address, goes there
// directly rather than to the proxy.
func TestProxyEnvironmentInGVisor(t *testing.T) {
	client, cfg := startTestWarden(t)
	st, log := runToExit(t, client, cfg, job.Job{
		Image:   "docker.io/library/python:3.13-alpine",
		Command: []string{"python3", "-c", proxySelfDial},
		Limits:  limits(256),
		Services: []job.Service{{
			Name: "svc", Image: "docker.io/library/alpine:3.20", Command: &[]string{"sh", "-c", "env && exec sleep 300"},
		}},
	})
	if st.ExitCode != 0 {
		t.Fatalf("exit %d (%s), want 0; log:\n%s", st.ExitCode, st.Reason, log)
	}
	for _, host := range []string{"0.0.0.0", "127.0.0.1", "localhost"} {
		if !strings.Contains(log, "direct "+host+"\n") {
			t.Errorf("no direct fetch of %s; log:\n%s", host, log)
		}
	}

	runID := filepath.Base(filepath.Dir(st.LogPath))
	noProxy := "localhost,127.0.0.1,::1,0.0.0.0,::," + runID + ",svc"
	var want []string
	for k, v := range map[string]string{"HTTP_PROXY": ProxyURL, "HTTPS_PROXY": ProxyURL, "NO_PROXY": noProxy} {
		want = append(want, k+"="+v+"\n", strings.ToLower(k)+"="+v+"\n")
	}
	svcLog := filepath.Join(filepath.Dir(st.LogPath), "svc.log")
	var svc []byte
	waitFor(t, time.Minute, func() bool {
		svc, _ = os.ReadFile(svcLog)
		return strings.Contains(string(svc), "no_proxy=")
	})
	for _, line := range want {
		if !strings.Contains(log, line) {
			t.Errorf("main lacks %q; log:\n%s", line, log)
		}
		if !strings.Contains(string(svc), line) {
			t.Errorf("svc lacks %q; log:\n%s", line, svc)
		}
	}
}

// processView defines processes(who), which lists every process the
// container can see in /proc, one line each: "<who> sees <pid>: <cmdline>".
const processView = `
import os

def processes(who):
    out = []
    for p in os.listdir("/proc"):
        if p.isdigit():
            try:
                with open("/proc/%s/cmdline" % p, "rb") as f:
                    cmd = f.read().replace(b"\0", b" ").replace(b"\n", b" ")
                out.append("%s sees %s: %s" % (who, p, cmd.decode().strip()))
            except OSError:
                pass
    return "\n".join(out)
`

// isolationService serves its processView on localhost:8080. Its last
// argument names it in the job's /proc, should the job see it.
const isolationService = processView + `
from http.server import HTTPServer, BaseHTTPRequestHandler

class Handler(BaseHTTPRequestHandler):
    def do_GET(self):
        self.send_response(200)
        self.end_headers()
        self.wfile.write(processes("service").encode())

HTTPServer(("127.0.0.1", 8080), Handler).serve_forever()
`

// isolationJob starts a marker process, asks the service over localhost what
// it sees, and prints that and what the job sees itself.
const isolationJob = processView + `
import subprocess, time, urllib.request

marker = subprocess.Popen(["sleep", "3601"])
for _ in range(120):
    try:
        seen = urllib.request.urlopen("http://localhost:8080/", timeout=5).read().decode()
        break
    except OSError:
        time.sleep(0.5)
else:
    raise SystemExit("service never answered on localhost:8080")
print(seen, flush=True)
print(processes("job"), flush=True)
marker.kill()
`

// A service shares the job's network, so it answers on localhost, but not its
// processes: a service often runs as root, and through /proc/<pid>/root it
// could otherwise reach into the job's workspace, pads and artifacts.
func TestServiceCannotSeeTheJobsProcessesInGVisor(t *testing.T) {
	client, cfg := startTestWarden(t)
	st, log := runToExit(t, client, cfg, job.Job{
		Image:   "docker.io/library/python:3.13-alpine",
		Command: []string{"python3", "-c", isolationJob},
		Limits:  limits(256),
		Services: []job.Service{{
			Name: "svc", Image: "docker.io/library/python:3.13-alpine",
			Command: &[]string{"python3", "-c", isolationService, "isolation-service-marker"},
		}},
	})
	if st.ExitCode != 0 {
		t.Fatalf("exit %d (%s), want 0; log:\n%s", st.ExitCode, st.Reason, log)
	}
	sees := func(who, what string) bool {
		for line := range strings.Lines(log) {
			if strings.Contains(line, " "+who+" sees ") && strings.Contains(line, what) {
				return true
			}
		}
		return false
	}
	for _, c := range []struct {
		who, what string
		want      bool
	}{
		{"service", "isolation-service-marker", true},
		{"service", "sleep 3601", false},
		{"job", "sleep 3601", true},
		{"job", "isolation-service-marker", false},
	} {
		if got := sees(c.who, c.what); got != c.want {
			t.Errorf("%s sees %q = %v, want %v", c.who, c.what, got, c.want)
		}
	}
	if t.Failed() {
		t.Logf("log:\n%s", log)
	}
}

// Stop says whether the job's container started, as containerd saw it: not
// while it waited on a service, nor when its start failed, and so when it
// ran. A second Stop finds no pod to look in, and can't say.
func TestStopReportsWhetherTheJobStartedInGVisor(t *testing.T) {
	client, cfg := startTestWarden(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	waiting := func(entrypoint []string) job.Job {
		return job.Job{
			Image: "docker.io/library/alpine:3.20", Entrypoint: &entrypoint, Command: []string{"true"}, Limits: limits(256),
			Services: []job.Service{{
				Name: "svc", Image: "docker.io/library/alpine:3.20", Command: &[]string{"sleep", "300"},
				Healthcheck: &job.Healthcheck{Test: []string{"CMD", "true"},
					Interval: time.Second, Timeout: 5 * time.Second, StartInterval: time.Second, Retries: 3},
			}},
			DependsOn: []job.Dependency{{Service: "svc", Condition: job.ServiceHealthy}},
		}
	}
	stopSays := func(runID string, want *bool) {
		t.Helper()
		resp, err := client.Stop(ctx, runID)
		if err != nil {
			t.Fatalf("Stop: %v", err)
		}
		if got := resp.JobStarted; (got == nil) != (want == nil) || got != nil && *got != *want {
			t.Errorf("Stop's JobStarted = %v, want %v", showBool(got), showBool(want))
		}
	}
	yes, no := true, false

	t.Run("waiting on its service", func(t *testing.T) {
		runID := stage(t, client, cfg)
		if _, err := client.Create(ctx, CreateRequest{RunID: runID, Job: waiting(nil)}); err != nil {
			t.Fatal(err)
		}
		stopSays(runID, &no)
	})
	t.Run("its start failed", func(t *testing.T) {
		runID := stage(t, client, cfg)
		j := waiting([]string{"/no-such-binary"})
		if _, err := client.Create(ctx, CreateRequest{RunID: runID, Job: j}); err != nil {
			t.Fatal(err)
		}
		err := client.Start(ctx, StartRequest{RunID: runID, Job: j, Container: job.MainContainer})
		if err == nil {
			t.Fatal("Start of a job whose entrypoint is missing succeeded")
		}
		t.Logf("Start: %v", err)
		stopSays(runID, &no)
	})
	t.Run("it ran", func(t *testing.T) {
		runID := stage(t, client, cfg)
		if _, err := client.Create(ctx, CreateRequest{RunID: runID, Job: job.Job{
			Image: "docker.io/library/alpine:3.20", Command: []string{"sleep", "300"}, Limits: limits(256),
		}}); err != nil {
			t.Fatal(err)
		}
		stopSays(runID, &yes)
		stopSays(runID, nil)
	})
}

// The job's uid has no entry in the image's passwd, so the warden adds one
// to a per-run copy: tools that look the user up work, the image's own
// entries stay, and the copy is read-only.
func TestJobUIDHasAPasswdEntry(t *testing.T) {
	client, cfg := startTestWarden(t)
	script := `
set -u
echo "user: $(id -un)"; echo "group: $(id -gn)"
python3 -c 'import getpass; print("getpass:", getpass.getuser())'
ssh-keygen -q -t ed25519 -N '' -f /tmp/k && echo "ssh-keygen: ok"
grep '^nobody:' /etc/passwd
grep '^root:' /etc/passwd
if echo x >> /etc/passwd; then echo "passwd: writable"; else echo "passwd: read-only"; fi
`
	st, log := runToExit(t, client, cfg, job.Job{
		Image: "docker.io/library/buildpack-deps:bookworm", Command: []string{"sh", "-c", script}, Limits: limits(512),
	})
	t.Logf("log:\n%s", log)
	if st.ExitCode != 0 {
		t.Fatalf("exit %d (%s), want 0", st.ExitCode, st.Reason)
	}
	for _, want := range []string{
		"user: allmyram-job", "group: allmyram-job", "getpass: allmyram-job", "ssh-keygen: ok", "root:x:0:0:root:/root:/bin/bash", "nobody:x:65534:", "passwd: read-only",
	} {
		if !strings.Contains(log, want) {
			t.Errorf("log lacks %q", want)
		}
	}
}

// An image with no shell, no head and no /etc/passwd, such as a scratch image,
// gets its entry too: the probe reads the image's files, and the warden's
// copies hold just the job's own lines. The job still runs.
func TestJobInAnImageWithNoPasswdGetsAnEntry(t *testing.T) {
	client, cfg := startTestWarden(t)
	runID := stage(t, client, cfg)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	if _, err := client.Create(ctx, CreateRequest{RunID: runID, Job: job.Job{
		Image: "docker.io/library/hello-world:latest", Command: []string{"/hello"}, Limits: limits(256),
	}}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 2*time.Minute, func() bool {
		st, err := client.Status(ctx, runID)
		return err == nil && st.State == StateExited
	})
	st, err := client.Status(ctx, runID)
	if err != nil || st.ExitCode != 0 {
		t.Fatalf("status %+v, %v; want exit 0 with the files mounted over a scratch image's missing /etc/passwd", st, err)
	}
	wantPasswd := fmt.Sprintf("allmyram-job:x:%d:%d:allmyram job:/tmp:/bin/sh\n", os.Getuid(), os.Getgid())
	got, err := os.ReadFile(accountFile(cfg.WorkspaceRoot, runID, passwdSuffix))
	t.Logf("passwd file for hello-world: %q", got)
	if err != nil || string(got) != wantPasswd {
		t.Errorf("passwd file = %q, %v; want %q", got, err, wantPasswd)
	}
}

// The probe measures a running job from inside its container: gVisor's tmpfs
// at an empty /tmp is memory, and what the job wrote elsewhere on its root
// filesystem is disk.
func TestProbeMeasuresTmpAndTheOverlayInGVisor(t *testing.T) {
	client, cfg := startTestWarden(t)
	runID := stage(t, client, cfg)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	script := `mkdir /tmp/cache && dd if=/dev/urandom of=/tmp/cache/inmemory bs=1M count=40 2>/dev/null &&
dd if=/dev/urandom of=/var/tmp/ondisk bs=1M count=30 2>/dev/null &&
exec sleep 300`
	if _, err := client.Create(ctx, CreateRequest{RunID: runID, Job: job.Job{
		Image: "docker.io/library/alpine:3.20", Command: []string{"sh", "-c", script}, Limits: limits(256),
	}}); err != nil {
		t.Fatal(err)
	}
	const mib = 1 << 20
	var resp ProbeResponse
	waitFor(t, 2*time.Minute, func() bool {
		var err error
		resp, err = client.Probe(ctx, ProbeRequest{RunID: runID, Walk: true})
		return err == nil && resp.TmpBytes >= 40*mib && resp.OverlayBytes >= 30*mib
	})
	t.Logf("probe: %+v", resp)
	// The walk names directories, so the file is in one under /tmp. The
	// image's own files are not the job's: the overlay holds about what
	// the job wrote, not the image's few MiB more.
	if resp.TmpBytes > 45*mib || resp.OverlayBytes > 40*mib {
		t.Errorf("probe = %+v, want about 40 MiB in /tmp and 30 MiB on disk", resp)
	}
	var tmpNamed, diskNamed bool
	for _, d := range resp.Largest {
		tmpNamed = tmpNamed || (d.Path == "/tmp/cache" && d.Memory)
		diskNamed = diskNamed || (d.Path == "/var" && !d.Memory)
	}
	if !tmpNamed || !diskNamed {
		t.Errorf("largest = %+v, want /tmp/cache in memory and /var on disk", resp.Largest)
	}
}

// A real job writes its artifacts where ALLMYRAM_ARTIFACTS says, which no
// service is told; after Stop the warden archives the file, leaves the link
// out, and the client key opens what it wrote.
func TestJobArtifactsEndToEnd(t *testing.T) {
	client, cfg := startTestWarden(t)
	runID := stage(t, client, cfg)
	staged := filepath.Join(cfg.StagingRoot, runID+job.ArtifactsStagingSuffix)
	if err := os.Mkdir(staged, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, p := range []string{staged, filepath.Join(cfg.StagingRoot, runID+job.ArtifactsArchiveSuffix)} {
			if err := os.RemoveAll(p); err != nil {
				t.Error(err)
			}
		}
	})
	k := newLaptopKey(t)
	j := job.Job{
		Image:   "docker.io/library/alpine:3.20",
		Command: []string{"sh", "-c", `echo hi > "$ALLMYRAM_ARTIFACTS/out.txt"; ln -s /etc/passwd "$ALLMYRAM_ARTIFACTS/l"`},
		Limits:  limits(256),
		Services: []job.Service{{
			Name: "svc", Image: "docker.io/library/alpine:3.20",
			Command: &[]string{"sh", "-c", `test -z "$ALLMYRAM_ARTIFACTS" && sleep 300`},
			Healthcheck: &job.Healthcheck{Test: []string{"CMD", "true"},
				Interval: time.Second, Timeout: 5 * time.Second, StartInterval: time.Second, Retries: 3},
		}},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	if _, err := client.Create(ctx, CreateRequest{RunID: runID, Job: j, Artifacts: true}); err != nil {
		t.Fatal(err)
	}
	var st StatusResponse
	waitFor(t, 2*time.Minute, func() bool {
		var err error
		if st, err = client.Status(ctx, runID); err != nil {
			t.Fatal(err)
		}
		return st.State == StateExited
	})
	if st.ExitCode != 0 {
		log, _ := os.ReadFile(st.LogPath)
		t.Fatalf("job exited %d (%s); log:\n%s", st.ExitCode, st.Reason, log)
	}
	// The service runs on only if it was not told where the artifacts go.
	if resp, err := client.Healthcheck(ctx, HealthcheckRequest{RunID: runID, Job: j, Service: "svc"}); err != nil || resp.Exited || !resp.Healthy {
		t.Fatalf("service = %+v, %v; want it still running", resp, err)
	}
	if _, err := client.Stop(ctx, runID); err != nil {
		t.Fatal(err)
	}
	resp, err := client.Artifacts(ctx, ArtifactsRequest{RunID: runID, Recipient: k.recipient})
	if err != nil || resp.Files != 1 || resp.Skipped != 1 {
		t.Fatalf("Artifacts = %+v, %v; want one file and one entry left out", resp, err)
	}
	if got, want := unpackArchive(t, cfg, runID, k), map[string]string{"out.txt": "hi\n"}; !maps.Equal(got, want) {
		t.Errorf("unpacked %v, want %v", got, want)
	}
}
