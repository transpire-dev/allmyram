package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"tailscale.com/types/key"

	"allmyram/internal/otlplink"
	"allmyram/internal/runner"
	"allmyram/internal/sink"
	"allmyram/internal/telemetry"
	"allmyram/internal/trust"
)

// syncBuffer is a log destination safe for concurrent writers.
type syncBuffer struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// hostUnsupportedLine is what the heartbeat logs, once, on a system
// hostmetrics can't read.
const hostUnsupportedLine = "telemetry: cannot read the host; heartbeats go without host metrics"

// telemetryRig is a runner's telemetry with one loopback telemetry port per
// sink key. tailcat is not used: a connection counts as coming from a key's
// node when it arrived on that key's port.
type telemetryRig struct {
	t     *testing.T
	cfg   runner.Config
	tel   *runnerTelemetry
	logs  *syncBuffer
	ports map[key.NodePublic]string
}

func newTelemetryRig(t *testing.T, rec *trust.SinkRecord, sinkKeys ...key.NodePublic) *telemetryRig {
	t.Helper()
	cfg := runner.Config{
		Name:              "smaug",
		StateDir:          t.TempDir(),
		OwnerReserve:      4 << 30,
		ZFSCacheShare:     0.5,
		HeartbeatInterval: 50 * time.Millisecond,
		TelemetrySpillCap: 64 << 20,
	}
	r := runner.New(cfg, nil)
	t.Cleanup(r.Close)

	ctx, cancel := context.WithCancel(context.Background())
	logs := &syncBuffer{}
	tel, err := newTelemetry(ctx, cfg, r, rec, "test", slog.New(slog.NewTextHandler(logs, nil)))
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	g := &telemetryRig{t: t, cfg: cfg, tel: tel, logs: logs, ports: map[key.NodePublic]string{}}

	var listeners []net.Listener
	for _, k := range sinkKeys {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		listeners = append(listeners, ln)
		g.ports[k] = ln.Addr().String()
	}
	tel.peerIs = func(c net.Conn, k key.NodePublic) bool { return c.LocalAddr().String() == g.ports[k] }
	tel.start()

	var accepting sync.WaitGroup
	for _, ln := range listeners {
		accepting.Go(func() {
			for {
				c, err := ln.Accept()
				if err != nil {
					return
				}
				tel.Accept(c)
			}
		})
	}
	t.Cleanup(func() {
		cancel()
		for _, ln := range listeners {
			ln.Close()
		}
		accepting.Wait()
		tel.Wait()
		g.checkLogs()
	})
	return g
}

// checkLogs fails the test on any telemetry log line but the one a system
// without host readings gives.
func (g *telemetryRig) checkLogs() {
	g.t.Helper()
	logs := g.logs.String()
	if runtime.GOOS != "linux" {
		if n := strings.Count(logs, hostUnsupportedLine); n > 1 {
			g.t.Errorf("unsupported host reading logged %d times, want at most once:\n%s", n, logs)
		}
		var rest []string
		for _, line := range strings.Split(strings.TrimSpace(logs), "\n") {
			if line != "" && !strings.Contains(line, hostUnsupportedLine) {
				rest = append(rest, line)
			}
		}
		logs = strings.Join(rest, "\n")
	}
	if logs != "" {
		g.t.Errorf("unexpected telemetry log:\n%s", logs)
	}
}

func (g *telemetryRig) spillFiles() []string {
	g.t.Helper()
	names, err := filepath.Glob(filepath.Join(g.cfg.StateDir, "telemetry", "spill.*"))
	if err != nil {
		g.t.Fatal(err)
	}
	return names
}

func (g *telemetryRig) bufferEmpty() bool {
	s := g.tel.buffer.Stats()
	return s.RAMBytes == 0 && s.SpillBytes == 0
}

// dialRaw connects to k's telemetry port as a bare TCP peer.
func (g *telemetryRig) dialRaw(k key.NodePublic) net.Conn {
	g.t.Helper()
	c, err := net.Dial("tcp", g.ports[k])
	if err != nil {
		g.t.Fatal(err)
	}
	g.t.Cleanup(func() { c.Close() })
	return c
}

// assertClosedUnused waits for the runner to close c, and fails if it sent
// anything on it first.
func assertClosedUnused(t *testing.T, c net.Conn) {
	t.Helper()
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	b, err := io.ReadAll(c)
	if err != nil {
		t.Fatalf("connection not closed by the runner: %v", err)
	}
	if len(b) != 0 {
		t.Fatalf("runner sent %d bytes on a connection it should have refused", len(b))
	}
}

// watchedConn reports when the sink's side of a connection is closed.
type watchedConn struct {
	net.Conn
	once   sync.Once
	closed chan struct{}
}

func (c *watchedConn) Close() error {
	c.once.Do(func() { close(c.closed) })
	return c.Conn.Close()
}

// testSink is a real sink for one runner: a Collector dialing the runner's
// telemetry port for key, storing into a sink.Store.
type testSink struct {
	dir    string
	dialed chan *watchedConn
	logs   *syncBuffer
}

func (g *telemetryRig) startSink(k key.NodePublic) *testSink {
	t := g.t
	t.Helper()
	s := &testSink{dir: t.TempDir(), dialed: make(chan *watchedConn, 100), logs: &syncBuffer{}}
	store, err := sink.OpenStore(sink.StoreOptions{Dir: s.dir})
	if err != nil {
		t.Fatal(err)
	}
	addr := g.ports[k]
	c := &otlplink.Collector{
		Runner: "smaug",
		Dial: func(ctx context.Context) (net.Conn, error) {
			conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", addr)
			if err != nil {
				return nil, err
			}
			w := &watchedConn{Conn: conn, closed: make(chan struct{})}
			select {
			case s.dialed <- w:
			default:
			}
			return w, nil
		},
		Handle: store.Append,
		Log:    slog.New(slog.NewTextHandler(s.logs, nil)),
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		c.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
		if logs := s.logs.String(); logs != "" {
			t.Errorf("unexpected sink log:\n%s", logs)
		}
	})
	return s
}

// lines returns every line the sink has stored.
func (s *testSink) lines(t *testing.T) []string {
	t.Helper()
	names, err := filepath.Glob(filepath.Join(s.dir, "*.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, name := range names {
		b, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		lines = append(lines, strings.Split(strings.TrimSpace(string(b)), "\n")...)
	}
	return lines
}

// waitForLine waits for a stored line holding every one of parts.
func (s *testSink) waitForLine(t *testing.T, parts ...string) string {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
	lines:
		for _, line := range s.lines(t) {
			for _, p := range parts {
				if !strings.Contains(line, p) {
					continue lines
				}
			}
			return line
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("no line holding %q reached the sink; it has:\n%s", parts, strings.Join(s.lines(t), "\n"))
	return ""
}

func sinkRecord(k key.NodePublic, signed time.Time) *trust.SinkRecord {
	return &trust.SinkRecord{Signed: signed, NodeKey: k}
}

func newNodeKey() key.NodePublic { return key.NewNode().Public() }

// A runner without a sink record keeps nothing: no heartbeats or log lines
// are buffered, nothing is spilled, and the telemetry port refuses everyone.
func TestNoSinkRecordCollectsNothing(t *testing.T) {
	k := newNodeKey()
	g := newTelemetryRig(t, nil, k)
	log := slog.New(g.tel.Handler(slog.NewTextHandler(io.Discard, nil)))
	log.Info("a runner line with nowhere to go")
	time.Sleep(6 * g.cfg.HeartbeatInterval)
	if !g.bufferEmpty() {
		t.Errorf("buffer holds %+v with no sink", g.tel.buffer.Stats())
	}
	if files := g.spillFiles(); len(files) != 0 {
		t.Errorf("spill files with no sink: %v", files)
	}
	assertClosedUnused(t, g.dialRaw(k))
}

// Spill files left by a runner that has since lost its sink are deleted at
// start.
func TestNoSinkRecordDeletesLeftoverSpill(t *testing.T) {
	stateDir := t.TempDir()
	dir := filepath.Join(stateDir, "telemetry")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := runner.Config{Name: "smaug", StateDir: stateDir, HeartbeatInterval: time.Hour, TelemetrySpillCap: 64 << 20}
	r := runner.New(cfg, nil)
	t.Cleanup(r.Close)
	// A spill file holding one record: kind 1 (logs), length 1, one byte.
	if err := os.WriteFile(filepath.Join(dir, "spill.0"), []byte{1, 1, 'x'}, 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	tel, err := newTelemetry(ctx, cfg, r, nil, "test", slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	tel.start()
	cancel()
	tel.Wait()
	if _, err := os.Stat(filepath.Join(dir, "spill.0")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("leftover spill file kept with no sink: %v", err)
	}
}

// With a sink record, heartbeats reach the sink. hostmetrics.Read is
// Linux-only: elsewhere the heartbeat carries the runner and shipper metrics
// only.
func TestHeartbeatReachesSink(t *testing.T) {
	k := newNodeKey()
	g := newTelemetryRig(t, sinkRecord(k, time.Now()), k)
	s := g.startSink(k)
	parts := []string{`"allmyram.runner.uptime"`, `"allmyram.shipper.ram"`, `"allmyram-runner"`, `"smaug"`}
	if runtime.GOOS == "linux" {
		parts = append(parts, `"allmyram.host.memory.hoardable"`)
	}
	line := s.waitForLine(t, parts...)
	if runtime.GOOS != "linux" && strings.Contains(line, "allmyram.host.") {
		t.Errorf("heartbeat without a host reading carries host metrics: %s", line)
	}
}

func TestRunEndReachesSink(t *testing.T) {
	k := newNodeKey()
	g := newTelemetryRig(t, sinkRecord(k, time.Now()), k)
	s := g.startSink(k)
	finished := time.Now()
	g.tel.runEnded(telemetry.RunEnd{
		RunID: "r-00000000000000aa", Reason: "Completed",
		Created: finished.Add(-time.Minute), Finished: finished, MemoryLimit: 1 << 30,
	})
	s.waitForLine(t, `"allmyram.run.end"`, `"r-00000000000000aa"`)
}

// The runner's own log lines at Info and above reach the sink, with the
// attributes given to the logger; Debug lines do not. Every line still goes
// to the handler the tee wraps.
func TestRunnerLogsReachSink(t *testing.T) {
	k := newNodeKey()
	g := newTelemetryRig(t, sinkRecord(k, time.Now()), k)
	s := g.startSink(k)
	local := &syncBuffer{}
	log := slog.New(g.tel.Handler(slog.NewTextHandler(local, &slog.HandlerOptions{Level: slog.LevelDebug})))
	log.Debug("runner debug line")
	log.With("run_id", "r-00000000000000bb").Warn("runner warning line", "attempt", 2)

	line := s.waitForLine(t, `"runner warning line"`)
	for _, want := range []string{`"run_id"`, `"r-00000000000000bb"`, `"attempt"`} {
		if !strings.Contains(line, want) {
			t.Errorf("runner log line lacks %s: %s", want, line)
		}
	}
	for _, line := range s.lines(t) {
		if strings.Contains(line, "runner debug line") {
			t.Errorf("a Debug line reached the sink: %s", line)
		}
	}
	for _, want := range []string{"runner debug line", "runner warning line"} {
		if !strings.Contains(local.String(), want) {
			t.Errorf("wrapped handler did not get %q:\n%s", want, local)
		}
	}
}

// Only the node named by the sink record gets the telemetry: a connection
// from another peer is closed with nothing sent on it.
func TestOnlySinkKeyAttaches(t *testing.T) {
	sinkKey, other := newNodeKey(), newNodeKey()
	g := newTelemetryRig(t, sinkRecord(sinkKey, time.Now()), sinkKey, other)
	s := g.startSink(sinkKey)
	s.waitForLine(t, `"allmyram.runner.uptime"`)
	assertClosedUnused(t, g.dialRaw(other))
	// The refused peer did not take the sink's place.
	before := len(s.lines(t))
	deadline := time.Now().Add(10 * time.Second)
	for len(s.lines(t)) == before {
		if time.Now().After(deadline) {
			t.Fatal("the sink stopped receiving after another peer connected")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// A newer sink record naming another node drops the old sink's connection,
// and the new sink's connection attaches.
func TestNewSinkRecordSwitchesSink(t *testing.T) {
	oldKey, newKey := newNodeKey(), newNodeKey()
	signed := time.Now()
	g := newTelemetryRig(t, sinkRecord(oldKey, signed), oldKey, newKey)
	oldSink := g.startSink(oldKey)
	oldSink.waitForLine(t, `"allmyram.runner.uptime"`)
	first := <-oldSink.dialed

	g.tel.Apply(*sinkRecord(newKey, signed.Add(time.Minute)))
	select {
	case <-first.closed:
	case <-time.After(10 * time.Second):
		t.Fatal("the old sink's connection is still open")
	}
	newSink := g.startSink(newKey)
	newSink.waitForLine(t, `"allmyram.runner.uptime"`)
	// The old sink redials, and is refused.
	select {
	case again := <-oldSink.dialed:
		select {
		case <-again.closed:
		case <-time.After(10 * time.Second):
			t.Fatal("the old sink's new connection was not refused")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the old sink did not redial")
	}
}

// A sink record with no key stops collection: the spill files are deleted
// and nothing more is kept.
func TestNoSinkRecordClearsTelemetry(t *testing.T) {
	k := newNodeKey()
	signed := time.Now()
	g := newTelemetryRig(t, sinkRecord(k, signed), k)
	log := slog.New(g.tel.Handler(slog.NewTextHandler(io.Discard, nil)))
	// No sink is connected, so lines past the 1 MiB RAM buffer spill.
	big := strings.Repeat("x", 600<<10)
	for range 3 {
		log.Info(big)
	}
	if len(g.spillFiles()) == 0 {
		t.Fatalf("nothing spilled; buffer holds %+v", g.tel.buffer.Stats())
	}

	g.tel.Apply(*sinkRecord(key.NodePublic{}, signed.Add(time.Minute)))
	if files := g.spillFiles(); len(files) != 0 {
		t.Errorf("spill files kept after the sink was removed: %v", files)
	}
	log.Info(big)
	time.Sleep(6 * g.cfg.HeartbeatInterval)
	if !g.bufferEmpty() {
		t.Errorf("buffer holds %+v after the sink was removed", g.tel.buffer.Stats())
	}
	if files := g.spillFiles(); len(files) != 0 {
		t.Errorf("spill files after the sink was removed: %v", files)
	}
	assertClosedUnused(t, g.dialRaw(k))
}
