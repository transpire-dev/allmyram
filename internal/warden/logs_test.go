// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

//go:build linux

package warden

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"allmyram.org/job"
)

// writeRunLogs makes <LogRoot>/<runID> with a job log and a service log in
// it, as containerd leaves them, and returns the directory.
func writeRunLogs(t *testing.T, cfg ServerConfig, runID string) string {
	t.Helper()
	dir := filepath.Join(cfg.LogRoot, runID)
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{mainName + ".log", "db.log"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("2026-12-19T00:00:00Z stdout F hello\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// RemoveLogs deletes a stopped run's log directory, with every log in it,
// and leaves other runs' logs alone. A run whose logs are already gone is
// no error.
func TestRemoveLogsDeletesAStoppedRunsLogs(t *testing.T) {
	cfg, _ := testConfig(t)
	client := startFakeServer(t, cfg, newFakeCRI(false), nil)
	run, other := job.NewRunID(), job.NewRunID()
	dir := writeRunLogs(t, cfg, run)
	otherDir := writeRunLogs(t, cfg, other)
	if err := client.RemoveLogs(context.Background(), run); err != nil {
		t.Fatalf("RemoveLogs: %v", err)
	}
	if _, err := os.Lstat(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the run's log directory is still there (lstat err %v)", err)
	}
	if _, err := os.Stat(filepath.Join(otherDir, mainName+".log")); err != nil {
		t.Errorf("another run's log went too: %v", err)
	}
	if err := client.RemoveLogs(context.Background(), run); err != nil {
		t.Errorf("RemoveLogs of logs already gone: %v", err)
	}
}

// RemoveLogs refuses a run that still has a pod: its containers may still
// be writing, and the runner reads the job's log until the run ends.
func TestRemoveLogsRefusesARunWithAPod(t *testing.T) {
	cfg, _ := testConfig(t)
	fake := newFakeCRI(false)
	fake.pods = []string{"pod-1"}
	client := startFakeServer(t, cfg, fake, nil)
	run := job.NewRunID()
	dir := writeRunLogs(t, cfg, run)
	err := client.RemoveLogs(context.Background(), run)
	var werr *Error
	if !errors.As(err, &werr) || werr.Detail != podStillThereDetail {
		t.Fatalf("RemoveLogs = %v; want a refusal with detail %q", err, podStillThereDetail)
	}
	if _, err := os.Stat(filepath.Join(dir, mainName+".log")); err != nil {
		t.Errorf("the refused run's log went: %v", err)
	}
}

// RemoveLogs refuses a run whose Create is under way: the pod may be about
// to exist.
func TestRemoveLogsRefusesARunBeingCreated(t *testing.T) {
	cfg, _ := testConfig(t)
	registered, release := make(chan struct{}), make(chan struct{})
	client := startFakeServer(t, cfg, newFakeCRI(false), func(s *server) {
		s.testHookCreateRegistered = func(string) {
			registered <- struct{}{}
			<-release
		}
	})
	run := stageRun(t, cfg)
	dir := writeRunLogs(t, cfg, run)
	created := make(chan error, 1)
	go func() {
		_, err := client.Create(context.Background(), CreateRequest{RunID: run, Job: simpleJob()})
		created <- err
	}()
	waitSignal(t, registered, "Create to register")
	err := client.RemoveLogs(context.Background(), run)
	close(release)
	waitSignal(t, created, "Create to return")
	var werr *Error
	if !errors.As(err, &werr) || werr.Detail != podStillThereDetail {
		t.Fatalf("RemoveLogs during Create = %v; want a refusal with detail %q", err, podStillThereDetail)
	}
	if _, err := os.Stat(filepath.Join(dir, mainName+".log")); err != nil {
		t.Errorf("the log went during Create: %v", err)
	}
}

func TestRemoveLogsRefusesABadRunID(t *testing.T) {
	cfg, _ := testConfig(t)
	client := startFakeServer(t, cfg, newFakeCRI(false), nil)
	victim := filepath.Join(cfg.LogRoot, "keep")
	if err := os.Mkdir(victim, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"", "..", "keep", "r-../keep"} {
		err := client.RemoveLogs(context.Background(), id)
		if err == nil || !strings.Contains(err.Error(), "not of the form") {
			t.Errorf("RemoveLogs(%q) = %v; want the run id refused", id, err)
		}
	}
	if _, err := os.Stat(victim); err != nil {
		t.Errorf("a directory not named by a run id went: %v", err)
	}
}

// A pod lookup that fails leaves the logs: the run may still have a pod.
func TestRemoveLogsKeepsLogsWhenPodsCannotBeListed(t *testing.T) {
	cfg, _ := testConfig(t)
	fake := newFakeCRI(false)
	fake.listErr = errors.New("containerd: unavailable")
	client := startFakeServer(t, cfg, fake, nil)
	run := job.NewRunID()
	dir := writeRunLogs(t, cfg, run)
	if err := client.RemoveLogs(context.Background(), run); err == nil || !strings.Contains(err.Error(), "unavailable") {
		t.Fatalf("RemoveLogs = %v; want the pod lookup's failure", err)
	}
	if _, err := os.Stat(filepath.Join(dir, mainName+".log")); err != nil {
		t.Errorf("the log went though the run's pods could not be listed: %v", err)
	}
}

// A link where the run's directory should be goes, and what it points to
// stays: the delete never leaves LogRoot.
func TestRemoveLogsDoesNotFollowALink(t *testing.T) {
	cfg, _ := testConfig(t)
	client := startFakeServer(t, cfg, newFakeCRI(false), nil)
	run := job.NewRunID()
	outside := filepath.Join(t.TempDir(), "keep")
	if err := os.Mkdir(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "file"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(cfg.LogRoot, run)); err != nil {
		t.Fatal(err)
	}
	if err := client.RemoveLogs(context.Background(), run); err != nil {
		t.Fatalf("RemoveLogs: %v", err)
	}
	if _, err := os.Stat(filepath.Join(outside, "file")); err != nil {
		t.Errorf("RemoveLogs deleted through a link: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(cfg.LogRoot, run)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the link is still there (lstat err %v)", err)
	}
}
