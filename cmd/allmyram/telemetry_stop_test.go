// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"allmyram.org/internal/runner"
	"allmyram.org/internal/warden"
	"allmyram.org/job"
)

// runningBackend stands in for the warden: every run it creates keeps
// running until it is stopped.
type runningBackend struct{}

func (*runningBackend) Create(context.Context, warden.CreateRequest) (warden.CreateResponse, error) {
	return warden.CreateResponse{PodIP: "10.78.0.10"}, nil
}
func (*runningBackend) Stop(context.Context, string) (warden.StopResponse, error) {
	return warden.StopResponse{}, nil
}
func (*runningBackend) Status(context.Context, string) (warden.StatusResponse, error) {
	return warden.StatusResponse{State: warden.StateRunning}, nil
}
func (*runningBackend) Start(context.Context, warden.StartRequest) error { return nil }
func (*runningBackend) Healthcheck(context.Context, warden.HealthcheckRequest) (warden.HealthcheckResponse, error) {
	return warden.HealthcheckResponse{Healthy: true}, nil
}

func (*runningBackend) Probe(context.Context, warden.ProbeRequest) (warden.ProbeResponse, error) {
	return warden.ProbeResponse{}, errors.New("this backend has no probe")
}

func (*runningBackend) Dial(context.Context, string, int) (net.Conn, error) {
	return nil, errors.New("this backend dials no runs")
}

func (*runningBackend) DialCheck(context.Context) error {
	return errors.New("this backend dials no runs")
}

func (*runningBackend) Artifacts(context.Context, warden.ArtifactsRequest) (warden.ArtifactsResponse, error) {
	return warden.ArtifactsResponse{}, nil
}

// startActiveRun submits a run to g's runner and waits until it is active.
func startActiveRun(t *testing.T, g *telemetryRig) string {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_SYSTEM", "/dev/null")
	if err := os.MkdirAll(g.cfg.StagingRoot, 0o770); err != nil {
		t.Fatal(err)
	}
	work := filepath.Join(t.TempDir(), "work")
	git := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git(filepath.Dir(work), "init", "-q", work)
	if err := os.WriteFile(filepath.Join(work, "a.txt"), []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(work, "add", "-A")
	git(work, "-c", "user.name=T", "-c", "user.email=t@example.com", "commit", "-q", "-m", "snap")
	sha := git(work, "rev-parse", "HEAD")
	if err := os.MkdirAll(g.cfg.RepoDir, 0o700); err != nil {
		t.Fatal(err)
	}
	git(work, "clone", "-q", "--bare", work, filepath.Join(g.cfg.RepoDir, sha+".git"))

	g.r.SetEgressReady(true)
	id, err := g.r.Submit(context.Background(), runner.SubmitRequest{
		Job: job.Job{
			Image:   "alpine",
			Command: []string{"true"},
			Limits:  job.Limits{MemoryBytes: 1 << 30, CPUMillis: 1000, Pids: 100},
		},
		Repo: sha, Snapshot: sha,
	})
	if err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(5 * time.Second); !g.r.Active(id); {
		if time.Now().After(deadline) {
			t.Fatal("the run never became active")
		}
		time.Sleep(10 * time.Millisecond)
	}
	return id
}

// A stopping runner ends its active runs as RunnerRestarted, and the sink
// must hear of those run ends before the process exits.
func TestStopRunnerSendsTheRunEndsOfRunsItStops(t *testing.T) {
	k := newNodeKey()
	g := newTelemetryRigWith(t, t.TempDir(), &runningBackend{}, sinkRecord(k, time.Now()), k)
	s := g.startSink(k)
	id := startActiveRun(t, g)

	stopRunner(g.r, g.tel)

	s.waitForLine(t, `"allmyram.run.end"`, `"`+id+`"`, `"RunnerRestarted"`)
}

// With the sink unreachable, stopping does not wait for it for long, and the
// run end is left in the spill file for the runner's next start.
func TestStopRunnerSpillsRunEndsWhenSinkIsUnreachable(t *testing.T) {
	k := newNodeKey()
	g := newTelemetryRigWith(t, t.TempDir(), &runningBackend{}, sinkRecord(k, time.Now()), k)
	g.tel.flushTimeout = 100 * time.Millisecond // no sink connects
	id := startActiveRun(t, g)

	begin := time.Now()
	stopRunner(g.r, g.tel)
	if took := time.Since(begin); took > 5*time.Second {
		t.Errorf("stopping took %v with the sink unreachable", took)
	}

	var spilled strings.Builder
	for _, name := range g.spillFiles() {
		b, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		spilled.Write(b)
	}
	for _, want := range []string{"allmyram.run.end", id, "RunnerRestarted"} {
		if !strings.Contains(spilled.String(), want) {
			t.Errorf("the spill files do not hold %q", want)
		}
	}
}
