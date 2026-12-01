// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

//go:build !darwin

package deploy

import "embed"

// Payload is empty off darwin; see payload_darwin.go.
var Payload embed.FS
