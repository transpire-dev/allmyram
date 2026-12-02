// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package owner

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"allmyram.org/internal/client"
)

// How the laptop waits for a member that has just joined, such as a sink
// for SyncNewSink: its service starts only after its join returns. Tests
// shorten them.
var (
	startRetry = 5 * time.Second
	startWait  = 2 * time.Minute
)

// SyncSink sends the sink the full list of runners in client.json, by name
// and address, so it dials exactly those. The sink is the one the laptop's
// sink record names (see CurrentSink); other sinks in client.json are left
// alone, and with no such sink SyncSink does nothing. Connecting renews the
// sink's host certificate when it has under client.HostRenewBefore left and
// swaps revocations, as connecting to a runner does; that exchange's
// failures go to Warn.
func (l *Laptop) SyncSink(ctx context.Context) error {
	name, err := l.CurrentSink()
	if err != nil || name == "" {
		return err
	}
	cfg, err := l.Dir.ReadConfig()
	if err != nil {
		return err
	}
	// Connecting needs a valid client certificate; an expired day key is
	// renewed here, with its prompt.
	if err := l.EnsureClientCert(ctx, false); err != nil {
		return err
	}
	list := make([]client.ListedRunner, 0, len(cfg.Runners))
	for _, runner := range slices.Sorted(maps.Keys(cfg.Runners)) {
		list = append(list, client.ListedRunner{Name: runner, Address: cfg.Runners[runner].Address})
	}
	c, err := client.Load(l.Dir.ConfigPath, name, client.Options{
		SignHost: l.signHost, Warn: l.warn(), Dial: l.Dial, LaptopOffset: l.ClockOffset,
	})
	if err == nil {
		err = c.SendRunnerList(ctx, list)
	}
	if err != nil {
		return fmt.Errorf("sink %q: %w", name, err)
	}
	return nil
}

// CurrentSink is the name of the sink in client.json whose client key the
// laptop's sink record names: the runners' sink. It is "" when the laptop
// holds no record, the record names no sink, or no sink in client.json has
// that key.
func (l *Laptop) CurrentSink() (string, error) {
	ownerPub, err := l.Dir.OwnerPub()
	if err != nil {
		return "", err
	}
	rec, err := l.Dir.ReadSinkRecord(ownerPub)
	if err != nil || rec == nil || rec.NodeKey.IsZero() {
		return "", err
	}
	cfg, err := l.Dir.ReadConfig()
	if err != nil {
		return "", err
	}
	for name, sink := range cfg.Sinks {
		if sink.ClientNodeKey == rec.NodeKey.String() {
			return name, nil
		}
	}
	return "", nil
}

// SyncNewSink is SyncSink for a sink that has just joined, tried every
// startRetry until it works or startWait has passed. Its error says
// to run `allmyram sync-sink` later, also when ctx ends the wait.
func (l *Laptop) SyncNewSink(ctx context.Context) error {
	if err := retryWhileStarting(ctx, func() error { return l.SyncSink(ctx) }); err != nil {
		return fmt.Errorf("could not send the sink the runner list: %w; once the sink's service runs, run `allmyram sync-sink`", err)
	}
	return nil
}

// retryWhileStarting calls try every startRetry until it succeeds or
// startWait has passed, for a member that has just joined and whose service
// may not be up yet. It returns try's last error, or ctx's when ctx ends the
// wait.
func retryWhileStarting(ctx context.Context, try func() error) error {
	deadline := time.Now().Add(startWait)
	for {
		err := try()
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if time.Now().Add(startRetry).After(deadline) {
			return fmt.Errorf("gave up after %s: %w", startWait, err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(startRetry):
		}
	}
}

// HoldsSinkRecord reports whether the laptop holds a sink record, naming a
// sink or none, for GiveNewRunnerSinkRecord to give.
func (l *Laptop) HoldsSinkRecord() (bool, error) {
	ownerPub, err := l.Dir.OwnerPub()
	if err != nil {
		return false, err
	}
	rec, err := l.Dir.ReadSinkRecord(ownerPub)
	return rec != nil, err
}

// GiveNewRunnerSinkRecord swaps trust with the runner name, which has just
// joined, so it holds the laptop's sink record, and lets the sink in, before
// the sink dials it. The runner's service starts only after its join, so it
// is tried every startRetry until it works or startWait has passed. Its
// error says the runner gets the record the next time the laptop connects
// to it.
func (l *Laptop) GiveNewRunnerSinkRecord(ctx context.Context, name string) error {
	err := l.EnsureClientCert(ctx, false)
	if err == nil {
		err = retryWhileStarting(ctx, func() error { return l.syncWith(ctx, name) })
	}
	if err != nil {
		return fmt.Errorf("runner %q does not hold the sink record yet, so the sink can't collect from it: %w; it gets the record the next time the laptop connects to it", name, err)
	}
	return nil
}

// syncSinkTrustOrWarn swaps trust with the sink the laptop's sink record
// names (see CurrentSink), after revocations went to the runners: the sink
// gets them too, and its host certificate is renewed when it has under
// client.HostRenewBefore left. Without such a sink it does nothing. It must
// not fail what pushed: a failure is one line on Warn.
func (l *Laptop) syncSinkTrustOrWarn(ctx context.Context) {
	name, err := l.CurrentSink()
	if err == nil && name == "" {
		return
	}
	if err == nil {
		err = l.EnsureClientCert(ctx, false)
	}
	if err == nil {
		var c *client.Client
		c, err = client.Load(l.Dir.ConfigPath, name, client.Options{
			SignHost: l.signHost, Warn: l.warn(), Dial: l.Dial, LaptopOffset: l.ClockOffset,
		})
		if err == nil {
			err = c.SyncTrust(ctx)
		}
	}
	if err != nil {
		msg := strings.Join(strings.Fields(err.Error()), " ")
		fmt.Fprintf(l.warn(), "allmyram: warning: the sink has not got the revocations: %s; run `allmyram sync-sink` to send them again\n", msg)
	}
}

// syncSinkOrWarn is SyncSink after the runners changed, which must not fail
// the change: a failure is one line on Warn.
func (l *Laptop) syncSinkOrWarn(ctx context.Context) {
	if err := l.SyncSink(ctx); err != nil {
		msg := strings.Join(strings.Fields(err.Error()), " ")
		fmt.Fprintf(l.warn(), "allmyram: warning: the sink's runner list is out of date: %s; run `allmyram sync-sink` to send it again\n", msg)
	}
}
