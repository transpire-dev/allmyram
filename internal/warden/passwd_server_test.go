// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

//go:build linux

package warden

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"slices"
	"strings"
	"testing"

	runtimeapi "k8s.io/cri-api/pkg/apis/runtime/v1"

	"allmyram.org/internal/probe"
)

// accountsOutput is what the probe's accounts command prints for an image
// holding these files; nil for a file the image lacks.
func accountsOutput(t *testing.T, passwd, group *string) []byte {
	t.Helper()
	var a probe.Accounts
	if passwd != nil {
		a.Passwd = []byte(*passwd)
	}
	if group != nil {
		a.Group = []byte(*group)
	}
	b, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func str(s string) *string { return &s }

// createWithImageAccounts creates a simple job against a fake containerd
// whose accounts container prints out, with a probe installed, and returns
// the config, client, run and fake.
func createWithImageAccounts(t *testing.T, out []byte, tweak func(*ServerConfig)) (cfg ServerConfig, client Client, run string, fake *fakeCRI) {
	t.Helper()
	cfg, _ = testConfig(t)
	cfg.RunnerUID, cfg.RunnerGID = 986, 985
	cfg.Probe = []byte("the probe")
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
	out := accountsOutput(t, str(debianPasswd), str(debianGroup))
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

	helper := fake.accounts
	if helper.GetImage().GetImage() != simpleJob().Image || !slices.Equal(helper.Command, []string{ProbeMount, "accounts"}) {
		t.Errorf("accounts container = image %q, command %q", helper.GetImage().GetImage(), helper.Command)
	}
	if len(helper.Mounts) != 1 || helper.Mounts[0].ContainerPath != ProbeMount || !helper.Mounts[0].Readonly ||
		helper.Mounts[0].HostPath != ProbeFile(cfg.WorkspaceRoot) || len(helper.Envs) != 0 {
		t.Errorf("accounts container has mounts %v and env %v, want only the probe, read-only", helper.Mounts, helper.Envs)
	}
	sc := helper.GetLinux().GetSecurityContext()
	if sc.GetRunAsUser().GetValue() != 986 || sc.GetRunAsGroup().GetValue() != 985 || !sc.NoNewPrivs ||
		!slices.Equal(sc.GetCapabilities().GetDropCapabilities(), []string{"ALL"}) {
		t.Errorf("accounts container security context = %v, want main's: the runner's uid and gid, no capabilities, no new privileges", sc)
	}
	if slices.Contains(fake.startedNames(), accountsContainer) {
		t.Errorf("started = %v, want the accounts container not among the job's containers", fake.startedNames())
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
	out := accountsOutput(t, str(debianPasswd+"node:x:986:985::/home/node:/bin/bash\n"), str(debianGroup+"node:x:985:\n"))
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

// A container that cannot start or produce the files still leaves the job
// running, as it ran before, with a warning.
func TestCreateWhenTheAccountsContainerFailsStillRuns(t *testing.T) {
	cfg, _ := testConfig(t)
	cfg.Probe = []byte("the probe")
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
	cfg.Probe = []byte("the probe")
	fake := newFakeCRI(false)
	fake.podID = "pod-1"
	fake.accountsOut = accountsOutput(t, str(debianPasswd), nil)
	// The pod's job container fails after the probe has run.
	fake.afterAccounts = func() { fake.startErr = errors.New("fake cri: no such binary") }
	client := startFakeServer(t, cfg, fake, nil)
	run := stageRun(t, cfg)
	if _, err := client.Create(context.Background(), CreateRequest{RunID: run, Job: simpleJob()}); err == nil {
		t.Fatal("Create succeeded though the container could not start")
	}
	if _, err := os.Lstat(accountFile(cfg.WorkspaceRoot, run, passwdSuffix)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("failed Create left its passwd file (lstat err %v)", err)
	}
}

// A warden with no probe cannot read the image's files: the job runs
// without an entry, and no container is started to try.
func TestCreateWithoutAProbeLeavesTheJobWithoutAnEntry(t *testing.T) {
	cfg, logs := testConfig(t)
	fake := newFakeCRI(false)
	fake.podID = "pod-1"
	fake.accountsOut = accountsOutput(t, str(debianPasswd), nil)
	client := startFakeServer(t, cfg, fake, nil)
	run := stageRun(t, cfg)
	if _, err := client.Create(context.Background(), CreateRequest{RunID: run, Job: simpleJob()}); err != nil {
		t.Fatalf("Create: %v", err)
	}
	if fake.accounts != nil {
		t.Error("an accounts container was started with no probe to run in it")
	}
	if _, err := os.Lstat(accountFile(cfg.WorkspaceRoot, run, passwdSuffix)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("passwd file written (lstat err %v)", err)
	}
	if !strings.Contains(logs.String(), "no probe") {
		t.Errorf("the warden's log does not say there was no probe:\n%s", logs.String())
	}
}

// An accounts container that exits non-zero, as when the runtime could not
// run the probe in it, gives the job no entry rather than a half-read one.
func TestCreateIgnoresAnAccountsContainerThatFailed(t *testing.T) {
	cfg, _ := testConfig(t)
	cfg.Probe = []byte("the probe")
	fake := newFakeCRI(false)
	fake.podID = "pod-1"
	fake.accountsOut = accountsOutput(t, str(debianPasswd), nil)
	fake.afterAccounts = func() { fake.containers[accountsContainer].ExitCode = 1 }
	client := startFakeServer(t, cfg, fake, nil)
	run := stageRun(t, cfg)
	if _, err := client.Create(context.Background(), CreateRequest{RunID: run, Job: simpleJob()}); err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := os.Lstat(accountFile(cfg.WorkspaceRoot, run, passwdSuffix)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("passwd file written from a failed container (lstat err %v)", err)
	}
}

// An image with no passwd or group at all (scratch) gets files holding just
// the job's entries, mounted like any other.
func TestCreateGivesAnImageWithNoAccountFilesJustTheJobsEntry(t *testing.T) {
	cfg, _, run, fake := createWithImageAccounts(t, accountsOutput(t, nil, nil), nil)
	for suffix, want := range map[string]string{
		passwdSuffix: "allmyram-job:x:986:985:allmyram job:/tmp:/bin/sh\n",
		groupSuffix:  "allmyram-job:x:985:\n",
	} {
		got, err := os.ReadFile(accountFile(cfg.WorkspaceRoot, run, suffix))
		if err != nil || string(got) != want {
			t.Errorf("%s file = %q, %v; want %q", suffix, got, err, want)
		}
	}
	var mounted []string
	for _, m := range mainStarted(t, fake).Mounts {
		mounted = append(mounted, m.ContainerPath)
	}
	if !slices.Contains(mounted, passwdMount) || !slices.Contains(mounted, groupMount) {
		t.Errorf("main mounts %v, want /etc/passwd and /etc/group", mounted)
	}
}

// A file the probe could not use is left as the image has it, and the other
// file still gets its entry.
func TestCreateUsesTheAccountFileThatCouldBeRead(t *testing.T) {
	out, err := json.Marshal(probe.Accounts{Passwd: []byte(debianPasswd), GroupError: "/etc/group is over 1048576 bytes"})
	if err != nil {
		t.Fatal(err)
	}
	cfg, _, run, fake := createWithImageAccounts(t, out, nil)
	if _, err := os.Lstat(accountFile(cfg.WorkspaceRoot, run, passwdSuffix)); err != nil {
		t.Errorf("passwd file: %v", err)
	}
	if _, err := os.Lstat(accountFile(cfg.WorkspaceRoot, run, groupSuffix)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("group file written for an unusable image file (lstat err %v)", err)
	}
	for _, m := range mainStarted(t, fake).Mounts {
		if m.ContainerPath == groupMount {
			t.Errorf("main mounts %v over an image group the probe could not read", m)
		}
	}
}
