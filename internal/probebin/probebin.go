// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

// Package probebin carries allmyram-probe inside the warden. The probe runs
// in every job's container, so it is built for the warden's own architecture
// and embedded in the same build: it can never be a different version from
// the warden that runs it, and a host needs nothing downloaded or installed
// for it. go:embed reaches only files at or below its package's directory,
// hence this package.
package probebin

// Binary is the probe program built for this warden's architecture, or nil
// when the warden was built without one (a plain `go build`; `just
// build-linux` builds the probe first).
func Binary() []byte {
	b, err := files.ReadFile(dir + "/allmyram-probe")
	if err != nil {
		return nil
	}
	return b
}
