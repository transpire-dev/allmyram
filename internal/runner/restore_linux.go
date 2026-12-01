// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package runner

import (
	"os"
	"strconv"

	"golang.org/x/sys/unix"
)

// restoreDirAccess gives the directory at path the group gid and the mode
// workspaceDirMode, reporting whether it changed either. It opens path with
// O_PATH, which needs no permission on the directory itself (a job may
// have made it mode 000) and, with O_NOFOLLOW, never follows a symlink;
// every change then goes through that descriptor.
func restoreDirAccess(path string, gid uint32) (bool, error) {
	fd, err := unix.Open(path, unix.O_PATH|unix.O_NOFOLLOW|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return false, &os.PathError{Op: "open", Path: path, Err: err}
	}
	defer unix.Close(fd)
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return false, &os.PathError{Op: "stat", Path: path, Err: err}
	}
	changed := false
	if st.Gid != gid {
		if err := unix.Fchownat(fd, "", -1, int(gid), unix.AT_EMPTY_PATH); err != nil {
			return false, &os.PathError{Op: "chown", Path: path, Err: err}
		}
		changed = true
	}
	if st.Mode&0o7777 != workspaceDirMode || changed {
		// fchmod refuses an O_PATH descriptor; the descriptor's /proc link
		// names the same inode, and chmod through it follows nothing else.
		if err := unix.Chmod("/proc/self/fd/"+strconv.Itoa(fd), workspaceDirMode); err != nil {
			return changed, &os.PathError{Op: "chmod", Path: path, Err: err}
		}
		changed = true
	}
	return changed, nil
}
