// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package snapshot

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// storedSnapshot pushes a snapshot of a two-commit history, as a client
// does, into a bare repo with the given object format, and returns the bare
// repo, the snapshot commit (a child of the history's tip) and the tip. The
// history holds a file, an executable, a symlink and an empty file.
func storedSnapshot(t *testing.T, format string) (store, snap, tip string) {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_SYSTEM", "/dev/null")
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	work := filepath.Join(root, "work")
	runGit(t, root, "init", "-q", "--object-format="+format, work)
	runGit(t, work, "config", "user.name", "Test")
	runGit(t, work, "config", "user.email", "test@example.com")
	writeFile(t, work, "old.txt", "history\n")
	runGit(t, work, "add", ".")
	runGit(t, work, "commit", "-q", "-m", "first")
	writeFile(t, work, "a.txt", "a\n")
	writeFile(t, work, "empty", "")
	writeFile(t, work, "run.sh", "#!/bin/sh\n")
	if err := os.Chmod(filepath.Join(work, "run.sh"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("a.txt", filepath.Join(work, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(work, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, work, "sub/b.txt", "b\n")
	runGit(t, work, "add", ".")
	runGit(t, work, "commit", "-q", "-m", "second")
	tip = runGit(t, work, "rev-parse", "HEAD")
	snap, err = Take(context.Background(), work, "allmyram run")
	if err != nil {
		t.Fatal(err)
	}
	store = filepath.Join(root, "store.git")
	runGit(t, root, "init", "-q", "--bare", "--template=", "--object-format="+format, store)
	runGit(t, work, "push", "-q", store, snap+":refs/allmyram/"+snap)
	return store, snap, tip
}

// unpackedFiles writes the files of commit sha in store into a new
// directory, as the runner's extraction does, and returns it.
func unpackedFiles(t *testing.T, store, sha string) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "ws")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	archive := exec.Command("git", "--git-dir="+store, "archive", sha)
	untar := exec.Command("tar", "-x", "-C", dir)
	pipe, err := archive.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	untar.Stdin = pipe
	if err := archive.Start(); err != nil {
		t.Fatal(err)
	}
	if out, err := untar.CombinedOutput(); err != nil {
		t.Fatalf("tar: %v\n%s", err, out)
	}
	if err := archive.Wait(); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestInitWorkspaceRepoMakesTheSnapshotsFilesClean(t *testing.T) {
	for _, format := range []string{"sha1", "sha256"} {
		t.Run(format, func(t *testing.T) {
			store, snap, tip := storedSnapshot(t, format)
			dir := unpackedFiles(t, store, snap)
			if err := InitWorkspaceRepo(context.Background(), store, snap, "feature/x", dir); err != nil {
				t.Fatal(err)
			}
			if got := runGit(t, dir, "status", "--porcelain"); got != "" {
				t.Errorf("git status --porcelain:\n%s\nwant it empty", got)
			}
			runGit(t, dir, "diff", "--exit-code")
			runGit(t, dir, "diff", "--cached", "--exit-code")
			if got := runGit(t, dir, "rev-parse", "--show-toplevel"); got != dir {
				t.Errorf("show-toplevel = %q, want %q", got, dir)
			}
			if got := runGit(t, dir, "rev-parse", "HEAD"); got != snap {
				t.Errorf("HEAD = %s, want the snapshot %s", got, snap)
			}
			if got := runGit(t, dir, "branch", "--show-current"); got != "feature/x" {
				t.Errorf("branch = %q, want feature/x", got)
			}
			want := "a.txt empty link old.txt run.sh sub/b.txt"
			if got := strings.Join(strings.Fields(runGit(t, dir, "ls-files")), " "); got != want {
				t.Errorf("ls-files = %q, want %q", got, want)
			}
			if got := runGit(t, dir, "log", "-1", "--format=%an <%ae> %s"); got != "allmyram <allmyram@localhost> allmyram run" {
				t.Errorf("log -1 = %q", got)
			}
			// The snapshot is the repository's whole history: the commits
			// before it stay in the runner's store.
			if got := runGit(t, dir, "rev-list", "--count", "HEAD"); got != "1" {
				t.Errorf("rev-list --count HEAD = %s, want 1", got)
			}
			if err := exec.Command("git", "-C", dir, "cat-file", "-e", tip).Run(); err == nil {
				t.Errorf("the snapshot's parent %s is in the workspace's repository", tip)
			}
			runGit(t, dir, "fsck", "--strict")

			// A change shows, so a clean status above is not an empty index.
			writeFile(t, dir, "a.txt", "changed\n")
			if got := runGit(t, dir, "status", "--porcelain"); got != "M a.txt" { // runGit trims the leading space
				t.Errorf("status after an edit = %q, want %q", got, "M a.txt")
			}
		})
	}
}

func TestInitWorkspaceRepoCarriesNothingElseOfTheStore(t *testing.T) {
	store, snap, _ := storedSnapshot(t, "sha1")
	dir := unpackedFiles(t, store, snap)
	if err := InitWorkspaceRepo(context.Background(), store, snap, "main", dir); err != nil {
		t.Fatal(err)
	}
	git := filepath.Join(dir, ".git")
	// An alternates file would share the store with the job.
	if _, err := os.Stat(filepath.Join(git, "objects", "info", "alternates")); !os.IsNotExist(err) {
		t.Errorf("objects/info/alternates: %v, want it absent", err)
	}
	// No name of the store, nor a ref the client pushed, reaches the job.
	err := filepath.WalkDir(git, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || strings.HasSuffix(p, ".pack") || strings.HasSuffix(p, ".idx") {
			return err
		}
		b, rerr := os.ReadFile(p)
		if rerr != nil {
			return rerr
		}
		if strings.Contains(string(b), store) || strings.Contains(string(b), "refs/allmyram") {
			t.Errorf("%s names the runner's store or its refs:\n%s", p, b)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := runGit(t, dir, "for-each-ref", "--format=%(refname)"); got != "refs/heads/main" {
		t.Errorf("refs = %q, want only refs/heads/main", got)
	}
}

func TestInitWorkspaceRepoDetachedHead(t *testing.T) {
	store, snap, _ := storedSnapshot(t, "sha1")
	for name, branch := range map[string]string{
		"no branch":            "",
		"not a valid ref name": "a..b",
	} {
		t.Run(name, func(t *testing.T) {
			dir := unpackedFiles(t, store, snap)
			if err := InitWorkspaceRepo(context.Background(), store, snap, branch, dir); err != nil {
				t.Fatal(err)
			}
			if got := runGit(t, dir, "rev-parse", "HEAD"); got != snap {
				t.Errorf("HEAD = %s, want the snapshot %s", got, snap)
			}
			if got := runGit(t, dir, "branch", "--show-current"); got != "" {
				t.Errorf("branch = %q, want a detached HEAD", got)
			}
			if got := runGit(t, dir, "for-each-ref"); got != "" {
				t.Errorf("refs = %q, want none", got)
			}
			if got := runGit(t, dir, "status", "--porcelain"); got != "" {
				t.Errorf("git status --porcelain:\n%s\nwant it empty", got)
			}
		})
	}
}

// The runner's own git configuration (a template directory with hooks, a
// global hooks path) never reaches the workspace, whose owner is the job.
func TestInitWorkspaceRepoIgnoresTheHostsGitConfig(t *testing.T) {
	store, snap, _ := storedSnapshot(t, "sha1")
	dir := unpackedFiles(t, store, snap)
	home := t.TempDir()
	tmpl := filepath.Join(home, "template")
	if err := os.MkdirAll(filepath.Join(tmpl, "hooks"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, tmpl, "hooks/post-checkout", "#!/bin/sh\ntouch "+filepath.Join(home, "ran")+"\n")
	if err := os.Chmod(filepath.Join(tmpl, "hooks", "post-checkout"), 0o755); err != nil {
		t.Fatal(err)
	}
	hostile := filepath.Join(home, "gitconfig")
	writeFile(t, home, "gitconfig", "[init]\n\ttemplateDir = "+tmpl+"\n[core]\n\thooksPath = "+filepath.Join(tmpl, "hooks")+"\n[fetch]\n\tfsckObjects = true\n[gc]\n\tauto = 1\n")
	t.Setenv("GIT_CONFIG_GLOBAL", hostile)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "")
	t.Setenv("GIT_DIR", filepath.Join(home, "elsewhere"))
	t.Setenv("GIT_WORK_TREE", home)
	t.Setenv("GIT_INDEX_FILE", filepath.Join(home, "index"))

	if err := InitWorkspaceRepo(context.Background(), store, snap, "main", dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, ".git", "hooks")); !os.IsNotExist(err) {
		t.Errorf(".git/hooks: %v, want it absent", err)
	}
	cfg, err := os.ReadFile(filepath.Join(dir, ".git", "config"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(cfg), "hooksPath") || strings.Contains(string(cfg), "templateDir") {
		t.Errorf(".git/config carries the host's settings:\n%s", cfg)
	}
	if _, err := os.Stat(filepath.Join(home, "ran")); err == nil {
		t.Error("a hook from the host's template ran")
	}
	if _, err := os.Stat(filepath.Join(home, "elsewhere")); err == nil {
		t.Error("the environment's GIT_DIR was used")
	}
}

func TestInitWorkspaceRepoFailsOnAMissingSnapshot(t *testing.T) {
	store, snap, _ := storedSnapshot(t, "sha1")
	dir := unpackedFiles(t, store, snap)
	missing := strings.Repeat("0", len(snap))
	if err := InitWorkspaceRepo(context.Background(), store, missing, "main", dir); err == nil {
		t.Error("InitWorkspaceRepo of a commit the store lacks succeeded")
	}
}

// The store's path can be relative to the runner's working directory.
func TestInitWorkspaceRepoWithARelativeStore(t *testing.T) {
	store, snap, _ := storedSnapshot(t, "sha1")
	dir := unpackedFiles(t, store, snap)
	t.Chdir(filepath.Dir(store))
	if err := InitWorkspaceRepo(context.Background(), filepath.Base(store), snap, "main", dir); err != nil {
		t.Fatal(err)
	}
	if got := runGit(t, dir, "rev-parse", "HEAD"); got != snap {
		t.Errorf("HEAD = %s, want the snapshot %s", got, snap)
	}
}
