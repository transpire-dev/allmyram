// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

// Package deploy carries the linux/arm64 allmyram and allmyram-warden inside
// the Mac runner's binary (payload_darwin.go), so the binary that Go's linker
// ad-hoc signs (it is not notarized) is what the VM runs. The VM's OS, deploy/linux's units
// included, is its disk image (deploy/vmimage, pinned by internal/vmimage).
// go:embed reaches only files at or below its package's directory, hence
// this package here.
package deploy
