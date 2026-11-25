package runner

import (
	"bytes"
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
