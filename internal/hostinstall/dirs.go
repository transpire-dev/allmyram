// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package hostinstall

import (
	"errors"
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

// regroupDirs gives every directory directly inside each parent that has group
// from the group to and the setgid bit, as install.sh's `find -type d -group
// -exec chgrp, chmod g+s` did. Each directory is opened without following a
// symlink and its group read again from the open descriptor, so the runner,
// who can write the parents, cannot redirect the change.
func regroupDirs(parents []string, from, to int) error {
	for _, parent := range parents {
		if err := regroupIn(parent, from, to); err != nil {
			return err
		}
	}
	return nil
}

func regroupIn(parent string, from, to int) error {
	pfd, err := openDir(parent, false)
	if err != nil {
		if errors.Is(err, unix.ENOENT) {
			return nil
		}
		return err
	}
	defer unix.Close(pfd)
	// ReadDir on the descriptor's path would re-resolve it; read through the fd.
	dup, err := unix.Dup(pfd)
	if err != nil {
		return err
	}
	dir := os.NewFile(uintptr(dup), parent)
	names, err := dir.Readdirnames(-1)
	dir.Close()
	if err != nil {
		return err
	}
	for _, name := range names {
		fd, err := unix.Openat(pfd, name, dirFlags, 0)
		switch err {
		case nil:
		case unix.ENOTDIR, unix.ELOOP, unix.ENOENT:
			continue // not a directory, a symlink, or gone
		default:
			return fmt.Errorf("%s/%s: %w", parent, name, err)
		}
		err = regroupFD(fd, from, to)
		unix.Close(fd)
		if err != nil {
			return fmt.Errorf("%s/%s: %w", parent, name, err)
		}
	}
	return nil
}

func regroupFD(fd, from, to int) error {
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return err
	}
	if int(st.Gid) != from {
		return nil
	}
	if err := unix.Fchown(fd, -1, to); err != nil {
		return err
	}
	return unix.Fchmod(fd, uint32(st.Mode&0o7777)|unix.S_ISGID)
}
