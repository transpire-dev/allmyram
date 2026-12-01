// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package runner

import (
	"bytes"
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

// canReflink reports whether the filesystem holding dir clones files: it
// clones a flushed 64 KiB file between two temporary files in dir with
// FICLONE, which fails rather than copying. Both files are removed.
func canReflink(dir string) bool {
	src, err := os.CreateTemp(dir, ".reflink-src-*")
	if err != nil {
		return false
	}
	defer os.Remove(src.Name())
	defer src.Close()
	if _, err := src.Write(bytes.Repeat([]byte{0x5a}, 64<<10)); err != nil {
		return false
	}
	if err := src.Sync(); err != nil {
		return false
	}
	dst, err := os.CreateTemp(dir, ".reflink-dst-*")
	if err != nil {
		return false
	}
	defer os.Remove(dst.Name())
	defer dst.Close()
	return unix.IoctlFileClone(int(dst.Fd()), int(src.Fd())) == nil
}

// syncfs flushes the filesystem holding dir to disk.
func syncfs(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := unix.Syncfs(int(f.Fd())); err != nil {
		return &os.PathError{Op: "syncfs", Path: dir, Err: err}
	}
	return nil
}

// fsTypeName names the type of the filesystem holding dir, for the log.
func fsTypeName(dir string) string {
	var st unix.Statfs_t
	if err := unix.Statfs(dir, &st); err != nil {
		return "unknown"
	}
	switch uint32(st.Type) {
	case unix.EXT4_SUPER_MAGIC:
		return "ext4"
	case unix.XFS_SUPER_MAGIC:
		return "xfs"
	case unix.BTRFS_SUPER_MAGIC:
		return "btrfs"
	case zfsSuperMagic:
		return "zfs"
	case unix.TMPFS_MAGIC:
		return "tmpfs"
	case unix.OVERLAYFS_SUPER_MAGIC:
		return "overlayfs"
	case unix.NFS_SUPER_MAGIC:
		return "nfs"
	case unix.FUSE_SUPER_MAGIC:
		return "fuse"
	case unix.V9FS_MAGIC:
		return "9p"
	}
	return fmt.Sprintf("type 0x%x", uint32(st.Type))
}

// zfsSuperMagic is OpenZFS's statfs type, which x/sys/unix doesn't name.
const zfsSuperMagic = 0x2fc12fc1
