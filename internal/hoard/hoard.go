// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

// Package hoard is the laptop's view of the hoard: what `allmyram runs` and
// `allmyram hoard` compute from the laptop's ledger, its keys and the
// sink's answers. The CLI only parses flags and prints what it returns.
package hoard

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
	"time"

	"allmyram.org/internal/laptopdir"
	"allmyram.org/internal/owner"
	"allmyram.org/internal/runner"
	"allmyram.org/internal/sinkquery"
)

// QuietAfter is how long without a heartbeat makes a runner quiet: more than
// two intervals.
const QuietAfter = 2 * runner.DefaultHeartbeatInterval

// SinkBudget is all the time Runs and Health give the sink, connecting
// included, unless a RunsFilter gives its own.
const SinkBudget = 10 * time.Second

// SinkQueryBudget is all the time one query of `allmyram sink-query`, or
// serve's output and run list, gives the sink, connecting included.
const SinkQueryBudget = 30 * time.Second

// Laptop is what a Hoard reads the laptop's keys and reaches the sink
// through. *owner.Laptop is the real one.
type Laptop interface {
	CurrentSink() (string, error) // "" when the laptop has no sink
	QuerySink(ctx context.Context, req sinkquery.Request) ([]byte, error)
	// Expiries reads the certificates' ends, the runners and the sinks
	// from the laptop's files, with no ssh-agent contact.
	Expiries() (owner.Expiries, error)
	// ClientCertExpires is when the client certificate ends; zero when
	// there is none.
	ClientCertExpires() (time.Time, error)
	// FollowSink follows the sink, handing line each line it sends, until
	// ctx ends or the stream does. It never prompts and always returns an
	// error.
	FollowSink(ctx context.Context, line func([]byte) error) error
	// CancelRun cancels the run runID on the runner named runner, as
	// `allmyram cancel` does, but never prompts: with no usable day key it
	// fails as QuerySink does.
	CancelRun(ctx context.Context, runner, runID string) error
}

// Hoard answers runs and hoard for one laptop.
type Hoard struct {
	dir    laptopdir.Dir
	laptop Laptop
	now    func() time.Time
	budget time.Duration // see SinkBudget

	// How Watch waits between attempts to follow the sink: see
	// FollowRetryMin, FollowRetryMax and TooOldRetry. pause waits d, or
	// until ctx ends, and says whether d passed.
	retryMin, retryMax, tooOldRetry time.Duration
	pause                           func(ctx context.Context, d time.Duration) bool

	ledgerIndex ledgerIndex // for Output and Cancel
}

// New returns a Hoard over the laptop directory dir, reaching the sink
// through laptop.
func New(dir laptopdir.Dir, laptop Laptop) *Hoard {
	return &Hoard{
		dir: dir, laptop: laptop, now: time.Now, budget: SinkBudget,
		retryMin: FollowRetryMin, retryMax: FollowRetryMax, tooOldRetry: TooOldRetry, pause: pause,
	}
}

// ErrNoSink means the laptop has no sink to ask.
var ErrNoSink = errors.New("the laptop has no sink")

// SinkStatus says whether the sink's part of an answer is there.
type SinkStatus struct {
	Name string `json:"name,omitempty"` // "" when the laptop has no sink
	// Asked is false when nothing was tried: the caller said not to, or the
	// laptop has no sink. A reader warns only when Asked and not Answered.
	Asked    bool `json:"asked"`
	Answered bool `json:"answered"`
	// DayKeyBusy is true when the query stopped before it reached the sink
	// because another allmyram process held the day key: the sink was not
	// slow or unable, only never reached. Error then says so.
	DayKeyBusy bool `json:"day_key_busy"`
	// DayKeyProblem is set when the query stopped before it reached the
	// sink because of the laptop's day key, which only a new day key mends:
	// "ended" (it, or the client certificate it signed, has ended),
	// "missing" (there is none yet) or "broken" (its files can't be used).
	// Error then says so. Left out otherwise.
	DayKeyProblem laptopdir.DayKeyProblem `json:"day_key_problem,omitempty"`
	// TooOld is true when the sink is too old for what the laptop asked: its
	// query or follow command. Error then says so. Left out when false.
	TooOld bool `json:"too_old,omitempty"`
	// Error is why the sink, asked, gave no answer (a busy day key included),
	// in words; set only then.
	Error string `json:"error,omitempty"`
	// Skipped is why the sink was not asked, in words; set only then.
	Skipped string `json:"skipped,omitempty"`
}

// SinkQuery sends one query to the laptop's sink. With no sink it returns
// ErrNoSink. A request that fails Validate is refused before anything is
// sent.
func (h *Hoard) SinkQuery(ctx context.Context, req sinkquery.Request) ([]byte, error) {
	if err := req.Validate(); err != nil {
		return nil, err
	}
	if _, err := h.currentSink(); err != nil {
		return nil, err
	}
	return h.laptop.QuerySink(ctx, req)
}

// SinkQueryErrorText is a failed SinkQuery's err in words: a query out of
// time says "the sink did not answer within 30s" (SinkQueryBudget) in place
// of the context's words, keeping any wrapped around them, such as the
// sink's name. A day key another process held, which stopped the query
// before the sink was reached, keeps its own words.
func SinkQueryErrorText(err error) string {
	msg := err.Error()
	if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, laptopdir.ErrDayKeyBusy) {
		return msg
	}
	late := fmt.Sprintf("the sink did not answer within %s", SinkQueryBudget)
	if out := strings.Replace(msg, context.DeadlineExceeded.Error(), late, 1); out != msg {
		return out
	}
	return late + ": " + msg
}

// currentSink is the laptop's sink, or ErrNoSink when it has none: no
// record names one, or there is no client config at all. Any other file
// that is missing, such as the owner key beside a client config, is a fault
// and its error is returned.
func (h *Hoard) currentSink() (string, error) {
	name, err := h.laptop.CurrentSink()
	if err == nil && name == "" {
		return "", ErrNoSink
	}
	if err != nil {
		if _, serr := os.Stat(h.dir.ConfigPath); errors.Is(serr, fs.ErrNotExist) {
			return "", ErrNoSink
		}
	}
	return name, err
}

// sinkStatus is the one place a SinkStatus is filled from how a caller's
// queries ended: err is nil when every one answered, else the first failure
// (a caller may wrap it to add words, such as how many runs were left
// unasked). ErrNoSink gives Asked false and its text in Skipped. Every
// other error gives Asked true and: for laptopdir.ErrDayKeyBusy, which also
// wraps the context's error, DayKeyBusy and its own text; for
// an error with a laptopdir.DayKeyProblem, that problem and its own text; for context.DeadlineExceeded,
// "the sink did not answer within 10s" (h.budget), with any words the
// caller wrapped around it; for any other, a failed CurrentSink included,
// its text.
func (h *Hoard) sinkStatus(name string, err error) SinkStatus {
	return h.sinkStatusWithin(name, err, h.budget)
}

// sinkStatusWithin is sinkStatus for a query given budget in place of
// h.budget.
func (h *Hoard) sinkStatusWithin(name string, err error, budget time.Duration) SinkStatus {
	switch {
	case err == nil:
		return SinkStatus{Name: name, Asked: true, Answered: true}
	case errors.Is(err, ErrNoSink):
		return SinkStatus{Skipped: err.Error()}
	case errors.Is(err, laptopdir.ErrDayKeyBusy):
		// The wait for the day key ran out before the sink was reached:
		// its words say so, and nothing of the sink not answering.
		return SinkStatus{Name: name, Asked: true, DayKeyBusy: true, Error: err.Error()}
	case laptopdir.DayKeyProblemOf(err) != "":
		return SinkStatus{Name: name, Asked: true, DayKeyProblem: laptopdir.DayKeyProblemOf(err), Error: err.Error()}
	case errors.Is(err, sinkquery.ErrUnsupported) || errors.Is(err, sinkquery.ErrFollowUnsupported):
		return SinkStatus{Name: name, Asked: true, TooOld: true, Error: err.Error()}
	case errors.Is(err, context.DeadlineExceeded):
		// Put the budget in place of the context's words, keeping any the
		// caller wrapped around them.
		late := fmt.Sprintf("the sink did not answer within %s", budget)
		msg := strings.Replace(err.Error(), context.DeadlineExceeded.Error(), late, 1)
		if !strings.Contains(msg, late) {
			msg = late
		}
		return SinkStatus{Name: name, Asked: true, Error: msg}
	default:
		return SinkStatus{Name: name, Asked: true, Error: err.Error()}
	}
}
