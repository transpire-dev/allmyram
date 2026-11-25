package owner

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"allmyram/internal/client"
)

// How SyncNewSink waits for a newly joined sink: its service starts only
// after its join returns. Tests shorten them.
var (
	sinkStartRetry = 5 * time.Second
	sinkStartWait  = 2 * time.Minute
)

// SyncSink sends every sink in client.json (there is normally one) the
// full list of runners in client.json, by name and address, so it dials
// exactly those. Connecting renews the sink's host certificate when it has
// under client.HostRenewBefore left and swaps revocations, as connecting to
// a runner does; that exchange's failures go to Warn. With no sink it does
// nothing.
func (l *Laptop) SyncSink(ctx context.Context) error {
	cfg, err := l.Dir.ReadConfig()
	if err != nil {
		return err
	}
	if len(cfg.Sinks) == 0 {
		return nil
	}
	// Connecting needs a valid client certificate; an expired day key is
	// renewed here, with its prompt.
	if err := l.EnsureClientCert(ctx, false); err != nil {
		return err
	}
	list := make([]client.ListedRunner, 0, len(cfg.Runners))
	for _, name := range slices.Sorted(maps.Keys(cfg.Runners)) {
		list = append(list, client.ListedRunner{Name: name, Address: cfg.Runners[name].Address})
	}
	var errs []error
	for _, name := range slices.Sorted(maps.Keys(cfg.Sinks)) {
		c, err := client.Load(l.Dir.ConfigPath, name, client.Options{
			SignHost: l.signHost, Warn: l.warn(), Dial: l.Dial, LaptopOffset: l.ClockOffset,
		})
		if err == nil {
			err = c.SendRunnerList(ctx, list)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("sink %q: %w", name, err))
		}
	}
	return errors.Join(errs...)
}

// SyncNewSink is SyncSink for a sink that has just joined, tried every
// sinkStartRetry until it works or sinkStartWait has passed.
func (l *Laptop) SyncNewSink(ctx context.Context) error {
	deadline := time.Now().Add(sinkStartWait)
	for {
		err := l.SyncSink(ctx)
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if time.Now().Add(sinkStartRetry).After(deadline) {
			return fmt.Errorf("could not send the sink the runner list within %s: %w; once the sink's service runs, run `allmyram sync-sink`", sinkStartWait, err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(sinkStartRetry):
		}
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
