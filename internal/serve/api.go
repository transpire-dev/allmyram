// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

// Package serve is `allmyram serve`: the hoard's JSON over HTTP on loopback,
// for the Mac app and later viewers. docs/reference/serve-api.md is the
// contract; every shape it serves beyond the small ones here is one of
// internal/hoard's.
package serve

import (
	"context"
	"io"

	"allmyram.org/internal/hoard"
	"allmyram.org/internal/laptopdir"
)

// Ready is the one line serve prints on stdout once it is listening.
type Ready struct {
	Listen  string `json:"listen"`  // the address it listens on, as host:port
	Token   string `json:"token"`   // every request's Allmyram-Token: 32 random bytes, base64url
	Version string `json:"version"` // this binary's version
}

// ErrorBody is the body of every HTTP error answer, 4xx and 5xx.
type ErrorBody struct {
	Error string `json:"error"` // why, in words for a person
	// DayKeyProblem names what is wrong with the laptop's day key when only
	// a new day key mends it, as hoard.SinkStatus's does. Left out otherwise.
	DayKeyProblem laptopdir.DayKeyProblem `json:"day_key_problem,omitempty"`
}

// RunAnswer is GET /v1/runs/ID.
type RunAnswer struct {
	Run  hoard.Run        `json:"run"`
	Sink hoard.SinkStatus `json:"sink"`
}

// OutputAnswer is GET /v1/runs/ID/output: the sink's output rows without
// their more field, and more.
type OutputAnswer = hoard.Output

// CancelAnswer is POST /v1/runs/ID/cancel when the runner took it.
type CancelAnswer struct {
	Cancelled bool `json:"cancelled"`
}

// Backend is everything serve answers from. *hoard.Hoard is the real one.
// A fake Backend tests only the HTTP layer's own rules (the token, Host and
// Origin checks, parameters, statuses); the answers themselves are tested
// with a real *hoard.Hoard.
type Backend interface {
	// Health is GET /v1/hoard.
	Health(ctx context.Context) (hoard.Health, error)
	// Runs is GET /v1/runs.
	Runs(ctx context.Context, f hoard.RunsFilter) hoard.RunList
	// Run is GET /v1/runs/ID: hoard.ErrNoSuchRun is 404, hoard.ErrLaptopFiles
	// 500.
	Run(ctx context.Context, id string) (hoard.Run, hoard.SinkStatus, error)
	// Output is GET /v1/runs/ID/output.
	Output(ctx context.Context, id string, stdout, stderr int64) (hoard.Output, error)
	// Cancel is POST /v1/runs/ID/cancel.
	Cancel(ctx context.Context, id string) error
	// Watch feeds GET /v1/events.
	Watch(ctx context.Context, out func(hoard.Event) error, warn io.Writer) error
}

var _ Backend = (*hoard.Hoard)(nil)
