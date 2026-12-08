// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

//go:build !(linux && (amd64 || arm64))

package probebin

import "embed"

// files is empty here: only a Linux warden mounts the probe.
var files embed.FS

const dir = "."
