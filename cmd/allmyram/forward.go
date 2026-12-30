// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"syscall"
)

func runForward(args []string, stdout, stderr io.Writer) int {
	fs := newFlagSetWithArgs("forward", "RUN PORT", `to open, on this laptop, a TCP port that a run declared with allmyram run --serve. It waits until the run's server answers on PORT, saying on stderr what it waits for, then prints a URL such as http://localhost:53124 alone on stdout and goes on until the run ends. It listens on the loopback addresses only, 127.0.0.1 and ::1. Only the laptop that submitted the run can forward to it, and the job's server must listen on 0.0.0.0. While it waits, and whenever a connection is made or carries data, the run counts as used and is not stopped for idling.

Ctrl-C or SIGTERM ends the forward, exits 0 and leaves the run going. Exits 1 when the runner refuses or the --local port is taken, 2 for bad usage, 126 when the runner stayed unreachable for 10 minutes, and once the run has ended with the status allmyram attach would: the job's own, or 122 (nothing used a forward for the run's idle length), 123, 124, 125, 126 or 130.`, stderr)
	configPath := configFlag(fs)
	runnerName := runnerFlag(fs)
	localPort := fs.Int("local", 0, "the local `PORT` to listen on (default: a free one)")
	verbose := verboseFlag(fs)
	operands, code, ok := parseFlagsWithArgs(fs, args, 2)
	if !ok {
		return code
	}
	if !requireFlags(fs, stderr, requiredFlag{"runner", *runnerName}) {
		return 2
	}
	port, err := strconv.Atoi(operands[1])
	if err != nil || port < 1 || port > 65535 {
		fmt.Fprintf(stderr, "allmyram forward: %q is not a port number from 1 to 65535\n", operands[1])
		return 2
	}
	if *localPort < 0 || *localPort > 65535 {
		fmt.Fprintf(stderr, "allmyram forward: --local %d is not a port number from 0 to 65535\n", *localPort)
		return 2
	}
	c, err := loadClient(*configPath, *runnerName, *verbose, stdinIsTerminal(), true, stderr)
	if err != nil {
		fmt.Fprintf(stderr, "allmyram forward: %v\n", err)
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// A second signal ends the process at once, should closing down hang.
	context.AfterFunc(ctx, stop)
	return c.Forward(ctx, operands[0], port, *localPort, stdout, stderr)
}
