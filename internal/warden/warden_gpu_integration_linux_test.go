// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

//go:build integration && gpu

package warden

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"allmyram.org/internal/cri"
	"allmyram.org/job"
)

// The Bazzite desktop, as set up by spike/install_bazzite_cri.sh (CRI, the
// delegated job cgroup, which a reboot removes) and
// spike/install_bazzite_gpu.sh (the pinned GPU handler). containerd's socket
// is root's there, so these tests run as root (just test-gpu) and call the
// server's handlers directly rather than through its socket, whose peer must
// not be root.
const (
	gpuHandler   = "runsc-gpu-pinned"
	gpuCDIDevice = "nvidia.com/gpu=all"
	gpuImage     = "nvcr.io/nvidia/k8s/cuda-sample:vectoradd-cuda11.7.1-ubi8"
)

// desktopCgroupRoot is the job cgroup spike/install_bazzite_cri.sh delegates
// on the desktop, which has no allmyram install for dev-host.sh to build on.
const desktopCgroupRoot = "/sys/fs/cgroup/allmyram"

// gpuDevServer returns a warden server for the desktop, with GPU set to the
// given driver ("" for the one loaded now), and the CRI client it uses.
func gpuDevServer(t *testing.T, driver string) (*server, *cri.Client) {
	t.Helper()
	if os.Geteuid() != 0 {
		t.Fatal("run as root (just test-gpu HOST): containerd's socket is root's on the desktop")
	}
	uid, uerr := strconv.ParseInt(os.Getenv("SUDO_UID"), 10, 64)
	gid, gerr := strconv.ParseInt(os.Getenv("SUDO_GID"), 10, 64)
	if uerr != nil || gerr != nil || uid <= 0 || gid <= 0 {
		t.Fatal("run through sudo: the job's main container runs as SUDO_UID:SUDO_GID")
	}
	if driver == "" {
		b, err := os.ReadFile(DriverVersionFile)
		if err != nil {
			t.Fatalf("NVIDIA driver version: %v", err)
		}
		driver = strings.TrimSpace(string(b))
	}
	root := t.TempDir()
	cfg := ServerConfig{
		Socket:        filepath.Join(root, "warden.sock"),
		CRISocket:     devCRISocket,
		CgroupRoot:    desktopCgroupRoot,
		StagingRoot:   filepath.Join(root, "staging"),
		WorkspaceRoot: filepath.Join(root, "workspaces"),
		LogRoot:       filepath.Join(root, "logs"),
		AllowedUID:    uint32(uid),
		RunnerUID:     uid,
		RunnerGID:     gid,
		Registries:    []string{"nvcr.io"},
		GPU:           &GPUConfig{RuntimeHandler: gpuHandler, CDIDevice: gpuCDIDevice, Driver: driver},
		Logger:        slog.New(slog.NewTextHandler(testLogWriter{t}, nil)),
	}
	if err := validateConfig(cfg); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{cfg.StagingRoot, cfg.WorkspaceRoot, cfg.LogRoot} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	c, err := cri.New(cfg.CRISocket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return newServer(cfg, c), c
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
	s, _ := gpuDevServer(t, "")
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
	s, c := gpuDevServer(t, "0.0.0")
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
