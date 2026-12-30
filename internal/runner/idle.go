// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package runner

import (
	"strings"
	"time"
)

// startIdleClock starts the idle clock of a serving run this process owns:
// the run is stopped once nothing has used a forward to it for idle.
func (r *Runner) startIdleClock(runID string, idle time.Duration) {
	now := r.now()
	r.ctlMu.Lock()
	defer r.ctlMu.Unlock()
	if c := r.ctls[runID]; c != nil {
		c.idle, c.idleFrom = idle, now
	}
}

// idleStopAt is when the run stops if nothing uses a forward before then;
// zero for a run with no idle clock going. It keeps its monotonic reading,
// which UTC would strip, so a step of the wall clock doesn't move the stop.
func (r *Runner) idleStopAt(runID string) time.Time {
	r.ctlMu.Lock()
	defer r.ctlMu.Unlock()
	c := r.ctls[runID]
	if c == nil || c.idleFrom.IsZero() {
		return time.Time{}
	}
	from := c.idleFrom
	if c.lastUsed.After(from) {
		from = c.lastUsed
	}
	return from.Add(c.idle)
}

// idleTimer fires when a run's idle clock may have run out. Uses don't touch
// it: whoever receives from fired calls ranOut, which sets it again if the
// run was used meanwhile. A nil idleTimer, a batch run's, never fires.
type idleTimer struct {
	r     *Runner
	runID string
	idle  time.Duration
	timer *time.Timer
}

// newIdleTimer returns the timer of the run's idle clock, or nil if it has
// none. Only the goroutine that owns the run calls it.
func (r *Runner) newIdleTimer(ctl *runCtl, runID string) *idleTimer {
	stopAt := r.idleStopAt(runID)
	if stopAt.IsZero() {
		return nil
	}
	return &idleTimer{r: r, runID: runID, idle: ctl.idle, timer: time.NewTimer(stopAt.Sub(r.now()))}
}

func (t *idleTimer) fired() <-chan time.Time {
	if t == nil {
		return nil
	}
	return t.timer.C
}

func (t *idleTimer) stop() {
	if t != nil {
		t.timer.Stop()
	}
}

// ranOut returns, once the timer has fired, how a run that has gone unused
// for its idle length ends. For a run used since, it sets the timer for the
// new stop and returns nil.
func (t *idleTimer) ranOut() *outcome {
	// The time is read first, so a use that lands meanwhile counts.
	now := t.r.now()
	left := t.r.idleStopAt(t.runID).Sub(now)
	if left > 0 {
		t.timer.Reset(left)
		return nil
	}
	o := outcomeIdle
	o.detail = "nothing used a forward for " + shortDuration(t.idle)
	return &o
}

// shortDuration writes d as a person would give it: 30m, where
// Duration.String says 30m0s.
func shortDuration(d time.Duration) string {
	s := d.String()
	if strings.HasSuffix(s, "m0s") {
		s = strings.TrimSuffix(s, "0s")
	}
	if strings.HasSuffix(s, "h0m") {
		s = strings.TrimSuffix(s, "0m")
	}
	return s
}
