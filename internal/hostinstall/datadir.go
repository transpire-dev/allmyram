// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package hostinstall

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// dataDirMarker is the file install leaves in a data directory other than
// /var/lib/allmyram: with it, a later install knows the directory is its own
// and not one that merely holds files.
const dataDirMarker = ".allmyram-data-dir"

// CheckDataDir refuses a data directory install must not use, before install
// changes anything. It looks at the filesystem: the directory is made only
// if it is missing, so one that exists must be a real directory that is
// empty (a fresh mount's lost+found aside) or that an earlier install made,
// which carries its marker. Anything else may hold files that are not
// allmyram's, and install gives its own subdirectories there a new owner and
// mode.
func CheckDataDir(dir string) error {
	if dir == libDir {
		return nil
	}
	st, err := os.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("data directory %s: %w", dir, err)
	}
	if st.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("data directory %s is a symlink; name the real directory", dir)
	}
	if !st.IsDir() {
		return fmt.Errorf("data directory %s is not a directory", dir)
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("data directory %s: %w", dir, err)
	}
	if hasDataDirMarker(dir) {
		return nil
	}
	for _, e := range entries {
		if e.Name() != "lost+found" {
			return fmt.Errorf("data directory %s is not empty and was not made by allmyram install, which gives the directories it makes inside it (staging, warden, runner) their own owners and modes; "+
				"name an empty directory, such as a new dataset's mount point", dir)
		}
	}
	return nil
}

// hasDataDirMarker reports whether dir holds the regular file install leaves
// in a data directory it has used. Anything else with that name, a directory
// or a FIFO, is not one.
func hasDataDirMarker(dir string) bool {
	st, err := os.Lstat(filepath.Join(dir, dataDirMarker))
	return err == nil && st.Mode().IsRegular()
}
