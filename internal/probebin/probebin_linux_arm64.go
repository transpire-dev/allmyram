// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

//go:build linux && arm64

package probebin

import "embed"

// files is internal/probebin/linux-arm64: its README, plus allmyram-probe
// after `just build-linux-arm64`.
//
//go:embed linux-arm64
var files embed.FS

const dir = "linux-arm64"
