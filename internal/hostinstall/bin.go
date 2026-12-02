// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package hostinstall

import (
	"os"
	"path/filepath"

	"allmyram.org/internal/components"
)

const (
	libDir    = "/var/lib/allmyram"
	binRoot   = libDir + "/bin"
	fetchUser = "allmyram-fetch"
)

// BinDir is where this build's unpacked binaries live: a directory named for
// the components file it was built from, so a changed pin never mixes with the
// old files, and a running version's directory is not touched by an update.
func BinDir() string {
	return filepath.Join(binRoot, components.ID())
}

// staleBinDirs lists every entry under root except keep: the other versions'
// directories and whatever a crashed install left in temp directories.
func staleBinDirs(root, keep string) ([]string, error) {
	entries, err := os.ReadDir(root)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var stale []string
	for _, e := range entries {
		if p := filepath.Join(root, e.Name()); p != keep {
			stale = append(stale, p)
		}
	}
	return stale, nil
}
