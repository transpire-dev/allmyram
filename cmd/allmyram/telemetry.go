// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"log/slog"
	"net"
	"path/filepath"
	"runtime"
	"sync"
	"time"

	"tailscale.com/types/key"

	"allmyram.org/internal/hostmetrics"
	"allmyram.org/internal/otlplink"
	"allmyram.org/internal/runner"
	"allmyram.org/internal/shipper"
	"allmyram.org/internal/telemetry"
	"allmyram.org/internal/transport"
	"allmyram.org/internal/trust"
)

// flushTimeout is how long a stopping runner waits for the sink to confirm
// the records still buffered. Runner.Close may take up to about 65 s of
// systemd's 150 s TimeoutStopSec; this leaves the rest to spare.
const flushTimeout = 5 * time.Second

// runnerTelemetry keeps the runner's telemetry while the runner holds a sink
// record naming a sink, and serves it to that sink on the telemetry port:
// heartbeats, run ends and the runner's own log lines go through the
// buffer, and each run's job output straight from its log file. Without a
// sink nothing is kept. Telemetry never fails a job: records are added
// without blocking, and its failures are only logged.
type runnerTelemetry struct {
	cfg      runner.Config
	r        *runner.Runner
	resource telemetry.Resource
	buffer   *shipper.Buffer
	exporter *otlplink.Exporter
	shipper  *shipper.Shipper
	// log gets telemetry's own lines and the shipper's. It must not be the
	// teed logger: a sink rejecting every batch would otherwise make each
	// rejection's warning the next rejected batch.
	log *slog.Logger
	// peerIs reports whether c comes from node k; transport.PeerIs, which
	// tests replace.
	peerIs func(c net.Conn, k key.NodePublic) bool
	// readHost reads the host for heartbeats.
	readHost func() (hostmetrics.Sample, error)

	// version is the runner's build, for the resource.
	version string
	// started is when telemetry was set up, the runner's start for the
	// heartbeats' uptime even if the buffer opened later.
	started time.Time
	// held is the sink record's key while the buffer is not open (buffer is
	// nil): the runner then keeps no telemetry, so sink stays zero until
	// the buffer opens and takes held. retiredWhileOff is set if a record
	// without a key came meanwhile, so that what the buffer's directory
	// holds from the old sink is deleted rather than sent to a new one.
	held            key.NodePublic
	retiredWhileOff bool

	ctx    context.Context
	cancel context.CancelFunc
	// flushTimeout bounds how long Stop waits for the sink to confirm what
	// is buffered.
	flushTimeout time.Duration
	startShipper sync.Once
	running      sync.WaitGroup

	// mu guards what follows. Records are added holding it for reading, so
	// none slips in after Apply has cleared the buffer.
	mu   sync.RWMutex
	sink key.NodePublic // zero: no sink, nothing is kept
	// listener is the tailcat listener a new sink's key is allowed on; nil
	// until SetListener.
	listener clientAllower
}

// clientAllower is the part of *transport.Listener telemetry uses.
type clientAllower interface {
	AllowClient(k key.NodePublic)
}

// startTelemetry starts the runner's telemetry under the sink record rec
// (nil for none). It runs until Stop, not until the runner's context ends:
// the runner's last records, its stopped runs' ends, are shipped after that.
// It sets r's run-end and log-path hooks, so it must be called before
// r.Reconcile.
func startTelemetry(cfg runner.Config, r *runner.Runner, rec *trust.SinkRecord, version string) *runnerTelemetry {
	t := newTelemetry(context.Background(), cfg, r, rec, version, slog.Default())
	t.start()
	return t
}

// newTelemetry sets up the runner's telemetry without starting it. Its own
// lines go to log. If its buffer can't open, the runner goes on without
// telemetry, since telemetry never stops the runner taking jobs: it logs an
// error once, and start keeps trying to open the buffer.
func newTelemetry(ctx context.Context, cfg runner.Config, r *runner.Runner, rec *trust.SinkRecord, version string, log *slog.Logger) *runnerTelemetry {
	ctx, cancel := context.WithCancel(ctx)
	t := &runnerTelemetry{
		cfg:     cfg,
		r:       r,
		version: version,
		started: time.Now(),
		log:     log,
		peerIs:  transport.PeerIs,
		readHost: func() (hostmetrics.Sample, error) {
			return hostmetrics.Read(hostmetrics.Paths{JobsCgroup: cfg.JobsCgroup, WardenCgroup: cfg.WardenCgroup})
		},
		ctx:          ctx,
		cancel:       cancel,
		flushTimeout: flushTimeout,
	}
	if rec != nil {
		t.held = rec.NodeKey
	}
	p, err := t.openPipeline()
	if err != nil {
		log.Error("telemetry: cannot open the telemetry buffer; running without telemetry until it can be opened", "dir", cfg.TelemetryDir(), "err", err)
		return t
	}
	t.install(p)
	t.sink = t.held
	return t
}

// pipeline is what telemetry keeps once its buffer is open.
type pipeline struct {
	resource telemetry.Resource
	buffer   *shipper.Buffer
	exporter *otlplink.Exporter
	shipper  *shipper.Shipper
}

// openPipeline opens the buffer, which may read the spill files a previous
// process left, so it must not be called with t.mu held: records are added
// holding it, and a stalled disk would then stall the runner's own logging.
func (t *runnerTelemetry) openPipeline() (pipeline, error) {
	dir := t.cfg.TelemetryDir()
	buf, err := shipper.OpenBuffer(shipper.BufferOptions{Dir: dir, SpillCap: t.cfg.TelemetrySpillCap})
	if err != nil {
		return pipeline{}, err
	}
	p := pipeline{
		resource: telemetry.Resource{Runner: t.cfg.Name, Version: t.version, Platform: runtime.GOOS},
		buffer:   buf,
		exporter: otlplink.NewExporter(),
	}
	p.shipper = &shipper.Shipper{
		Buffer:        buf,
		Sender:        p.exporter,
		Resource:      p.resource,
		PositionsFile: filepath.Join(dir, "positions.json"),
		Log:           t.log,
	}
	return p, nil
}

// install makes p what telemetry keeps. t.mu must be held, or t not yet
// shared.
func (t *runnerTelemetry) install(p pipeline) {
	t.resource, t.buffer, t.exporter, t.shipper = p.resource, p.buffer, p.exporter, p.shipper
}

// start sets the runner's hooks and starts the heartbeats, and the shipper
// if a sink is set. With the buffer not open it starts trying to open it
// instead; the hooks keep nothing until then.
func (t *runnerTelemetry) start() {
	t.r.OnRunEnd(t.runEnded)
	t.r.OnLogPath(t.followRun)
	t.r.OnLogsRemoving(t.forgetRun)
	t.mu.Lock()
	if t.buffer == nil {
		t.mu.Unlock()
		t.running.Go(t.openWhenPossible)
		return
	}
	t.begin()
	t.mu.Unlock()
	t.running.Go(t.heartbeats)
}

// begin starts shipping to the sink, after clearing what is left from an
// earlier one if there is no sink or the owner retired one while the buffer
// was not open. t.mu must be held.
func (t *runnerTelemetry) begin() {
	if t.sink.IsZero() || t.retiredWhileOff {
		t.forget()
		t.retiredWhileOff = false
	}
	if !t.sink.IsZero() {
		t.beginCollecting()
	}
}

// openWhenPossible retries opening the buffer every heartbeat interval until
// it opens, so a directory that was unavailable at start (a full disk, a
// mount that came up late) doesn't cost the runner its telemetry until the
// next restart. It logs only the first failure, in newTelemetry.
func (t *runnerTelemetry) openWhenPossible() {
	tick := time.NewTicker(t.cfg.HeartbeatInterval)
	defer tick.Stop()
	for {
		select {
		case <-t.ctx.Done():
			return
		case <-tick.C:
		}
		p, err := t.openPipeline()
		if err != nil {
			continue
		}
		t.mu.Lock()
		t.install(p)
		t.sink = t.held
		t.begin()
		if !t.sink.IsZero() && t.listener != nil {
			t.listener.AllowClient(t.sink)
		}
		t.mu.Unlock()
		t.log.Info("telemetry: the telemetry buffer opened; telemetry is on", "dir", t.cfg.TelemetryDir())
		t.running.Go(t.heartbeats)
		return
	}
}

// beginCollecting starts shipping to a newly set sink. t.mu must be held.
func (t *runnerTelemetry) beginCollecting() {
	t.startShipper.Do(func() {
		t.running.Go(func() { t.shipper.Run(t.ctx) })
	})
}

// forget drops everything kept for a sink: the buffered records and their
// spill files, the job output followers and their read positions. t.mu must
// be held. Its failures go to t.log, which is never the teed logger, so
// logging here does not come back to t.mu.
func (t *runnerTelemetry) forget() {
	if err := t.buffer.Clear(); err != nil {
		t.log.Warn("telemetry: cannot delete the spill files", "err", err)
	}
	if err := t.shipper.Reset(); err != nil {
		t.log.Warn("telemetry: cannot delete the job output positions", "err", err)
	}
}

// Wait waits for the heartbeats and the shipper to stop after ctx is done.
func (t *runnerTelemetry) Wait() { t.running.Wait() }

// Stop gives the sink up to flushTimeout to confirm what is buffered, stops
// the heartbeats and the shipper, and spills what the sink did not confirm
// so the runner's next start sends it. The runner's runs should have ended
// already, so their run ends are among the records.
func (t *runnerTelemetry) Stop() {
	t.mu.RLock()
	off := t.buffer == nil
	t.mu.RUnlock()
	if off {
		t.cancel()
		t.Wait()
		// The buffer may have opened just after off was read.
		t.mu.RLock()
		defer t.mu.RUnlock()
		if t.buffer != nil {
			t.buffer.SpillRAM()
		}
		return
	}
	t.awaitEmptyBuffer()
	t.cancel()
	t.Wait()
	t.buffer.SpillRAM()
}

// awaitEmptyBuffer waits until the sink has confirmed every buffered record,
// or flushTimeout has passed.
func (t *runnerTelemetry) awaitEmptyBuffer() {
	timeout := time.NewTimer(t.flushTimeout)
	defer timeout.Stop()
	poll := time.NewTicker(10 * time.Millisecond)
	defer poll.Stop()
	for {
		if s := t.buffer.Stats(); s.RAMBytes == 0 && s.SpillBytes == 0 {
			return
		}
		select {
		case <-timeout.C:
			return
		case <-poll.C:
		}
	}
}

// SetListener gives Apply the listener whose allowed clients a new sink's
// key joins, and allows the sink held now.
func (t *runnerTelemetry) SetListener(l *transport.Listener) { t.setListener(l) }

func (t *runnerTelemetry) setListener(l clientAllower) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.listener = l
	if !t.sink.IsZero() {
		l.AllowClient(t.sink)
	}
}

// Accept serves the telemetry port: a connection from the sink's node
// becomes the one the exporter sends on; any other is closed.
func (t *runnerTelemetry) Accept(c net.Conn) {
	t.mu.RLock()
	sink := t.sink
	t.mu.RUnlock()
	if sink.IsZero() || !t.peerIs(c, sink) {
		c.Close()
		return
	}
	t.exporter.Attach(c)
	// A record naming another sink may have come while c was attached;
	// Apply detached the connection held then, which was not yet c.
	t.mu.RLock()
	moved := t.sink != sink
	t.mu.RUnlock()
	if moved {
		t.exporter.Detach()
	}
}

// Apply takes up a newer sink record; it is sshsrv's OnSinkRecord, so it
// must not block. A new sink's key is allowed to connect and the old sink's
// connection is dropped. No key stops collection and deletes what was kept.
// With the buffer not open it only remembers the sink for when it opens.
func (t *runnerTelemetry) Apply(rec trust.SinkRecord) {
	t.mu.Lock()
	if t.buffer == nil {
		t.held = rec.NodeKey
		if rec.NodeKey.IsZero() {
			t.retiredWhileOff = true
		}
		t.mu.Unlock()
		return
	}
	old := t.sink
	if rec.NodeKey == old {
		t.mu.Unlock()
		return
	}
	t.sink = rec.NodeKey
	if !old.IsZero() {
		t.exporter.Detach()
	}
	switch {
	case rec.NodeKey.IsZero():
		t.forget()
	case old.IsZero():
		t.beginCollecting()
	}
	if !rec.NodeKey.IsZero() && t.listener != nil {
		t.listener.AllowClient(rec.NodeKey)
	}
	t.mu.Unlock()
}

// add keeps the record build makes, if a sink is set. Records are built only
// then.
func (t *runnerTelemetry) add(k shipper.Kind, build func() []byte) {
	t.mu.RLock()
	defer t.mu.RUnlock()
	if !t.sink.IsZero() {
		t.buffer.Add(k, build())
	}
}

func (t *runnerTelemetry) runEnded(e telemetry.RunEnd) {
	t.add(shipper.Logs, func() []byte { return telemetry.RunEndLog(t.resource, e) })
}

// followRun ships a run's job output while a sink is set. The follower
// starts holding t.mu, so a sink removed meanwhile resets it.
func (t *runnerTelemetry) followRun(runID, logPath string) {
	t.mu.RLock()
	defer t.mu.RUnlock()
	if !t.sink.IsZero() {
		t.shipper.FollowRun(t.ctx, runID, logPath, func() bool { return t.r.Active(runID) })
	}
}

// forgetRun stops shipping a run's job output, letting go of its log, before
// the runner deletes the log for disk space.
func (t *runnerTelemetry) forgetRun(ctx context.Context, runID string) {
	t.mu.RLock()
	defer t.mu.RUnlock()
	if t.shipper != nil {
		t.shipper.Forget(ctx, runID)
	}
}

func (t *runnerTelemetry) shipperStats() telemetry.ShipperStats {
	s := t.buffer.Stats()
	return telemetry.ShipperStats{
		RAMBytes:   s.RAMBytes,
		SpillBytes: s.SpillBytes,
		OldestAge:  s.OldestAge,
		Dropped:    t.buffer.TakeDropped(),
	}
}

// heartbeats adds a heartbeat every HeartbeatInterval until ctx is done. The
// host is read even with no sink set, so the first heartbeat to a new sink
// covers only the interval before it. A host that can't be read still gets
// heartbeats, without host metrics; the failure is logged when it changes,
// so a system hostmetrics doesn't support logs it once.
func (t *runnerTelemetry) heartbeats() {
	src := telemetry.HeartbeatSource{
		Read:     t.readHost,
		Runs:     t.r.RunGauges,
		Shipper:  t.shipperStats,
		Reserved: t.r.UnusedReservations,
		Reserve:  t.cfg.OwnerReserve,
		ARCShare: t.cfg.ZFSCacheShare,
		Started:  t.started,
	}
	tick := time.NewTicker(t.cfg.HeartbeatInterval)
	defer tick.Stop()
	var lastAt time.Time
	var lastErr string
	for {
		select {
		case <-t.ctx.Done():
			return
		case now := <-tick.C:
			hb, err := src.Next(now)
			if err != nil {
				if err.Error() != lastErr {
					t.log.Warn("telemetry: cannot read the host; heartbeats go without host metrics", "err", err)
				}
				lastErr = err.Error()
				hb = telemetry.Heartbeat{
					At: now, PrevAt: lastAt, Uptime: now.Sub(src.Started),
					Runs: t.r.RunGauges(), Shipper: t.shipperStats(), NoHost: true,
				}
			} else {
				lastErr = ""
			}
			lastAt = now
			t.add(shipper.Metrics, func() []byte { return telemetry.HeartbeatMetrics(t.resource, hb) })
		}
	}
}

// Handler wraps h so that records at Info and above are also kept as runner
// log lines while a sink is set.
func (t *runnerTelemetry) Handler(h slog.Handler) slog.Handler {
	return &teeHandler{t: t, next: h}
}

// teeHandler passes every record to next and keeps a copy of those at Info
// and above.
type teeHandler struct {
	t    *runnerTelemetry
	next slog.Handler
	// attrs were given by WithAttrs, already nested in the groups open then.
	attrs []slog.Attr
	// groups are the groups opened by WithGroup, outermost first.
	groups []string
}

func (h *teeHandler) Enabled(ctx context.Context, l slog.Level) bool {
	return l >= slog.LevelInfo || h.next.Enabled(ctx, l)
}

func (h *teeHandler) Handle(ctx context.Context, r slog.Record) error {
	if r.Level >= slog.LevelInfo {
		h.t.add(shipper.Logs, func() []byte { return telemetry.RunnerLog(h.t.resource, h.withAttrs(r)) })
	}
	if !h.next.Enabled(ctx, r.Level) {
		return nil
	}
	return h.next.Handle(ctx, r)
}

// withAttrs returns r with the logger's attributes, and its own nested in
// the open groups.
func (h *teeHandler) withAttrs(r slog.Record) slog.Record {
	if len(h.attrs) == 0 && len(h.groups) == 0 {
		return r
	}
	out := slog.NewRecord(r.Time, r.Level, r.Message, r.PC)
	out.AddAttrs(h.attrs...)
	var own []slog.Attr
	r.Attrs(func(a slog.Attr) bool {
		own = append(own, a)
		return true
	})
	out.AddAttrs(nest(h.groups, own)...)
	return out
}

func (h *teeHandler) WithAttrs(as []slog.Attr) slog.Handler {
	c := *h
	c.next = h.next.WithAttrs(as)
	c.attrs = append(append([]slog.Attr(nil), h.attrs...), nest(h.groups, as)...)
	return &c
}

func (h *teeHandler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	c := *h
	c.next = h.next.WithGroup(name)
	c.groups = append(append([]string(nil), h.groups...), name)
	return &c
}

// nest wraps as in groups, outermost first.
func nest(groups []string, as []slog.Attr) []slog.Attr {
	if len(as) == 0 {
		return nil
	}
	for i := len(groups) - 1; i >= 0; i-- {
		as = []slog.Attr{{Key: groups[i], Value: slog.GroupValue(as...)}}
	}
	return as
}

// stopRunner stops r's runs, then telemetry. Each stopped run's end goes to
// telemetry, so telemetry must still be running to ship it.
func stopRunner(r *runner.Runner, tel *runnerTelemetry) {
	r.Close()
	tel.Stop()
}
