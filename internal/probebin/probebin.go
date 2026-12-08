// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

// Package probebin carries allmyram-probe inside the warden. The probe runs
// in every job's container, so it is built for the warden's own architecture
// and embedded in the same build: it can never be a different version from
// the warden that runs it, and a host needs nothing downloaded or installed
// for it. go:embed reaches only files at or below its package's directory,
// hence this package.
package probebin

import (
	"bytes"
	"debug/buildinfo"
	"fmt"
	"runtime/debug"
)

// Binary is the probe program built for this warden's architecture, or nil
// when the warden was built without one (a plain `go build` in a tree where
// `just build-linux` never ran). A probe left in the tree by an earlier
// build, from other source than this warden, is an error: the probe must be
// the warden's own version.
func Binary() ([]byte, error) {
	b, err := files.ReadFile(dir + "/allmyram-probe")
	if err != nil {
		return nil, nil
	}
	if own, ok := debug.ReadBuildInfo(); ok {
		theirs, err := buildinfo.Read(bytes.NewReader(b))
		if err != nil {
			return nil, fmt.Errorf("probebin: the embedded probe has no build information: %w", err)
		}
		if err := sameBuild(own, theirs); err != nil {
			return nil, err
		}
	}
	return b, nil
}

// sameBuild checks that the warden and the probe were built from the same
// commit, both clean or both modified. A warden with no commit to compare,
// as a test binary, takes any probe; otherwise the probe must name it.
func sameBuild(warden, probe *debug.BuildInfo) error {
	rev, modified := vcs(warden)
	if rev == "" {
		return nil
	}
	if probeRev, probeModified := vcs(probe); probeRev != rev || probeModified != modified {
		return fmt.Errorf("probebin: the embedded probe was built from commit %q (modified %q), but this warden from %q (modified %q); rebuild with just build-linux",
			probeRev, probeModified, rev, modified)
	}
	return nil
}

func vcs(bi *debug.BuildInfo) (revision, modified string) {
	for _, s := range bi.Settings {
		switch s.Key {
		case "vcs.revision":
			revision = s.Value
		case "vcs.modified":
			modified = s.Value
		}
	}
	return revision, modified
}
