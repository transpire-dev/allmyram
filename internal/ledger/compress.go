// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package ledger

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"allmyram.org/internal/filelock"
	"github.com/google/renameio/v2"
	"github.com/klauspost/compress/zstd"
)

// CompressFinished compresses every plain file of a week before the current
// one. A week that fails does not stop the newer ones; the failures come back
// joined. A missing ledger directory is not an error.
func (l *Ledger) CompressFinished() error {
	if _, err := os.Stat(l.dir); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	unlock, err := filelock.Lock(filepath.Join(l.dir, "compress.lock"))
	if err != nil {
		return err
	}
	defer unlock()

	weeks, err := l.weekNames()
	if err != nil {
		return err
	}
	current := weekOf(weekFile(l.now()))
	var errs []error
	for _, w := range weeks {
		if w >= current {
			break
		}
		if err := l.compressWeek(w); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", w, err))
		}
	}
	return errors.Join(errs...)
}

// compressWeek folds the plain file of week w into its compressed file as a
// new zstd frame after any frames already there, then removes the plain file.
// Readers of concatenated frames see the older lines first.
func (l *Ledger) compressWeek(w string) error {
	plain := filepath.Join(l.dir, w+plainSuffix)
	src, err := os.Open(plain)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer src.Close()

	// The pending file is made in a subdirectory, on the same filesystem, so
	// nothing short-lived appears in the ledger directory itself: on macOS a
	// watch of the directory (watch) holds a descriptor for each file in it,
	// and can keep one for a file removed as soon as it was made. The
	// directory also spares renameio its probe for a same-filesystem
	// temporary directory, a file it would make and remove there.
	tmp := filepath.Join(l.dir, "tmp")
	if err := os.MkdirAll(tmp, 0o700); err != nil {
		return err
	}
	dst := filepath.Join(l.dir, w+compressedSuffix)
	out, err := renameio.NewPendingFile(dst, renameio.WithPermissions(0o600), renameio.WithTempDir(tmp))
	if err != nil {
		return err
	}
	defer out.Cleanup()
	if err := copyExisting(out, dst); err != nil {
		return err
	}
	zw, err := zstd.NewWriter(out)
	if err != nil {
		return err
	}
	if _, err := io.Copy(zw, src); err != nil {
		zw.Close()
		return err
	}
	if err := zw.Close(); err != nil {
		return err
	}
	if err := out.CloseAtomicallyReplace(); err != nil {
		return err
	}
	// A crash between publishing the compressed file and this removal leaves
	// the plain file, so the next compression appends that week's lines again.
	// The ledger is a best-effort record and accepts the duplicates.
	return os.Remove(plain)
}

// copyExisting writes the bytes of the file at path to w. A missing file adds
// nothing.
func copyExisting(w io.Writer, path string) error {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = io.Copy(w, f)
	return err
}
