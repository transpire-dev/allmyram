// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

//go:build integration && darwin

package limavm

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"allmyram.org/internal/crilog"
	"allmyram.org/internal/warden"
	"allmyram.org/job"
)

// vmWorkspaceRoot is the warden's workspace_root in the VM, on the job data
// disk (vmpayload.WardenConfig).
const vmWorkspaceRoot = "/var/lib/allmyram/warden/workspaces"

// TestRunJobInVM runs a job through the Backend in a real VM: the VM starts
// for the Create, the job, an unprivileged user, uses its workspace as its
// own, and its log is read from the Mac through the translated LogPath.
// Stop removes the workspace from the VM's disk, even a directory the job
// closed to everyone.
func TestRunJobInVM(t *testing.T) {
	cfg := integrationConfig(t)
	v := mustNew(t, cfg)
	ctx := context.Background()
	passes := func(context.Context) error { return nil }
	b := NewBackend(v, warden.Client{Socket: v.WardenSocket()}, passes, time.Hour, cfg.ShareDir, GuestShare)

	// Staged as the runner's prepareWorkspace does: a 0770 top directory.
	runID := job.NewRunID()
	staged := filepath.Join(cfg.ShareDir, "staging", runID)
	if err := os.MkdirAll(staged, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(staged, 0o770); err != nil {
		t.Fatal(err)
	}
	const content = "hello from the Mac's share\n"
	if err := os.WriteFile(filepath.Join(staged, "f.txt"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	// The job writes a new directory and file, changes a staged file's mode,
	// and leaves a directory with something in it that nobody may enter.
	script := `set -e
cat f.txt
mkdir made
echo written > made/new.txt
cat made/new.txt
chmod 0600 f.txt
stat -c %a f.txt
mkdir closed
touch closed/inside
chmod 0000 closed
exit 3`
	begin := time.Now()
	resp, err := b.Create(ctx, warden.CreateRequest{RunID: runID, Job: job.Job{
		Image:   "docker.io/library/alpine:3.20",
		Command: []string{"sh", "-c", script},
		Limits:  job.Limits{MemoryBytes: 256 << 20, CPUMillis: 500, Pids: 64},
	}})
	if err != nil {
		t.Fatalf("Create: %v (detail %q)", err, resp.Detail)
	}
	t.Logf("Create (VM created and started) took %v; pod IP %s", time.Since(begin).Round(time.Second), resp.PodIP)
	if _, err := os.Lstat(staged); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("staged copy still in the share after Create: %v", err)
	}

	var st warden.StatusResponse
	deadline := time.Now().Add(3 * time.Minute)
	for {
		st, err = b.Status(ctx, runID)
		if err != nil {
			t.Fatalf("Status: %v", err)
		}
		if st.State == warden.StateExited {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("run not exited after 3 minutes: %+v", st)
		}
		time.Sleep(time.Second)
	}
	if want := filepath.Join(cfg.ShareDir, "logs", runID, "main.log"); st.LogPath != want {
		t.Errorf("LogPath = %q, want %q", st.LogPath, want)
	}
	var stdout, stderr strings.Builder
	err = crilog.ReadFrames(ctx, st.LogPath, nil, func() bool { return false }, func(f crilog.Frame) error {
		switch f.Stream {
		case "stdout":
			stdout.Write(f.Data)
		case "stderr":
			stderr.Write(f.Data)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("ReadFrames: %v", err)
	}
	if st.ExitCode != 3 {
		t.Errorf("exit code %d (%s), want 3; job's stderr:\n%s", st.ExitCode, st.Reason, stderr.String())
	}
	if want := content + "written\n600\n"; stdout.String() != want {
		t.Errorf("job's stdout = %q, want %q", stdout.String(), want)
	}

	if _, err := b.Stop(ctx, runID); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	left, err := v.run(ctx, "shell", instanceName, "sudo", "ls", "-A", vmWorkspaceRoot)
	if err != nil {
		t.Fatalf("list the VM's workspaces: %v", err)
	}
	if len(left) != 0 {
		t.Errorf("left in the VM's %s after Stop: %s", vmWorkspaceRoot, left)
	}
	entries, err := os.ReadDir(filepath.Join(cfg.ShareDir, "staging"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Errorf("%s left in the share's staging/", entries[0].Name())
	}
	if _, err := os.Lstat(filepath.Join(cfg.ShareDir, "workspaces")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the share has a workspaces/: %v", err)
	}

	if err := b.StopIfRunning(ctx); err != nil {
		t.Fatalf("StopIfRunning: %v", err)
	}
	if state, err := v.State(ctx); err != nil || state != Stopped {
		t.Errorf("VM %s, %v after StopIfRunning; want stopped", state, err)
	}
}

// TestVMStopUnderRunLeavesNoRun stops the VM under a running job, twice.
// First cleanly, as a runner that restarts stops a VM it finds running: the
// runner's Stop then finds the VM down and does nothing, so the warden clears
// what the run left when the VM next starts: its pod, which containerd still
// lists, and its workspace on the job data disk. Then by force, as a crash
// would: the next Start rebuilds the VM around the same data disk, and the
// warden sweeps the dead run's workspace from it, so nothing of the run is
// left either.
func TestVMStopUnderRunLeavesNoRun(t *testing.T) {
	cfg := integrationConfig(t)
	v := mustNew(t, cfg)
	ctx := context.Background()
	passes := func(context.Context) error { return nil }
	b := NewBackend(v, warden.Client{Socket: v.WardenSocket()}, passes, time.Hour, cfg.ShareDir, GuestShare)

	startRun := func() string {
		t.Helper()
		runID := job.NewRunID()
		if err := os.MkdirAll(filepath.Join(cfg.ShareDir, "staging", runID), 0o700); err != nil {
			t.Fatal(err)
		}
		resp, err := b.Create(ctx, warden.CreateRequest{RunID: runID, Job: job.Job{
			Image:   "docker.io/library/alpine:3.20",
			Command: []string{"sleep", "600"},
			Limits:  job.Limits{MemoryBytes: 256 << 20, CPUMillis: 500, Pids: 64},
		}})
		if err != nil {
			t.Fatalf("Create: %v (detail %q)", err, resp.Detail)
		}
		if left, err := v.run(ctx, "shell", instanceName, "sudo", "ls", "-A", vmWorkspaceRoot); err != nil || !strings.Contains(string(left), runID) {
			t.Fatalf("the run's workspace is not on the VM's disk while it runs: %q, %v", left, err)
		}
		return runID
	}
	assertRunGone := func(runID string) {
		t.Helper()
		left, err := v.run(ctx, "shell", instanceName, "sudo", "ls", "-A", vmWorkspaceRoot)
		if err != nil {
			t.Fatalf("list the VM's workspaces: %v", err)
		}
		if len(left) != 0 {
			t.Errorf("left in the VM's %s after the stop and a start: %s", vmWorkspaceRoot, left)
		}
		st, err := warden.Client{Socket: v.WardenSocket()}.Status(ctx, runID)
		if err != nil || st.State != warden.StateUnknown {
			t.Errorf("Status of the stopped run = %+v, %v; want unknown (no pod)", st, err)
		}
	}

	// A clean stop keeps the VM, and the warden clears the run at boot.
	runID := startRun()
	if err := v.Stop(ctx); err != nil {
		t.Fatalf("Stop the VM: %v", err)
	}
	if _, err := b.Stop(ctx, runID); err != nil {
		t.Fatalf("Stop with the VM down: %v", err)
	}
	if err := v.Start(ctx); err != nil {
		t.Fatalf("Start after the stop: %v", err)
	}
	assertRunGone(runID)
	journal, _ := v.run(ctx, "shell", instanceName, "sudo", "journalctl", "-u", "allmyram-warden", "--no-pager", "-o", "cat")
	for _, want := range []string{"removed a pod from before this boot", "removed a workspace with no pod"} {
		if !strings.Contains(string(journal), want+" run_id="+runID) {
			t.Errorf("warden journal lacks %q for %s:\n%s", want, runID, journal)
		}
	}

	// A forced stop rebuilds the VM. The guest's writes are synced first:
	// killed, XFS keeps only what its log had written, and the workspace,
	// made seconds ago, might not be on the disk for the sweep to find.
	runID = startRun()
	if _, err := v.run(ctx, "shell", instanceName, "sudo", "sync"); err != nil {
		t.Fatal(err)
	}
	if _, err := v.run(ctx, "stop", "-f", instanceName); err != nil {
		t.Fatalf("force stop: %v", err)
	}
	if _, err := b.Stop(ctx, runID); err != nil {
		t.Fatalf("Stop with the VM down: %v", err)
	}
	var logs bytes.Buffer
	prevLog := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	err := v.Start(ctx)
	slog.SetDefault(prevLog)
	if err != nil {
		t.Fatalf("Start after the crash: %v", err)
	}
	if !strings.Contains(logs.String(), "the VM stopped without a clean shutdown; rebuilding it") {
		t.Errorf("Start after a forced stop did not rebuild the VM: %s", logs.String())
	}
	assertRunGone(runID)
	// The new instance kept the data disk, and with it the dead run's
	// workspace, which the warden's start-up sweep removed.
	journal, _ = v.run(ctx, "shell", instanceName, "sudo", "journalctl", "-u", "allmyram-warden", "--no-pager", "-o", "cat")
	if want := "removed a workspace with no pod run_id=" + runID; !strings.Contains(string(journal), want) {
		t.Errorf("warden journal lacks %q after the rebuild:\n%s", want, journal)
	}

	if err := b.StopIfRunning(ctx); err != nil {
		t.Fatalf("StopIfRunning: %v", err)
	}
}
