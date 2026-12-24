// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"errors"
	"io"
	"log"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"tailscale.com/types/key"

	"allmyram.org/internal/hostmetrics"
	"allmyram.org/internal/otlplink"
	"allmyram.org/internal/runner"
	"allmyram.org/internal/shipper"
	"allmyram.org/internal/sink"
	"allmyram.org/internal/telemetry"
	"allmyram.org/internal/trust"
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

// take returns what was written so far and clears it.
func (b *syncBuffer) take() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.buf.String()
	b.buf.Reset()
	return s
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
	r     *runner.Runner
	tel   *runnerTelemetry
	logs  *syncBuffer
	ports map[key.NodePublic]string
}

func newTelemetryRig(t *testing.T, rec *trust.SinkRecord, sinkKeys ...key.NodePublic) *telemetryRig {
	t.Helper()
	return newTelemetryRigIn(t, t.TempDir(), rec, sinkKeys...)
}

// newTelemetryRigIn is newTelemetryRig over an existing state directory.
func newTelemetryRigIn(t *testing.T, stateDir string, rec *trust.SinkRecord, sinkKeys ...key.NodePublic) *telemetryRig {
	t.Helper()
	return newTelemetryRigWith(t, stateDir, nil, rec, sinkKeys...)
}

// newTelemetryRigWith is newTelemetryRigIn over a runner that has backend.
func newTelemetryRigWith(t *testing.T, stateDir string, backend runner.Backend, rec *trust.SinkRecord, sinkKeys ...key.NodePublic) *telemetryRig {
	t.Helper()
	return newTelemetryRigReading(t, stateDir, backend, nil, rec, sinkKeys...)
}

// newTelemetryRigReading is newTelemetryRigWith whose heartbeats read the
// host with readHost, or with hostmetrics.Read when readHost is nil.
func newTelemetryRigReading(t *testing.T, stateDir string, backend runner.Backend, readHost func() (hostmetrics.Sample, error), rec *trust.SinkRecord, sinkKeys ...key.NodePublic) *telemetryRig {
	t.Helper()
	cfg := runner.Config{
		Name:              "smaug",
		StateDir:          stateDir,
		RepoDir:           filepath.Join(stateDir, "repos"),
		StagingRoot:       filepath.Join(stateDir, "staging"),
		DefaultTimeLimit:  2 * time.Hour,
		OwnerReserve:      4 << 30,
		ZFSCacheShare:     0.5,
		HeartbeatInterval: 50 * time.Millisecond,
		TelemetrySpillCap: 64 << 20,
	}
	r := runner.New(cfg, backend)
	t.Cleanup(r.Close)

	ctx, cancel := context.WithCancel(context.Background())
	logs := &syncBuffer{}
	tel := newTelemetry(ctx, cfg, r, rec, "test", slog.New(slog.NewTextHandler(logs, nil)))
	g := &telemetryRig{t: t, cfg: cfg, r: r, tel: tel, logs: logs, ports: map[key.NodePublic]string{}}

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
	if readHost != nil {
		tel.readHost = readHost
	}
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

// checkLogs fails the test on any telemetry log line but the one a host
// hostmetrics can't read gives: macOS, and a Linux whose /proc lacks what the
// reader needs, as a gVisor sandbox's has no /proc/pressure.
func (g *telemetryRig) checkLogs() {
	g.t.Helper()
	logs := g.logs.String()
	if n := strings.Count(logs, hostUnsupportedLine); n > 1 {
		g.t.Errorf("unsupported host reading logged %d times, want at most once:\n%s", n, logs)
	}
	var rest []string
	for _, line := range strings.Split(strings.TrimSpace(logs), "\n") {
		if line != "" && !strings.Contains(line, hostUnsupportedLine) {
			rest = append(rest, line)
		}
	}
	if logs = strings.Join(rest, "\n"); logs != "" {
		g.t.Errorf("unexpected telemetry log:\n%s", logs)
	}
}

// hostReadable reports whether the heartbeat can read this host's metrics:
// macOS, or Linux with the pressure files hostmetrics reads. A gVisor
// sandbox is Linux without them. On Linux this tests only that the files can
// be opened; whether the heartbeat then carries the gauges is what the
// caller checks.
func hostReadable() bool {
	switch runtime.GOOS {
	case "darwin":
		return true
	case "linux":
	default:
		return false
	}
	for _, name := range []string{"/proc/pressure/memory", "/proc/pressure/cpu"} {
		f, err := os.Open(name)
		if err != nil {
			return false
		}
		f.Close()
	}
	return true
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
	t.Parallel()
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
	t.Parallel()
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
	tel := newTelemetry(ctx, cfg, r, nil, "test", slog.New(slog.NewTextHandler(io.Discard, nil)))
	tel.start()
	cancel()
	tel.Wait()
	if _, err := os.Stat(filepath.Join(dir, "spill.0")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("leftover spill file kept with no sink: %v", err)
	}
}

// With a sink record, heartbeats reach the sink. hostmetrics.Read reads
// Linux with /proc/pressure and macOS: where it can't read, the heartbeat
// carries the runner and shipper metrics only.
func TestHeartbeatReachesSink(t *testing.T) {
	t.Parallel()
	k := newNodeKey()
	g := newTelemetryRig(t, sinkRecord(k, time.Now()), k)
	s := g.startSink(k)
	parts := []string{`"allmyram.runner.uptime"`, `"allmyram.shipper.ram"`, `"allmyram-runner"`, `"smaug"`}
	host := hostReadable()
	if host {
		parts = append(parts, `"allmyram.host.memory.hoardable"`, `"allmyram.host.memory.available_for_jobs"`)
	}
	mac := runtime.GOOS == "darwin"
	if mac {
		parts = append(parts, `"allmyram.host.memory.pressure_level"`)
	}
	line := s.waitForLine(t, parts...)
	if !host && strings.Contains(line, "allmyram.host.") {
		t.Errorf("heartbeat without a host reading carries host metrics: %s", line)
	}
	// A Mac has a pressure level in place of stall percentages, and its
	// warden runs inside the VM.
	if mac {
		for _, name := range []string{`"allmyram.host.memory.pressure"`, `"allmyram.host.cpu.pressure"`, `"allmyram.warden.memory"`} {
			if strings.Contains(line, name) {
				t.Errorf("a Mac's heartbeat carries %s: %s", name, line)
			}
		}
	}
}

// A host hostmetrics can't read still gets heartbeats, without host
// metrics, and the failure is logged once however many heartbeats go out.
func TestHeartbeatWithoutHostReadingCarriesNoHostMetrics(t *testing.T) {
	t.Parallel()
	k := newNodeKey()
	unsupported := func() (hostmetrics.Sample, error) { return hostmetrics.Sample{}, errors.ErrUnsupported }
	g := newTelemetryRigReading(t, t.TempDir(), nil, unsupported, sinkRecord(k, time.Now()), k)
	s := g.startSink(k)
	s.waitForLine(t, `"allmyram.runner.uptime"`)
	time.Sleep(3 * g.cfg.HeartbeatInterval)
	for _, line := range s.lines(t) {
		if strings.Contains(line, "allmyram.host.") {
			t.Errorf("heartbeat without a host reading carries host metrics: %s", line)
		}
	}
	if n := strings.Count(g.logs.String(), hostUnsupportedLine); n != 1 {
		t.Errorf("unsupported host reading logged %d times, want once:\n%s", n, g.logs.String())
	}
}

func TestRunEndReachesSink(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	// The old sink says why it is turned away.
	const refused = "runner closed the telemetry connection at once; its telemetry may be off, it may not have its sink record yet, or its sink record may not name this sink"
	deadline := time.Now().Add(10 * time.Second)
	for !strings.Contains(oldSink.logs.String(), refused) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := oldSink.logs.take(); strings.Count(got, refused) != 1 || strings.Count(got, "\n") != 1 {
		t.Errorf("old sink logs = %q, want one warning that the runner refused it", got)
	}
}

// A sink record with no key stops collection: the spill files are deleted
// and nothing more is kept.
func TestNoSinkRecordClearsTelemetry(t *testing.T) {
	t.Parallel()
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

func (g *telemetryRig) positionsFile() string {
	return filepath.Join(g.cfg.StateDir, "telemetry", "positions.json")
}

func (g *telemetryRig) assertNoPositionsFile() {
	g.t.Helper()
	if _, err := os.Stat(g.positionsFile()); !errors.Is(err, os.ErrNotExist) {
		g.t.Errorf("job output positions kept: %v", err)
	}
}

// startRun records runID as running and writes its CRI log, returning the
// log's path.
func (g *telemetryRig) startRun(runID string, lines ...string) string {
	g.t.Helper()
	store := runner.Store{Dir: filepath.Join(g.cfg.StateDir, "runs")}
	if err := store.Put(runner.Record{RunID: runID, State: runner.Running, Created: time.Now()}); err != nil {
		g.t.Fatal(err)
	}
	logPath := filepath.Join(g.t.TempDir(), "0.log")
	appendCRI(g.t, logPath, lines...)
	return logPath
}

func appendCRI(t *testing.T, path string, lines ...string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	for _, l := range lines {
		if _, err := f.WriteString(l + "\n"); err != nil {
			t.Fatal(err)
		}
	}
}

// The runner's teed logger writes to the journal exactly as Go's default
// logger does, which allmyram-warden install reads the egress self-check verdict from.
func TestRunnerLoggerKeepsJournalFormat(t *testing.T) {
	k := newNodeKey()
	g := newTelemetryRig(t, sinkRecord(k, time.Now()), k)
	s := g.startSink(k)
	journal := &syncBuffer{}
	prevOut, prevFlags := log.Writer(), log.Flags()
	log.SetOutput(journal)
	t.Cleanup(func() { log.SetOutput(prevOut); log.SetFlags(prevFlags) })

	// As serveRunner makes the runner's logger.
	runnerLog := slog.New(g.tel.Handler(slog.Default().Handler()))
	runnerLog.Info("egress self-check", "passed", true, "run_id", "r-00000000000000cc", "pod_ip", "10.78.0.10")
	slog.Default().Info("egress self-check", "passed", true, "run_id", "r-00000000000000cc", "pod_ip", "10.78.0.10")

	// The installer's line_start, followed by its verdict match.
	verdict := regexp.MustCompile(`^[0-9]{4}/[0-9]{2}/[0-9]{2} [0-9]{2}:[0-9]{2}:[0-9]{2} (INFO|ERROR) egress self-check passed=true( |$)`)
	lines := strings.Split(strings.TrimSuffix(journal.String(), "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("journal = %q, want two lines", journal)
	}
	for _, line := range lines {
		if !verdict.MatchString(line) {
			t.Errorf("journal line %q does not match the installer's verdict pattern", line)
		}
	}
	// The same but for the timestamp, which may have ticked between them.
	if lines[0][20:] != lines[1][20:] {
		t.Errorf("runner logger wrote %q, the default logger %q", lines[0], lines[1])
	}
	s.waitForLine(t, `"egress self-check"`, `"r-00000000000000cc"`)
}

// With no sink, a run's job output is not followed: no read position is
// kept.
func TestJobOutputNotFollowedWithoutSink(t *testing.T) {
	t.Parallel()
	g := newTelemetryRig(t, nil)
	logPath := g.startRun("r-00000000000000dd", "2026-11-25T12:00:00Z stdout F one")
	g.tel.followRun("r-00000000000000dd", logPath)
	time.Sleep(6 * g.cfg.HeartbeatInterval)
	g.assertNoPositionsFile()
}

// Removing the sink stops the job output followers and forgets their read
// positions: a later sink gets none of the run's output.
func TestNoSinkRecordStopsJobOutput(t *testing.T) {
	t.Parallel()
	oldKey, newKey := newNodeKey(), newNodeKey()
	signed := time.Now()
	g := newTelemetryRig(t, sinkRecord(oldKey, signed), oldKey, newKey)
	oldSink := g.startSink(oldKey)
	runID := "r-00000000000000ee"
	logPath := g.startRun(runID, "2026-11-25T12:00:00Z stdout F one")
	g.tel.followRun(runID, logPath)
	oldSink.waitForLine(t, `"one\n"`, runID)

	g.tel.Apply(*sinkRecord(key.NodePublic{}, signed.Add(time.Minute)))
	g.assertNoPositionsFile()
	g.tel.Apply(*sinkRecord(newKey, signed.Add(2*time.Minute)))
	newSink := g.startSink(newKey)
	appendCRI(t, logPath, "2026-11-25T12:00:01Z stdout F two")
	newSink.waitForLine(t, `"allmyram.runner.uptime"`)
	time.Sleep(6 * g.cfg.HeartbeatInterval)
	for _, line := range newSink.lines(t) {
		if strings.Contains(line, runID) {
			t.Errorf("the new sink got the old run's output: %s", line)
		}
	}
	g.assertNoPositionsFile()
}

// A runner that starts without a sink forgets the read positions an earlier
// sink left, so a later sink doesn't get that old output.
func TestSinklessStartForgetsPositions(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	runID := "r-00000000000000ff"
	logPath := filepath.Join(t.TempDir(), "0.log")
	appendCRI(t, logPath, "2026-11-25T12:00:00Z stdout F old output")
	if err := os.MkdirAll(filepath.Join(stateDir, "telemetry"), 0o700); err != nil {
		t.Fatal(err)
	}
	positions := `{"` + runID + `":{"LogPath":"` + logPath + `","From":{"stdout":0}}}`
	if err := os.WriteFile(filepath.Join(stateDir, "telemetry", "positions.json"), []byte(positions), 0o600); err != nil {
		t.Fatal(err)
	}

	k := newNodeKey()
	g := newTelemetryRigIn(t, stateDir, nil, k)
	g.assertNoPositionsFile()
	g.tel.Apply(*sinkRecord(k, time.Now()))
	s := g.startSink(k)
	s.waitForLine(t, `"allmyram.runner.uptime"`)
	time.Sleep(6 * g.cfg.HeartbeatInterval)
	for _, line := range s.lines(t) {
		if strings.Contains(line, runID) {
			t.Errorf("the sink got output from before the runner lost its sink: %s", line)
		}
	}
}

// allowedClients records the keys a listener was told to allow.
type allowedClients struct {
	mu   sync.Mutex
	keys []key.NodePublic
}

func (a *allowedClients) AllowClient(k key.NodePublic) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.keys = append(a.keys, k)
}

func (a *allowedClients) got() []key.NodePublic {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]key.NodePublic(nil), a.keys...)
}

// A sink record taken up before the listener exists is allowed once the
// listener is set; later ones are allowed as they come, and no key allows
// nothing.
func TestSinkKeyAllowedOnListener(t *testing.T) {
	t.Parallel()
	first, second, third := newNodeKey(), newNodeKey(), newNodeKey()
	signed := time.Now()
	g := newTelemetryRig(t, sinkRecord(first, signed))
	g.tel.Apply(*sinkRecord(second, signed.Add(time.Minute)))

	allowed := &allowedClients{}
	g.tel.setListener(allowed)
	if got := allowed.got(); !slices.Equal(got, []key.NodePublic{second}) {
		t.Fatalf("allowed %v once the listener was set, want only the held sink %v", got, second)
	}
	g.tel.Apply(*sinkRecord(third, signed.Add(2*time.Minute)))
	g.tel.Apply(*sinkRecord(key.NodePublic{}, signed.Add(3*time.Minute)))
	if got := allowed.got(); !slices.Equal(got, []key.NodePublic{second, third}) {
		t.Fatalf("allowed %v, want %v", got, []key.NodePublic{second, third})
	}
}

// A runner whose telemetry buffer can't open runs without telemetry, with
// an error in its log: telemetry never stops the runner taking jobs.
func TestTelemetryOffWhenBufferCannotOpen(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	// A file where the telemetry directory belongs.
	if err := os.WriteFile(filepath.Join(stateDir, "telemetry"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := runner.Config{Name: "smaug", StateDir: stateDir, HeartbeatInterval: 10 * time.Millisecond, TelemetrySpillCap: 64 << 20}
	r := runner.New(cfg, nil)
	t.Cleanup(r.Close)
	k := newNodeKey()
	logs := &syncBuffer{}
	ctx, cancel := context.WithCancel(context.Background())
	tel := newTelemetry(ctx, cfg, r, sinkRecord(k, time.Now()), "test", slog.New(slog.NewTextHandler(logs, nil)))
	tel.start()
	allowed := &allowedClients{}
	tel.setListener(allowed)
	tel.Apply(*sinkRecord(newNodeKey(), time.Now().Add(time.Minute)))
	slog.New(tel.Handler(slog.NewTextHandler(io.Discard, nil))).Info("a line with nowhere to go")
	time.Sleep(5 * cfg.HeartbeatInterval)
	runnerEnd, sinkEnd := net.Pipe()
	defer sinkEnd.Close()
	tel.Accept(runnerEnd)
	if _, err := sinkEnd.Read(make([]byte, 1)); err == nil {
		t.Error("the telemetry port served a connection with telemetry off")
	}
	cancel()
	tel.Wait()
	if got := allowed.got(); len(got) != 0 {
		t.Errorf("sink keys allowed with telemetry off: %v", got)
	}
	out := logs.String()
	if strings.Count(out, "level=ERROR") != 1 || strings.Count(out, "\n") != 1 || !strings.Contains(out, "running without telemetry") || !strings.Contains(out, filepath.Join(stateDir, "telemetry")) {
		t.Errorf("telemetry logs = %q, want one error naming the directory", out)
	}
}

// A buffer that can't open at start doesn't switch telemetry off for good:
// once the directory can be made, the runner opens the buffer, logs that
// telemetry is on, and the sink record it held reaches the sink.
func TestTelemetryOpensBufferOnceItCan(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	blocker := filepath.Join(stateDir, "telemetry")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	k := newNodeKey()
	g := newTelemetryRigIn(t, stateDir, sinkRecord(k, time.Now()), k)
	allowed := &allowedClients{}
	g.tel.setListener(allowed)
	time.Sleep(3 * g.cfg.HeartbeatInterval) // still failing: it must not log again
	if err := os.Remove(blocker); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(g.logs.String(), "telemetry is on") {
		if time.Now().After(deadline) {
			t.Fatalf("telemetry never opened its buffer; log:\n%s", g.logs.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := allowed.got(); !slices.Equal(got, []key.NodePublic{k}) {
		t.Errorf("allowed %v once the buffer opened, want the held sink %v", got, k)
	}
	s := g.startSink(k)
	s.waitForLine(t, `"allmyram.runner.uptime"`)

	// A host the runner can't read adds its own line.
	var lines []string
	for _, l := range strings.Split(strings.TrimSpace(g.logs.take()), "\n") {
		if !strings.Contains(l, hostUnsupportedLine) {
			lines = append(lines, l)
		}
	}
	out := strings.Join(lines, "\n")
	if strings.Count(out, "level=ERROR") != 1 || strings.Count(out, "telemetry is on") != 1 || len(lines) != 2 {
		t.Errorf("telemetry logs = %q, want one error for the failed open and one line when it opened", out)
	}
}

// A sink retired while the buffer can't open is still retired when it
// opens: what an earlier sink left in the spill files is deleted, not sent
// to the sink that replaced it.
func TestTelemetryOpeningAfterRetiredSinkDeletesItsSpill(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	// The old sink's backlog is in the directory the buffer will open, which
	// can't open while a directory stands where its spill.1 belongs.
	telemetryDir := filepath.Join(stateDir, "telemetry")
	b, err := shipper.OpenBuffer(shipper.BufferOptions{Dir: telemetryDir})
	if err != nil {
		t.Fatal(err)
	}
	b.Add(shipper.Logs, []byte(`{"old":"sink"}`+"\n"))
	b.SpillRAM()
	blocker := filepath.Join(telemetryDir, "spill.1")
	if err := os.Mkdir(blocker, 0o700); err != nil {
		t.Fatal(err)
	}
	old, next := newNodeKey(), newNodeKey()
	signed := time.Now()
	g := newTelemetryRigIn(t, stateDir, sinkRecord(old, signed), old, next)
	g.tel.Apply(*sinkRecord(key.NodePublic{}, signed.Add(time.Minute)))
	g.tel.Apply(*sinkRecord(next, signed.Add(2*time.Minute)))
	if err := os.Remove(blocker); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(g.logs.String(), "telemetry is on") {
		if time.Now().After(deadline) {
			t.Fatalf("telemetry never opened its buffer; log:\n%s", g.logs.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
	if files := g.spillFiles(); len(files) != 0 {
		t.Errorf("spill files %v left from the retired sink", files)
	}
	g.logs.take() // the failed open and the opening, both expected
}

// Before the runner deletes a run's logs for disk space, telemetry stops
// shipping them and forgets the run's read position.
func TestLogsRemovingForgetsTheRunsPosition(t *testing.T) {
	t.Parallel()
	k := newNodeKey()
	g := newTelemetryRig(t, sinkRecord(k, time.Now()), k)
	sink := g.startSink(k)
	runID := "r-00000000000000ab"
	logPath := g.startRun(runID, "2026-11-25T12:00:00Z stdout F one")
	g.tel.followRun(runID, logPath)
	sink.waitForLine(t, `"one\n"`, runID)
	g.tel.forgetRun(context.Background(), runID)
	data, err := os.ReadFile(g.positionsFile())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), runID) {
		t.Errorf("positions file still holds %s: %s", runID, data)
	}
}
