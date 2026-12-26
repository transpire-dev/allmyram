// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package runner

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"allmyram.org/job"
)

func TestNativeJobRequiresConfiguredBackend(t *testing.T) {
	t.Parallel()
	for _, backend := range []string{BackendLima, BackendWarden} {
		t.Run(backend, func(t *testing.T) {
			r := New(Config{StateDir: t.TempDir(), Backend: backend}, nil)
			defer r.Close()
			req := SubmitRequest{Job: job.Job{Target: job.TargetMacOS, Command: []string{"pwd"}}}
			if id, err := r.Submit(t.Context(), req); id != "" || err == nil || !strings.Contains(err.Error(), "macOS") {
				t.Fatalf("Submit: %q %v", id, err)
			}
		})
	}
}

func TestReconcileNativeJobWithoutWarden(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	r := New(Config{StateDir: root, Backend: BackendLima, StagingRoot: filepath.Join(root, "vm-share", "staging")}, nil)
	defer r.Close()
	if err := os.MkdirAll(r.cfg.StagingRoot, 0700); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	r.SetLog(slog.New(slog.NewTextHandler(&logs, nil)))
	rec := Record{RunID: job.NewRunID(), State: Running, Job: job.Job{Target: job.TargetMacOS, Command: []string{"pwd"}}}
	logPath := filepath.Join(root, "macos-logs", rec.RunID+".log")
	if err := os.MkdirAll(filepath.Dir(logPath), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(logPath, []byte("saved"), 0600); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "macos-staging", rec.RunID)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := r.store.Put(rec); err != nil {
		t.Fatal(err)
	}
	if err := r.Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(logs.String(), "stopped run left") || strings.Contains(logs.String(), "level=ERROR") {
		t.Fatal(logs.String())
	}
	got, err := r.store.Get(rec.RunID)
	if err != nil || got.LogPath != logPath || got.State != Stopped || got.TeardownPending || got.Reason != "RunnerRestarted" {
		t.Fatalf("record: %+v %v", got, err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("native stage remains: %v", err)
	}
}

func TestNativeWorkspaceOutsideLima(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	g.r.cfg.Backend = BackendLima
	if err := os.MkdirAll(g.r.nativeRoot(), 0700); err != nil {
		t.Fatal(err)
	}
	repo, sha := g.seed(map[string]string{"source": "private"})
	id := job.NewRunID()
	ctl := g.r.newCtl(id, true, 0)
	defer g.r.releaseCtl(ctl, id)
	dir, err := g.r.prepareWorkspace(t.Context(), g.r.repoPath(repo), sha, "main", id)
	if err != nil {
		t.Fatal(err)
	}
	if dir != filepath.Join(g.cfg.StateDir, "macos-staging", id) {
		t.Fatal(dir)
	}
	if _, err := os.Stat(filepath.Join(g.cfg.StagingRoot, id)); !os.IsNotExist(err) {
		t.Fatalf("shared staging: %v", err)
	}
	if got, err := os.ReadFile(filepath.Join(dir, "source")); err != nil || string(got) != "private" {
		t.Fatalf("staged source: %q %v", got, err)
	}
	g.r.cleanup(id, "")
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("workspace not removed: %v", err)
	}
}
