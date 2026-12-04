// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package hostinstall

import (
	"os"
	"path/filepath"
	"strings"

	"allmyram.org/internal/components"
	"allmyram.org/internal/version"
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

// binDirsInUse is those of dirs that hold the executable of a running
// process, given the targets of /proc/PID/exe. A file replaced or removed
// since it started reads "<path> (deleted)", and still counts.
func binDirsInUse(dirs, exes []string) map[string]bool {
	busy := map[string]bool{}
	for _, exe := range exes {
		exe = strings.TrimSuffix(exe, " (deleted)")
		for _, d := range dirs {
			if strings.HasPrefix(exe, d+"/") {
				busy[d] = true
			}
		}
	}
	return busy
}

// InstalledVersionLine is the install summary's line naming the allmyram
// version being installed.
func InstalledVersionLine() string {
	return "allmyram " + version.Version()
}
