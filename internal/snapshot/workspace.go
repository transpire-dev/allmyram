// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package snapshot

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// workspaceGit runs git for InitWorkspaceRepo and returns its stdout. The
// runner's own git configuration is switched off and the variables that pick
// a repository are dropped, so what lands in the workspace, which the job
// owns, depends on nothing but the snapshot's objects and this code. git runs
// from the runner's working directory, never inside the workspace, and is
// always told its repository explicitly.
func workspaceGit(ctx context.Context, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Env = append(withoutRepoSelection(os.Environ()), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return stdout.Bytes(), nil
}

// InitWorkspaceRepo gives dir, which holds the files of commit sha, a git
// repository whose only history is that commit, so git status, diff,
// rev-parse and ls-files work there. sha is a commit in the bare repo store.
//
// The repository holds a copy of the commit's own objects (the commit, its
// trees and blobs) and nothing else of the store: it is a depth-1 fetch, so
// the commit's parents are not there and the job never sees another
// snapshot's objects. HEAD is that commit, on branch, or detached when branch
// is empty or not a valid branch name. The index is the commit's tree without
// the files' stat data, so the first git command in the job reads each file
// once and then finds the tree clean; reading them here would cost the
// runner's time instead of the job's, and a copy of the workspace to another
// disk would throw the stat data away anyway.
//
// dir must have no .git. The repository gets no hooks and only the settings
// below, so nothing in it can run code the snapshot supplied.
func InitWorkspaceRepo(ctx context.Context, store, sha, branch, dir string) error {
	// A file:// URL needs an absolute path.
	store, err := filepath.Abs(store)
	if err != nil {
		return err
	}
	format := "sha1"
	if len(sha) == 64 {
		format = "sha256"
	}
	if _, err := workspaceGit(ctx, "init", "--quiet", "--template=", "--object-format="+format, dir); err != nil {
		return err
	}
	gitDir := filepath.Join(dir, ".git")
	g := func(args ...string) error {
		_, err := workspaceGit(ctx, append([]string{"--git-dir=" + gitDir, "--work-tree=" + dir}, args...)...)
		return err
	}
	// init probes the filesystem it runs on for these, and the staging
	// directory (a Mac runner's shared folder) can answer differently from the
	// disk the job's workspace ends up on, which is a Linux filesystem that
	// keeps modes and symlinks and tells names apart by case.
	for _, kv := range [][2]string{{"core.filemode", "true"}, {"core.symlinks", "true"}, {"core.ignorecase", "false"}} {
		if err := g("config", kv[0], kv[1]); err != nil {
			return err
		}
	}
	// --no-write-fetch-head keeps the store's path out of FETCH_HEAD, and
	// gc.auto=0 keeps fetch from leaving a background gc behind.
	if err := g("-c", "gc.auto=0", "-c", "maintenance.auto=false", "fetch", "--quiet", "--depth=1", "--no-tags",
		"--no-recurse-submodules", "--no-write-fetch-head", "file://"+store, sha); err != nil {
		return err
	}
	// No reflog: its entries would carry whatever identity the runner has.
	noReflog := []string{"-c", "core.logAllRefUpdates=false"}
	if validBranchRef(ctx, branch) {
		if err := g(append(noReflog, "update-ref", "refs/heads/"+branch, sha)...); err != nil {
			return err
		}
		if err := g("symbolic-ref", "HEAD", "refs/heads/"+branch); err != nil {
			return err
		}
	} else if err := g(append(noReflog, "update-ref", "--no-deref", "HEAD", sha)...); err != nil {
		return err
	}
	return g("read-tree", sha)
}

// validBranchRef reports whether refs/heads/branch is a ref name git accepts.
func validBranchRef(ctx context.Context, branch string) bool {
	if branch == "" {
		return false
	}
	_, err := workspaceGit(ctx, "check-ref-format", "refs/heads/"+branch)
	return err == nil
}
