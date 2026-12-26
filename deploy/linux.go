// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package deploy

import "embed"

// Linux holds the templates of every config file and unit a Linux host or the
// Mac VM image runs (deploy/linux), as Go text/template files.
// internal/hostrender fills them in.
//
//go:embed linux/*.service linux/*.slice linux/*.toml linux/*.conflist linux/*.nft linux/*.json linux/*.rules linux/allmyram-cni.conf linux/*-data-dir.conf linux/allmyram-containerd-egress-proxy.conf linux/allmyram-slice-yield.conf
var Linux embed.FS
