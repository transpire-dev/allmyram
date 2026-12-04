// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

//go:build integration && gpu

package warden

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"allmyram.org/internal/cri"
	"allmyram.org/internal/jobslice"
	"allmyram.org/job"
)

// An installed runner with a GPU: allmyram-warden install wrote its config,
// GPU section included. The tests run as allmyram-warden (just test-gpu) and
// call the server's handlers directly rather than through its socket.
const (
	gpuImage = "nvcr.io/nvidia/k8s/cuda-sample:vectoradd-cuda11.7.1-ubi8"
)

// gpuTestServer returns a warden server for this runner, with GPU set to the
// given driver ("" for the one loaded now), and the CRI client it uses.
func gpuTestServer(t *testing.T, driver string) (*server, *cri.Client) {
	t.Helper()
	if driver == "" {
		b, err := os.ReadFile(DriverVersionFile)
		if err != nil {
			t.Fatalf("NVIDIA driver version: %v", err)
		}
		driver = strings.TrimSpace(string(b))
	}
	cfg := installedConfig(t)
	if cfg.GPU == nil {
		t.Fatalf("%s has no gpu section: this host's install found no GPU", installedConfigPath)
	}
	cfg.GPU.Driver = driver
	cfg.Registries = []string{"nvcr.io"}
	if err := validateConfig(cfg); err != nil {
		t.Fatal(err)
	}
	c, err := cri.New(cfg.CRISocket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	slices, err := jobslice.Open(context.Background(), cfg.JobSlice)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { slices.Close() })
	return newServer(cfg, c, slices), c
}

// stageGPURun stages an empty workspace for a new run and stops the run at
// the end of the test.
func stageGPURun(t *testing.T, s *server) string {
	t.Helper()
	runID := job.NewRunID()
	if err := os.Mkdir(filepath.Join(s.cfg.StagingRoot, runID), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		if resp := s.stop(ctx, runID); resp.Error != "" {
			t.Errorf("stop %s: %s", runID, resp.Error)
		}
	})
	return runID
}

func cudaSampleJob() job.Job {
	// An explicitly empty entrypoint runs the sample itself, whatever
	// entrypoint the image sets.
	return job.Job{
		Image:      gpuImage,
		Entrypoint: &[]string{},
		Command:    []string{"/cuda-samples/sample"},
		Limits:     job.Limits{MemoryBytes: 2 << 30, CPUMillis: 2000, Pids: 512},
		GPU:        true,
	}
}

func TestGPUJobRunsCUDASample(t *testing.T) {
	s, _ := gpuTestServer(t, "")
	ctx := context.Background()
	runID := stageGPURun(t, s)
	if resp := s.create(ctx, CreateRequest{RunID: runID, Job: cudaSampleJob()}); resp.Error != "" {
		t.Fatalf("create: %s (detail %q)", resp.Error, resp.Detail)
	}
	var st StatusResponse
	waitFor(t, 3*time.Minute, func() bool {
		st = s.status(ctx, runID)
		return st.Error != "" || st.State == StateExited
	})
	if st.Error != "" {
		t.Fatalf("status: %s", st.Error)
	}
	logs, err := os.ReadFile(st.LogPath)
	if err != nil {
		t.Fatal(err)
	}
	if st.ExitCode != 0 || !strings.Contains(string(logs), "Test PASSED") {
		t.Errorf("exit %d (%s), log:\n%s", st.ExitCode, st.Reason, logs)
	}
}

func TestGPUJobRefusedOnDriverMismatch(t *testing.T) {
	s, c := gpuTestServer(t, "0.0.0")
	ctx := context.Background()
	runID := stageGPURun(t, s)
	resp := s.create(ctx, CreateRequest{RunID: runID, Job: cudaSampleJob()})
	if resp.Error == "" || !strings.Contains(resp.Detail, "checked against 0.0.0") {
		t.Errorf("create on a mismatched driver: error %q, detail %q", resp.Error, resp.Detail)
	}
	pods, err := c.PodsLabelled(ctx, map[string]string{LabelRunID: runID})
	if err != nil {
		t.Fatal(err)
	}
	if len(pods) != 0 {
		t.Errorf("a refused GPU job left pods %v", pods)
	}
}
