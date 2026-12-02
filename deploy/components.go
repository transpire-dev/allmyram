// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package deploy

import _ "embed"

// Components is components.toml, which pins every third-party binary and VM
// image base allmyram installs. It is embedded on every platform because the
// Linux installer and the Mac runner both read it. internal/components parses
// it.
//
//go:embed components.toml
var Components []byte
