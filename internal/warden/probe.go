// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package warden

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/google/renameio/v2"
)

const (
	// ProbeMount is where the job's container sees the probe: a single
	// read-only file, so a job can see it and what it is called. The warden
	// runs it there (see Probe).
	ProbeMount = "/.allmyram-probe"
	// probeName is the probe's file in the workspace root, which only the
	// warden can write: a job's uid and the runner can't swap it.
	probeName = ".allmyram-probe"
)

// ProbeFile is the host file mounted at ProbeMount.
func ProbeFile(workspaceRoot string) string { return filepath.Join(workspaceRoot, probeName) }

// installProbe puts binary in the workspace root as the probe, replacing any
// earlier one atomically (a running job keeps the old inode mounted). With no
// binary, a build without a probe, it removes an older build's: the probe
// must always be the warden's own version.
func installProbe(workspaceRoot string, binary []byte) error {
	if len(binary) == 0 {
		if err := os.Remove(ProbeFile(workspaceRoot)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("warden: remove old probe: %w", err)
		}
		return nil
	}
	// Not renameio.WriteFile: it gives the new file an old one's permissions,
	// and every job's uid must read and run this one, whatever the umask.
	f, err := renameio.NewPendingFile(ProbeFile(workspaceRoot),
		renameio.WithTempDir(workspaceRoot), renameio.WithStaticPermissions(0o755))
	if err != nil {
		return fmt.Errorf("warden: install probe: %w", err)
	}
	defer f.Cleanup()
	if _, err := f.Write(binary); err != nil {
		return fmt.Errorf("warden: install probe: %w", err)
	}
	if err := f.CloseAtomicallyReplace(); err != nil {
		return fmt.Errorf("warden: install probe: %w", err)
	}
	return nil
}

// checkProbeFile returns the probe file in workspaceRoot, resolved as
// checkWorkspace resolves the workspace, or "" if the warden has none (a
// build without a probe). A probe file that is not a regular file is an
// error.
func checkProbeFile(workspaceRoot string) (string, error) {
	root, err := filepath.EvalSymlinks(workspaceRoot)
	if err != nil {
		return "", fmt.Errorf("podspec: workspace root: %w", err)
	}
	probe := ProbeFile(root)
	fi, err := os.Lstat(probe)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("podspec: probe file: %w", err)
	}
	if !fi.Mode().IsRegular() {
		return "", fmt.Errorf("podspec: probe file %q is not a regular file (mode %v)", probe, fi.Mode().Type())
	}
	return probe, nil
}
