// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

//go:build !darwin

package main

import (
	"fmt"
	"io"
)

// runInstall exists only on macOS; a Linux runner is installed by
// allmyram-warden install.
func runInstall(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fmt.Fprintln(stderr, "allmyram install: installs a runner on an Apple-silicon Mac only; on Linux use allmyram-warden install")
	return 1
}
