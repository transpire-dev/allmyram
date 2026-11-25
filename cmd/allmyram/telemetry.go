package main

import (
	"context"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"sync"
	"time"

	"tailscale.com/types/key"

	"allmyram/internal/hostmetrics"
	"allmyram/internal/otlplink"
	"allmyram/internal/runner"
	"allmyram/internal/shipper"
	"allmyram/internal/telemetry"
	"allmyram/internal/transport"
	"allmyram/internal/trust"
)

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
	// log gets telemetry's own lines and the shipper's. It must not lead
	// back into the buffer: a sink rejecting every batch would otherwise
	// make each rejection's warning the next rejected batch.
	log *slog.Logger
	// peerIs reports whether c comes from node k; transport.PeerIs, which
	// tests replace.
	peerIs func(c net.Conn, k key.NodePublic) bool
	// readHost reads the host for heartbeats.
	readHost func() (hostmetrics.Sample, error)

	ctx          context.Context
	startShipper sync.Once
	running      sync.WaitGroup

	// mu guards what follows. Records are added holding it for reading, so
	// none slips in after Apply has cleared the buffer.
	mu       sync.RWMutex
	sink     key.NodePublic // zero: no sink, nothing is kept
	listener *transport.Listener
	// followCtx bounds the job output followers started while this sink is
	// set; stopFollowing ends them when the sink is removed.
	followCtx     context.Context
	stopFollowing context.CancelFunc
}

// startTelemetry starts the runner's telemetry under the sink record rec
// (nil for none) until ctx is done. It sets r's run-end and log-path hooks,
// so it must be called before r.Reconcile.
func startTelemetry(ctx context.Context, cfg runner.Config, r *runner.Runner, rec *trust.SinkRecord, version string) (*runnerTelemetry, error) {
	t, err := newTelemetry(ctx, cfg, r, rec, version, slog.New(runnerLogHandler()))
	if err != nil {
		return nil, err
	}
	t.start()
	return t, nil
}

// newTelemetry sets up the runner's telemetry without starting it. Its own
// lines go to log.
func newTelemetry(ctx context.Context, cfg runner.Config, r *runner.Runner, rec *trust.SinkRecord, version string, log *slog.Logger) (*runnerTelemetry, error) {
	dir := filepath.Join(cfg.StateDir, "telemetry")
	buf, err := shipper.OpenBuffer(shipper.BufferOptions{Dir: dir, SpillCap: cfg.TelemetrySpillCap})
	if err != nil {
		return nil, err
	}
	res := telemetry.Resource{Runner: cfg.Name, Version: version, Platform: runtime.GOOS}
	exp := otlplink.NewExporter()
	t := &runnerTelemetry{
		cfg:      cfg,
		r:        r,
		resource: res,
		buffer:   buf,
		exporter: exp,
		shipper: &shipper.Shipper{
			Buffer:        buf,
			Sender:        exp,
			Resource:      res,
			PositionsFile: filepath.Join(dir, "positions.json"),
			Log:           log,
		},
		log:    log,
		peerIs: transport.PeerIs,
		readHost: func() (hostmetrics.Sample, error) {
			return hostmetrics.Read(hostmetrics.Paths{JobsCgroup: cfg.JobsCgroup, WardenCgroup: cfg.WardenCgroup})
		},
		ctx: ctx,
	}
	if rec != nil {
		t.sink = rec.NodeKey
	}
	return t, nil
}

// start sets the runner's hooks and starts the heartbeats, and the shipper
// if a sink is set.
func (t *runnerTelemetry) start() {
	t.mu.Lock()
	if t.sink.IsZero() {
		// Spill files left from when this runner had a sink.
		if err := t.buffer.Clear(); err != nil {
			t.log.Warn("telemetry: cannot delete the spill files", "err", err)
		}
	} else {
		t.beginCollecting()
	}
	t.mu.Unlock()
	t.r.OnRunEnd(t.runEnded)
	t.r.OnLogPath(t.followRun)
	t.running.Go(t.heartbeats)
}

// beginCollecting starts shipping to a newly set sink. t.mu must be held.
func (t *runnerTelemetry) beginCollecting() {
	t.followCtx, t.stopFollowing = context.WithCancel(t.ctx)
	t.startShipper.Do(func() {
		t.running.Go(func() { t.shipper.Run(t.ctx) })
	})
}

// Wait waits for the heartbeats and the shipper to stop after ctx is done.
func (t *runnerTelemetry) Wait() { t.running.Wait() }

// SetListener gives Apply the listener whose allowed clients a new sink's
// key joins, and allows the sink held now.
func (t *runnerTelemetry) SetListener(l *transport.Listener) {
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
func (t *runnerTelemetry) Apply(rec trust.SinkRecord) {
	t.mu.Lock()
	old := t.sink
	if rec.NodeKey == old {
		t.mu.Unlock()
		return
	}
	t.sink = rec.NodeKey
	if !old.IsZero() {
		t.exporter.Detach()
	}
	var clearErr error
	switch {
	case rec.NodeKey.IsZero():
		t.stopFollowing()
		clearErr = t.buffer.Clear()
	case old.IsZero():
		t.beginCollecting()
	}
	if !rec.NodeKey.IsZero() && t.listener != nil {
		t.listener.AllowClient(rec.NodeKey)
	}
	t.mu.Unlock()
	// Logged after unlocking: the line may come back through Handler.
	if clearErr != nil {
		t.log.Warn("telemetry: cannot delete the spill files", "err", clearErr)
	}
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

// followRun ships a run's job output while a sink is set.
func (t *runnerTelemetry) followRun(runID, logPath string) {
	t.mu.RLock()
	ctx := t.followCtx
	collecting := !t.sink.IsZero()
	t.mu.RUnlock()
	if !collecting {
		return
	}
	t.shipper.FollowRun(ctx, runID, logPath, func() bool { return t.r.Active(runID) })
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
		Reserve:  t.cfg.OwnerReserve,
		ARCShare: t.cfg.ZFSCacheShare,
		Started:  time.Now(),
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

// runnerLogHandler is where the runner's log lines are written: stderr,
// which systemd keeps in the journal. The slog default handler can't be
// wrapped for this: it writes through the log package, which
// slog.SetDefault points back at the new default handler.
func runnerLogHandler() slog.Handler {
	return slog.NewTextHandler(os.Stderr, nil)
}

// buildVersion is the version this binary was built as: its VCS revision
// when the build recorded one, otherwise the module version.
func buildVersion() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "unknown"
	}
	version := info.Main.Version
	modified := false
	for _, s := range info.Settings {
		switch s.Key {
		case "vcs.revision":
			version = s.Value
		case "vcs.modified":
			modified = s.Value == "true"
		}
	}
	if modified {
		version += "-modified"
	}
	return version
}
