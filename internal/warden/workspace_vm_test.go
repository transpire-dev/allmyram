// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

//go:build linux

package warden

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"allmyram.org/internal/cri"
	"allmyram.org/internal/snapshot"
	"allmyram.org/job"
)

// copyOwner returns the uid and gid the copy tests give the workspace: the
// test's own uid, and a group it is in other than its primary one when it
// has one, so the gid check means something without privilege.
func copyOwner(t *testing.T) (int, int) {
	t.Helper()
	gid := os.Getgid()
	groups, err := os.Getgroups()
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range groups {
		if g != gid {
			gid = g
			break
		}
	}
	return os.Getuid(), gid
}

func mustMkdir(t *testing.T, path string, mode os.FileMode) {
	t.Helper()
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

func mustWrite(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

func mustSymlink(t *testing.T, target, path string) {
	t.Helper()
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
}

// stageTree stages a run the way the runner does: a 2770 top directory
// holding files, directories and symlinks.
func stageTree(t *testing.T, cfg ServerConfig) string {
	t.Helper()
	run := stageRun(t, cfg)
	staged := filepath.Join(cfg.StagingRoot, run)
	if err := os.Chmod(staged, 0o2770); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	mustWrite(t, filepath.Join(outside, "secret"), "not the job's", 0o600)

	mustWrite(t, filepath.Join(staged, "f.txt"), "hello\n", 0o644)
	mustWrite(t, filepath.Join(staged, "run.sh"), "#!/bin/sh\n", 0o755)
	mustMkdir(t, filepath.Join(staged, "sub"), 0o755)
	mustWrite(t, filepath.Join(staged, "sub", "g.txt"), "nested\n", 0o600)
	mustWrite(t, filepath.Join(staged, "sub", "h.txt"), "read only\n", 0o444)
	mustSymlink(t, "/etc", filepath.Join(staged, "etc"))
	mustSymlink(t, outside, filepath.Join(staged, "outside"))
	mustSymlink(t, "f.txt", filepath.Join(staged, "rel"))
	return run
}

func TestCopyInWorkspace(t *testing.T) {
	cfg, _ := testConfig(t)
	run := stageTree(t, cfg)
	uid, gid := copyOwner(t)

	if err := copyInWorkspace(context.Background(), cfg.StagingRoot, cfg.WorkspaceRoot, run, uid, gid); err != nil {
		t.Fatal(err)
	}
	ws := filepath.Join(cfg.WorkspaceRoot, run)
	wantModes := map[string]os.FileMode{
		".":         fs.ModeDir | 0o770, // setgid dropped
		"f.txt":     0o644,
		"run.sh":    0o755,
		"sub":       fs.ModeDir | 0o755,
		"sub/g.txt": 0o600,
		"sub/h.txt": 0o444,
		"etc":       fs.ModeSymlink | 0o777,
		"outside":   fs.ModeSymlink | 0o777,
		"rel":       fs.ModeSymlink | 0o777,
	}
	seen := 0
	err := filepath.WalkDir(ws, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(ws, p)
		fi, err := os.Lstat(p)
		if err != nil {
			return err
		}
		want, ok := wantModes[rel]
		if !ok {
			t.Errorf("%s was copied but not staged", rel)
			return nil
		}
		seen++
		if fi.Mode() != want {
			t.Errorf("%s: mode %v, want %v", rel, fi.Mode(), want)
		}
		st := fi.Sys().(*syscall.Stat_t)
		if int(st.Uid) != uid || int(st.Gid) != gid {
			t.Errorf("%s: owner %d:%d, want %d:%d", rel, st.Uid, st.Gid, uid, gid)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if seen != len(wantModes) {
		t.Errorf("copied %d entries, want %d", seen, len(wantModes))
	}
	for name, want := range map[string]string{"f.txt": "hello\n", "sub/g.txt": "nested\n", "sub/h.txt": "read only\n"} {
		if b, err := os.ReadFile(filepath.Join(ws, name)); err != nil || string(b) != want {
			t.Errorf("%s = %q, %v; want %q", name, b, err, want)
		}
	}
	for name, want := range map[string]string{"etc": "/etc", "rel": "f.txt"} {
		if got, err := os.Readlink(filepath.Join(ws, name)); err != nil || got != want {
			t.Errorf("%s -> %q, %v; want -> %q", name, got, err, want)
		}
	}
	if _, err := os.Lstat(filepath.Join(cfg.StagingRoot, run)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("staged copy still there after a copy: %v", err)
	}
}

// A staged entry that is neither a directory, a file nor a symlink fails the
// copy, which then leaves no workspace and the staged copy untouched.
// stageSnapshotRepo fills the staged workspace dir as the runner does: the
// files of a snapshot commit (a child of an earlier commit, as a client's
// is), then a repository whose one commit is the snapshot, on branch. It
// returns the git runner for a directory and the snapshot's SHA.
func stageSnapshotRepo(t *testing.T, dir, branch string) (git func(dir string, args ...string) string, snap string) {
	t.Helper()
	git = func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
		}
		return strings.TrimSpace(string(out))
	}
	commit := func(work, msg string) {
		git(work, "add", "-A")
		git(work, "-c", "user.name=T", "-c", "user.email=t@example.com", "commit", "-q", "-m", msg)
	}
	work := t.TempDir()
	git(work, "init", "-q")
	mustWrite(t, filepath.Join(work, "old.txt"), "history\n", 0o644)
	commit(work, "first")
	mustWrite(t, filepath.Join(work, "f.txt"), "hello\n", 0o644)
	mustWrite(t, filepath.Join(work, "run.sh"), "#!/bin/sh\n", 0o755)
	mustMkdir(t, filepath.Join(work, "sub"), 0o755)
	mustWrite(t, filepath.Join(work, "sub", "g.txt"), "nested\n", 0o644)
	mustSymlink(t, "f.txt", filepath.Join(work, "rel"))
	commit(work, "snap")
	snap = git(work, "rev-parse", "HEAD")
	store := filepath.Join(t.TempDir(), "store.git")
	git(work, "clone", "-q", "--bare", work, store)
	archive := exec.Command("sh", "-c", `git --git-dir="$1" archive "$2" | tar -x -C "$3"`, "sh", store, snap, dir)
	if out, err := archive.CombinedOutput(); err != nil {
		t.Fatalf("unpack: %v\n%s", err, out)
	}
	if err := snapshot.InitWorkspaceRepo(context.Background(), store, snap, branch, dir); err != nil {
		t.Fatal(err)
	}
	return git, snap
}

// A Mac runner's workspace is copied onto the VM's disk, which keeps no file
// times or inodes: the repository the runner made in it must still read clean
// there, owned by the job's uid so git's ownership check passes.
func TestCopyInWorkspaceKeepsTheGitRepository(t *testing.T) {
	cfg, _ := testConfig(t)
	run := stageRun(t, cfg)
	uid, gid := copyOwner(t)
	git, snap := stageSnapshotRepo(t, filepath.Join(cfg.StagingRoot, run), "main")

	if err := copyInWorkspace(context.Background(), cfg.StagingRoot, cfg.WorkspaceRoot, run, uid, gid); err != nil {
		t.Fatal(err)
	}
	ws := filepath.Join(cfg.WorkspaceRoot, run)
	// Checked before git runs in the copy: git rewrites its index as whoever
	// runs it.
	err := filepath.WalkDir(filepath.Join(ws, ".git"), func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		fi, err := os.Lstat(p)
		if err != nil {
			return err
		}
		if st := fi.Sys().(*syscall.Stat_t); int(st.Uid) != uid || int(st.Gid) != gid {
			t.Errorf("%s: owner %d:%d, want %d:%d", p, st.Uid, st.Gid, uid, gid)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := git(ws, "status", "--porcelain"); got != "" {
		t.Errorf("git status --porcelain in the copy:\n%s\nwant it empty", got)
	}
	git(ws, "diff", "--exit-code")
	git(ws, "fsck", "--strict")
	if got := git(ws, "rev-parse", "HEAD"); got != snap {
		t.Errorf("HEAD in the copy = %s, want %s", got, snap)
	}
}

func TestCopyInWorkspaceRefusesFifo(t *testing.T) {
	cfg, _ := testConfig(t)
	run := stageTree(t, cfg)
	staged := filepath.Join(cfg.StagingRoot, run)
	if err := unix.Mkfifo(filepath.Join(staged, "sub", "pipe"), 0o644); err != nil {
		t.Fatal(err)
	}
	uid, gid := copyOwner(t)

	err := copyInWorkspace(context.Background(), cfg.StagingRoot, cfg.WorkspaceRoot, run, uid, gid)
	if err == nil || !strings.Contains(err.Error(), "sub/pipe") {
		t.Fatalf("copy of a staged fifo: err = %v, want a refusal naming it", err)
	}
	if _, err := os.Lstat(filepath.Join(cfg.WorkspaceRoot, run)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a failed copy left a workspace: %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(staged, "f.txt")); err != nil || string(b) != "hello\n" {
		t.Errorf("staged copy changed after a failed copy: %q, %v", b, err)
	}
}

// A staged run that is a symlink is refused, wherever it points.
func TestCopyInWorkspaceRefusesSymlinkedRun(t *testing.T) {
	cfg, _ := testConfig(t)
	target := t.TempDir()
	mustWrite(t, filepath.Join(target, "secret"), "x", 0o644)
	run := stageRun(t, cfg)
	staged := filepath.Join(cfg.StagingRoot, run)
	if err := os.Remove(staged); err != nil {
		t.Fatal(err)
	}
	mustSymlink(t, target, staged)
	uid, gid := copyOwner(t)

	if err := copyInWorkspace(context.Background(), cfg.StagingRoot, cfg.WorkspaceRoot, run, uid, gid); err == nil {
		t.Fatal("copy of a symlinked run succeeded")
	}
	if _, err := os.Lstat(filepath.Join(cfg.WorkspaceRoot, run)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a refused copy left a workspace: %v", err)
	}
	if _, err := os.Stat(filepath.Join(target, "secret")); err != nil {
		t.Errorf("the symlink's target was touched: %v", err)
	}
}

// A copy stops when its context ends and leaves no workspace.
func TestCopyInWorkspaceCancelled(t *testing.T) {
	cfg, _ := testConfig(t)
	run := stageTree(t, cfg)
	uid, gid := copyOwner(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	err := copyInWorkspace(ctx, cfg.StagingRoot, cfg.WorkspaceRoot, run, uid, gid)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled copy: err = %v, want context.Canceled", err)
	}
	if _, err := os.Lstat(filepath.Join(cfg.WorkspaceRoot, run)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a cancelled copy left a workspace: %v", err)
	}
}

func vmConfig(t *testing.T) (ServerConfig, *logBuffer) {
	t.Helper()
	cfg, logs := testConfig(t)
	cfg.InRunnerVM = true
	return cfg, logs
}

// In the runner's VM, Create copies the staged workspace onto the warden's
// root and removes the staged copy before it builds the pod, and a Create
// that fails after that removes the copy.
func TestCreateInRunnerVMCopiesWorkspace(t *testing.T) {
	cfg, logs := vmConfig(t)
	run := stageTree(t, cfg)
	// A slice that fails to start fails the Create at the step after the
	// pod spec, whose check needs the workspace in place.
	ds := newDirSlices(cfg)
	ds.startErr = errors.New("jobslice: start failed")
	client := startFakeServer(t, cfg, newFakeCRI(false), withSlices(ds))

	_, err := client.Create(context.Background(), CreateRequest{RunID: run, Job: simpleJob()})
	if err == nil || !strings.Contains(err.Error(), "jobslice: start failed") || strings.Contains(err.Error(), "workspace") {
		t.Fatalf("Create: err = %v, want the slice's failure and nothing about the workspace", err)
	}
	if _, err := os.Lstat(filepath.Join(cfg.WorkspaceRoot, run)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("failed Create left its workspace: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(cfg.StagingRoot, run)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("staged copy still there after the copy: %v", err)
	}
	if !strings.Contains(logs.String(), "create failed") {
		t.Errorf("failure not logged:\n%s", logs)
	}
}

// A workspace already in place is never replaced or removed by a Create.
func TestCreateInRunnerVMRefusesStaleWorkspace(t *testing.T) {
	cfg, _ := vmConfig(t)
	client := startFakeServer(t, cfg, newFakeCRI(false), nil)
	run := stageRun(t, cfg)
	stale := filepath.Join(cfg.WorkspaceRoot, run)
	if err := os.Mkdir(stale, 0o755); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(stale, "left-by-an-earlier-run")
	mustWrite(t, marker, "", 0o644)

	_, err := client.Create(context.Background(), CreateRequest{RunID: run, Job: simpleJob()})
	if err == nil || !strings.Contains(err.Error(), "file exists") {
		t.Errorf("Create over a stale workspace: err = %v, want 'file exists'", err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Errorf("stale workspace was replaced: %v", err)
	}
	if _, err := os.Stat(filepath.Join(cfg.StagingRoot, run)); err != nil {
		t.Errorf("staged workspace gone: %v", err)
	}
}

// In the runner's VM, a job asking for scratch pads is refused before
// anything is moved: Mac runners have no pads yet.
func TestCreateInRunnerVMRefusesPads(t *testing.T) {
	cfg, _ := vmConfig(t)
	run := stageRun(t, cfg)
	stagePads(t, cfg, run)
	client := startFakeServer(t, cfg, newFakeCRI(false), nil)
	_, err := client.Create(context.Background(), CreateRequest{RunID: run, Job: padsJob()})
	if err == nil || !strings.Contains(err.Error(), "scratch pads are not supported in the runner's VM") {
		t.Fatalf("Create = %v, want the refusal of pads", err)
	}
	if _, err := os.Lstat(filepath.Join(cfg.StagingRoot, run)); err != nil {
		t.Errorf("the refused Create moved the staged workspace: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(cfg.WorkspaceRoot, run)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the refused Create left a workspace: %v", err)
	}
}

// In the runner's VM, Stop removes the workspace (on Linux it goes back
// to staging), including a directory the job closed to everyone, and returns
// the job slice's final usage, as on Linux.
func TestStopInRunnerVMRemovesWorkspace(t *testing.T) {
	cfg, logs := vmConfig(t)
	client := startFakeServer(t, cfg, newFakeCRI(false), nil)
	run, other := stageRun(t, cfg), stageRun(t, cfg)
	for _, r := range []string{run, other} {
		if err := os.Remove(filepath.Join(cfg.StagingRoot, r)); err != nil {
			t.Fatal(err)
		}
	}
	ws := filepath.Join(cfg.WorkspaceRoot, run)
	mustMkdir(t, ws, 0o770)
	mustWrite(t, filepath.Join(ws, "f.txt"), "x", 0o600)
	mustMkdir(t, filepath.Join(ws, "sub"), 0o755)
	mustWrite(t, filepath.Join(ws, "sub", "g.txt"), "y", 0o400)
	mustMkdir(t, filepath.Join(ws, "sub", "closed"), 0o000)
	mustSymlink(t, cfg.StagingRoot, filepath.Join(ws, "staging"))
	keep := filepath.Join(cfg.WorkspaceRoot, other)
	mustMkdir(t, keep, 0o770)
	sliceDir := writeUsageFiles(t, cfg, run, "1000\n", "500\n", "usage_usec 1234\nuser_usec 1000\n")

	resp, err := client.Stop(context.Background(), run)
	u := resp.Usage
	if want := (Usage{MemoryPeak: 1000, MemoryCurrent: 500, CPUUsec: 1234}); err != nil || u != want {
		t.Fatalf("Stop = %+v, %v; want %+v", u, err, want)
	}
	if _, err := os.Stat(sliceDir); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("slice directory still present after Stop: %v", err)
	}
	if _, err := os.Lstat(ws); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("workspace still there after Stop: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(cfg.StagingRoot, run)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Stop moved the workspace back to staging: %v", err)
	}
	if _, err := os.Stat(cfg.StagingRoot); err != nil {
		t.Errorf("Stop followed the workspace's symlink to staging: %v", err)
	}
	if _, err := os.Lstat(keep); err != nil {
		t.Errorf("another run's workspace went too: %v", err)
	}
	// Gone already: nothing to do, and nothing left to read.
	if resp, err := client.Stop(context.Background(), run); err != nil || resp.Usage != (Usage{}) {
		t.Errorf("second Stop = %+v, %v; want no usage and no error", resp.Usage, err)
	}
	if !strings.Contains(logs.String(), "msg=stopped run_id="+run) {
		t.Errorf("stop not logged:\n%s", logs)
	}
}

// waitForLog waits until the server's log holds want.
func waitForLog(t *testing.T, logs *logBuffer, want string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(logs.String(), want) {
		if time.Now().After(deadline) {
			t.Fatalf("log never had %q:\n%s", want, logs)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// At start in the runner's VM, the warden removes every workspace whose run
// has no pod: a VM stopped under a run leaves workspaces only it can remove.
func TestStartSweepsWorkspacesInRunnerVM(t *testing.T) {
	cfg, logs := vmConfig(t)
	orphan, live := stageRun(t, cfg), stageRun(t, cfg)
	for _, r := range []string{orphan, live} {
		ws := filepath.Join(cfg.WorkspaceRoot, r)
		mustMkdir(t, ws, 0o770)
		mustMkdir(t, filepath.Join(ws, "closed"), 0o000)
	}
	for _, f := range []string{"not-a-run", "not-a-run.hosts", orphan + ".hosts", live + ".hosts", orphan + ".passwd", live + ".passwd", live + ".group"} {
		mustWrite(t, filepath.Join(cfg.WorkspaceRoot, f), "", 0o644)
	}
	fake := newFakeCRI(false)
	fake.sandboxes = []cri.Pod{runPod("pod-live", live, time.Now(), true)}

	startFakeServer(t, cfg, fake, nil)
	for _, gone := range []string{orphan, orphan + ".hosts", orphan + ".passwd", "not-a-run", "not-a-run.hosts"} {
		if _, err := os.Lstat(filepath.Join(cfg.WorkspaceRoot, gone)); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s survived the start-up sweep: %v", gone, err)
		}
	}
	for _, kept := range []string{live, live + ".hosts", live + ".passwd", live + ".group"} {
		if _, err := os.Lstat(filepath.Join(cfg.WorkspaceRoot, kept)); err != nil {
			t.Errorf("%s, of a run with a pod, was swept: %v", kept, err)
		}
	}
	for _, r := range []string{orphan, live} {
		if _, err := os.Lstat(filepath.Join(cfg.StagingRoot, r)); err != nil {
			t.Errorf("the sweep touched staging: %v", err)
		}
	}
	waitForLog(t, logs, `msg="removed a workspace with no pod" run_id=`+orphan)
}

// If the pods can't be listed, the sweep removes nothing and the warden
// starts anyway.
func TestStartSweepSkippedWhenPodsUnlisted(t *testing.T) {
	cfg, logs := vmConfig(t)
	run := stageRun(t, cfg)
	ws := filepath.Join(cfg.WorkspaceRoot, run)
	mustMkdir(t, ws, 0o770)
	fake := newFakeCRI(false)
	fake.listErr = errors.New("containerd is not up")

	startFakeServer(t, cfg, fake, nil)
	if _, err := os.Lstat(ws); err != nil {
		t.Errorf("a workspace was swept although the pods could not be listed: %v", err)
	}
	waitForLog(t, logs, "containerd is not up")
}

// A Linux host's warden sweeps nothing and removes no pod at start: its
// workspaces go back to the runner, and the runner stops its own runs.
func TestStartSweepsNothingOutsideRunnerVM(t *testing.T) {
	cfg, _ := testConfig(t)
	run := stageRun(t, cfg)
	ws := filepath.Join(cfg.WorkspaceRoot, run)
	mustMkdir(t, ws, 0o770)
	boot := time.Now().Add(-time.Hour)
	fake := newFakeCRI(false)
	fake.sandboxes = []cri.Pod{runPod("pod-old", job.NewRunID(), boot.Add(-time.Hour), false)}

	startFakeServer(t, cfg, fake, func(s *server) { s.bootTime = fixedBoot(boot) })
	if _, err := os.Lstat(ws); err != nil {
		t.Errorf("a Linux host's workspace was swept: %v", err)
	}
	if got := fake.removedPods(); len(got) != 0 {
		t.Errorf("a Linux host's warden removed pods at start: %v", got)
	}
}

// runPod is an allmyram pod sandbox of run, created at created.
func runPod(id, run string, created time.Time, ready bool) cri.Pod {
	return cri.Pod{ID: id, Labels: map[string]string{LabelRunID: run}, Created: created, Ready: ready}
}

func fixedBoot(t time.Time) func() (time.Time, error) {
	return func() (time.Time, error) { return t, nil }
}

// At start in the runner's VM, the warden removes every allmyram pod created
// before the VM's current boot (containerd keeps their records across a
// crash, but none can be alive), and then the workspaces of those runs. A
// pod created since boot is kept, ready or not: one that is not may hold an
// exit status the runner hasn't collected yet. Pods that aren't allmyram's
// are left alone.
func TestStartClearsPodsFromBeforeBoot(t *testing.T) {
	cfg, logs := vmConfig(t)
	boot := time.Now().Add(-time.Hour)
	crashed, running, exited := job.NewRunID(), job.NewRunID(), job.NewRunID()
	for _, r := range []string{crashed, running, exited} {
		mustMkdir(t, filepath.Join(cfg.WorkspaceRoot, r), 0o770)
	}
	fake := newFakeCRI(false)
	fake.sandboxes = []cri.Pod{
		runPod("pod-crashed", crashed, boot.Add(-10*time.Minute), true),
		runPod("pod-running", running, boot.Add(10*time.Minute), true),
		runPod("pod-exited", exited, boot.Add(20*time.Minute), false),
		{ID: "pod-not-ours", Labels: map[string]string{"app": "x"}, Created: boot.Add(-time.Hour)},
	}

	startFakeServer(t, cfg, fake, func(s *server) { s.bootTime = fixedBoot(boot) })
	if got := fake.removedPods(); !slices.Equal(got, []string{"pod-crashed"}) {
		t.Errorf("removed pods %v, want just pod-crashed", got)
	}
	if _, err := os.Lstat(filepath.Join(cfg.WorkspaceRoot, crashed)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the crashed run's workspace survived: %v", err)
	}
	for _, r := range []string{running, exited} {
		if _, err := os.Lstat(filepath.Join(cfg.WorkspaceRoot, r)); err != nil {
			t.Errorf("the workspace of a run with a pod since boot was swept: %v", err)
		}
	}
	waitForLog(t, logs, `msg="removed a pod from before this boot" run_id=`+crashed+" pod_id=pod-crashed")
	waitForLog(t, logs, `msg="removed a workspace with no pod" run_id=`+crashed)
}

// Without the boot time the warden removes no pod, and so no workspace that
// still has one, and starts anyway.
func TestStartKeepsPodsWithoutBootTime(t *testing.T) {
	cfg, logs := vmConfig(t)
	run := job.NewRunID()
	ws := filepath.Join(cfg.WorkspaceRoot, run)
	mustMkdir(t, ws, 0o770)
	fake := newFakeCRI(false)
	fake.sandboxes = []cri.Pod{runPod("pod-old", run, time.Now().Add(-24*time.Hour), true)}

	startFakeServer(t, cfg, fake, func(s *server) {
		s.bootTime = func() (time.Time, error) { return time.Time{}, errors.New("no btime here") }
	})
	if got := fake.removedPods(); len(got) != 0 {
		t.Errorf("removed pods %v without knowing the boot time", got)
	}
	if _, err := os.Lstat(ws); err != nil {
		t.Errorf("the workspace of a run with a pod was swept: %v", err)
	}
	waitForLog(t, logs, "no btime here")
}

func TestReadBootTime(t *testing.T) {
	boot, err := readBootTime()
	if err != nil {
		t.Fatal(err)
	}
	if now := time.Now(); !boot.Before(now) || boot.Before(now.AddDate(-10, 0, 0)) {
		t.Errorf("boot time %v is not in the ten years before %v", boot, now)
	}
	if _, err := parseBootTime([]byte("cpu  1 2 3\nctxt 5\n")); err == nil {
		t.Error("a /proc/stat without btime parsed")
	}
	if got, err := parseBootTime([]byte("cpu  1 2 3\nbtime 1700000000\nprocesses 9\n")); err != nil || !got.Equal(time.Unix(1700000000, 0)) {
		t.Errorf("parseBootTime = %v, %v; want %v", got, err, time.Unix(1700000000, 0))
	}
}

// In the runner's VM, Create makes the run's artifacts directory on the
// VM's own disk, owned by the job's uid and closed to everyone else, and
// mounts it; a Create that fails removes it.
func TestVMCreateMakesArtifactsDir(t *testing.T) {
	cfg, _ := vmConfig(t)
	uid, gid := copyOwner(t)
	cfg.RunnerUID, cfg.RunnerGID = int64(uid), int64(gid)
	fake := newFakeCRI(false)
	fake.podID = "pod-1"
	client := startFakeServer(t, cfg, fake, nil)
	run := stageRun(t, cfg)
	if _, err := client.Create(context.Background(), CreateRequest{RunID: run, Job: simpleJob(), Artifacts: true}); err != nil {
		t.Fatalf("Create: %v", err)
	}
	dir := filepath.Join(cfg.WorkspaceRoot, run+job.ArtifactsStagingSuffix)
	fi, err := os.Lstat(dir)
	if err != nil {
		t.Fatalf("no artifacts directory: %v", err)
	}
	st := fi.Sys().(*syscall.Stat_t)
	if !fi.IsDir() || fi.Mode().Perm() != 0o700 || int(st.Uid) != uid || int(st.Gid) != gid {
		t.Errorf("artifacts directory is %v owned by %d:%d, want a 0700 directory owned by %d:%d", fi.Mode(), st.Uid, st.Gid, uid, gid)
	}
	if !hasArtifactsMount(startedMain(t, fake), dir) {
		t.Errorf("job's container does not mount %s read-write at %s", dir, job.ArtifactsMount)
	}

	cfg, _ = vmConfig(t)
	client = startFakeServer(t, cfg, newFakeCRI(false), nil) // RunPod fails
	run = stageRun(t, cfg)
	if _, err := client.Create(context.Background(), CreateRequest{RunID: run, Job: simpleJob(), Artifacts: true}); err == nil {
		t.Fatal("Create succeeded against a fake CRI that cannot run pods")
	}
	if _, err := os.Lstat(filepath.Join(cfg.WorkspaceRoot, run+job.ArtifactsStagingSuffix)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("failed Create left its artifacts directory (lstat err %v)", err)
	}
}

// In the runner's VM, Stop leaves the artifacts directory for the Artifacts
// operation, though it removes the workspace.
func TestVMStopLeavesArtifactsDir(t *testing.T) {
	cfg, _ := vmConfig(t)
	client := startFakeServer(t, cfg, newFakeCRI(false), nil)
	run := job.NewRunID()
	mustMkdir(t, filepath.Join(cfg.WorkspaceRoot, run), 0o700)
	dir := filepath.Join(cfg.WorkspaceRoot, run+job.ArtifactsStagingSuffix)
	mustMkdir(t, dir, 0o700)
	mustWrite(t, filepath.Join(dir, "out.txt"), "x", 0o644)
	if _, err := client.Stop(context.Background(), run); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "out.txt")); err != nil {
		t.Errorf("Stop removed the artifacts directory: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(cfg.WorkspaceRoot, run)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("workspace still there after Stop: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(cfg.StagingRoot, run+job.ArtifactsStagingSuffix)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Stop moved the artifacts directory to staging (lstat err %v)", err)
	}
}

// The start-up sweep keeps the artifacts directory of a run that has a pod.
func TestSweepKeepsLiveArtifactsDir(t *testing.T) {
	cfg, logs := vmConfig(t)
	live := job.NewRunID()
	dir := filepath.Join(cfg.WorkspaceRoot, live+job.ArtifactsStagingSuffix)
	mustMkdir(t, dir, 0o700)
	fake := newFakeCRI(false)
	fake.sandboxes = []cri.Pod{runPod("pod-live", live, time.Now(), true)}
	startFakeServer(t, cfg, fake, nil)
	// The sweep runs before the socket is served, so it is done by now.
	if _, err := os.Lstat(dir); err != nil {
		t.Errorf("a live run's artifacts directory was swept: %v", err)
	}
	if strings.Contains(logs.String(), "removed a workspace with no pod") {
		t.Errorf("the sweep removed something:\n%s", logs)
	}
}

// The start-up sweep removes the artifacts directory of a run with no pod,
// a directory the job closed included.
func TestSweepRemovesDeadArtifactsDir(t *testing.T) {
	cfg, logs := vmConfig(t)
	dead := job.NewRunID()
	dir := filepath.Join(cfg.WorkspaceRoot, dead+job.ArtifactsStagingSuffix)
	mustMkdir(t, dir, 0o700)
	mustMkdir(t, filepath.Join(dir, "closed"), 0o000)
	startFakeServer(t, cfg, newFakeCRI(false), nil)
	waitForLog(t, logs, `msg="removed a workspace with no pod" run_id=`+dead+job.ArtifactsStagingSuffix)
	if _, err := os.Lstat(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a dead run's artifacts directory survived the sweep (lstat err %v)", err)
	}
}
