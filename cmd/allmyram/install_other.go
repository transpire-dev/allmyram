// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

//go:build !darwin

package main

import (
	"fmt"
	"io"
)

// runInstall exists only on macOS; on Linux a runner or a sink is installed
// by allmyram-warden install.
func runInstall(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fmt.Fprintln(stderr, "allmyram install: installs a runner or a sink on a Mac only; on Linux use allmyram-warden install (--role sink for a sink)")
	return 1
}
