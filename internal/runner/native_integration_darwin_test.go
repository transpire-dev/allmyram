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
	"allmyram.org/internal/egress"
	"allmyram.org/internal/limavm"
	"allmyram.org/internal/tartvm"
	"allmyram.org/internal/vmimage"
	"allmyram.org/internal/warden"
	"allmyram.org/job"
)

// TestSubmitTart requires a dedicated, disposable state directory holding
// a stopped tart/vms/base. Never point this at a running runner's state.
func TestSubmitTart(t *testing.T) {
	testNativeSubmission(t, BackendLima, "", []string{"/bin/bash", "-ec", `cat input; echo "$1" >&2; exit 1`, "test", "literal $HOME; *"}, 1, "from snapshot\n", "literal $HOME; *\n")
}

// TestSubmitTartUI consumes the offline project from spike/macos-desktop/pack.
func TestSubmitTartUI(t *testing.T) {
	archive := os.Getenv("ALLMYRAM_TEST_DESKTOP")
	if archive == "" {
		t.Skip("set ALLMYRAM_TEST_DESKTOP to the packed desktop probe")
	}
	testNativeSubmission(t, BackendLima, archive, []string{"/bin/bash", "-ec", `
tar -xzf desktop.tar.gz
if ! ./probe test > build.log 2>&1; then cat build.log >&2; exit 1; fi
grep -Ev "IDELaunchParametersSnapshot: (debugger version lookup failed for path .*: noURL|no debugger version)$|IDETestOperationsObserverDebug:|^Testing started$|^$" build.log >&2 || [[ $? == 1 ]]
xcrun xcresulttool get test-results summary --path build/Logs/Test/*.xcresult > summary.json
test "$(plutil -extract totalTestCount raw summary.json)" = 1
plutil -extract passedTests raw summary.json
`}, 0, "1\n", "")
}

func TestSubmitTartCancel(t *testing.T) {
	testNativeSubmission(t, BackendLima, "", []string{"/bin/bash", "-ec", "echo started; sleep 90; echo finished"}, -1, "started\n", "")
}

func TestSubmitTartMacOSOnly(t *testing.T) {
	testNativeSubmission(t, BackendMacOS, "", []string{"/usr/bin/uname", "-s"}, 0, "Darwin\n", "")
}

func testNativeSubmission(t *testing.T, backend, archive string, argv []string, exit int, stdout, stderr string) {
	tart, state := os.Getenv("ALLMYRAM_TEST_TART"), os.Getenv("ALLMYRAM_TEST_STATE")
	if tart == "" && state == "" {
		t.Skip("set ALLMYRAM_TEST_TART and ALLMYRAM_TEST_STATE for a disposable Tart runner")
	}
	if !filepath.IsAbs(tart) || !filepath.IsAbs(state) {
		t.Fatal("both test paths must be absolute")
	}
	cfg := Config{Backend: backend, StateDir: state, RepoDir: t.TempDir(), StagingRoot: filepath.Join(state, "macos-staging"), DefaultTimeLimit: 5 * time.Minute}
	var linux Backend
	if backend == BackendLima {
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
		cfg.StagingRoot = filepath.Join(share, "staging")
		if err := os.MkdirAll(cfg.StagingRoot, 0700); err != nil {
			t.Fatal(err)
		}
		// The VM's proxy refuses every request without the Mac's networks.
		nets, err := egress.HostNetworks()
		if err != nil {
			t.Fatal(err)
		}
		if err := egress.WriteNetworksFile(filepath.Join(share, limavm.HostNetworksFile), nets); err != nil {
			t.Fatal(err)
		}
		vm, err := limavm.New(limavm.Config{Limactl: limactl, Home: filepath.Join(home, "lima"), ShareDir: share, BinDir: filepath.Join(home, "bin"), Image: vmimage.Raw(home), ImageSHA512: vmimage.SHA512, CPUs: 4, Memory: "8GiB"})
		if err != nil {
			t.Fatal(err)
		}
		linux = limavm.NewBackend(vm, warden.Client{Socket: vm.WardenSocket()}, nil, time.Minute, share, limavm.GuestShare)
	}
	native, err := tartvm.New(t.Context(), tart, state)
	if err != nil {
		t.Fatal(err)
	}
	r := New(cfg, linux)
	defer r.Close()
	if err := r.EnableMacOS(native); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{"input": "from snapshot\n"}
	if archive != "" {
		data, err := os.ReadFile(archive)
		if err != nil {
			t.Fatal(err)
		}
		files["desktop.tar.gz"] = string(data)
	}
	dir, sha := workRepo(t, files)
	testGit(t, dir, "clone", "-q", "--bare", dir, r.repoPath(sha))
	req := SubmitRequest{Repo: sha, Snapshot: sha, IdempotencyKey: job.NewRunID(), Job: job.Job{Target: job.TargetMacOS, Command: argv}}
	r.testHookCreated = func(id string) {
		if _, err := os.Stat(filepath.Join(r.nativeRoot(), id, "input")); err != nil {
			t.Error(err)
		}
		if backend == BackendLima {
			if _, err := os.Stat(filepath.Join(cfg.StagingRoot, id)); !os.IsNotExist(err) {
				t.Errorf("native job reached Lima staging: %v", err)
			}
		}
		if err := r.reserveNative(t.Context()); err == nil {
			t.Error("second VM reservation succeeded before teardown")
			r.releaseNative()
		}
	}
	id, err := r.Submit(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	if exit == -1 {
		deadline := time.Now().Add(30 * time.Second)
		for {
			rec, err := r.store.Get(id)
			if err != nil {
				t.Fatal(err)
			}
			if rec.LogPath != "" {
				data, err := os.ReadFile(rec.LogPath)
				if err != nil {
					t.Fatal(err)
				}
				if len(data) > 0 {
					break
				}
			}
			if !active(rec.State) || time.Now().After(deadline) {
				t.Fatalf("no start signal: %+v", rec)
			}
			time.Sleep(100 * time.Millisecond)
		}
		if err := r.Cancel(t.Context(), id); err != nil {
			t.Fatal(err)
		}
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
	if exit == -1 {
		if rec.State != Stopped || rec.Reason != "Cancelled" || rec.ExitCode != -1 {
			t.Fatalf("cancel outcome: %+v", rec)
		}
	} else if rec.State != Exited || rec.ExitCode != exit || rec.PodIP != "" {
		t.Fatalf("unexpected run: %+v", rec)
	}
	streams := map[string]string{}
	if err := crilog.ReadFrames(t.Context(), rec.LogPath, nil, func() bool { return false }, func(f crilog.Frame) error { streams[f.Stream] += string(f.Data); return nil }); err != nil {
		t.Fatal(err)
	}
	if streams["stdout"] != stdout || streams["stderr"] != stderr {
		t.Fatalf("guest streams: %q", streams)
	}
	if _, err := os.Stat(filepath.Join(r.nativeRoot(), id)); !os.IsNotExist(err) {
		t.Fatalf("staged workspace remains: %v", err)
	}
	if err := r.reserveNative(t.Context()); err != nil {
		t.Fatalf("Lima still paused after teardown: %v", err)
	}
	r.releaseNative()
}

// Leave a stopped clone behind as a process interrupted between stop and
// deletion would. Startup must preserve the base and reap the run.
func TestTartStartup(t *testing.T) {
	tart, state := os.Getenv("ALLMYRAM_TEST_TART"), os.Getenv("ALLMYRAM_TEST_STATE")
	if tart == "" && state == "" {
		t.Skip("requires disposable Tart test state")
	}
	if !filepath.IsAbs(tart) || !filepath.IsAbs(state) {
		t.Fatal("use absolute test paths")
	}
	if err := tartvm.CheckBase(t.Context(), tart, state); err != nil {
		t.Fatal(err)
	}
	id := job.NewRunID()
	home := filepath.Join(state, "tart")
	clone := exec.CommandContext(t.Context(), tart, "clone", "base", id)
	clone.Env = append(os.Environ(), "TART_HOME="+home, "TART_NO_AUTO_PRUNE=1")
	if out, err := clone.CombinedOutput(); err != nil {
		t.Fatalf("clone: %v: %s", err, out)
	}
	if _, err := tartvm.New(t.Context(), tart, state); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(home, "vms", id)); !os.IsNotExist(err) {
		t.Fatalf("orphan remains: %v", err)
	}
}
