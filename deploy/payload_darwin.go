// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package deploy

import "embed"

// Payload is deploy/payload, which `just build-darwin` fills with the
// gzipped linux/arm64 builds payload/linux-arm64/allmyram.gz and
// payload/linux-arm64/allmyram-warden.gz. Without that build it holds only
// its README. Only a Mac runs a VM, so only darwin builds embed it: a Linux
// binary built after build-darwin would otherwise carry them for nothing.
//
//go:embed payload
var Payload embed.FS
