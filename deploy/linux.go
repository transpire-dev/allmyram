// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package deploy

import "embed"

// Linux holds the templates of every config file and unit a Linux host or the
// Mac VM image runs (deploy/linux), as Go text/template files.
// internal/hostrender fills them in. legacy/ holds the containerd 1.7 config
// that install.sh wrote, which the migration compares an existing host's with.
//
//go:embed linux/*.service linux/*.slice linux/*.toml linux/*.conflist linux/*.nft linux/*.json linux/legacy
var Linux embed.FS
