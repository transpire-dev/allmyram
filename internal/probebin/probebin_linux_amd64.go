// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

//go:build linux && amd64

package probebin

import "embed"

// files is internal/probebin/linux-amd64: its README, plus allmyram-probe
// after `just build-linux`.
//
//go:embed linux-amd64
var files embed.FS

const dir = "linux-amd64"
