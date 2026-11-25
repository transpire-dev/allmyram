package owner

import (
	"context"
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
// sinkStartRetry until it works or sinkStartWait has passed. Its error says
// to run `allmyram sync-sink` later, also when ctx ends the wait.
func (l *Laptop) SyncNewSink(ctx context.Context) error {
	failed := func(err error) error {
		return fmt.Errorf("could not send the sink the runner list: %w; once the sink's service runs, run `allmyram sync-sink`", err)
	}
	deadline := time.Now().Add(sinkStartWait)
	for {
		err := l.SyncSink(ctx)
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return failed(ctx.Err())
		}
		if time.Now().Add(sinkStartRetry).After(deadline) {
			return failed(fmt.Errorf("gave up after %s: %w", sinkStartWait, err))
		}
		select {
		case <-ctx.Done():
			return failed(ctx.Err())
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
