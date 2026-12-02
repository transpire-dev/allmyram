// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

//go:build linux && arm64 && !nohostpayload

package deploy

import "embed"

// HostPayload is deploy/hostpayload/linux-arm64: its README, plus
// payload.tar.zst after `just build-linux-arm64`. The Mac runner's VM builds with the
// nohostpayload tag because its image has these components baked in.
//
//go:embed hostpayload/linux-arm64
var HostPayload embed.FS
