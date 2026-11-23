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
	"path/filepath"
	"strings"
)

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
	if err := extractSnapshot(ctx, repoPath, sha, dir); err != nil {
		os.RemoveAll(dir)
		return "", err
	}
	return dir, nil
}

// extractSnapshot writes the tree of commit sha into dir, using git archive
// and an in-process tar reader.
func extractSnapshot(ctx context.Context, repoPath, sha, dir string) error {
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
	extractErr := untar(out, dir)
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

// untar extracts directories, regular files and symlinks as git stores them.
// Symlink targets are written as they are: they are resolved inside the
// sandbox, never followed on the host, and a git tree cannot hold both a
// symlink and a path beneath it. Entry names must stay inside dir.
func untar(r io.Reader, dir string) error {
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
		target := filepath.Join(dir, filepath.FromSlash(name))
		switch h.Typeflag {
		case tar.TypeDir:
			err = os.Mkdir(target, 0o755)
		case tar.TypeReg:
			mode := os.FileMode(0o644)
			if h.Mode&0o100 != 0 {
				mode = 0o755
			}
			err = writeNewFile(target, tr, mode)
		case tar.TypeSymlink:
			err = os.Symlink(h.Linkname, target)
		default:
			return fmt.Errorf("snapshot entry %q has unsupported type %q", h.Name, h.Typeflag)
		}
		if err != nil {
			return err
		}
	}
}

// writeNewFile creates path, which must not exist, with content from r.
func writeNewFile(path string, r io.Reader, mode fs.FileMode) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, r); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}
