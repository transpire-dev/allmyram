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

// ParseSince reads how far back to list runs: a Go duration, or a whole
// number of days such as 7d.
func ParseSince(s string) (time.Duration, error) {
	if days, ok := strings.CutSuffix(s, "d"); ok {
		n, err := strconv.Atoi(days)
		if err != nil || n < 0 || n > math.MaxInt64/int(24*time.Hour) {
			return 0, fmt.Errorf("%q is neither a duration nor a number of days", s)
		}
		return time.Duration(n) * 24 * time.Hour, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil || d < 0 {
		return 0, fmt.Errorf("%q is neither a duration nor a number of days", s)
	}
	return d, nil
}
