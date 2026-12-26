// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package hoard

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"allmyram.org/internal/ledger"
)

// How `allmyram runs` and serve's GET /v1/runs read their filters.

// runStates maps the state a caller names to the runs' states: each state's
// own spelling, and no-reply for no_reply.
var runStates = map[string]string{
	"no_reply": ledger.StateNoReply,
	"no-reply": ledger.StateNoReply,
	"started":  ledger.StateStarted,
	"running":  StateRunning,
	"unknown":  StateUnknown,
	"ended":    ledger.StateEnded,
}

// ParseState is the run state s names, for RunsFilter.State; false when it
// names none.
func ParseState(s string) (string, bool) {
	state, ok := runStates[s]
	return state, ok
}

// SinceAll is the since that lists every run the ledger holds.
const SinceAll = "all"

// ParseSince reads how far back from now to list runs, as RunsFilter.Since:
// a Go duration, a whole number of days such as 7d, or SinceAll for the
// zero time, which reads every week of the ledger.
func ParseSince(s string, now time.Time) (time.Time, error) {
	refused := fmt.Errorf("%q is not a duration, a number of days or %s", s, SinceAll)
	if s == SinceAll {
		return time.Time{}, nil
	}
	if days, ok := strings.CutSuffix(s, "d"); ok {
		n, err := strconv.Atoi(days)
		if err != nil || n < 0 || n > math.MaxInt64/int(24*time.Hour) {
			return time.Time{}, refused
		}
		return now.Add(-time.Duration(n) * 24 * time.Hour), nil
	}
	d, err := time.ParseDuration(s)
	if err != nil || d < 0 {
		return time.Time{}, refused
	}
	return now.Add(-d), nil
}
