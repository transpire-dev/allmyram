// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

//go:build integration && darwin

package runner

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"allmyram.org/internal/crilog"
	"allmyram.org/internal/limavm"
	"allmyram.org/internal/tartvm"
	"allmyram.org/internal/vmimage"
	"allmyram.org/internal/warden"
	"allmyram.org/job"
)

// TestSubmitTart requires a dedicated, disposable state directory holding
// a stopped tart/vms/base. Never point this at a running runner's state.
func TestSubmitTart(t *testing.T) {
	tart, state := os.Getenv("ALLMYRAM_TEST_TART"), os.Getenv("ALLMYRAM_TEST_STATE")
	if tart == "" && state == "" {
		t.Skip("set ALLMYRAM_TEST_TART and ALLMYRAM_TEST_STATE for a disposable Tart runner")
	}
	if !filepath.IsAbs(tart) || !filepath.IsAbs(state) {
		t.Fatal("both test paths must be absolute")
	}
	limactl, err := exec.LookPath("limactl")
	if err != nil {
		t.Fatal(err)
	}
	home, err := os.MkdirTemp("/private/tmp", "amr-lima-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(home)
	share := filepath.Join(home, "share")
	cfg := Config{Backend: BackendLima, StateDir: state, RepoDir: t.TempDir(), StagingRoot: filepath.Join(share, "staging"), DefaultTimeLimit: time.Minute}
	if err := os.MkdirAll(cfg.StagingRoot, 0700); err != nil {
		t.Fatal(err)
	}
	vm, err := limavm.New(limavm.Config{Limactl: limactl, Home: filepath.Join(home, "lima"), ShareDir: share, BinDir: filepath.Join(home, "bin"), Image: vmimage.Raw(home), ImageSHA512: vmimage.SHA512, CPUs: 4, Memory: "8GiB"})
	if err != nil {
		t.Fatal(err)
	}
	linux := limavm.NewBackend(vm, warden.Client{Socket: vm.WardenSocket()}, nil, time.Minute, share, limavm.GuestShare)
	native, err := tartvm.New(t.Context(), tart, state)
	if err != nil {
		t.Fatal(err)
	}
	r := New(cfg, linux)
	defer r.Close()
	if err := r.EnableMacOS(native); err != nil {
		t.Fatal(err)
	}
	dir, sha := workRepo(t, map[string]string{"input": "from snapshot\n"})
	testGit(t, dir, "clone", "-q", "--bare", dir, r.repoPath(sha))
	req := SubmitRequest{Repo: sha, Snapshot: sha, IdempotencyKey: job.NewRunID(), Job: job.Job{Target: job.TargetMacOS, Command: []string{
		"/bin/bash", "-ec", `cat input; echo "$1" >&2; exit 1`, "test", "literal $HOME; *",
	}}}
	r.testHookCreated = func(id string) {
		if _, err := os.Stat(filepath.Join(r.nativeRoot(), id, "input")); err != nil {
			t.Error(err)
		}
		if _, err := os.Stat(filepath.Join(cfg.StagingRoot, id)); !os.IsNotExist(err) {
			t.Errorf("native job reached Lima staging: %v", err)
		}
		if err := linux.Pause(t.Context()); err == nil {
			t.Error("second VM reservation succeeded before teardown")
			linux.Resume()
		}
	}
	id, err := r.Submit(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Minute)
	var rec Record
	for {
		rec, err = r.store.Get(id)
		if err != nil {
			t.Fatal(err)
		}
		if !active(rec.State) && !rec.TeardownPending {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("waiting for run teardown: %+v", rec)
		}
		time.Sleep(100 * time.Millisecond)
	}
	if rec.State != Exited || rec.ExitCode != 1 || rec.PodIP != "" {
		t.Fatalf("unexpected run: %+v", rec)
	}
	streams := map[string]string{}
	if err := crilog.ReadFrames(t.Context(), rec.LogPath, nil, func() bool { return false }, func(f crilog.Frame) error { streams[f.Stream] += string(f.Data); return nil }); err != nil {
		t.Fatal(err)
	}
	if streams["stdout"] != "from snapshot\n" || streams["stderr"] != "literal $HOME; *\n" {
		t.Fatalf("guest streams: %q", streams)
	}
	if _, err := os.Stat(filepath.Join(r.nativeRoot(), id)); !os.IsNotExist(err) {
		t.Fatalf("staged workspace remains: %v", err)
	}
	if err := linux.Pause(t.Context()); err != nil {
		t.Fatalf("Lima still paused after teardown: %v", err)
	}
	linux.Resume()
}
