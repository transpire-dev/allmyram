// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package owner

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"allmyram.org/internal/client"
	"allmyram.org/internal/laptopdir"
	"allmyram.org/internal/sinkquery"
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

// QuerySink runs one named query on the runners' sink (see CurrentSink).
// It never prompts and never renews the sink's host certificate. It adds no
// prefix of its own: Query and client.Load already name the sink.
func (l *Laptop) QuerySink(ctx context.Context, req sinkquery.Request) ([]byte, error) {
	name, err := l.CurrentSink()
	if err != nil {
		return nil, err
	}
	if name == "" {
		return nil, errors.New("the laptop has no sink")
	}
	if err := l.RefreshClientCert(ctx); err != nil {
		return nil, err
	}
	// No SignHost: renewing the sink's host certificate is for commands
	// the owner runs.
	c, err := client.Load(l.Dir.ConfigPath, name, client.Options{
		Warn: l.warn(), Dial: l.Dial, LaptopOffset: l.ClockOffset,
	})
	if err != nil {
		return nil, err
	}
	return c.Query(ctx, req)
}

// lockWait is the longest FollowSink and CancelRun wait for the day key
// lock, which another allmyram process may hold while the owner key's agent
// waits for the owner to approve a signature.
var lockWait = 10 * time.Second

// FollowSink follows the runners' sink (see CurrentSink), handing each line
// it sends to line, as client.Follow does, until ctx ends. Like QuerySink it
// never prompts and never renews the sink's host certificate. It takes the
// day key lock only to refresh the client certificate, waiting for it at
// most lockWait, and holds no lock while the stream is open. It always
// returns an error.
func (l *Laptop) FollowSink(ctx context.Context, line func([]byte) error) error {
	name, err := l.CurrentSink()
	if err != nil {
		return err
	}
	if name == "" {
		return errors.New("the laptop has no sink")
	}
	lockCtx, cancel := context.WithTimeout(ctx, lockWait)
	err = l.RefreshClientCert(lockCtx)
	cancel()
	if err != nil {
		return err
	}
	// No SignHost: renewing the sink's host certificate is for commands
	// the owner runs.
	c, err := client.Load(l.Dir.ConfigPath, name, client.Options{
		Warn: l.warn(), Dial: l.Dial, LaptopOffset: l.ClockOffset,
	})
	if err != nil {
		return err
	}
	return c.Follow(ctx, line)
}

// CurrentSink is the name of the sink in client.json whose client key the
// laptop's sink record names: the runners' sink. It is "" when client.json
// names no sink, the laptop holds no record, the record names no sink, or
// no sink in client.json has that key. client.json is read first, so a
// laptop with no sink is told so without its owner key, which reading the
// record needs.
func (l *Laptop) CurrentSink() (string, error) {
	cfg, err := l.Dir.ReadConfig()
	if err != nil {
		return "", err
	}
	if len(cfg.Sinks) == 0 {
		return "", nil
	}
	ownerPub, err := l.Dir.OwnerPub()
	if err != nil {
		return "", err
	}
	rec, err := l.Dir.ReadSinkRecord(ownerPub)
	if err != nil || rec == nil || rec.NodeKey.IsZero() {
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
		return fmt.Errorf("could not send the sink the runner list: %w; once the sink's service runs, run `%s`", err, l.command("sync-sink"))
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
		msg := client.OneLine(err.Error())
		fmt.Fprintf(l.warn(), "allmyram: warning: the sink has not got the revocations: %s; run `%s` to send them again\n", msg, l.command("sync-sink"))
	}
}

// syncSinkOrWarn is SyncSink after the runners changed, which must not fail
// the change: a failure is one line on Warn.
func (l *Laptop) syncSinkOrWarn(ctx context.Context) {
	if err := l.SyncSink(ctx); err != nil {
		msg := client.OneLine(err.Error())
		fmt.Fprintf(l.warn(), "allmyram: warning: the sink's runner list is out of date: %s; run `%s` to send it again\n", msg, l.command("sync-sink"))
	}
}

// How RenewSinkCertIfDue reaches the sink. A sink that is off would
// otherwise slow every command that connects to a runner by up to
// sinkRenewTimeout, so after an attempt the laptop leaves the sink alone for
// sinkRenewRetry. The 10-day renewal window leaves room for many attempts.
const (
	sinkRenewTimeout = 30 * time.Second
	sinkRenewRetry   = time.Hour
)

// RenewSinkCertIfDue connects to the sink the laptop's sink record names
// (see CurrentSink) when its host certificate was last seen with under
// client.HostRenewBefore left, or never seen, and that connection renews it
// (and swaps revocations) as a connection to a runner does. Commands that
// connect to a runner call it, so the sink renews as often as the runners do
// though the laptop rarely talks to it otherwise. A sink not due is not
// dialled, and the sink is tried at most once per sinkRenewRetry. A sink
// last seen expired is dialled too, since the cache may be out of date (a
// sink can rejoin under its old name); if it has expired, the connection
// refuses it and the warning names `allmyram renew`, which reaches it.
//
// It signs with the day key as it is and never asks the owner key for a new
// one: the caller has already made sure of the client certificate, and an
// expired day key fails the renewal instead of prompting. It must not fail
// the command that called it: a failure is one line on Warn.
func (l *Laptop) RenewSinkCertIfDue(ctx context.Context) {
	name, err := l.renewSinkCertIfDue(ctx)
	if err == nil {
		return
	}
	msg := client.OneLine(err.Error())
	if name == "" {
		fmt.Fprintf(l.warn(), "allmyram: warning: could not check the sink's host certificate: %s\n", msg)
		return
	}
	fmt.Fprintf(l.warn(), "allmyram: warning: could not renew sink %q's host certificate: %s; run `%s` to renew it now\n", name, msg, l.command("renew", name))
}

// renewSinkCertIfDue is RenewSinkCertIfDue returning what went wrong, with
// the sink's name.
func (l *Laptop) renewSinkCertIfDue(ctx context.Context) (string, error) {
	name, err := l.CurrentSink()
	if err != nil || name == "" {
		return name, err
	}
	expiries, err := l.Dir.HostExpiries()
	if err != nil {
		return name, err
	}
	ends, seen := expiries[name]
	if seen && ends.Sub(l.Now()) >= client.HostRenewBefore {
		return name, nil
	}
	if l.sinkTriedRecently() {
		return name, nil
	}
	l.noteSinkTried()
	ctx, cancel := context.WithTimeout(ctx, sinkRenewTimeout)
	defer cancel()
	c, err := client.Load(l.Dir.ConfigPath, name, client.Options{
		SignHost: l.signHost, Warn: l.warn(), Dial: l.Dial, LaptopOffset: l.ClockOffset,
	})
	if err != nil {
		return name, err
	}
	return name, c.SyncTrust(ctx)
}

// sinkTriedRecently reports whether RenewSinkCertIfDue dialled the sink
// under sinkRenewRetry ago. A missing or unreadable note is no attempt.
func (l *Laptop) sinkTriedRecently() bool {
	b, err := os.ReadFile(l.Dir.File(laptopdir.SinkRenewTriedFile))
	if err != nil {
		return false
	}
	secs, err := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
	if err != nil {
		return false
	}
	since := l.Now().Sub(time.Unix(secs, 0))
	return since >= 0 && since < sinkRenewRetry
}

// noteSinkTried notes that RenewSinkCertIfDue is dialling the sink now. It
// is noted before dialling, so commands started meanwhile do not dial too.
// A note that cannot be written is warned about; the attempt goes ahead.
func (l *Laptop) noteSinkTried() {
	path := l.Dir.File(laptopdir.SinkRenewTriedFile)
	if err := laptopdir.WriteSecret(path, []byte(strconv.FormatInt(l.Now().Unix(), 10)+"\n")); err != nil {
		fmt.Fprintf(l.warn(), "allmyram: warning: could not note the attempt to renew the sink's host certificate: %v\n", err)
	}
}
