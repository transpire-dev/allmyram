// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package runner

import (
	"archive/tar"
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"allmyram.org/internal/snapshot"
)

// workspaceLimits bounds what one snapshot may extract to.
type workspaceLimits struct {
	bytes   int64 // sum of the regular files' sizes
	entries int   // files, directories and symlinks
}

// clientError is a workspace refusal whose text is safe to show a client:
// a snapshot over a limit, or a working directory it doesn't have.
type clientError struct{ msg string }

func (e *clientError) Error() string { return e.msg }

// prepareWorkspace extracts the snapshot sha from the bare repo at repoPath
// into <StagingRoot>/<runID>, gives it a git repository whose one commit is
// the snapshot (on branch, the client's; "" for a detached HEAD), and returns
// that directory. On failure it leaves nothing behind.
func (r *Runner) prepareWorkspace(ctx context.Context, repoPath, sha, branch, runID string) (string, error) {
	dir := r.stagingDir(runID)
	if err := os.Mkdir(dir, 0o770); err != nil {
		return "", err
	}
	// The warden, in this directory's group, renames it into its workspace
	// root, and moving a directory to a new parent needs write permission on
	// the directory itself. Mkdir's mode can't carry setgid, so set it here.
	if err := os.Chmod(dir, os.ModeSetgid|0o770); err != nil {
		os.RemoveAll(dir)
		return "", err
	}
	limits := workspaceLimits{bytes: r.cfg.MaxWorkspaceBytes, entries: r.cfg.MaxWorkspaceEntries}
	used, err := extractSnapshot(ctx, repoPath, sha, dir, limits)
	if err == nil {
		err = snapshot.InitWorkspaceRepo(ctx, repoPath, sha, branch, dir)
	}
	if err == nil {
		err = checkRepositoryWithinLimits(dir, used, limits)
	}
	if err != nil {
		os.RemoveAll(dir)
		return "", err
	}
	return dir, nil
}

// checkRepositoryWithinLimits refuses a workspace whose files (used) plus the
// repository InitWorkspaceRepo made in dir are over limits. The repository's
// size is known only once it exists, so the check follows the fetch. A depth-1
// fetch of a large tree leaves one pack and its index; of a small one (under
// 100 objects) loose objects, each in a directory. Both kinds count, as
// entries and as bytes.
func checkRepositoryWithinLimits(dir string, used workspaceLimits, limits workspaceLimits) error {
	var gitBytes int64
	gitEntries := 0
	err := filepath.WalkDir(filepath.Join(dir, ".git"), func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		gitEntries++
		if d.Type().IsRegular() {
			fi, err := d.Info()
			if err != nil {
				return err
			}
			gitBytes += fi.Size()
		}
		return nil
	})
	if err != nil {
		return err
	}
	if used.entries+gitEntries > limits.entries {
		return &clientError{fmt.Sprintf("snapshot's files and git repository have more than %d entries, the runner's limit", limits.entries)}
	}
	if used.bytes+gitBytes > limits.bytes {
		return &clientError{fmt.Sprintf("snapshot's files and git objects are larger than %d bytes, the runner's limit (its files are %d bytes and its git objects are %d bytes)", limits.bytes, used.bytes, gitBytes)}
	}
	return nil
}

// checkWorkdir refuses a working directory that is not a directory in the
// workspace at dir. Git keeps no empty directories, so a directory that was
// empty on the client is not in the snapshot.
func checkWorkdir(dir, workdir string) error {
	if workdir == "" {
		return nil
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	if fi, err := root.Stat(path.Clean(workdir)); err != nil || !fi.IsDir() {
		return &clientError{fmt.Sprintf("working directory %q is not a directory in the snapshot (git keeps no empty directories)", workdir)}
	}
	return nil
}

// extractSnapshot writes the tree of commit sha into dir exactly as it is
// stored: entries from git ls-tree, contents from git cat-file. git archive
// is not used because it applies .gitattributes (export-ignore drops paths,
// export-subst rewrites contents), so the workspace could differ from the
// snapshot without anyone knowing.
func extractSnapshot(ctx context.Context, repoPath, sha, dir string, limits workspaceLimits) (used workspaceLimits, err error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel() // stops cat-file if extraction ends early
	listing, err := runGit(ctx, "--git-dir="+repoPath, "ls-tree", "-r", "-t", "-z", sha)
	if err != nil {
		return used, err
	}
	x, err := newExtractor(dir, limits)
	if err != nil {
		return used, err
	}
	defer x.close()
	cat, err := startCatFile(ctx, repoPath)
	if err != nil {
		return used, err
	}
	if err := extractListing(listing, x, cat); err != nil {
		cancel() // git may be blocked writing a blob nobody will read
		cat.abandon()
		return used, err
	}
	return workspaceLimits{bytes: x.total, entries: x.entries}, cat.finish()
}

// extractListing extracts each entry of a `git ls-tree -r -t -z` listing,
// which names every tree before the entries in it.
func extractListing(listing []byte, x *extractor, cat *catFile) error {
	for rec := range strings.SplitSeq(strings.TrimSuffix(string(listing), "\x00"), "\x00") {
		if rec == "" {
			continue // an empty tree
		}
		meta, name, ok := strings.Cut(rec, "\t")
		f := strings.Fields(meta) // mode, type, object
		if !ok || len(f) != 3 {
			return fmt.Errorf("git ls-tree: unexpected line %q", rec)
		}
		mode, obj := f[0], f[2]
		var err error
		switch mode {
		case "040000":
			err = x.add(&tar.Header{Name: name + "/", Typeflag: tar.TypeDir}, nil)
		case "100644", "100755":
			var size int64
			if size, err = cat.open(obj); err != nil {
				return err
			}
			h := &tar.Header{Name: name, Typeflag: tar.TypeReg, Size: size, Mode: 0o644}
			if mode == "100755" {
				h.Mode = 0o755
			}
			if err = x.add(h, cat.content); err == nil {
				err = cat.close()
			}
		case "120000":
			var target string
			if target, err = cat.readSymlink(obj); err == nil {
				err = x.add(&tar.Header{Name: name, Typeflag: tar.TypeSymlink, Linkname: target}, nil)
			}
		case "160000":
			return fmt.Errorf("snapshot entry %q is a submodule, which runners cannot fetch", name)
		default:
			return fmt.Errorf("snapshot entry %q has unsupported git mode %s", name, mode)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// submodulePaths lists the gitlinks (submodules and embedded repos) in
// commit sha's tree. Their content is not in the snapshot.
func submodulePaths(ctx context.Context, repoPath, sha string) ([]string, error) {
	listing, err := runGit(ctx, "--git-dir="+repoPath, "ls-tree", "-r", "-z", sha)
	if err != nil {
		return nil, err
	}
	var paths []string
	for rec := range strings.SplitSeq(string(listing), "\x00") {
		if meta, name, ok := strings.Cut(rec, "\t"); ok && strings.HasPrefix(meta, "160000 ") {
			paths = append(paths, name)
		}
	}
	return paths, nil
}

// maxSymlinkTarget bounds a symlink's target, as PATH_MAX does on Linux.
const maxSymlinkTarget = 4096

// catFile reads blobs through one `git cat-file --batch`: write an object
// name, read its header, then its content and a newline.
type catFile struct {
	cmd     *exec.Cmd
	in      io.WriteCloser
	out     *bufio.Reader
	stderr  bytes.Buffer
	content *io.LimitedReader // the open blob's unread content
}

func startCatFile(ctx context.Context, repoPath string) (*catFile, error) {
	c := &catFile{cmd: exec.CommandContext(ctx, "git", "--git-dir="+repoPath, "cat-file", "--batch")}
	c.cmd.Stderr = &c.stderr
	var err error
	if c.in, err = c.cmd.StdinPipe(); err != nil {
		return nil, err
	}
	out, err := c.cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	c.out = bufio.NewReader(out)
	if err := c.cmd.Start(); err != nil {
		return nil, err
	}
	return c, nil
}

// open asks for blob obj and returns its size; its content is then in
// c.content until close.
func (c *catFile) open(obj string) (int64, error) {
	if _, err := fmt.Fprintf(c.in, "%s\n", obj); err != nil {
		return 0, c.failed(err)
	}
	line, err := c.out.ReadString('\n')
	if err != nil {
		return 0, c.failed(err)
	}
	f := strings.Fields(line) // object, type, size; or object, "missing"
	if len(f) != 3 || f[1] != "blob" {
		return 0, fmt.Errorf("git cat-file %s: %s", obj, strings.TrimSpace(line))
	}
	size, err := strconv.ParseInt(f[2], 10, 64)
	if err != nil || size < 0 {
		return 0, fmt.Errorf("git cat-file %s: bad size in %q", obj, strings.TrimSpace(line))
	}
	c.content = &io.LimitedReader{R: c.out, N: size}
	return size, nil
}

// close skips whatever is left of the open blob and the newline after it.
func (c *catFile) close() error {
	if _, err := io.Copy(io.Discard, c.content); err != nil {
		return c.failed(err)
	}
	if b, err := c.out.ReadByte(); err != nil || b != '\n' {
		return c.failed(fmt.Errorf("blob not followed by a newline (%v)", err))
	}
	return nil
}

func (c *catFile) readSymlink(obj string) (string, error) {
	size, err := c.open(obj)
	if err != nil {
		return "", err
	}
	if size > maxSymlinkTarget {
		return "", fmt.Errorf("snapshot symlink object %s has a %d-byte target, over %d", obj, size, maxSymlinkTarget)
	}
	target, err := io.ReadAll(c.content)
	if err != nil {
		return "", c.failed(err)
	}
	return string(target), c.close()
}

// finish ends cat-file and reports whether it exited cleanly.
func (c *catFile) finish() error {
	c.in.Close()
	if err := c.cmd.Wait(); err != nil {
		return fmt.Errorf("git cat-file: %w: %s", err, strings.TrimSpace(c.stderr.String()))
	}
	return nil
}

// abandon reaps cat-file after a failed extraction, once the caller has
// cancelled its context: git may be blocked writing a blob nobody will read.
func (c *catFile) abandon() {
	c.in.Close()
	_ = c.cmd.Wait()
}

func (c *catFile) failed(err error) error {
	return fmt.Errorf("git cat-file: %w: %s", err, strings.TrimSpace(c.stderr.String()))
}

// untar extracts a tar stream with the same rules as a snapshot's tree; it
// is how the extraction rules are tested against streams git itself would
// never produce.
func untar(r io.Reader, dir string, limits workspaceLimits) error {
	x, err := newExtractor(dir, limits)
	if err != nil {
		return err
	}
	defer x.close()
	tr := tar.NewReader(r)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read snapshot archive: %w", err)
		}
		if h.Typeflag == tar.TypeXGlobalHeader {
			continue
		}
		if err := x.add(h, tr); err != nil {
			return err
		}
	}
}

// extractor writes directories, regular files and symlinks as git stores
// them, within limits. It never follows a symlink: an entry is written only
// beneath a directory this same extraction created (or dir itself), so a
// symlink or file planted earlier can never be a parent. A clean git tree
// cannot hold both a symlink and a path beneath it, but a client can push a
// tree that does. Symlink targets are written as they are; they are resolved
// inside the sandbox, never on the host. Entries are created through an
// os.Root, so even a mistake here cannot leave dir.
type extractor struct {
	root     *os.Root
	limits   workspaceLimits
	madeDirs map[string]bool
	seen     map[string]bool
	total    int64
	entries  int
}

func newExtractor(dir string, limits workspaceLimits) (*extractor, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	return &extractor{root: root, limits: limits, madeDirs: map[string]bool{".": true}, seen: map[string]bool{}}, nil
}

func (x *extractor) close() { x.root.Close() }

// add creates the entry h describes (a directory's name ends in "/"),
// reading a regular file's h.Size bytes from content.
func (x *extractor) add(h *tar.Header, content io.Reader) error {
	name := strings.TrimSuffix(h.Name, "/")
	if name == "" || path.IsAbs(name) || path.Clean(name) != name || name == ".." || strings.HasPrefix(name, "../") {
		return fmt.Errorf("snapshot entry %q is not a path inside the workspace", h.Name)
	}
	// The workspace's own .git is made after extraction (InitWorkspaceRepo).
	// Git cannot store such a path, so a snapshot holding one is not a
	// snapshot a client's git made.
	if slices.ContainsFunc(strings.Split(name, "/"), func(c string) bool { return strings.EqualFold(c, ".git") }) {
		return fmt.Errorf("snapshot entry %q is or is under a path named .git, which git does not store", h.Name)
	}
	if x.seen[name] {
		return fmt.Errorf("snapshot entry %q appears twice", h.Name)
	}
	x.seen[name] = true
	if !x.madeDirs[path.Dir(name)] {
		return fmt.Errorf("snapshot entry %q is not inside a directory of the snapshot (its parent is a symlink, a file, or missing)", h.Name)
	}
	if x.entries++; x.entries > x.limits.entries {
		return &clientError{fmt.Sprintf("snapshot has more than %d entries, the runner's limit", x.limits.entries)}
	}
	var err error
	switch h.Typeflag {
	case tar.TypeDir:
		if err = x.root.Mkdir(name, 0o755); err == nil {
			x.madeDirs[name] = true
		}
	case tar.TypeReg:
		if h.Size < 0 || h.Size > x.limits.bytes-x.total {
			return &clientError{fmt.Sprintf("snapshot is larger than %d bytes, the runner's limit", x.limits.bytes)}
		}
		x.total += h.Size
		mode := os.FileMode(0o644)
		if h.Mode&0o100 != 0 {
			mode = 0o755
		}
		err = writeNewFile(x.root, name, io.LimitReader(content, h.Size), mode)
	case tar.TypeSymlink:
		err = x.root.Symlink(h.Linkname, name)
	default:
		return fmt.Errorf("snapshot entry %q has unsupported type %q", h.Name, h.Typeflag)
	}
	return err
}

// writeNewFile creates name under root, which must not exist, with content
// from r.
func writeNewFile(root *os.Root, name string, r io.Reader, mode fs.FileMode) error {
	f, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, r); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}
