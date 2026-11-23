package main

import (
	"io"

	"allmyram/internal/client"
)

// runGitSSH is git's ssh during `allmyram run`, which sets GIT_SSH_COMMAND to
// "<this executable> git-ssh". It runs git's command on the runner that run
// names in ALLMYRAM_RUNNER and exits with its status, or 255 when it could
// not run it.
func runGitSSH(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	return client.GitSSH(args, stdin, stdout, stderr)
}
