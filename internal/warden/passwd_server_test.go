// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

//go:build linux

package warden

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"slices"
	"strings"
	"testing"

	runtimeapi "k8s.io/cri-api/pkg/apis/runtime/v1"
)

// createWithImageAccounts creates a simple job against a fake containerd
// whose image's head prints out, and returns the run's workspace root, the
// run, and the fake.
func createWithImageAccounts(t *testing.T, out []byte, tweak func(*ServerConfig)) (cfg ServerConfig, client Client, run string, fake *fakeCRI) {
	t.Helper()
	cfg, _ = testConfig(t)
	cfg.RunnerUID, cfg.RunnerGID = 986, 985
	if tweak != nil {
		tweak(&cfg)
	}
	fake = newFakeCRI(false)
	fake.podID = "pod-1"
	fake.accountsOut = out
	client = startFakeServer(t, cfg, fake, nil)
	run = stageRun(t, cfg)
	if _, err := client.Create(context.Background(), CreateRequest{RunID: run, Job: simpleJob()}); err != nil {
		t.Fatal(err)
	}
	return cfg, client, run, fake
}

func mainStarted(t *testing.T, fake *fakeCRI) *runtimeapi.ContainerConfig {
	t.Helper()
	fake.sandboxMu.Lock()
	defer fake.sandboxMu.Unlock()
	for _, c := range fake.started {
		if c.GetMetadata().GetName() == mainName {
			return c
		}
	}
	t.Fatal("main was not started")
	return nil
}

// Create reads the image's passwd and group through a short container of
// the job's image, writes them with the job's uid and gid added, and mounts
// them read-only into the job's container and nothing else.
func TestCreateGivesTheJobAPasswdAndGroup(t *testing.T) {
	out := []byte(passwdHeader + debianPasswd + "\n" + groupHeader + debianGroup)
	cfg, client, run, fake := createWithImageAccounts(t, out, nil)

	wantPasswd := debianPasswd + "allmyram-job:x:986:985:allmyram job:/tmp:/bin/sh\n"
	wantGroup := debianGroup + "allmyram-job:x:985:\n"
	for suffix, want := range map[string]string{passwdSuffix: wantPasswd, groupSuffix: wantGroup} {
		got, err := os.ReadFile(accountFile(cfg.WorkspaceRoot, run, suffix))
		if err != nil || string(got) != want {
			t.Errorf("%s file = %q, %v; want %q", suffix, got, err, want)
		}
		if fi, err := os.Stat(accountFile(cfg.WorkspaceRoot, run, suffix)); err != nil || fi.Mode().Perm() != 0o644 {
			t.Errorf("%s file: %v, %v; want mode 0644", suffix, fi, err)
		}
	}

	mounts := map[string]*runtimeapi.Mount{}
	for _, m := range mainStarted(t, fake).Mounts {
		mounts[m.ContainerPath] = m
	}
	for mount, suffix := range map[string]string{passwdMount: passwdSuffix, groupMount: groupSuffix} {
		m := mounts[mount]
		if m == nil || !m.Readonly || !strings.HasSuffix(m.HostPath, run+suffix) {
			t.Errorf("main's %s mount = %v, want a read-only mount of the run's %s file", mount, m, suffix)
		}
	}

	probe := fake.probe
	if probe.GetImage().GetImage() != simpleJob().Image || !slices.Equal(probe.Command, accountsCommand) {
		t.Errorf("probe = image %q, command %q", probe.GetImage().GetImage(), probe.Command)
	}
	if len(probe.Mounts) != 0 || len(probe.Envs) != 0 {
		t.Errorf("probe has mounts %v and env %v, want none", probe.Mounts, probe.Envs)
	}
	sc := probe.GetLinux().GetSecurityContext()
	if sc.GetRunAsUser().GetValue() != 986 || sc.GetRunAsGroup().GetValue() != 985 || !sc.NoNewPrivs ||
		!slices.Equal(sc.GetCapabilities().GetDropCapabilities(), []string{"ALL"}) {
		t.Errorf("probe security context = %v, want main's: the runner's uid and gid, no capabilities, no new privileges", sc)
	}
	if slices.Contains(fake.startedNames(), accountsContainer) {
		t.Errorf("started = %v, want the probe not among the job's containers", fake.startedNames())
	}

	if _, err := client.Stop(context.Background(), run); err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{passwdSuffix, groupSuffix} {
		if _, err := os.Lstat(accountFile(cfg.WorkspaceRoot, run, suffix)); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s file still there after Stop (lstat err %v)", suffix, err)
		}
	}
}

// An image that already has the uid keeps its own passwd; nothing is mounted
// over it.
func TestCreateKeepsAnImagePasswdThatNamesTheUID(t *testing.T) {
	out := []byte(passwdHeader + debianPasswd + "node:x:986:985::/home/node:/bin/bash\n\n" + groupHeader + debianGroup + "node:x:985:\n")
	cfg, _, run, fake := createWithImageAccounts(t, out, nil)
	for _, suffix := range []string{passwdSuffix, groupSuffix} {
		if _, err := os.Lstat(accountFile(cfg.WorkspaceRoot, run, suffix)); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s file written for an image that has the id (lstat err %v)", suffix, err)
		}
	}
	for _, m := range mainStarted(t, fake).Mounts {
		if m.ContainerPath == passwdMount || m.ContainerPath == groupMount {
			t.Errorf("main mounts %v over the image's own", m)
		}
	}
}

// An image whose probe cannot run (no head: distroless, scratch) still
// runs the job, as it did before, with a warning.
func TestCreateWithAnImageThatCannotBeProbedStillRuns(t *testing.T) {
	cfg, _ := testConfig(t)
	fake := newFakeCRI(false)
	fake.podID = "pod-1"
	client := startFakeServer(t, cfg, fake, nil)
	run := stageRun(t, cfg)
	if _, err := client.Create(context.Background(), CreateRequest{RunID: run, Job: simpleJob()}); err != nil {
		t.Fatalf("Create: %v", err)
	}
	if !slices.Equal(fake.startedNames(), []string{mainName}) {
		t.Errorf("started %v, want just main", fake.startedNames())
	}
	for _, suffix := range []string{passwdSuffix, groupSuffix} {
		if _, err := os.Lstat(accountFile(cfg.WorkspaceRoot, run, suffix)); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s file written (lstat err %v)", suffix, err)
		}
	}
	for _, m := range mainStarted(t, fake).Mounts {
		if m.ContainerPath == passwdMount || m.ContainerPath == groupMount {
			t.Errorf("main mounts %v with nothing to mount", m)
		}
	}
}

// A failed Create leaves none of the run's account files behind.
func TestFailedCreateRemovesTheAccountFiles(t *testing.T) {
	cfg, _ := testConfig(t)
	fake := newFakeCRI(false)
	fake.podID = "pod-1"
	fake.accountsOut = []byte(passwdHeader + debianPasswd)
	// The pod's job container fails after the probe has run.
	fake.afterProbe = func() { fake.startErr = errors.New("fake cri: no such binary") }
	client := startFakeServer(t, cfg, fake, nil)
	run := stageRun(t, cfg)
	if _, err := client.Create(context.Background(), CreateRequest{RunID: run, Job: simpleJob()}); err == nil {
		t.Fatal("Create succeeded though the container could not start")
	}
	if _, err := os.Lstat(accountFile(cfg.WorkspaceRoot, run, passwdSuffix)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("failed Create left its passwd file (lstat err %v)", err)
	}
}
