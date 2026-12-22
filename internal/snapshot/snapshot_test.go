// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package snapshot

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// runGit runs git in dir with the developer's global and system config
// disabled, so hooks and settings cannot leak into the tests.
func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(withoutRepoSelection(os.Environ()), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

func writeFile(t *testing.T, dir, name, content string) {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestMain(m *testing.M) {
	// Isolate git config once so tests can call t.Parallel() without per-test
	// t.Setenv. Tests that explicitly set git/PATH/TMPDIR vars stay sequential.
	os.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	os.Setenv("GIT_CONFIG_SYSTEM", "/dev/null")
	os.Unsetenv("GIT_CONFIG")
	os.Exit(m.Run())
}

// newRepo builds a repo with one commit containing committed.txt and
// modified.txt, and returns its directory.
func newRepo(t *testing.T) string {
	t.Helper()
	// Resolve symlinks (macOS /var -> /private/var) so paths compare equal.
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(dir, "repo")
	if err := os.Mkdir(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(t, repo, "init", "-q")
	// git reads a global ignore file even unconfigured; the repo ignores
	// only what its own .gitignore says.
	runGit(t, repo, "config", "core.excludesFile", "/dev/null")
	runGit(t, repo, "config", "user.name", "Test")
	runGit(t, repo, "config", "user.email", "test@example.com")
	writeFile(t, repo, "committed.txt", "committed\n")
	writeFile(t, repo, "modified.txt", "original\n")
	runGit(t, repo, "add", ".")
	runGit(t, repo, "commit", "-q", "-m", "initial")
	return repo
}

func TestTakeIncludesUntrackedExcludesIgnored(t *testing.T) {
	t.Parallel()
	repo := newRepo(t)
	writeFile(t, repo, ".gitignore", "ignored.txt\n")
	runGit(t, repo, "add", ".gitignore")
	runGit(t, repo, "commit", "-q", "-m", "ignore")
	writeFile(t, repo, "modified.txt", "changed\n")
	writeFile(t, repo, "untracked.txt", "new\n")
	writeFile(t, repo, "ignored.txt", "secret\n")

	sha, err := Take(context.Background(), repo, "snap")
	if err != nil {
		t.Fatal(err)
	}
	files := strings.Fields(runGit(t, repo, "ls-tree", "-r", "--name-only", sha))
	for _, want := range []string{"committed.txt", "modified.txt", "untracked.txt"} {
		found := false
		for _, f := range files {
			if f == want {
				found = true
			}
		}
		if !found {
			t.Errorf("snapshot lacks %s; has %v", want, files)
		}
	}
	for _, f := range files {
		if f == "ignored.txt" {
			t.Errorf("snapshot contains ignored file; has %v", files)
		}
	}
	if got := runGit(t, repo, "show", sha+":modified.txt"); got != "changed" {
		t.Errorf("modified.txt = %q, want %q", got, "changed")
	}
	if got := runGit(t, repo, "log", "-1", "--format=%s", sha); got != "snap" {
		t.Errorf("message = %q, want snap", got)
	}
}

func TestTakeLeavesUserStateAlone(t *testing.T) {
	t.Parallel()
	repo := newRepo(t)
	writeFile(t, repo, "modified.txt", "changed\n")
	writeFile(t, repo, "untracked.txt", "new\n")
	runGit(t, repo, "add", "modified.txt")
	writeFile(t, repo, "modified.txt", "changed again\n")

	state := func() []string {
		index, err := os.ReadFile(filepath.Join(repo, ".git", "index"))
		if err != nil {
			t.Fatal(err)
		}
		return []string{
			runGit(t, repo, "rev-parse", "HEAD"),
			runGit(t, repo, "status", "--porcelain"),
			string(index),
			runGit(t, repo, "stash", "list"),
		}
	}
	before := state()
	if _, err := Take(context.Background(), repo, "snap"); err != nil {
		t.Fatal(err)
	}
	after := state()
	if !reflect.DeepEqual(before, after) {
		t.Errorf("user state changed:\nbefore %q\nafter  %q", before, after)
	}
}

func TestTakeInWorktree(t *testing.T) {
	t.Parallel()
	repo := newRepo(t)
	wt := filepath.Join(filepath.Dir(repo), "wt")
	runGit(t, repo, "worktree", "add", "-q", wt)
	writeFile(t, wt, "modified.txt", "from worktree\n")

	mainIndex, err := os.ReadFile(filepath.Join(repo, ".git", "index"))
	if err != nil {
		t.Fatal(err)
	}
	sha, err := Take(context.Background(), wt, "snap")
	if err != nil {
		t.Fatal(err)
	}
	if got := runGit(t, wt, "show", sha+":modified.txt"); got != "from worktree" {
		t.Errorf("modified.txt = %q, want worktree content", got)
	}
	after, err := os.ReadFile(filepath.Join(repo, ".git", "index"))
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(mainIndex) {
		t.Error("main checkout's index changed")
	}
}

func TestTakeDetachedHead(t *testing.T) {
	t.Parallel()
	repo := newRepo(t)
	runGit(t, repo, "checkout", "-q", "--detach")
	writeFile(t, repo, "untracked.txt", "new\n")

	sha, err := Take(context.Background(), repo, "snap")
	if err != nil {
		t.Fatal(err)
	}
	head := runGit(t, repo, "rev-parse", "HEAD")
	if parent := runGit(t, repo, "rev-parse", sha+"^"); parent != head {
		t.Errorf("parent = %s, want HEAD %s", parent, head)
	}
}

func TestTakeWithoutIndexFile(t *testing.T) {
	t.Parallel()
	repo := newRepo(t)
	if err := os.Remove(filepath.Join(repo, ".git", "index")); err != nil {
		t.Fatal(err)
	}
	sha, err := Take(context.Background(), repo, "snap")
	if err != nil {
		t.Fatal(err)
	}
	if got := runGit(t, repo, "show", sha+":committed.txt"); got != "committed" {
		t.Errorf("committed.txt = %q", got)
	}
}

func TestTakeNotARepo(t *testing.T) {
	t.Parallel()
	if _, err := Take(context.Background(), t.TempDir(), "snap"); err == nil {
		t.Error("Take outside a repo succeeded")
	}
}

func TestLFSPaths(t *testing.T) {
	t.Parallel()
	repo := newRepo(t)
	ctx := context.Background()

	got, err := LFSPaths(ctx, repo, "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Errorf("no LFS attributes: got %v, want empty", got)
	}

	writeFile(t, repo, ".gitattributes", "*.bin filter=lfs diff=lfs merge=lfs -text\n")
	writeFile(t, repo, "a.bin", "binary\n")
	writeFile(t, repo, "b.txt", "text\n")
	runGit(t, repo, "add", ".")
	runGit(t, repo, "commit", "-q", "-m", "lfs")

	got, err = LFSPaths(ctx, repo, "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"a.bin"}; !reflect.DeepEqual(got, want) {
		t.Errorf("LFSPaths = %v, want %v", got, want)
	}
}

func TestRepoKeySameAcrossWorktree(t *testing.T) {
	t.Parallel()
	repo := newRepo(t)
	wt := filepath.Join(filepath.Dir(repo), "wt")
	runGit(t, repo, "worktree", "add", "-q", wt)

	ctx := context.Background()
	a, err := RepoKey(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	b, err := RepoKey(ctx, wt)
	if err != nil {
		t.Fatal(err)
	}
	if a != b {
		t.Errorf("repo key %s != worktree key %s", a, b)
	}
	if want := runGit(t, repo, "rev-list", "--max-parents=0", "HEAD"); a != want {
		t.Errorf("key = %s, want root commit %s", a, want)
	}
}

func TestRepoKeyPicksLexicallyFirstRoot(t *testing.T) {
	t.Parallel()
	repo := newRepo(t)
	// Merge in an unrelated history so the repo has two root commits.
	original := runGit(t, repo, "rev-parse", "--abbrev-ref", "HEAD")
	runGit(t, repo, "checkout", "-q", "--orphan", "other")
	runGit(t, repo, "rm", "-rfq", ".")
	writeFile(t, repo, "other.txt", "other\n")
	runGit(t, repo, "add", ".")
	runGit(t, repo, "commit", "-q", "-m", "other root")
	runGit(t, repo, "checkout", "-q", original)
	runGit(t, repo, "merge", "-q", "--allow-unrelated-histories", "-m", "merge", "other")

	roots := strings.Fields(runGit(t, repo, "rev-list", "--max-parents=0", "HEAD"))
	if len(roots) != 2 {
		t.Fatalf("setup: want 2 roots, got %v", roots)
	}
	want := roots[0]
	if roots[1] < want {
		want = roots[1]
	}
	got, err := RepoKey(context.Background(), repo)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Errorf("RepoKey = %s, want %s", got, want)
	}
}

func TestTakeWithoutConfiguredIdentity(t *testing.T) {
	t.Parallel()
	repo := newRepo(t)
	runGit(t, repo, "config", "--unset", "user.name")
	runGit(t, repo, "config", "--unset", "user.email")
	writeFile(t, repo, "untracked.txt", "new\n")

	sha, err := Take(context.Background(), repo, "snap")
	if err != nil {
		t.Fatal(err)
	}
	if got := runGit(t, repo, "log", "-1", "--format=%an <%ae>|%cn <%ce>", sha); got != "allmyram <allmyram@localhost>|allmyram <allmyram@localhost>" {
		t.Errorf("identity = %q", got)
	}
}

func TestLFSPathsSpecialNames(t *testing.T) {
	t.Parallel()
	repo := newRepo(t)
	writeFile(t, repo, ".gitattributes", "*.bin filter=lfs diff=lfs merge=lfs -text\n")
	writeFile(t, repo, "with space.bin", "x\n")
	writeFile(t, repo, "a\nb.bin", "x\n")
	writeFile(t, repo, "plain.txt", "x\n")
	runGit(t, repo, "add", ".")
	runGit(t, repo, "commit", "-q", "-m", "lfs")

	got, err := LFSPaths(context.Background(), repo, "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(got)
	want := []string{"a\nb.bin", "with space.bin"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("LFSPaths = %q, want %q", got, want)
	}
}

func TestLFSPathsFromSubdirectory(t *testing.T) {
	t.Parallel()
	repo := newRepo(t)
	writeFile(t, repo, ".gitattributes", "*.bin filter=lfs diff=lfs merge=lfs -text\n")
	writeFile(t, repo, "top.bin", "x\n")
	if err := os.Mkdir(filepath.Join(repo, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(repo, "sub"), "deep.bin", "x\n")
	runGit(t, repo, "add", ".")
	runGit(t, repo, "commit", "-q", "-m", "lfs")

	got, err := LFSPaths(context.Background(), filepath.Join(repo, "sub"), "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(got)
	if want := []string{"sub/deep.bin", "top.bin"}; !reflect.DeepEqual(got, want) {
		t.Errorf("LFSPaths = %q, want %q", got, want)
	}
}

// newLFSRepo returns a repo whose HEAD tree has a.bin matching an LFS filter.
func newLFSRepo(t *testing.T) string {
	t.Helper()
	repo := newRepo(t)
	writeFile(t, repo, ".gitattributes", "*.bin filter=lfs diff=lfs merge=lfs -text\n")
	writeFile(t, repo, "a.bin", "x\n")
	runGit(t, repo, "add", ".")
	runGit(t, repo, "commit", "-q", "-m", "lfs")
	return repo
}

func TestLFSPathsInBareRepository(t *testing.T) {
	t.Parallel()
	repo := newLFSRepo(t)
	bare := filepath.Join(filepath.Dir(repo), "bare.git")
	runGit(t, repo, "clone", "-q", "--bare", repo, bare)
	sha := runGit(t, repo, "rev-parse", "HEAD")

	got, err := LFSPaths(context.Background(), bare, sha)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"a.bin"}; !reflect.DeepEqual(got, want) {
		t.Errorf("LFSPaths = %q, want %q", got, want)
	}
}

func TestLFSPathsInLinkedWorktree(t *testing.T) {
	t.Parallel()
	repo := newLFSRepo(t)
	wt := filepath.Join(filepath.Dir(repo), "wt")
	runGit(t, repo, "worktree", "add", "-q", wt)

	got, err := LFSPaths(context.Background(), wt, "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"a.bin"}; !reflect.DeepEqual(got, want) {
		t.Errorf("LFSPaths = %q, want %q", got, want)
	}
}

// Take must work on the repo it is given even when the caller's shell exports
// GIT_DIR, GIT_INDEX_FILE or GIT_WORK_TREE (as git hooks do).
func TestTakeIgnoresAmbientGitEnvironment(t *testing.T) {
	repo := newRepo(t)
	other := newRepo(t)
	writeFile(t, repo, "untracked.txt", "new\n")
	t.Setenv("GIT_DIR", filepath.Join(other, ".git"))
	t.Setenv("GIT_WORK_TREE", other)
	t.Setenv("GIT_INDEX_FILE", filepath.Join(other, ".git", "index"))

	sha, err := Take(context.Background(), repo, "snap")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := runGit(t, repo, "rev-parse", sha+"^"), runGit(t, repo, "rev-parse", "HEAD"); got != want {
		t.Errorf("snapshot parent = %s, want this repo's HEAD %s", got, want)
	}
	if files := runGit(t, repo, "ls-tree", "-r", "--name-only", sha); !strings.Contains(files, "untracked.txt") {
		t.Errorf("snapshot lacks this repo's untracked file; files:\n%s", files)
	}
	if status := runGit(t, other, "status", "--porcelain"); status != "" {
		t.Errorf("Take disturbed the other repo:\n%s", status)
	}
}

// Take finds the repo's index through git, which honours GIT_INDEX_FILE, so
// an ambient one pointing somewhere unusable must not reach it.
func TestTakeIgnoresAmbientIndexFile(t *testing.T) {
	repo := newRepo(t)
	writeFile(t, repo, "untracked.txt", "new\n")
	t.Setenv("GIT_INDEX_FILE", t.TempDir()) // a directory, not an index

	sha, err := Take(context.Background(), repo, "snap")
	if err != nil {
		t.Fatal(err)
	}
	if files := runGit(t, repo, "ls-tree", "-r", "--name-only", sha); !strings.Contains(files, "untracked.txt") {
		t.Errorf("snapshot lacks the untracked file; files:\n%s", files)
	}
}

// A failed Take must not leave its throwaway index directory behind.
func TestTakeRemovesTempDirOnError(t *testing.T) {
	repo := newRepo(t)
	// An index that is a directory makes reading it fail after the temp dir exists.
	index := filepath.Join(repo, ".git", "index")
	if err := os.Remove(index); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(index, 0o755); err != nil {
		t.Fatal(err)
	}
	tmpRoot := t.TempDir()
	t.Setenv("TMPDIR", tmpRoot)

	if _, err := Take(context.Background(), repo, "snap"); err == nil {
		t.Fatal("Take succeeded with an unreadable index")
	}
	if entries, _ := os.ReadDir(tmpRoot); len(entries) != 0 {
		t.Errorf("Take left %d entries in the temp dir", len(entries))
	}
}

func TestCurrentBranch(t *testing.T) {
	t.Parallel()
	repo := newRepo(t)
	ctx := context.Background()
	runGit(t, repo, "checkout", "-q", "-B", "feature/x")
	if got, err := CurrentBranch(ctx, repo); err != nil || got != "feature/x" {
		t.Errorf("on a branch: got %q, %v; want feature/x", got, err)
	}
	runGit(t, repo, "checkout", "-q", "--detach")
	if got, err := CurrentBranch(ctx, repo); err != nil || got != "" {
		t.Errorf("detached: got %q, %v; want empty and no error", got, err)
	}
	if _, err := CurrentBranch(ctx, t.TempDir()); err == nil {
		t.Error("outside a repo: want an error")
	}
}

func TestTopLevel(t *testing.T) {
	t.Parallel()
	repo := newRepo(t)
	ctx := context.Background()
	sub := filepath.Join(repo, "a", "b")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{repo, sub} {
		if got, err := TopLevel(ctx, dir); err != nil || got != repo {
			t.Errorf("TopLevel(%s) = %q, %v; want %q", dir, got, err, repo)
		}
	}
	if _, err := TopLevel(ctx, t.TempDir()); err == nil {
		t.Error("outside a repo: want an error")
	}
}

// Ignored answers for what Take leaves out: an untracked file .gitignore
// excludes, and not a tracked one, whatever .gitignore says. A path is
// placed as TreePath places it, so one reached through a symlink to the
// tree counts. A name spelled like pathspec magic or holding wildcards is
// that name alone: a tracked file the wildcards match changes nothing.
func TestIgnored(t *testing.T) {
	t.Parallel()
	repo := newRepo(t)
	ctx := context.Background()
	writeFile(t, repo, ".gitignore", "*.secret\n:(top)*\n")
	writeFile(t, repo, "a.secret", "x\n")
	writeFile(t, repo, ":(top)untracked.txt", "x\n")
	writeFile(t, repo, "b1.secret", "x\n")
	writeFile(t, repo, "b[1].secret", "x\n")
	runGit(t, repo, "add", "-f", "b1.secret")
	// A tracked directory replaced by an ignored file of its name, the
	// deletion not yet staged: the file itself is not tracked.
	if err := os.MkdirAll(filepath.Join(repo, "dir.secret"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, repo, "dir.secret/inside", "x\n")
	runGit(t, repo, "add", "-f", "dir.secret/inside")
	if err := os.RemoveAll(filepath.Join(repo, "dir.secret")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, repo, "dir.secret", "x\n")
	// With core.precomposeunicode (macOS's default), the index holds a
	// decomposed name precomposed, as the directory entry doesn't.
	runGit(t, repo, "config", "core.precomposeunicode", "true")
	decomposed := "cafe\u0301.secret"
	writeFile(t, repo, decomposed, "x\n")
	runGit(t, repo, "add", "-f", decomposed)
	writeFile(t, repo, "tracked.secret", "x\n")
	writeFile(t, repo, "untracked.txt", "x\n")
	runGit(t, repo, "add", "-f", "tracked.secret")
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(repo, link); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]bool{
		filepath.Join(repo, "a.secret"):            true,
		filepath.Join(link, "a.secret"):            true,
		filepath.Join(repo, "tracked.secret"):      false,
		filepath.Join(repo, "untracked.txt"):       false,
		filepath.Join(repo, ":(top)untracked.txt"): true,
		filepath.Join(repo, "b[1].secret"):         true,
		filepath.Join(repo, "b1.secret"):           false,
		filepath.Join(repo, "dir.secret"):          true,
		filepath.Join(repo, decomposed):            false,
		filepath.Join(repo, "committed.txt"):       false,
	} {
		if got, err := Ignored(ctx, repo, path); err != nil || got != want {
			t.Errorf("Ignored(%s) = %v, %v; want %v", path, got, err, want)
		}
	}
	if _, err := Ignored(ctx, repo, filepath.Join(t.TempDir(), "outside")); err == nil {
		t.Error("outside the tree: want an error")
	}
}

func TestOriginURLStripsCredentials(t *testing.T) {
	t.Parallel()
	repo := newRepo(t)
	runGit(t, repo, "remote", "add", "origin", "https://user:t0ken@example.org/x.git")
	got, err := OriginURL(context.Background(), repo)
	if err != nil || got != "https://example.org/x.git" {
		t.Errorf("OriginURL = %q, %v; want https://example.org/x.git", got, err)
	}
}

func TestOriginURLKeepsScpForm(t *testing.T) {
	t.Parallel()
	repo := newRepo(t)
	runGit(t, repo, "remote", "add", "origin", "git@example.org:team/x.git")
	got, err := OriginURL(context.Background(), repo)
	if err != nil || got != "git@example.org:team/x.git" {
		t.Errorf("OriginURL = %q, %v; want git@example.org:team/x.git", got, err)
	}
}

func TestOriginURLNoOrigin(t *testing.T) {
	t.Parallel()
	repo := newRepo(t)
	got, err := OriginURL(context.Background(), repo)
	if err != nil || got != "" {
		t.Errorf("OriginURL = %q, %v; want empty and no error", got, err)
	}
}

// Git's <transport>::<address> form names a remote helper; the address
// inside may carry credentials of its own.
func TestOriginURLStripsCredentialsBehindAHelper(t *testing.T) {
	t.Parallel()
	repo := newRepo(t)
	runGit(t, repo, "remote", "add", "origin", "https::https://user:t0ken@example.org/x.git")
	got, err := OriginURL(context.Background(), repo)
	if err != nil || got != "https::https://example.org/x.git" {
		t.Errorf("OriginURL = %q, %v; want https::https://example.org/x.git", got, err)
	}
}

// A URL whose path holds "::" is not a helper form, and its own
// credentials still go.
func TestOriginURLWithDoubleColonInPath(t *testing.T) {
	t.Parallel()
	repo := newRepo(t)
	runGit(t, repo, "remote", "add", "origin", "https://user:t0ken@example.org/a::b.git")
	got, err := OriginURL(context.Background(), repo)
	if err != nil || got != "https://example.org/a::b.git" {
		t.Errorf("OriginURL = %q, %v; want https://example.org/a::b.git", got, err)
	}
}

// An opaque URL (scheme:rest, no //) can hide credentials url.URL does not
// see, so it is refused rather than recorded.
func TestOriginURLRefusesOpaqueURL(t *testing.T) {
	t.Parallel()
	repo := newRepo(t)
	runGit(t, repo, "remote", "add", "origin", "https:user:t0ken@example.org/x.git://")
	got, err := OriginURL(context.Background(), repo)
	if err == nil || got != "" || strings.Contains(err.Error(), "t0ken") {
		t.Errorf("OriginURL = %q, %v; want empty and an error that does not quote the URL", got, err)
	}
}

// originOf is OriginURL for a repo whose origin is origin.
func originOf(t *testing.T, origin string) (string, error) {
	t.Helper()
	repo := newRepo(t)
	runGit(t, repo, "remote", "add", "origin", origin)
	return OriginURL(context.Background(), repo)
}

func TestOriginURLDropsQueryAndFragment(t *testing.T) {
	t.Parallel()
	got, err := originOf(t, "https://example.org/x.git?access_token=abc#f")
	if err != nil || got != "https://example.org/x.git" || strings.Contains(got, "abc") {
		t.Errorf("OriginURL = %q, %v; want https://example.org/x.git", got, err)
	}
}

func TestOriginURLKeepsOnlyTheHelperOfANonURLAddress(t *testing.T) {
	t.Parallel()
	got, err := originOf(t, `ext::sh -c "git-upload-pack --token s3cret %S"`)
	if err != nil || got != "ext::" || strings.Contains(got, "s3cret") {
		t.Errorf("OriginURL = %q, %v; want ext::", got, err)
	}
}

func TestOriginURLStripsAHelperURLsCredentialsAndQuery(t *testing.T) {
	t.Parallel()
	got, err := originOf(t, "codecommit::https://user:pw@example.org/x?token=s3cret#frag")
	if err != nil || got != "codecommit::https://example.org/x" || strings.Contains(got, "s3cret") || strings.Contains(got, "pw") {
		t.Errorf("OriginURL = %q, %v; want codecommit::https://example.org/x", got, err)
	}
}

// A helper's command line that only mentions a URL is still a command line.
func TestOriginURLKeepsOnlyTheHelperOfACommandWithAURL(t *testing.T) {
	t.Parallel()
	got, err := originOf(t, "ext::/usr/bin/env TOKEN=s3cret /opt/bin/git-proxy https://example.org/x.git")
	if err != nil || got != "ext::" || strings.Contains(got, "s3cret") {
		t.Errorf("OriginURL = %q, %v; want ext::", got, err)
	}
}

func TestOriginURLKeepsOnlyExtOfAURLShapedCommand(t *testing.T) {
	t.Parallel()
	got, err := originOf(t, "ext::tools://bin/git-proxy --token s3cret")
	if err != nil || got != "ext::" || strings.Contains(got, "s3cret") {
		t.Errorf("OriginURL = %q, %v; want ext::", got, err)
	}
}

// A git wrapper that answers and exits, leaving a child that holds its
// output open for a while, has still answered.
func TestGitKeepsTheAnswerOfAWrapperThatLeavesAChild(t *testing.T) {
	bin := t.TempDir()
	pids := filepath.Join(bin, "pids")
	script := "#!/bin/sh\nsh -c 'echo $$ >> \"$FAKE_GIT_PIDS\"; exec sleep 5' &\necho feature/x\nexit 0\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_GIT_PIDS", pids)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Cleanup(func() {
		b, _ := os.ReadFile(pids)
		for _, f := range strings.Fields(string(b)) {
			if pid, err := strconv.Atoi(f); err == nil {
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
		}
	})
	got, err := CurrentBranch(context.Background(), t.TempDir())
	if err != nil || got != "feature/x" {
		t.Errorf("CurrentBranch = %q, %v; want feature/x", got, err)
	}
	if b, _ := os.ReadFile(pids); len(strings.Fields(string(b))) == 0 {
		t.Error("the fake git's child never started")
	}
}

// treeFiles lists the files in sha's tree.
func treeFiles(t *testing.T, repo, sha string) []string {
	t.Helper()
	return strings.Split(runGit(t, repo, "ls-tree", "-r", "--name-only", sha), "\n")
}

// A left-out directory's files, untracked or tracked, are not in the
// snapshot; a sibling whose name is a glob that would match it is, and the
// user's index is as it was.
func TestTakeLeavesOutAPath(t *testing.T) {
	t.Parallel()
	repo := newRepo(t)
	arts := filepath.Join(repo, "allmyram-artifacts")
	if err := os.MkdirAll(filepath.Join(arts, "r-1"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, arts, "tracked.txt", "tracked\n")
	runGit(t, repo, "add", "allmyram-artifacts/tracked.txt")
	runGit(t, repo, "commit", "-q", "-m", "track one")
	writeFile(t, arts, "tracked.txt", "changed\n")
	writeFile(t, arts, "r-1/out.txt", "out\n")
	writeFile(t, repo, "a*", "glob-like\n")
	writeFile(t, repo, "allmyram-artifacts.txt", "beside\n")
	index, err := os.ReadFile(filepath.Join(repo, ".git", "index"))
	if err != nil {
		t.Fatal(err)
	}

	sha, err := Take(context.Background(), repo, "snap", arts)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"a*", "allmyram-artifacts.txt", "committed.txt", "modified.txt"}
	if got := treeFiles(t, repo, sha); !reflect.DeepEqual(got, want) {
		t.Errorf("snapshot holds %q, want %q", got, want)
	}
	after, err := os.ReadFile(filepath.Join(repo, ".git", "index"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(index, after) {
		t.Error("the user's index changed")
	}
}

// A path is placed in the tree after resolving symlinks, and Take run from a
// subdirectory leaves it out all the same.
func TestTakeLeavesOutAPathByWhereItLeads(t *testing.T) {
	t.Parallel()
	repo := newRepo(t)
	if err := os.MkdirAll(filepath.Join(repo, "sub", "arts"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, repo, "sub/arts/out.txt", "out\n")
	writeFile(t, repo, "sub/kept.txt", "kept\n")
	link := filepath.Join(t.TempDir(), "link") // unresolved: macOS's /var is /private/var
	if err := os.Symlink(filepath.Join(repo, "sub"), link); err != nil {
		t.Fatal(err)
	}
	sha, err := Take(context.Background(), filepath.Join(repo, "sub"), "snap", filepath.Join(link, "arts"))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"committed.txt", "modified.txt", "sub/kept.txt"}
	if got := treeFiles(t, repo, sha); !reflect.DeepEqual(got, want) {
		t.Errorf("snapshot holds %q, want %q", got, want)
	}
}

// A path outside the working tree leaves nothing out.
func TestTakeLeavesOutNothingOutsideTheTree(t *testing.T) {
	t.Parallel()
	repo := newRepo(t)
	writeFile(t, repo, "untracked.txt", "new\n")
	sha, err := Take(context.Background(), repo, "snap", filepath.Join(t.TempDir(), "elsewhere"), filepath.Dir(repo)+"/repo-sibling")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"committed.txt", "modified.txt", "untracked.txt"}
	if got := treeFiles(t, repo, sha); !reflect.DeepEqual(got, want) {
		t.Errorf("snapshot holds %q, want %q", got, want)
	}
}

// Leaving out the top level, or a directory that holds it, would leave out
// everything: it is refused.
func TestTakeRefusesToLeaveOutTheTree(t *testing.T) {
	t.Parallel()
	repo := newRepo(t)
	for _, p := range []string{repo, filepath.Dir(repo), repo + "/."} {
		if _, err := Take(context.Background(), repo, "snap", p); !errors.Is(err, ErrHoldsTree) {
			t.Errorf("leaving out %s: err %v, want ErrHoldsTree", p, err)
		}
	}
}

func TestTreePath(t *testing.T) {
	t.Parallel()
	repo := newRepo(t)
	ctx := context.Background()
	if err := os.Mkdir(filepath.Join(repo, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	links := t.TempDir()
	if err := os.Symlink(filepath.Join(repo, "sub"), filepath.Join(links, "link")); err != nil {
		t.Fatal(err)
	}
	for p, want := range map[string]string{
		filepath.Join(repo, "x"):           "x",
		filepath.Join(repo, "x", "y*"):     "x/y*",
		filepath.Join(t.TempDir(), "x"):    "",
		filepath.Join(repo, "..", "other"): "",
		// Not there yet: placed by its nearest parent that is.
		filepath.Join(links, "link", "new", "deeper"): "sub/new/deeper",
	} {
		if got, err := TreePath(ctx, repo, p); err != nil || got != want {
			t.Errorf("TreePath(%s) = %q, %v; want %q", p, got, err, want)
		}
	}
	if _, err := TreePath(ctx, repo, filepath.Dir(repo)); !errors.Is(err, ErrHoldsTree) {
		t.Errorf("the tree's parent: err %v, want ErrHoldsTree", err)
	}
}

// An ambient setting that changes how git reads pathspecs does not reach
// the ones Take gives it.
func TestTakeLeavesOutWhateverThePathspecSettings(t *testing.T) {
	for _, v := range []string{"GIT_LITERAL_PATHSPECS", "GIT_GLOB_PATHSPECS", "GIT_ICASE_PATHSPECS"} {
		t.Run(v, func(t *testing.T) {
			repo := newRepo(t)
			if err := os.Mkdir(filepath.Join(repo, "arts"), 0o755); err != nil {
				t.Fatal(err)
			}
			writeFile(t, repo, "arts/out.txt", "out\n")
			writeFile(t, repo, "ARTS.txt", "kept\n")
			t.Setenv(v, "1")
			sha, err := Take(context.Background(), repo, "snap", filepath.Join(repo, "arts"))
			if err != nil {
				t.Fatal(err)
			}
			want := []string{"ARTS.txt", "committed.txt", "modified.txt"}
			if got := treeFiles(t, repo, sha); !reflect.DeepEqual(got, want) {
				t.Errorf("snapshot holds %q, want %q", got, want)
			}
		})
	}
}

// A file under the left-out path that is staged, then changed again, so
// that the index differs from both HEAD and the working tree, is left out
// all the same, and the user's index keeps it staged.
func TestTakeLeavesOutAFileStagedAndChangedAgain(t *testing.T) {
	t.Parallel()
	repo := newRepo(t)
	if err := os.Mkdir(filepath.Join(repo, "arts"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, repo, "arts/f.txt", "committed\n")
	runGit(t, repo, "add", "arts/f.txt")
	runGit(t, repo, "commit", "-q", "-m", "arts")
	writeFile(t, repo, "arts/f.txt", "staged\n")
	runGit(t, repo, "add", "arts/f.txt")
	writeFile(t, repo, "arts/f.txt", "changed again\n")
	before := runGit(t, repo, "status", "--porcelain")
	sha, err := Take(context.Background(), repo, "snap", filepath.Join(repo, "arts"))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"committed.txt", "modified.txt"}
	if got := treeFiles(t, repo, sha); !reflect.DeepEqual(got, want) {
		t.Errorf("snapshot holds %q, want %q", got, want)
	}
	if after := runGit(t, repo, "status", "--porcelain"); after != before {
		t.Errorf("status %q, was %q", after, before)
	}
}

// A left-out directory whose name is a glob leaves out that directory
// alone, not the siblings the glob would match.
func TestTakeLeavesOutAGlobNamedDirectoryLiterally(t *testing.T) {
	t.Parallel()
	repo := newRepo(t)
	for _, d := range []string{"a*", "ab"} {
		if err := os.Mkdir(filepath.Join(repo, d), 0o755); err != nil {
			t.Fatal(err)
		}
		writeFile(t, repo, d+"/f.txt", d+"\n")
	}
	sha, err := Take(context.Background(), repo, "snap", filepath.Join(repo, "a*"))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"ab/f.txt", "committed.txt", "modified.txt"}
	if got := treeFiles(t, repo, sha); !reflect.DeepEqual(got, want) {
		t.Errorf("snapshot holds %q, want %q", got, want)
	}
}

// In a sparse checkout, tracked files under the left-out path outside the
// cone are left out too.
func TestTakeLeavesOutTrackedFilesOutsideTheSparseCone(t *testing.T) {
	t.Parallel()
	repo := newRepo(t)
	for _, f := range []string{"arts/in/f.txt", "arts/out/g.txt", "keep/h.txt"} {
		if err := os.MkdirAll(filepath.Join(repo, filepath.Dir(f)), 0o755); err != nil {
			t.Fatal(err)
		}
		writeFile(t, repo, f, f+"\n")
	}
	runGit(t, repo, "add", ".")
	runGit(t, repo, "commit", "-q", "-m", "dirs")
	runGit(t, repo, "sparse-checkout", "set", "--cone", "arts/in", "keep")
	sha, err := Take(context.Background(), repo, "snap", filepath.Join(repo, "arts"))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"committed.txt", "keep/h.txt", "modified.txt"}
	if got := treeFiles(t, repo, sha); !reflect.DeepEqual(got, want) {
		t.Errorf("snapshot holds %q, want %q", got, want)
	}
}

// TreePath follows a symlink before the ".." after it, as the filesystem
// does, and knows the tree by its identity, not its spelling.
func TestTreePathGoesWhereTheFilesystemGoes(t *testing.T) {
	t.Parallel()
	repo := newRepo(t)
	ctx := context.Background()
	if err := os.Mkdir(filepath.Join(repo, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	links := t.TempDir()
	if err := os.Symlink(filepath.Join(repo, "sub"), filepath.Join(links, "link")); err != nil {
		t.Fatal(err)
	}
	if got, err := TreePath(ctx, repo, links+"/link/../arts"); err != nil || got != "arts" {
		t.Errorf("link/../arts: %q, %v; want arts", got, err)
	}
	if got, err := TreePath(ctx, repo, links+"/link/.."); err != ErrHoldsTree {
		t.Errorf("link/..: %q, %v; want ErrHoldsTree", got, err)
	}

	// On a case-insensitive volume, as macOS's usually is, another
	// spelling of the tree's directory is the tree.
	other := filepath.Join(filepath.Dir(repo), strings.ToUpper(filepath.Base(repo)))
	if _, err := os.Stat(other); err != nil {
		t.Skipf("this volume is case-sensitive: %v", err)
	}
	if got, err := TreePath(ctx, repo, filepath.Join(other, "arts")); err != nil || got != "arts" {
		t.Errorf("%s: %q, %v; want arts", filepath.Join(other, "arts"), got, err)
	}
	if got, err := TreePath(ctx, repo, other); err != ErrHoldsTree {
		t.Errorf("%s: %q, %v; want ErrHoldsTree", other, got, err)
	}
}

// A tree whose directory's name ends in a space is still found.
func TestTreePathInATreeNamedWithATrailingSpace(t *testing.T) {
	t.Parallel()
	repo := newRepo(t)
	spaced := repo + " "
	if err := os.Rename(repo, spaced); err != nil {
		t.Fatal(err)
	}
	if got, err := TreePath(context.Background(), spaced, filepath.Join(spaced, "arts")); err != nil || got != "arts" {
		t.Errorf("TreePath = %q, %v; want arts", got, err)
	}
}

// On a case-insensitive volume, a left-out path spelled in another case,
// below the top level as well as in it, leaves out the tree's own
// spelling.
func TestTakeLeavesOutAPathSpelledInAnotherCase(t *testing.T) {
	t.Parallel()
	repo := newRepo(t)
	other := filepath.Join(filepath.Dir(repo), strings.ToUpper(filepath.Base(repo)))
	if _, err := os.Stat(other); err != nil {
		t.Skipf("this volume is case-sensitive: %v", err)
	}
	if err := os.Mkdir(filepath.Join(repo, "arts"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, repo, "arts/tracked.txt", "t\n")
	runGit(t, repo, "add", "arts/tracked.txt")
	runGit(t, repo, "commit", "-q", "-m", "arts")
	writeFile(t, repo, "arts/untracked.txt", "u\n")
	sha, err := Take(context.Background(), repo, "snap", filepath.Join(other, "ARTS"))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"committed.txt", "modified.txt"}
	if got := treeFiles(t, repo, sha); !reflect.DeepEqual(got, want) {
		t.Errorf("snapshot holds %q, want %q", got, want)
	}
}

// A ".." after a directory that does not exist cancels it, as the
// filesystem would once it exists, and what that leads to is placed.
func TestTreePathThroughADirectoryNotThere(t *testing.T) {
	t.Parallel()
	repo := newRepo(t)
	if err := os.Mkdir(filepath.Join(repo, "arts"), 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Dir(repo) + "/missing/../" + filepath.Base(repo) + "/arts"
	if got, err := TreePath(context.Background(), repo, p); err != nil || got != "arts" {
		t.Errorf("TreePath(%s) = %q, %v; want arts", p, got, err)
	}
}

// A path the volume takes as another spelling of a directory in the tree
// is placed under the tree's own spelling, which git matches exactly;
// one that does not exist yet keeps the spelling given.
func TestTreePathGivesTheTreesSpelling(t *testing.T) {
	t.Parallel()
	repo := newRepo(t)
	if err := os.Mkdir(filepath.Join(repo, "results"), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if got, err := TreePath(ctx, repo, filepath.Join(repo, "results", "New")); err != nil || got != "results/New" {
		t.Errorf("results/New: %q, %v; want results/New", got, err)
	}
	for _, alias := range []string{"RESULTS", "re\u017fults"} { // ſ, which a volume may fold to s
		p := filepath.Join(repo, alias)
		fi, err := os.Stat(p)
		if err != nil {
			t.Logf("%s: no alias on this volume (%v)", alias, err)
			continue
		}
		want, _ := os.Stat(filepath.Join(repo, "results"))
		if !os.SameFile(fi, want) {
			continue
		}
		if got, err := TreePath(ctx, repo, filepath.Join(p, "New")); err != nil || got != "results/New" {
			t.Errorf("%s/New: %q, %v; want results/New", alias, got, err)
		}
	}
}
