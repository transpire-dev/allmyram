package main

import (
	"context"
	"log/slog"
	"time"

	"allmyram/internal/selfcheck"
)

const (
	// egressCheckInterval is how often a passing runner re-proves its egress.
	egressCheckInterval = 6 * time.Hour
	// egressRetryInterval is how soon a runner whose check failed or could not
	// run tries again; until it passes the runner accepts no jobs.
	egressRetryInterval = time.Minute
)

// egressGate is the runner's egress gate (runner.Runner.SetEgressReady).
type egressGate interface{ SetEgressReady(ok bool) }

// applyEgressReport logs the report in full and opens the gate only if it
// passed.
func applyEgressReport(gate egressGate, log *slog.Logger, rep selfcheck.Report) {
	gate.SetEgressReady(rep.Passed)
	level := slog.LevelInfo
	if !rep.Passed {
		level = slog.LevelError
	}
	log.Log(context.Background(), level, "egress self-check", "passed", rep.Passed, "run_id", rep.RunID, "pod_ip", rep.PodIP)
	for _, c := range rep.Checks {
		log.Log(context.Background(), level, "egress self-check result", "run_id", rep.RunID,
			"check", c.Name, "expected", c.Expected, "outcome", c.Outcome, "ok", c.OK, "detail", c.Detail)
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
