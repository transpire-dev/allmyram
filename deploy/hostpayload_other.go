// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

//go:build !(linux && (amd64 || arm64)) || nohostpayload

package deploy

import "embed"

// HostPayload is empty here; see hostpayload_linux_amd64.go.
var HostPayload embed.FS
