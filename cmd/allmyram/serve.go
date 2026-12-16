// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"allmyram.org/internal/serve"
	"allmyram.org/internal/version"
)

// runServe answers the hoard's questions over HTTP on loopback until its
// stdin reaches end of file or it is interrupted. See
// docs/reference/serve-api.md.
func runServe(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := newFlagSet("serve", "to answer the hoard's questions over HTTP on loopback, for the Mac app or another viewer that starts it: the health, the runs, one run, its output, cancel, and the hoard's events over a WebSocket, as docs/reference/serve-api.md describes. Once listening it prints one JSON line on stdout with the address and a token every request must carry, and nothing more there; warnings go to stderr. It exits when its stdin reaches end of file, so a viewer gives it a pipe, or when interrupted. It never prompts: a request that would need the day key renewed is answered with the words the command line gives.", stderr)
	configPath := configFlag(fs)
	listen := fs.String("listen", "127.0.0.1:0", "the loopback address to listen on; port 0 lets the system pick one")
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	ln, err := serve.Listen(*listen)
	if err != nil {
		fmt.Fprintf(stderr, "allmyram serve: %v\n", err)
		if errors.Is(err, serve.ErrNotLoopback) {
			return 2
		}
		return 1
	}
	h, err := openHoard(*configPath)
	if err != nil {
		ln.Close()
		fmt.Fprintf(stderr, "allmyram serve: %v\n", err)
		return 1
	}

	// With SIGPIPE caught, a ready line written to a closed stdout is an
	// error Serve returns, where it would otherwise end the process.
	pipe := make(chan os.Signal, 1)
	signal.Notify(pipe, syscall.SIGPIPE)
	defer signal.Stop(pipe)
	signals, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	// The viewer that started serve holds its stdin open; when the viewer
	// ends, however it ends, the pipe closes and serve stops. Whatever comes
	// on stdin is ignored. A read that fails is taken as the same end. The
	// signals stay caught until serve returns, so one sent while it stops
	// does not end it with another status.
	ctx, stdinClosed := context.WithCancel(signals)
	defer stdinClosed()
	go func() {
		io.Copy(io.Discard, stdin)
		stdinClosed()
	}()

	if err := serve.New(h, version.Version(), stderr).Serve(ctx, ln, stdout); err != nil {
		fmt.Fprintf(stderr, "allmyram serve: %v\n", err)
		return 1
	}
	return 0
}
