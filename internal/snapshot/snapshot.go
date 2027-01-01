// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

// Package snapshot captures a git working tree as a commit without touching
// the user's index, HEAD, branches or stash, so the tree can be sent to a
// runner.
package snapshot

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
)

// withoutRepoSelection drops the variables that make git ignore -C and work on
// a different repo, index or tree (git hooks export them), and those that
// change how git reads the pathspecs Take gives it. Take sets its own
// GIT_INDEX_FILE through extraEnv.
func withoutRepoSelection(env []string) []string {
	kept := make([]string, 0, len(env))
	for _, kv := range env {
		switch strings.SplitN(kv, "=", 2)[0] {
		case "GIT_DIR", "GIT_INDEX_FILE", "GIT_WORK_TREE",
			"GIT_LITERAL_PATHSPECS", "GIT_GLOB_PATHSPECS", "GIT_NOGLOB_PATHSPECS", "GIT_ICASE_PATHSPECS":
			continue
		}
		kept = append(kept, kv)
	}
	return kept
}

// git runs git -C repoDir args... with extraEnv appended to the environment,
// feeding stdin if non-nil, and returns stdout.
func git(ctx context.Context, repoDir string, extraEnv []string, stdin io.Reader, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", repoDir}, args...)...)
	cmd.Env = append(withoutRepoSelection(os.Environ()), extraEnv...)
	cmd.Stdin = stdin
	// Once ctx is done or git has exited, stop waiting soon for a child of
	// git's that holds its output open, so a deadline on ctx holds.
	// ErrWaitDelay means git itself exited successfully with its answer
	// written; only the child's output is cut off.
	cmd.WaitDelay = time.Second
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil && !errors.Is(err, exec.ErrWaitDelay) {
		return nil, fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return stdout.Bytes(), nil
}

func gitLine(ctx context.Context, repoDir string, extraEnv []string, args ...string) (string, error) {
	out, err := git(ctx, repoDir, extraEnv, nil, args...)
	return strings.TrimSpace(string(out)), err
}

// CheckPrivateKeys refuses a push that includes a configured key blob, even
// under a different name. send-pack sends ancestors as well as the new tree.
func CheckPrivateKeys(ctx context.Context, repoDir, sha string, paths ...string) error {
	wd, err := os.Getwd()
	if err != nil {
		return err
	}
	args := []string{"hash-object", "--no-filters", "--"}
	for _, path := range paths {
		if !filepath.IsAbs(path) {
			path = wd + string(filepath.Separator) + path
		}
		args = append(args, path)
	}
	ids, err := git(ctx, repoDir, nil, nil, args...)
	if err != nil {
		return fmt.Errorf("identify private key blobs: %w", err)
	}
	// Avoid walking history on every run. An object in the local database
	// may also be staged, dangling or reachable only on another branch.
	env := []string{"GIT_NO_LAZY_FETCH=1", "GIT_NO_REPLACE_OBJECTS=1"}
	info, err := git(ctx, repoDir, env, bytes.NewReader(ids), "cat-file", "--batch-check=%(objecttype)")
	if err != nil {
		return err
	}
	if !bytes.Contains(info, []byte("blob\n")) {
		return nil
	}
	objects, err := git(ctx, repoDir, env, nil, "rev-list", "--objects", "--no-object-names", sha)
	if err != nil {
		return err
	}
	for _, id := range bytes.Fields(ids) {
		if bytes.Contains(objects, append(id, '\n')) {
			return errors.New("private key in snapshot history: refusing to send this repository to the runner")
		}
	}
	return nil
}

// CurrentBranch returns the branch HEAD is on in repoDir, or "" with no error
// when HEAD is detached.
func CurrentBranch(ctx context.Context, repoDir string) (string, error) {
	branch, err := gitLine(ctx, repoDir, nil, "symbolic-ref", "--short", "-q", "HEAD")
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return "", nil // -q: exit 1 with no message means HEAD is not a symbolic ref
	}
	return branch, err
}

// Take commits the working tree of repoDir (tracked changes plus untracked
// files that .gitignore does not exclude) as a child of HEAD and returns the
// commit's SHA. It stages into a throwaway index, so the user's index, HEAD,
// branches and stash are untouched; it only adds objects to the object store.
//
// Nothing under a path in leaveOut is in the commit, tracked or not. Each is
// placed in the working tree as TreePath places it: one outside the tree
// leaves nothing out, and one that is the top level or holds it is refused
// with ErrHoldsTree, since it would leave out everything.
func Take(ctx context.Context, repoDir, message string, leaveOut ...string) (string, error) {
	var leftOut []string // from the top level
	for _, p := range leaveOut {
		rel, err := TreePath(ctx, repoDir, p)
		if err != nil {
			return "", fmt.Errorf("leave %s out of the snapshot: %w", p, err)
		}
		if rel != "" {
			leftOut = append(leftOut, rel)
		}
	}
	realIndex, err := gitLine(ctx, repoDir, nil, "rev-parse", "--path-format=absolute", "--git-path", "index")
	if err != nil {
		return "", err
	}
	head, err := gitLine(ctx, repoDir, nil, "rev-parse", "--verify", "HEAD")
	if err != nil {
		return "", err
	}
	tmp, err := os.MkdirTemp("", "allmyram-snapshot-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)

	tempIndex := filepath.Join(tmp, "index")
	// Starting from a copy of the real index lets git reuse its cached file
	// stats, so unchanged files are not re-hashed. A repo with no index yet
	// starts empty.
	data, err := os.ReadFile(realIndex)
	switch {
	case err == nil:
		if err := os.WriteFile(tempIndex, data, 0o600); err != nil {
			return "", err
		}
	case !errors.Is(err, os.ErrNotExist):
		return "", err
	}
	env := []string{"GIT_INDEX_FILE=" + tempIndex}
	// A left-out path is excluded from what add stages, and what the index
	// already holds under it (files the user tracks there) is taken out:
	// with -f, even a file staged and then changed again, and with
	// --sparse, even outside a sparse checkout's cone. This index is the
	// throwaway one, so nothing the user staged is lost. The pathspecs are
	// literal, so a name like "a*" is that name alone, in the tree's own
	// spelling (TreePath gives it), and from the top level, which repoDir
	// may be below.
	add := []string{"add", "--all", "--"}
	for _, rel := range leftOut {
		add = append(add, ":(top,literal,exclude)"+rel)
	}
	if _, err := git(ctx, repoDir, env, nil, add...); err != nil {
		return "", err
	}
	if len(leftOut) > 0 {
		rm := []string{"rm", "--cached", "-r", "-q", "-f", "--sparse", "--ignore-unmatch", "--"}
		for _, rel := range leftOut {
			rm = append(rm, ":(top,literal)"+rel)
		}
		if _, err := git(ctx, repoDir, env, nil, rm...); err != nil {
			return "", err
		}
	}
	tree, err := gitLine(ctx, repoDir, env, "write-tree")
	if err != nil {
		return "", err
	}
	// A fixed identity keeps snapshots working on hosts with no git identity
	// configured, and keeps the user's identity out of runner-bound commits.
	identity := []string{
		"GIT_AUTHOR_NAME=allmyram", "GIT_AUTHOR_EMAIL=allmyram@localhost",
		"GIT_COMMITTER_NAME=allmyram", "GIT_COMMITTER_EMAIL=allmyram@localhost",
	}
	return gitLine(ctx, repoDir, identity, "commit-tree", tree, "-p", head, "-m", message)
}

// ErrHoldsTree is TreePath's answer for a path that is the working tree's
// top level or holds it.
var ErrHoldsTree = errors.New("it is the working tree's top level, or holds it")

// TreePath places path in the working tree that repoDir is in, and returns
// it from the top level, slash-separated; "" when it is outside the tree,
// and ErrHoldsTree when it is the top level or holds it. It goes where the
// filesystem goes: symlinks are followed before the ".." after them, and
// the tree is known by the directory's identity, so another spelling of it
// on a case-insensitive volume, or a path through a symlink (macOS's /tmp
// is /private/tmp), is the tree too. The parts of the path that exist are
// given in the spelling of the tree's own entries, which git matches
// exactly. A path that does not exist yet is placed by its nearest parent
// that does. A relative path is from the current directory.
func TreePath(ctx context.Context, repoDir, path string) (string, error) {
	top, err := TopLevel(ctx, repoDir)
	if err != nil {
		return "", err
	}
	if top, err = filepath.EvalSymlinks(top); err != nil {
		return "", err
	}
	topInfo, err := os.Stat(top)
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(path) {
		// Joined by hand: filepath.Abs would clean "link/.." away before
		// the link is followed.
		wd, err := os.Getwd()
		if err != nil {
			return "", err
		}
		path = wd + string(filepath.Separator) + path
	}
	real, rest, err := resolveExisting(path)
	if err != nil {
		return "", err
	}
	if rest != "" {
		// A ".." in rest may have cancelled a directory that is not there,
		// leading back to one that is: place the clean path again.
		if real, rest, err = resolveExisting(filepath.Join(real, rest)); err != nil {
			return "", err
		}
	}
	// Inside the tree: the tree is real or one of its parents.
	for dir := real; ; dir = filepath.Dir(dir) {
		if fi, err := os.Stat(dir); err == nil && os.SameFile(fi, topInfo) {
			rel, err := filepath.Rel(dir, filepath.Join(real, rest))
			switch {
			case err != nil || !filepath.IsLocal(rel) && rel != ".":
				return "", nil
			case rel == ".":
				return "", ErrHoldsTree
			}
			return treeSpelling(top, rel), nil
		}
		if filepath.Dir(dir) == dir {
			break
		}
	}
	// Holding the tree: path, all of which exists, is one of the tree's
	// parents.
	if rest == "" {
		realInfo, err := os.Stat(real)
		if err != nil {
			return "", err
		}
		for dir := top; ; dir = filepath.Dir(dir) {
			if fi, err := os.Stat(dir); err == nil && os.SameFile(fi, realInfo) {
				return "", ErrHoldsTree
			}
			if filepath.Dir(dir) == dir {
				break
			}
		}
	}
	return "", nil
}

// treeSpelling is rel, a path below top, in the spelling of the tree's own
// directory entries, slash-separated: a volume that folds case (or more)
// takes "ARTS" for the tree's "arts", and git, which matches the name
// exactly, must be given "arts". A part that does not exist keeps the
// spelling given.
func treeSpelling(top, rel string) string {
	parts := strings.Split(rel, string(filepath.Separator))
	dir := top
	for i, part := range parts {
		given, err := os.Lstat(filepath.Join(dir, part))
		if err != nil {
			break
		}
		if entries, err := os.ReadDir(dir); err == nil && !slices.ContainsFunc(entries, func(e fs.DirEntry) bool { return e.Name() == part }) {
			for _, e := range entries {
				if fi, err := os.Lstat(filepath.Join(dir, e.Name())); err == nil && os.SameFile(fi, given) {
					parts[i] = e.Name()
					break
				}
			}
		}
		dir = filepath.Join(dir, parts[i])
	}
	return strings.Join(parts, "/")
}

// resolveExisting splits the absolute path p into real, its longest part
// that exists with its symlinks resolved, and rest, the part after that,
// which does not exist yet, cleaned.
func resolveExisting(p string) (real, rest string, err error) {
	for {
		r, err := filepath.EvalSymlinks(p)
		if err == nil {
			return r, rest, nil
		}
		// Cut by hand: filepath.Dir would clean "link/.." away.
		i := strings.LastIndexByte(p, filepath.Separator)
		parent := p[:i]
		if parent == "" {
			parent = string(filepath.Separator)
		}
		if !errors.Is(err, os.ErrNotExist) || parent == p {
			return "", "", err
		}
		rest = filepath.Join(p[i+1:], rest)
		p = parent
	}
}

// TopLevel returns the top level of the working tree that dir is in.
func TopLevel(ctx context.Context, dir string) (string, error) {
	out, err := git(ctx, dir, nil, nil, "rev-parse", "--show-toplevel")
	// Only the newline is git's: a directory's name may end in a space.
	return strings.TrimSuffix(string(out), "\n"), err
}

// Ignored reports whether Take leaves path out of the snapshot of the
// working tree repoDir is in because .gitignore excludes it: it is
// untracked and ignored. path is placed as TreePath places it; one outside
// the tree is an error.
func Ignored(ctx context.Context, repoDir, path string) (bool, error) {
	rel, err := TreePath(ctx, repoDir, path)
	if err == nil && rel == "" {
		err = fmt.Errorf("%s is outside the working tree", path)
	}
	if err != nil {
		return false, err
	}
	top, err := TopLevel(ctx, repoDir)
	if err != nil {
		return false, err
	}
	// A tracked file is in the snapshot whatever .gitignore says. ls-files
	// lists the name and what is tracked under a directory of the name, so
	// only an entry as deep as the name is the name itself. It is compared
	// by depth, not spelling: with core.precomposeunicode git gives the
	// name precomposed, though the directory entry, and rel, may not be.
	tracked, err := git(ctx, top, nil, nil, "--literal-pathspecs", "ls-files", "-z", "--", rel)
	if err != nil {
		return false, err
	}
	depth := strings.Count(rel, "/")
	for _, entry := range strings.Split(string(tracked), "\x00") {
		if entry != "" && strings.Count(entry, "/") == depth {
			return false, nil
		}
	}
	// check-ignore exits 0 for an ignored path and 1 for one that isn't. It
	// reads pathspec magic at the start of a path, such as ":(top)", and
	// refuses --literal-pathspecs, so "./" keeps the name literal; without
	// --no-index it would also take wildcards in the name as a pattern
	// matching tracked files, and answer for them.
	_, err = git(ctx, top, nil, nil, "check-ignore", "--no-index", "-q", "--", "./"+rel)
	var exit *exec.ExitError
	switch {
	case err == nil:
		return true, nil
	case errors.As(err, &exit) && exit.ExitCode() == 1:
		return false, nil
	}
	return false, err
}

// OriginURL returns remote.origin.url without the parts that can hold
// secrets, or "" when the repo has no origin. A URL loses its user,
// password, query and fragment. A remote helper's address
// (<transport>::<address>) is kept only when it is a URL, so treated;
// otherwise, as for ext::<command>, only "<transport>::" is returned. An
// scp-like address (git@host:path) is not a URL and is returned as it is.
func OriginURL(ctx context.Context, repoDir string) (string, error) {
	origin, err := gitLine(ctx, repoDir, nil, "config", "--get", "remote.origin.url")
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return "", nil // the key is not set
	}
	if err != nil {
		return "", err
	}
	return withoutCredentials(origin)
}

// remoteHelper matches the <transport> of git's <transport>::<address>.
var remoteHelper = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9+.-]*$`)

// urlStart matches an address that is a URL to git: <scheme>://.
var urlStart = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]*://`)

// withoutCredentials is a git remote address without the parts that can hold
// secrets (see OriginURL). Errors never quote the address, which may hold
// them.
func withoutCredentials(addr string) (string, error) {
	if helper, inner, ok := strings.Cut(addr, "::"); ok && remoteHelper.MatchString(helper) {
		// ext's address is always a command line, whatever it looks like.
		if helper == "ext" || !urlStart.MatchString(inner) {
			// A command line or other form only the helper understands,
			// even one that mentions a URL.
			return helper + "::", nil
		}
		inner, err := withoutCredentials(inner)
		if err != nil {
			return "", err
		}
		return helper + "::" + inner, nil
	}
	if !strings.Contains(addr, "://") {
		return addr, nil
	}
	u, err := url.Parse(addr)
	if err != nil {
		// url.Error quotes the URL, credentials and all; keep only the cause.
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return "", fmt.Errorf("origin is not a valid URL: %w", err)
	}
	if u.Opaque != "" {
		// scheme:rest with no //: any credentials are in Opaque, out of reach.
		return "", errors.New("origin is an opaque URL, which may hide credentials")
	}
	u.User = nil
	u.RawQuery, u.ForceQuery = "", false
	u.Fragment, u.RawFragment = "", ""
	return u.String(), nil
}

// LFSPaths returns the paths in treeish whose "filter" attribute is "lfs".
func LFSPaths(ctx context.Context, repoDir, treeish string) ([]string, error) {
	// Work from the top level so a subdirectory repoDir still sees every path:
	// ls-tree --full-tree lists root-relative paths and check-attr reads them
	// relative to its working directory. A bare repo has no top level, so it
	// runs from repoDir.
	workDir := repoDir
	bare, err := gitLine(ctx, repoDir, nil, "rev-parse", "--is-bare-repository")
	if err != nil {
		return nil, err
	}
	if bare != "true" {
		workDir, err = TopLevel(ctx, repoDir)
		if err != nil {
			return nil, err
		}
	}
	listing, err := git(ctx, workDir, nil, nil, "ls-tree", "-r", "-z", "--full-tree", "--name-only", treeish)
	if err != nil {
		return nil, err
	}
	paths := []string{}
	if len(listing) == 0 {
		return paths, nil
	}
	out, err := git(ctx, workDir, nil, bytes.NewReader(listing),
		"check-attr", "-z", "--stdin", "--source="+treeish, "filter")
	if err != nil {
		return nil, err
	}
	// Output is a stream of NUL-terminated triples: path, attribute, value.
	fields := bytes.Split(bytes.TrimSuffix(out, []byte{0}), []byte{0})
	if len(fields)%3 != 0 {
		return nil, fmt.Errorf("git check-attr: unexpected output with %d fields", len(fields))
	}
	for i := 0; i < len(fields); i += 3 {
		if string(fields[i+2]) == "lfs" {
			paths = append(paths, string(fields[i]))
		}
	}
	return paths, nil
}

// RepoKey returns the lexically first root commit SHA reachable from HEAD,
// which identifies a repo across clones and worktrees. It is 40 hex
// characters in a SHA-1 repo and 64 in a SHA-256 repo.
func RepoKey(ctx context.Context, repoDir string) (string, error) {
	out, err := gitLine(ctx, repoDir, nil, "rev-list", "--max-parents=0", "HEAD")
	if err != nil {
		return "", err
	}
	roots := strings.Fields(out)
	if len(roots) == 0 {
		return "", errors.New("repository has no root commit")
	}
	sort.Strings(roots)
	return roots[0], nil
}
