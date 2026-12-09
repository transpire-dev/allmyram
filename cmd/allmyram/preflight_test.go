// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"allmyram.org/internal/runner"
)

// fakeHostTool writes an executable script named name into dir that prints
// out, standing in for the host's tool.
func fakeHostTool(t *testing.T, dir, name, out string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte("#!/bin/sh\necho '"+out+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

// hostToolsDir makes a directory holding a git that prints gitVersion and
// makes it the whole of PATH for the rest of the test.
func hostToolsDir(t *testing.T, gitVersion string) string {
	t.Helper()
	dir := t.TempDir()
	fakeHostTool(t, dir, "git", gitVersion)
	t.Setenv("PATH", dir)
	return dir
}

func TestRunnerStartRefusesOldGit(t *testing.T) {
	hostToolsDir(t, "git version 2.39.5 (Apple Git-154)")
	var logs bytes.Buffer
	err := checkHostTools(context.Background(), runner.Config{}, slog.New(slog.NewTextHandler(&logs, nil)), 0)
	if err == nil || !strings.Contains(err.Error(), "git 2.39.5") || !strings.Contains(err.Error(), "2.40.0 or later") {
		t.Fatalf("checkHostTools = %v, want a refusal naming git 2.39.5 and 2.40.0", err)
	}
	if !strings.Contains(logs.String(), "level=ERROR") || !strings.Contains(logs.String(), "git 2.39.5") {
		t.Errorf("log %q, want an error line with the problem", logs.String())
	}
}

// A Mac runner checks limactl at its configured path; a Linux runner has
// none to check.
func TestRunnerStartChecksLimactlOnlyForTheVM(t *testing.T) {
	dir := hostToolsDir(t, "git version 2.54.0 (Apple Git-157)")
	limactl := fakeHostTool(t, dir, "limactl", "limactl version 2.2.1")
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	err := checkHostTools(context.Background(), runner.Config{Backend: runner.BackendLima, Limactl: limactl}, log, 0)
	if err == nil || !strings.Contains(err.Error(), "limactl 2.2.1") {
		t.Errorf("Lima runner: checkHostTools = %v, want a refusal naming limactl 2.2.1", err)
	}
	if err := checkHostTools(context.Background(), runner.Config{Limactl: limactl}, log, 0); err != nil {
		t.Errorf("Linux runner: checkHostTools = %v, want nil", err)
	}
}

func TestRunnerStartWarnsAndGoesOn(t *testing.T) {
	hostToolsDir(t, "git, a build of our own")
	var logs bytes.Buffer
	if err := checkHostTools(context.Background(), runner.Config{}, slog.New(slog.NewTextHandler(&logs, nil)), 0); err != nil {
		t.Fatalf("checkHostTools = %v, want nil for a warning", err)
	}
	if !strings.Contains(logs.String(), "level=WARN") || !strings.Contains(logs.String(), "a build of our own") {
		t.Errorf("log %q, want a warning with git's output", logs.String())
	}
}

// A refusing runner waits before it exits, so that the service manager
// doesn't restart it and log the same refusal every few seconds; a stop ends the
// wait.
func TestRunnerStartRefusalWaitsUntilStopped(t *testing.T) {
	hostToolsDir(t, "git version 2.39.5")
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(50 * time.Millisecond); cancel() }()
	start := time.Now()
	err := checkHostTools(ctx, runner.Config{}, slog.New(slog.NewTextHandler(io.Discard, nil)), time.Hour)
	if err == nil {
		t.Fatal("checkHostTools = nil, want a refusal")
	}
	if waited := time.Since(start); waited > 10*time.Second {
		t.Errorf("waited %v after the stop", waited)
	}
}

// With no stop, a refusal is returned once the hold has passed.
func TestRunnerStartRefusalWaitsTheHold(t *testing.T) {
	hostToolsDir(t, "git version 2.39.5")
	const hold = 300 * time.Millisecond
	start := time.Now()
	err := checkHostTools(context.Background(), runner.Config{}, slog.New(slog.NewTextHandler(io.Discard, nil)), hold)
	if err == nil {
		t.Fatal("checkHostTools = nil, want a refusal")
	}
	if waited := time.Since(start); waited < hold {
		t.Errorf("returned after %v, before the %v hold", waited, hold)
	}
}

// A stop while git is still answering is a stop, not a broken git: nothing is
// logged as a refusal.
func TestRunnerStartStoppedMidCheckIsNoRefusal(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte("#!/bin/sh\n/bin/sleep 5\necho 'git version 2.54.0'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(100 * time.Millisecond); cancel() }()
	var logs bytes.Buffer
	err := checkHostTools(ctx, runner.Config{}, slog.New(slog.NewTextHandler(&logs, nil)), time.Hour)
	if err == nil || !errors.Is(err, context.Canceled) {
		t.Errorf("checkHostTools = %v, want the stop", err)
	}
	if logs.Len() != 0 {
		t.Errorf("log %q, want nothing", logs.String())
	}
}

// A runner stopped during its check exits cleanly, so that systemd's
// Restart=on-failure doesn't start it again.
func TestServeRunnerStoppedDuringTheCheckExitsCleanly(t *testing.T) {
	hostToolsDir(t, "git version 2.39.5")
	dir := t.TempDir()
	runnerJSON, err := json.Marshal(map[string]string{
		"name": "smaug", "state_dir": filepath.Join(dir, "state"), "repo_dir": filepath.Join(dir, "repos"),
		"staging_root": filepath.Join(dir, "stage"), "workspace_root": filepath.Join(dir, "ws"),
		"warden_socket": filepath.Join(dir, "warden.sock"), "trust_file": writeTestTrustFile(t, dir),
		"host_key": filepath.Join(dir, "host"),
	})
	if err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(dir, "runner.json")
	if err := os.WriteFile(configPath, runnerJSON, 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := serveRunner(ctx, configPath, io.Discard); err != nil {
		t.Errorf("serveRunner = %v, want nil after a stop", err)
	}
}

// serveRunner checks the host's tools before anything else.
func TestServeRunnerRefusesOldGit(t *testing.T) {
	hostToolsDir(t, "git version 2.39.5")
	prev := hostToolsHold
	hostToolsHold = 0
	t.Cleanup(func() { hostToolsHold = prev })
	dir := t.TempDir()
	runnerJSON, err := json.Marshal(map[string]string{
		"name": "smaug", "state_dir": filepath.Join(dir, "state"), "repo_dir": filepath.Join(dir, "repos"),
		"staging_root": filepath.Join(dir, "stage"), "workspace_root": filepath.Join(dir, "ws"),
		"warden_socket": filepath.Join(dir, "warden.sock"), "trust_file": writeTestTrustFile(t, dir),
		"host_key": filepath.Join(dir, "host"),
	})
	if err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(dir, "runner.json")
	if err := os.WriteFile(configPath, runnerJSON, 0o644); err != nil {
		t.Fatal(err)
	}
	err = serveRunner(context.Background(), configPath, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "git 2.39.5") {
		t.Errorf("serveRunner = %v, want the git refusal", err)
	}
}
