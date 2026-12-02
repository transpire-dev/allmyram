// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"io"

	"allmyram.org/internal/client"
)

// runGitSSH is git's ssh during `allmyram run`, which sets GIT_SSH_COMMAND to
// "<this executable> git-ssh". It runs git's command on the runner that run
// names in ALLMYRAM_RUNNER and exits with its status, or 255 when it could
// not run it. It never renews the day key early: git gives it pipes, not a
// terminal, and `run` already decided about renewal when it started.
func runGitSSH(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	return client.GitSSH(args, stdin, stdout, stderr, func(configPath string) (client.Options, error) {
		return clientOptions(configPath, false, stderr)
	})
}
