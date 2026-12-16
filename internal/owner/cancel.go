// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package owner

import (
	"context"

	"allmyram.org/internal/client"
)

// CancelRun cancels the run runID on the runner named runner, as `allmyram
// cancel` does, but like QuerySink it never prompts and never renews the
// runner's host certificate: a missing or expired day key is an error that
// names `allmyram renew-day-key`. It waits for the day key lock at most
// lockWait, or until ctx ends, and then fails with laptopdir.ErrDayKeyBusy.
// A refusal is the runner's words, prefixed with its name.
func (l *Laptop) CancelRun(ctx context.Context, runner, runID string) error {
	lockCtx, cancel := context.WithTimeout(ctx, lockWait)
	err := l.RefreshClientCert(lockCtx)
	cancel()
	if err != nil {
		return err
	}
	// No SignHost and no Refresh: renewing anything is for commands the
	// owner runs at a terminal.
	c, err := client.Load(l.Dir.ConfigPath, runner, client.Options{
		Warn: l.warn(), Dial: l.Dial, LaptopOffset: l.ClockOffset,
	})
	if err != nil {
		return err
	}
	return c.Cancel(ctx, runID)
}
