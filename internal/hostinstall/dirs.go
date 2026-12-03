// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package hostinstall

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

const dirFlags = unix.O_RDONLY | unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC

// openDir opens the directory at the absolute path p one component at a time
// without following a symlink at any step, so a user who owns a directory on
// the way (allmyram-runner owns /var/lib/allmyram/runner) cannot swap in a
// link to /etc that root's chown and chmod would then follow. With create,
// missing components are made root-owned 0755.
func openDir(p string, create bool) (int, error) {
	p = filepath.Clean(p)
	if !filepath.IsAbs(p) {
		return -1, fmt.Errorf("%s is not an absolute path", p)
	}
	fd, err := unix.Open("/", dirFlags, 0)
	if err != nil {
		return -1, err
	}
	for _, comp := range strings.Split(strings.Trim(p, "/"), "/") {
		if comp == "" {
			continue
		}
		next, err := unix.Openat(fd, comp, dirFlags, 0)
		if err == unix.ENOENT && create {
			if err = unix.Mkdirat(fd, comp, 0o755); err == nil || err == unix.EEXIST {
				next, err = unix.Openat(fd, comp, dirFlags, 0)
				if err == nil {
					err = unix.Fchmod(next, 0o755)
				}
			}
		}
		unix.Close(fd)
		if err != nil {
			if err == unix.ELOOP || err == unix.ENOTDIR {
				return -1, fmt.Errorf("%s: %s is not a real directory (a symlink?)", p, comp)
			}
			return -1, fmt.Errorf("%s: %w", p, err)
		}
		fd = next
	}
	return fd, nil
}

// modeBits turns a FileMode into chmod's bits, setgid included.
func modeBits(m os.FileMode) uint32 {
	bits := uint32(m.Perm())
	if m&os.ModeSetgid != 0 {
		bits |= unix.S_ISGID
	}
	return bits
}

// installDir makes path (and any missing parents, root-owned 0755) and sets
// its owner and mode as `install -d -o -g -m` does, refusing a symlink at any
// step. The owner comes first: chown clears the setgid bit that mode may carry.
func installDir(path string, uid, gid int, mode os.FileMode) error {
	fd, err := openDir(path, true)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	if err := unix.Fchown(fd, uid, gid); err != nil {
		return err
	}
	return unix.Fchmod(fd, modeBits(mode))
}
