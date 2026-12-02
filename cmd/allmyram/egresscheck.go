// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"allmyram.org/internal/limavm"
	"allmyram.org/internal/selfcheck"
	"allmyram.org/internal/warden"
)

const (
	// egressCheckInterval is how often a passing runner re-proves its egress.
	egressCheckInterval = 6 * time.Hour
	// egressRetryInterval is how soon a runner whose check failed or could not
	// run tries again; until it passes the runner accepts no jobs.
	egressRetryInterval = time.Minute
	// While the warden's socket cannot be dialled (the warden is still
	// starting, say), a check is retried this often, for up to
	// wardenDownLimit, before it counts as unable to run.
	wardenDownInterval = 2 * time.Second
	wardenDownLimit    = 30 * time.Second
)

// The runner's log lines that the macOS install waits for, as its start-up
// verdict (install_darwin.go waitForVerdict). The runner logs them with these
// constants, so the two can't drift apart.
const (
	// egressReportMsg is logEgressReport's summary line; with
	// egressPassedKey=true the VM passed.
	egressReportMsg = "egress self-check"
	egressPassedKey = "passed"
	// startupCheckFailedMsg is warmInBackground's line for a start-up check
	// that failed even after the backend rebuilt the VM and checked again.
	startupCheckFailedMsg = "start-up egress self-check failed"
)

// retryWhileWardenDown runs check, and runs it again every interval while it
// fails only because the warden's socket could not be dialled, until limit
// has passed or ctx ends. Any other outcome returns at once.
func retryWhileWardenDown(ctx context.Context, check func(context.Context) (selfcheck.Report, error), interval, limit time.Duration) (selfcheck.Report, error) {
	deadline := time.Now().Add(limit)
	for {
		rep, err := check(ctx)
		// The self-check dials nothing but the warden; its probe runs inside
		// the job.
		if err == nil || !warden.Unreachable(err) || time.Now().Add(interval).After(deadline) {
			return rep, err
		}
		select {
		case <-ctx.Done():
			return rep, err
		case <-time.After(interval):
		}
	}
}

// egressGate is the runner's egress gate (runner.Runner.SetEgressReady).
type egressGate interface{ SetEgressReady(ok bool) }

// applyEgressReport logs the report in full and opens the gate only if it
// passed.
func applyEgressReport(gate egressGate, log *slog.Logger, rep selfcheck.Report) {
	gate.SetEgressReady(rep.Passed)
	logEgressReport(log, rep)
}

// logEgressReport logs the report in full: its outcome and every check.
func logEgressReport(log *slog.Logger, rep selfcheck.Report) {
	level := slog.LevelInfo
	if !rep.Passed {
		level = slog.LevelError
	}
	log.Log(context.Background(), level, egressReportMsg, egressPassedKey, rep.Passed, "run_id", rep.RunID, "pod_ip", rep.PodIP)
	for _, c := range rep.Checks {
		log.Log(context.Background(), level, "egress self-check result", "run_id", rep.RunID,
			"check", c.Name, "expected", c.Expected, "outcome", c.Outcome, "ok", c.OK, "detail", c.Detail)
	}
}

// vmEgressChecker is the Mac runner's egress self-check, which its VM backend
// runs on each start of the VM before admitting a run. It logs the report in
// full and returns nil only if the check passed, opening the gate. It never
// closes the gate: the backend refuses runs into a VM that failed, and a
// closed gate would refuse the very run whose Create starts the next check.
func vmEgressChecker(check func(context.Context) (selfcheck.Report, error), gate egressGate, log *slog.Logger) limavm.Checker {
	return func(ctx context.Context) error {
		// The backend logs the error this returns.
		rep, err := check(ctx)
		if err != nil {
			return fmt.Errorf("egress self-check could not run: %w", err)
		}
		logEgressReport(log, rep)
		if !rep.Passed {
			return fmt.Errorf("egress self-check failed: %s", strings.Join(rep.Failures(), "; "))
		}
		gate.SetEgressReady(true)
		return nil
	}
}

// watchEgress runs check now and again after each interval until ctx is done,
// opening the gate when it passes and closing it when it fails or cannot run.
func watchEgress(ctx context.Context, gate egressGate, log *slog.Logger, check func(context.Context) (selfcheck.Report, error), every, retry time.Duration) {
	for {
		rep, err := check(ctx)
		if ctx.Err() != nil {
			return
		}
		wait := every
		if err != nil {
			log.Error("egress self-check could not run; accepting no jobs", "err", err)
			gate.SetEgressReady(false)
			wait = retry
		} else {
			applyEgressReport(gate, log, rep)
			if !rep.Passed {
				wait = retry
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}
