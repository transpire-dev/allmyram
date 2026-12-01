// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

//go:build !linux

package runner

import (
	"os"

	"golang.org/x/sys/unix"
)

// restoreDirAccess is restore_linux.go's for systems without O_PATH, such as
// macOS: it works by path with calls that don't follow a final symlink. A Mac
// runner has no workspace root (its running workspaces are on the VM's own
// disk), so it never calls this; the runner's tests do, on a Mac.
func restoreDirAccess(path string, gid uint32) (bool, error) {
	var st unix.Stat_t
	if err := unix.Lstat(path, &st); err != nil {
		return false, &os.PathError{Op: "stat", Path: path, Err: err}
	}
	if st.Mode&unix.S_IFMT != unix.S_IFDIR {
		return false, &os.PathError{Op: "stat", Path: path, Err: unix.ENOTDIR}
	}
	changed := false
	if st.Gid != gid {
		if err := unix.Lchown(path, -1, int(gid)); err != nil {
			return false, &os.PathError{Op: "chown", Path: path, Err: err}
		}
		changed = true
	}
	if uint32(st.Mode)&0o7777 != workspaceDirMode || changed {
		if err := unix.Fchmodat(unix.AT_FDCWD, path, workspaceDirMode, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			return changed, &os.PathError{Op: "chmod", Path: path, Err: err}
		}
		changed = true
	}
	return changed, nil
}
