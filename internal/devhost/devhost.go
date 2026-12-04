// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

// Package devhost names what deploy/linux/dev-host.sh sets up on a
// development host, for the integration tests that run there (just
// test-linux). Nothing in a release uses it.
package devhost

import "allmyram.org/internal/hostrender"

const (
	// CRISocket is allmyram's own containerd's socket. dev-host.sh puts the
	// developer in its group, allmyram-warden, which is root-equivalent.
	CRISocket = hostrender.ContainerdSocket
	// Root holds the tests' staging, workspaces and logs directories,
	// owned by the developer.
	Root = "/var/lib/allmyram-dev"
	// Setup is what to run when any of these is missing.
	Setup = "sudo bash deploy/linux/dev-host.sh on the test host (after allmyram-warden install)"
)
