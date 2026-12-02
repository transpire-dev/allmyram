// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package hostinstall

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// installDir makes path (and any missing parents, root-owned 0755) and sets
// its owner and mode as `install -d -o -g -m` does. The owner comes first:
// chown clears the setgid bit that mode may carry.
func installDir(path string, uid, gid int, mode os.FileMode) error {
	if err := os.MkdirAll(path, 0o755); err != nil {
		return err
	}
	if err := os.Chown(path, uid, gid); err != nil {
		return err
	}
	return os.Chmod(path, mode)
}

// regroupDirs gives every directory directly inside each parent that has group
// from the group to and the setgid bit, as install.sh's `find -type d -group
// -exec chgrp, chmod g+s` did. Lstat never follows a symlink, so nothing
// outside the parents changes.
func regroupDirs(parents []string, from, to int) error {
	for _, parent := range parents {
		entries, err := os.ReadDir(parent)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return err
		}
		for _, e := range entries {
			p := filepath.Join(parent, e.Name())
			st, err := os.Lstat(p)
			if err != nil {
				return err
			}
			sys, ok := st.Sys().(*syscall.Stat_t)
			if !st.IsDir() || !ok || int(sys.Gid) != from {
				continue
			}
			if err := os.Lchown(p, -1, to); err != nil {
				return fmt.Errorf("chgrp %s: %w", p, err)
			}
			if err := os.Chmod(p, st.Mode().Perm()|os.ModeSetgid); err != nil {
				return fmt.Errorf("chmod g+s %s: %w", p, err)
			}
		}
	}
	return nil
}
