package runner

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"strings"
)

// workspaceLimits bounds what one snapshot may extract to.
type workspaceLimits struct {
	bytes   int64 // sum of the regular files' sizes
	entries int   // files, directories and symlinks
}

// limitError reports a snapshot over a workspace limit. Its text is safe to
// show a client.
type limitError struct{ msg string }

func (e *limitError) Error() string { return e.msg }

// prepareWorkspace extracts the snapshot sha from the bare repo at repoPath
// into <StagingRoot>/<runID> and returns that directory. On failure it leaves
// nothing behind.
func (r *Runner) prepareWorkspace(ctx context.Context, repoPath, sha, runID string) (string, error) {
	dir := r.stagingDir(runID)
	if err := os.Mkdir(dir, 0o770); err != nil {
		return "", err
	}
	// The helper, in this directory's group, renames it into its workspace
	// root, and moving a directory to a new parent needs write permission on
	// the directory itself. Mkdir's mode can't carry setgid, so set it here.
	if err := os.Chmod(dir, os.ModeSetgid|0o770); err != nil {
		os.RemoveAll(dir)
		return "", err
	}
	limits := workspaceLimits{bytes: r.cfg.MaxWorkspaceBytes, entries: r.cfg.MaxWorkspaceEntries}
	if err := extractSnapshot(ctx, repoPath, sha, dir, limits); err != nil {
		os.RemoveAll(dir)
		return "", err
	}
	return dir, nil
}

// extractSnapshot writes the tree of commit sha into dir, using git archive
// and an in-process tar reader.
func extractSnapshot(ctx context.Context, repoPath, sha, dir string, limits workspaceLimits) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "--git-dir="+repoPath, "archive", "--format=tar", sha)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	extractErr := untar(out, dir, limits)
	if extractErr != nil {
		cancel() // stop git rather than wait for it to finish writing
	}
	waitErr := cmd.Wait()
	if extractErr != nil {
		return extractErr
	}
	if waitErr != nil {
		return fmt.Errorf("git archive %s: %w: %s", sha, waitErr, strings.TrimSpace(stderr.String()))
	}
	return nil
}

// untar extracts directories, regular files and symlinks as git stores them,
// within limits. It never follows a symlink: an entry is written only beneath
// a directory this same extraction created (or dir itself), so a symlink or
// file the stream planted earlier can never be a parent. A clean git tree
// cannot hold both a symlink and a path beneath it, but a client can push a
// tree that does. Symlink targets are written as they are; they are resolved
// inside the sandbox, never on the host. Entries are created through an
// os.Root, so even a mistake here cannot leave dir.
func untar(r io.Reader, dir string, limits workspaceLimits) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()

	madeDirs := map[string]bool{".": true}
	seen := map[string]bool{}
	var total int64
	entries := 0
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
			continue // git archive's record of the commit ID
		}
		name := strings.TrimSuffix(h.Name, "/")
		if name == "" || path.IsAbs(name) || path.Clean(name) != name || name == ".." || strings.HasPrefix(name, "../") {
			return fmt.Errorf("snapshot entry %q is not a path inside the workspace", h.Name)
		}
		if seen[name] {
			return fmt.Errorf("snapshot entry %q appears twice", h.Name)
		}
		seen[name] = true
		if !madeDirs[path.Dir(name)] {
			return fmt.Errorf("snapshot entry %q is not inside a directory of the snapshot (its parent is a symlink, a file, or missing)", h.Name)
		}
		if entries++; entries > limits.entries {
			return &limitError{fmt.Sprintf("snapshot has more than %d entries, the runner's limit", limits.entries)}
		}
		switch h.Typeflag {
		case tar.TypeDir:
			if err = root.Mkdir(name, 0o755); err == nil {
				madeDirs[name] = true
			}
		case tar.TypeReg:
			if h.Size < 0 || h.Size > limits.bytes-total {
				return &limitError{fmt.Sprintf("snapshot is larger than %d bytes, the runner's limit", limits.bytes)}
			}
			total += h.Size
			mode := os.FileMode(0o644)
			if h.Mode&0o100 != 0 {
				mode = 0o755
			}
			err = writeNewFile(root, name, tr, mode)
		case tar.TypeSymlink:
			err = root.Symlink(h.Linkname, name)
		default:
			return fmt.Errorf("snapshot entry %q has unsupported type %q", h.Name, h.Typeflag)
		}
		if err != nil {
			return err
		}
	}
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
