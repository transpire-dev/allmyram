// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	"allmyram.org/internal/hoard"
)

// runWatch prints the hoard's events as JSON lines until interrupted or its
// output closes.
func runWatch(args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("watch", "to print the hoard as it changes, as JSON lines: one event a line; the snapshot, runner and run events each carry a whole health, runner or run object, so a viewer keeps its picture current without asking again. It never prompts, holds one stream to the sink, and keeps trying while the sink cannot be reached. It runs until interrupted or its output closes.", stderr)
	configPath := configFlag(fs)
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	h, err := openHoard(*configPath)
	if err != nil {
		fmt.Fprintf(stderr, "allmyram watch: %v\n", err)
		return 1
	}
	// With SIGPIPE caught, a write to a closed stdout returns EPIPE where
	// it would otherwise end the process.
	pipe := make(chan os.Signal, 1)
	signal.Notify(pipe, syscall.SIGPIPE)
	defer signal.Stop(pipe)
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	return watchUntil(ctx, h, stdout, stderr)
}

// watchUntil prints h's events to stdout until ctx ends or stdout closes
// (both exit 0), or stdout fails or h's files cannot be read (exit 1).
func watchUntil(ctx context.Context, h *hoard.Hoard, stdout, stderr io.Writer) int {
	var writeErr error
	out := interruptibleOut(ctx, watchPrinter(stdout), watchWriteGrace, &writeErr)
	err := h.Watch(ctx, out, stderr)
	switch {
	case ctx.Err() != nil, errors.Is(writeErr, syscall.EPIPE), errors.Is(writeErr, io.ErrClosedPipe):
		return 0
	case writeErr != nil:
		fmt.Fprintf(stderr, "allmyram watch: could not write the output: %v\n", writeErr)
		return 1
	case err != nil:
		fmt.Fprintf(stderr, "allmyram watch: %v\n", err)
		return 1
	}
	return 0
}

// watchPrinter writes each event to w as one compact JSON object and a
// newline, in a single Write so a reader never sees half a line.
func watchPrinter(w io.Writer) func(hoard.Event) error {
	return func(e hoard.Event) error {
		b, err := json.Marshal(e)
		if err != nil {
			return err
		}
		_, err = w.Write(append(b, '\n'))
		return err
	}
}

// watchWriteGrace is how long an interrupted watch waits for the line it is
// writing, so a reader that is reading gets the line whole.
const watchWriteGrace = time.Second

// interruptibleOut is an out function for hoard.Watch that returns when ctx
// ends, which Watch needs, since a write to a stdout nobody reads can block
// for good. The write runs on its own goroutine. When ctx ends mid-write, out
// waits up to grace for it, then abandons it; the process is ending. A
// failed write is saved in *writeErr.
func interruptibleOut(ctx context.Context, write func(hoard.Event) error, grace time.Duration, writeErr *error) func(hoard.Event) error {
	return func(e hoard.Event) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		done := make(chan error, 1)
		go func() { done <- write(e) }()
		select {
		case err := <-done:
			*writeErr = err
			return err
		case <-ctx.Done():
			t := time.NewTimer(grace)
			defer t.Stop()
			select {
			case <-done:
			case <-t.C:
			}
			return ctx.Err()
		}
	}
}
