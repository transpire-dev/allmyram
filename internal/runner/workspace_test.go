// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package runner

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"allmyram.org/job"
)

var generousLimits = workspaceLimits{bytes: 1 << 30, entries: 1000}

// gitStdin runs git in dir with stdin and returns its trimmed stdout.
func gitStdin(t *testing.T, dir string, stdin []byte, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
	cmd.Stdin = bytes.NewReader(stdin)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, stderr.String())
	}
	return strings.TrimSpace(string(out))
}

// treeEntry is one raw entry of a git tree object.
func treeEntry(t *testing.T, mode, name, sha string) []byte {
	t.Helper()
	raw, err := hex.DecodeString(sha)
	if err != nil {
		t.Fatal(err)
	}
	return append([]byte(mode+" "+name+"\x00"), raw...)
}

// plantedSymlinkCommit adds to the repo at dir a commit whose malformed root
// tree holds both a symlink x -> target and a directory x containing
// hooks/pre-receive. fsck refuses such a tree; git archive emits the symlink
// and then the paths beneath it. It returns the commit's SHA, also at
// refs/heads/planted.
func plantedSymlinkCommit(t *testing.T, dir, target string) string {
	t.Helper()
	link := gitStdin(t, dir, []byte(target), "hash-object", "-w", "--stdin")
	hook := gitStdin(t, dir, []byte("#!/bin/sh\ntouch pwned\n"), "hash-object", "-w", "--stdin")
	mktree := func(entries ...[]byte) string {
		return gitStdin(t, dir, bytes.Join(entries, nil), "hash-object", "-w", "--literally", "-t", "tree", "--stdin")
	}
	hooks := mktree(treeEntry(t, "100755", "pre-receive", hook))
	xdir := mktree(treeEntry(t, "40000", "hooks", hooks))
	root := mktree(treeEntry(t, "120000", "x", link), treeEntry(t, "40000", "x", xdir))
	commit := gitStdin(t, dir, nil, "-c", "user.name=T", "-c", "user.email=t@example.com", "commit-tree", root, "-m", "planted")
	testGit(t, dir, "update-ref", "refs/heads/planted", commit)
	return commit
}

// victim makes an empty directory beside the rig's staging root, the place a
// planted symlink aims at.
func (g *testRig) victim() string {
	g.t.Helper()
	v := filepath.Join(filepath.Dir(g.cfg.StagingRoot), "victim")
	if err := os.Mkdir(v, 0o755); err != nil {
		g.t.Fatal(err)
	}
	return v
}

func assertEmpty(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Errorf("%s holds %v; nothing may be written there", dir, entries)
	}
}

// symlinkTargets are the planted link's targets, from <staging>/<runID>/x.
func symlinkTargets(victim string) map[string]string {
	return map[string]string{"relative": "../../victim", "absolute": victim}
}

func TestPushRefusesPlantedSymlinkTree(t *testing.T) {
	t.Parallel()
	for name, target := range map[string]string{"relative": "../../victim", "absolute": "/tmp/allmyram-victim"} {
		t.Run(name, func(t *testing.T) {
			s := newSSHRig(t)
			dir, sha := workRepo(t, map[string]string{"a.txt": "a\n"})
			commit := plantedSymlinkCommit(t, dir, target)
			out, err := s.push(dir, sha, commit)
			if err == nil {
				t.Fatalf("push of a planted-symlink tree succeeded:\n%s", out)
			}
			if !strings.Contains(out, "duplicateEntries") || !strings.Contains(out, "fsck error") {
				t.Errorf("push refused, but not by fsck:\n%s", out)
			}
			bare := filepath.Join(s.cfg.RepoDir, sha+".git")
			cmd := exec.Command("git", "--git-dir="+bare, "cat-file", "-e", commit)
			if cmd.Run() == nil {
				t.Error("the refused commit is in the runner's repo")
			}
		})
	}
}

func TestWorkspaceRefusesPlantedSymlinkTree(t *testing.T) {
	t.Parallel()
	for name := range symlinkTargets("") {
		t.Run(name, func(t *testing.T) {
			g := newTestRig(t)
			victim := g.victim()
			dir, _ := workRepo(t, map[string]string{"a.txt": "a\n"})
			commit := plantedSymlinkCommit(t, dir, symlinkTargets(victim)[name])
			// A local clone copies objects without fsck: as if the push check
			// had been bypassed.
			bare := filepath.Join(g.cfg.RepoDir, "planted.git")
			testGit(t, dir, "clone", "-q", "--bare", dir, bare)

			runID := job.NewRunID()
			_, err := g.r.prepareWorkspace(context.Background(), bare, commit, "main", runID)
			if err == nil || !strings.Contains(err.Error(), `snapshot entry "x/" appears twice`) {
				t.Fatalf("err %v, want untar's refusal", err)
			}
			assertEmpty(t, victim)
			if _, err := os.Lstat(filepath.Join(g.cfg.StagingRoot, runID)); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("staging dir left behind: %v", err)
			}
		})
	}
}

func TestUntarNeverWritesThroughAParent(t *testing.T) {
	t.Parallel()
	parent := t.TempDir()
	victim := filepath.Join(parent, "victim")
	if err := os.Mkdir(victim, 0o755); err != nil {
		t.Fatal(err)
	}
	type entry struct {
		typ  byte
		name string
		link string
	}
	cases := map[string][]entry{
		"absolute symlink then a file beneath": {
			{tar.TypeSymlink, "x", victim}, {tar.TypeReg, "x/pre-receive", ""},
		},
		"in-workspace symlink as a parent": {
			{tar.TypeDir, "d/", ""}, {tar.TypeSymlink, "x", "d"}, {tar.TypeReg, "x/f", ""},
		},
		"file as a parent":   {{tar.TypeReg, "f", ""}, {tar.TypeReg, "f/g", ""}},
		"missing parent dir": {{tar.TypeReg, "a/b", ""}},
	}
	for name, entries := range cases {
		t.Run(name, func(t *testing.T) {
			var buf bytes.Buffer
			tw := tar.NewWriter(&buf)
			for _, e := range entries {
				h := &tar.Header{Name: e.name, Typeflag: e.typ, Linkname: e.link, Mode: 0o755}
				if e.typ == tar.TypeReg {
					h.Size = 4
				}
				if err := tw.WriteHeader(h); err != nil {
					t.Fatal(err)
				}
				if e.typ == tar.TypeReg {
					tw.Write([]byte("evil"))
				}
			}
			tw.Close()
			ws := filepath.Join(parent, "ws-"+strings.ReplaceAll(name, " ", "-"))
			if err := os.Mkdir(ws, 0o755); err != nil {
				t.Fatal(err)
			}
			err := untar(&buf, ws, generousLimits)
			if err == nil || !strings.Contains(err.Error(), "snapshot entry") {
				t.Errorf("err %v, want a refusal naming the entry", err)
			}
			assertEmpty(t, victim)
			// Top-level files may be written before the refusal (the caller
			// removes the workspace); nothing may land deeper.
			filepath.WalkDir(ws, func(p string, d fs.DirEntry, err error) error {
				if err == nil && d.Type().IsRegular() && filepath.Dir(p) != ws {
					t.Errorf("wrote %s", p)
				}
				return nil
			})
		})
	}
}

func TestNewRepoChecksPushes(t *testing.T) {
	t.Parallel()
	s := newSSHRig(t)
	dir, sha := workRepo(t, map[string]string{"a.txt": "a\n"})
	if out, err := s.push(dir, sha, sha); err != nil {
		t.Fatalf("push: %v\n%s", err, out)
	}
	bare := filepath.Join(s.cfg.RepoDir, sha+".git")
	for key, want := range map[string]string{
		"receive.fsckObjects":  "true",
		"transfer.fsckObjects": "true",
		"receive.maxInputSize": "2147483648",
	} {
		if got := testGit(t, bare, "config", "--get", key); got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
}

func TestPushOverSizeLimit(t *testing.T) {
	t.Parallel()
	s := newSSHRig(t)
	s.r.cfg.MaxPushBytes = 16 << 10
	big := make([]byte, 256<<10)
	rand.Read(big) // incompressible, so the pack is larger than the limit
	dir, sha := workRepo(t, map[string]string{"big.bin": string(big)})
	if out, err := s.push(dir, sha, sha); err == nil {
		t.Fatalf("a push over the limit succeeded:\n%s", out)
	}
	bare := filepath.Join(s.cfg.RepoDir, sha+".git")
	if exec.Command("git", "--git-dir="+bare, "cat-file", "-e", sha).Run() == nil {
		t.Error("the oversized push's commit is in the repo")
	}
}

func TestWorkspaceLimits(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		set  func(*Config)
		want string
	}{
		"bytes":   {func(c *Config) { c.MaxWorkspaceBytes = 10 }, "snapshot is larger than 10 bytes"},
		"entries": {func(c *Config) { c.MaxWorkspaceEntries = 2 }, "snapshot has more than 2 entries"},
	} {
		t.Run(name, func(t *testing.T) {
			g := newTestRig(t)
			tc.set(&g.r.cfg)
			repo, snap := g.seed(map[string]string{"a.txt": "0123456789\n", "b.txt": "b\n", "c.txt": "c\n"})
			id, err := g.r.Submit(context.Background(), SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err %v, want %q", err, tc.want)
			}
			if rec := g.record(id); rec.State != Stopped || rec.Reason != "StartFailed" {
				t.Errorf("record %+v", rec)
			}
			if n := g.backend.createCount(); n != 0 {
				t.Errorf("Create called %d times", n)
			}
			assertEmpty(t, g.cfg.StagingRoot)
		})
	}
}

// The workspace is the snapshot's tree byte for byte: .gitattributes
// export rules, which git archive applies, must not change it.
func TestWorkspaceIgnoresExportAttributes(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	repo, snap := g.seed(map[string]string{
		".gitattributes":  "tests export-ignore\nversion.txt export-subst\n",
		"tests/a_test.sh": "echo test\n",
		"version.txt":     "$Format:%H$\n",
	})
	runID := job.NewRunID()
	ws, err := g.r.prepareWorkspace(context.Background(), g.r.repoPath(repo), snap, "main", runID)
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"tests/a_test.sh": "echo test\n", "version.txt": "$Format:%H$\n"} {
		got, err := os.ReadFile(filepath.Join(ws, name))
		if err != nil || string(got) != want {
			t.Errorf("%s: %q, %v; want %q as committed", name, got, err, want)
		}
	}
}

// A submodule (or an embedded repo, which git stores the same way) has no
// content in the snapshot; running without it would be running a different
// tree, so the submit is refused and names it.
func TestSubmoduleRefused(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	dir, _ := workRepo(t, map[string]string{"a.txt": "a\n"})
	_, innerSHA := workRepo(t, map[string]string{"b.txt": "b\n"})
	testGit(t, dir, "update-index", "--add", "--cacheinfo", "160000,"+innerSHA+",vendor/lib")
	testGit(t, dir, "-c", "user.name=T", "-c", "user.email=t@example.com", "commit", "-q", "-m", "submodule")
	snap := testGit(t, dir, "rev-parse", "HEAD")
	root := testGit(t, dir, "rev-list", "--max-parents=0", "HEAD")
	if err := os.MkdirAll(g.cfg.RepoDir, 0o700); err != nil {
		t.Fatal(err)
	}
	testGit(t, dir, "clone", "-q", "--bare", dir, g.r.repoPath(root))

	_, err := g.r.Submit(context.Background(), SubmitRequest{Job: testJob(), Repo: root, Snapshot: snap})
	if err == nil || !strings.Contains(err.Error(), "vendor/lib") || !strings.Contains(err.Error(), "submodule") {
		t.Fatalf("err %v, want a refusal naming the submodule vendor/lib", err)
	}
	if recs, _ := g.r.store.List(); len(recs) != 0 {
		t.Errorf("records created: %+v", recs)
	}
	// Extraction refuses one too, should a snapshot get that far.
	_, err = g.r.prepareWorkspace(context.Background(), g.r.repoPath(root), snap, "main", job.NewRunID())
	if err == nil || !strings.Contains(err.Error(), "vendor/lib") {
		t.Errorf("prepareWorkspace err %v, want a refusal naming vendor/lib", err)
	}
	assertEmpty(t, g.cfg.StagingRoot)
}

// A refusal partway through a large blob must not wait on git, which is
// still writing it.
func TestWorkspaceLimitStopsMidBlob(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	g.r.cfg.MaxWorkspaceBytes = 10
	repo, snap := g.seed(map[string]string{"big.bin": strings.Repeat("x", 4<<20)})
	done := make(chan error, 1)
	go func() {
		_, err := g.r.prepareWorkspace(context.Background(), g.r.repoPath(repo), snap, "main", job.NewRunID())
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "larger than 10 bytes") {
			t.Errorf("err %v, want the size refusal", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("extraction hung after refusing the snapshot")
	}
	assertEmpty(t, g.cfg.StagingRoot)
}

// The workspace is a git repository whose one commit is the snapshot, on the
// client's branch, so tools that ask git about the tree work in a job.
func TestWorkspaceIsAGitRepositoryOfTheSnapshot(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	repo, snap := g.seed(map[string]string{"a.txt": "a\n", "bin/run*": "#!/bin/sh\n", "sub/l": "->../a.txt"})
	ws, err := g.r.prepareWorkspace(context.Background(), g.r.repoPath(repo), snap, "feature/x", job.NewRunID())
	if err != nil {
		t.Fatal(err)
	}
	if got := testGit(t, ws, "status", "--porcelain"); got != "" {
		t.Errorf("git status --porcelain:\n%s\nwant it empty", got)
	}
	testGit(t, ws, "diff", "--exit-code")
	if got := testGit(t, ws, "rev-parse", "HEAD"); got != snap {
		t.Errorf("HEAD = %s, want the snapshot %s", got, snap)
	}
	if got := testGit(t, ws, "branch", "--show-current"); got != "feature/x" {
		t.Errorf("branch = %q, want feature/x", got)
	}
	if got := testGit(t, ws, "rev-parse", "--show-toplevel"); got != ws {
		t.Errorf("show-toplevel = %q, want %q", got, ws)
	}
}

// Git never stores a path named .git, and fsck refuses a push that holds one.
// Were one to get here, the workspace would hold a repository the snapshot
// supplied, which the runner would then run git over, so extraction refuses
// it at any depth and in any case.
func TestUntarRefusesDotGitPaths(t *testing.T) {
	t.Parallel()
	cases := map[string][]string{
		"top-level directory": {".git/", ".git/config"},
		"top-level file":      {".git"},
		"nested directory":    {"a/", "a/.git/", "a/.git/hooks/"},
		"nested file":         {"a/", "a/.git"},
		"upper case":          {".GIT/", ".GIT/config"},
	}
	for name, entries := range cases {
		t.Run(name, func(t *testing.T) {
			var buf bytes.Buffer
			tw := tar.NewWriter(&buf)
			for _, e := range entries {
				h := &tar.Header{Name: e, Typeflag: tar.TypeReg, Size: 1, Mode: 0o644}
				if strings.HasSuffix(e, "/") {
					h = &tar.Header{Name: e, Typeflag: tar.TypeDir, Mode: 0o755}
				}
				if err := tw.WriteHeader(h); err != nil {
					t.Fatal(err)
				}
				if h.Typeflag == tar.TypeReg {
					tw.Write([]byte("x"))
				}
			}
			tw.Close()
			ws := t.TempDir()
			err := untar(&buf, ws, generousLimits)
			if err == nil || !strings.Contains(err.Error(), "a path named .git") {
				t.Errorf("err %v, want a refusal naming .git", err)
			}
		})
	}
}

// incompressible returns n pseudo-random bytes as a string, so a blob's
// object is about as large as the file.
func incompressible(t *testing.T, n int) string {
	t.Helper()
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return "bin:" + string(b[4:]) // not "->", which the fixture helper reads as a symlink
}

// The workspace limits count the repository in .git as well as the files: a
// snapshot whose files fit but whose files and git objects do not is refused,
// naming both sizes, and leaves nothing behind.
func TestWorkspaceLimitsCountGitObjects(t *testing.T) {
	t.Parallel()
	files := map[string]string{"a.bin": incompressible(t, 60<<10), "b.bin": incompressible(t, 60<<10)}
	t.Run("bytes over with the objects", func(t *testing.T) {
		g := newTestRig(t)
		g.r.cfg.MaxWorkspaceBytes = 150 << 10 // the files are 120 KiB; with their objects, about 240 KiB
		repo, snap := g.seed(files)
		_, err := g.r.prepareWorkspace(context.Background(), g.r.repoPath(repo), snap, "main", job.NewRunID())
		var ce *clientError
		if !errors.As(err, &ce) {
			t.Fatalf("err %v, want a refusal for the client", err)
		}
		for _, want := range []string{"snapshot's files and .git directory are larger than 153600 bytes", "files are 122880 bytes", "its .git is "} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("err %q lacks %q", err, want)
			}
		}
		assertEmpty(t, g.cfg.StagingRoot)
	})
	t.Run("bytes within with the objects", func(t *testing.T) {
		g := newTestRig(t)
		g.r.cfg.MaxWorkspaceBytes = 400 << 10
		repo, snap := g.seed(files)
		if _, err := g.r.prepareWorkspace(context.Background(), g.r.repoPath(repo), snap, "main", job.NewRunID()); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("entries over with the repository", func(t *testing.T) {
		g := newTestRig(t)
		repo, snap := g.seed(files)
		ws, err := g.r.prepareWorkspace(context.Background(), g.r.repoPath(repo), snap, "main", job.NewRunID())
		if err != nil {
			t.Fatal(err)
		}
		gitEntries := -1 // WalkDir counts .git itself, as the check does
		filepath.WalkDir(filepath.Join(ws, ".git"), func(string, fs.DirEntry, error) error { gitEntries++; return nil })
		gitEntries++
		// Each count fits alone (the files are 2 entries); their sum does not.
		g.r.cfg.MaxWorkspaceEntries = gitEntries
		_, err = g.r.prepareWorkspace(context.Background(), g.r.repoPath(repo), snap, "main", job.NewRunID())
		var ce *clientError
		if !errors.As(err, &ce) || !strings.Contains(err.Error(), "files and git repository have more than") {
			t.Fatalf("err %v, want the entry refusal naming the repository", err)
		}
		if entries, _ := os.ReadDir(g.cfg.StagingRoot); len(entries) != 1 {
			t.Errorf("staging holds %d entries, want only the first run's workspace", len(entries))
		}
	})
}

// extractor.add refuses a name that is not a clean relative path with its
// own error, naming the entry, before os.Root is asked.
func TestExtractorRefusesPathsOutsideTheWorkspace(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"", "/etc/passwd", "../x", "..", "a/../../x", "a//b", "./a"} {
		ws := t.TempDir()
		x, err := newExtractor(ws, generousLimits)
		if err != nil {
			t.Fatal(err)
		}
		err = x.add(&tar.Header{Name: name, Typeflag: tar.TypeSymlink, Linkname: "t"}, nil)
		x.close()
		if err == nil || !strings.Contains(err.Error(), "is not a path inside the workspace") {
			t.Errorf("add(%q) = %v, want it refused as not a path inside the workspace", name, err)
		}
		if entries, err := os.ReadDir(ws); err != nil || len(entries) != 0 {
			t.Errorf("add(%q) left %v (%v) in the workspace", name, entries, err)
		}
	}
}

// A listing entry of a mode git trees hold but snapshots cannot (here a
// group-writable file, which old git wrote) is refused, not skipped.
func TestExtractListingRefusesAnUnsupportedMode(t *testing.T) {
	t.Parallel()
	x, err := newExtractor(t.TempDir(), generousLimits)
	if err != nil {
		t.Fatal(err)
	}
	defer x.close()
	listing := "100664 blob 0123456789012345678901234567890123456789\tf\x00"
	err = extractListing([]byte(listing), x, nil)
	if err == nil || !strings.Contains(err.Error(), `snapshot entry "f" has unsupported git mode 100664`) {
		t.Errorf("extractListing = %v, want the mode refused", err)
	}
}
