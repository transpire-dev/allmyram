// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package shipper

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"allmyram.org/internal/crilog"
	"allmyram.org/internal/otlplink"
	"allmyram.org/internal/sink"
	"allmyram.org/internal/telemetry"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"
	"google.golang.org/protobuf/encoding/protojson"
)

var testResource = telemetry.Resource{Runner: "smaug", Version: "test", Platform: "linux"}

// logBuffer collects log output from several goroutines.
type logBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *logBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

// String returns what was logged so far.
func (b *logBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// take returns what was logged so far and clears it.
func (b *logBuffer) take() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.buf.String()
	b.buf.Reset()
	return s
}

// testLogger returns a logger whose output must be empty at the end of the
// test unless the test took it.
func testLogger(t *testing.T, name string) (*slog.Logger, *logBuffer) {
	t.Helper()
	logs := &logBuffer{}
	t.Cleanup(func() {
		if got := logs.take(); got != "" {
			t.Errorf("unexpected %s logs:\n%s", name, got)
		}
	})
	return slog.New(slog.NewTextHandler(logs, nil)), logs
}

// sinkEnv is a runner-side Exporter and the sink's store it will reach once
// connect starts the Collector, all over loopback TCP.
type sinkEnv struct {
	exp      *otlplink.Exporter
	storeDir string
	connect  func()
	logs     *logBuffer // the collector's

	mu       sync.Mutex
	requests []int // the body size of each request the collector got, in order
}

// requestSizes returns the body size of each request the collector got.
func (e *sinkEnv) requestSizes() []int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.requests)
}

func newSink(t *testing.T, maxBody int64) *sinkEnv {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	exp := otlplink.NewExporter()
	accepted := make(chan struct{})
	go func() {
		defer close(accepted)
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			exp.Attach(c)
		}
	}()
	t.Cleanup(func() {
		ln.Close()
		<-accepted
		exp.Detach()
	})

	storeDir := filepath.Join(t.TempDir(), "sink")
	store, err := sink.OpenStore(sink.StoreOptions{Dir: storeDir})
	if err != nil {
		t.Fatal(err)
	}
	log, logs := testLogger(t, "collector")
	env := &sinkEnv{exp: exp, storeDir: storeDir, logs: logs}
	c := &otlplink.Collector{
		Runner: "smaug",
		Dial: func(ctx context.Context) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "tcp", ln.Addr().String())
		},
		Handle: func(runner, kind string, body []byte) error {
			if kind == "logs" {
				env.mu.Lock()
				env.requests = append(env.requests, len(body))
				env.mu.Unlock()
			}
			err := store.Append(runner, kind, body)
			if errors.Is(err, sink.ErrMalformed) {
				return errors.Join(err, otlplink.ErrMalformed)
			}
			return err
		},
		MaxBody: maxBody,
		Log:     log,
	}
	connect := func() {
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			c.Run(ctx)
		}()
		t.Cleanup(func() {
			cancel()
			<-done
		})
	}
	env.connect = connect
	return env
}

// sinkLines returns the lines of the sink's files for kind, oldest first.
func sinkLines(t *testing.T, dir, kind string) [][]byte {
	t.Helper()
	names, err := filepath.Glob(filepath.Join(dir, kind+"-*.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(names)
	var lines [][]byte
	for _, name := range names {
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		for line := range bytes.Lines(data) {
			lines = append(lines, bytes.TrimSuffix(line, []byte("\n")))
		}
	}
	return lines
}

// sinkUptimes returns the allmyram.runner.uptime of every heartbeat the sink
// stored, in order.
func sinkUptimes(t *testing.T, dir string) []float64 {
	t.Helper()
	var uptimes []float64
	for _, line := range sinkLines(t, dir, "metrics") {
		var d metricspb.MetricsData
		if err := protojson.Unmarshal(line, &d); err != nil {
			t.Fatal(err)
		}
		for _, rm := range d.ResourceMetrics {
			for _, sm := range rm.ScopeMetrics {
				for _, m := range sm.Metrics {
					if m.Name == "allmyram.runner.uptime" {
						uptimes = append(uptimes, m.GetGauge().DataPoints[0].GetAsDouble())
					}
				}
			}
		}
	}
	return uptimes
}

// outputRecord is one job output record as the sink stored it.
type outputRecord struct {
	runner, runID, stream string
	offset                int64
	data                  []byte
}

func sinkOutput(t *testing.T, dir string) []outputRecord {
	t.Helper()
	var out []outputRecord
	for _, line := range sinkLines(t, dir, "logs") {
		var d logspb.LogsData
		if err := protojson.Unmarshal(line, &d); err != nil {
			t.Fatal(err)
		}
		for _, rl := range d.ResourceLogs {
			var r outputRecord
			for _, kv := range rl.Resource.Attributes {
				if kv.Key == "allmyram.runner" {
					r.runner = kv.Value.GetStringValue()
				}
			}
			for _, sl := range rl.ScopeLogs {
				for _, lr := range sl.LogRecords {
					r := r
					for _, kv := range lr.Attributes {
						switch kv.Key {
						case "run_id":
							r.runID = kv.Value.GetStringValue()
						case "stream":
							r.stream = kv.Value.GetStringValue()
						case "offset":
							r.offset = kv.Value.GetIntValue()
						}
					}
					switch v := lr.Body.Value.(type) {
					case *commonpb.AnyValue_StringValue:
						r.data = []byte(v.StringValue)
					case *commonpb.AnyValue_BytesValue:
						r.data = v.BytesValue
					}
					out = append(out, r)
				}
			}
		}
	}
	return out
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func heartbeat(uptime int) []byte {
	return telemetry.HeartbeatMetrics(testResource, telemetry.Heartbeat{
		At:     time.Date(2026, 11, 25, 12, 0, uptime, 0, time.UTC),
		Uptime: time.Duration(uptime) * time.Second,
	})
}

// newShipper returns a Shipper over a fresh buffer in dir, sending on exp.
func newShipper(t *testing.T, dir string, exp *otlplink.Exporter, log *slog.Logger) *Shipper {
	t.Helper()
	b, err := OpenBuffer(BufferOptions{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	return &Shipper{
		Buffer:          b,
		Sender:          exp,
		Resource:        testResource,
		PositionsFile:   filepath.Join(dir, "positions.json"),
		Log:             log,
		checkpointEvery: 20 * time.Millisecond,
	}
}

// start runs s until the returned stop is called or the test ends; stop
// waits for Run and every job output follower to return.
func start(t *testing.T, s *Shipper) (ctx context.Context, stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.Run(ctx)
	}()
	var once sync.Once
	stop = func() {
		once.Do(func() {
			cancel()
			<-done
			s.followers.Wait()
		})
	}
	t.Cleanup(stop)
	return ctx, stop
}

func TestShipsBufferedRecordsToSink(t *testing.T) {
	env := newSink(t, 0)
	log, _ := testLogger(t, "shipper")
	s := newShipper(t, filepath.Join(t.TempDir(), "telemetry"), env.exp, log)
	start(t, s)

	for i := 1; i <= 3; i++ {
		s.Buffer.Add(Metrics, heartbeat(i))
	}
	// Nothing can arrive without a connection.
	time.Sleep(50 * time.Millisecond)
	if got := sinkUptimes(t, env.storeDir); len(got) != 0 {
		t.Fatalf("sink stored %v before the collector connected", got)
	}

	env.connect()
	waitFor(t, "the first records", func() bool { return len(sinkUptimes(t, env.storeDir)) == 3 })
	for i := 4; i <= 5; i++ {
		s.Buffer.Add(Metrics, heartbeat(i))
	}
	waitFor(t, "every record", func() bool { return len(sinkUptimes(t, env.storeDir)) == 5 })

	if got, want := fmt.Sprint(sinkUptimes(t, env.storeDir)), "[1 2 3 4 5]"; got != want {
		t.Fatalf("sink uptimes = %s, want %s", got, want)
	}
	waitFor(t, "the buffer to empty", func() bool { return s.Buffer.Stats().RAMBytes == 0 })
}

func TestRejectedBatchDiscarded(t *testing.T) {
	// Room for a heartbeat, which is over 1 KiB, and not for the 2 KiB
	// records meant to be rejected.
	env := newSink(t, 3<<9)
	env.connect()
	log, logs := testLogger(t, "shipper")
	s := newShipper(t, filepath.Join(t.TempDir(), "telemetry"), env.exp, log)
	start(t, s)

	big := telemetry.JobOutputLog(testResource, "run-big", crilog.Frame{Stream: "stdout", Data: bytes.Repeat([]byte("x"), 2<<10)}, time.Now())
	s.Buffer.Add(Logs, big)
	s.Buffer.Add(Metrics, heartbeat(7))

	waitFor(t, "the record after the rejected batch", func() bool { return len(sinkUptimes(t, env.storeDir)) == 1 })
	if got := sinkLines(t, env.storeDir, "logs"); len(got) != 0 {
		t.Fatalf("sink stored the oversized batch: %d lines", len(got))
	}
	waitFor(t, "the buffer to empty", func() bool { return s.Buffer.Stats().RAMBytes == 0 })
	got := logs.take()
	if strings.Count(got, "level=WARN") != 1 || !strings.Contains(got, "413") || !strings.Contains(got, "kind=logs") {
		t.Fatalf("shipper logs = %q, want one warning with the 413 and kind", got)
	}
}

// writeCRI appends CRI log lines to path.
func writeCRI(t *testing.T, path string, lines ...string) {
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

func readPositions(t *testing.T, path string) map[string]position {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var p map[string]position
	if err := json.Unmarshal(data, &p); err != nil {
		t.Fatalf("positions file %q: %v", data, err)
	}
	return p
}

// streamOutput joins the sink's output for runID per stream, checking that
// every record continues exactly where the previous one of its stream ended.
func streamOutput(t *testing.T, records []outputRecord, runID string) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, r := range records {
		if r.runID != runID {
			continue
		}
		if r.offset != int64(len(out[r.stream])) {
			t.Fatalf("%s record at offset %d, want %d: resent or missing output", r.stream, r.offset, len(out[r.stream]))
		}
		out[r.stream] += string(r.data)
	}
	return out
}

func TestJobOutputShipped(t *testing.T) {
	env := newSink(t, 0)
	env.connect()
	dir := filepath.Join(t.TempDir(), "telemetry")
	log, _ := testLogger(t, "shipper")
	s := newShipper(t, dir, env.exp, log)
	ctx, _ := start(t, s)

	logPath := filepath.Join(t.TempDir(), "0.log")
	writeCRI(t, logPath,
		"2026-11-25T12:00:00.000000001Z stdout P hel",
		"2026-11-25T12:00:00.000000002Z stdout F lo",
		"2026-11-25T12:00:00.000000003Z stderr F oops",
		"2026-11-25T12:00:00.000000004Z stdout F bye",
		"2026-11-25T12:00:00.000000005Z stderr F \xff\xfe",
	)
	s.FollowRun(ctx, "run-1", logPath, func() bool { return false })
	s.followers.Wait()

	got := sinkOutput(t, env.storeDir)
	want := []outputRecord{
		{"smaug", "run-1", "stdout", 0, []byte("hel")},
		{"smaug", "run-1", "stdout", 3, []byte("lo\n")},
		{"smaug", "run-1", "stderr", 0, []byte("oops\n")},
		{"smaug", "run-1", "stdout", 6, []byte("bye\n")},
		{"smaug", "run-1", "stderr", 5, []byte("\xff\xfe\n")},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("sink job output =\n%+v\nwant\n%+v", got, want)
	}
	if p := readPositions(t, s.PositionsFile); len(p) != 0 {
		t.Fatalf("positions after the run ended = %v, want none", p)
	}
}

func TestJobOutputFollowsActiveRun(t *testing.T) {
	env := newSink(t, 0)
	env.connect()
	dir := filepath.Join(t.TempDir(), "telemetry")
	log, _ := testLogger(t, "shipper")
	s := newShipper(t, dir, env.exp, log)
	ctx, _ := start(t, s)

	logPath := filepath.Join(t.TempDir(), "0.log")
	writeCRI(t, logPath, "2026-11-25T12:00:00Z stdout F one")
	var mu sync.Mutex
	running := true
	s.FollowRun(ctx, "run-1", logPath, func() bool { mu.Lock(); defer mu.Unlock(); return running })

	waitFor(t, "the first line", func() bool { return streamOutput(t, sinkOutput(t, env.storeDir), "run-1")["stdout"] == "one\n" })
	writeCRI(t, logPath, "2026-11-25T12:00:01Z stdout F two")
	waitFor(t, "the line written later", func() bool {
		return streamOutput(t, sinkOutput(t, env.storeDir), "run-1")["stdout"] == "one\ntwo\n"
	})
	waitFor(t, "a checkpoint while the run is active", func() bool {
		return readPositions(t, s.PositionsFile)["run-1"].From["stdout"] == 8
	})

	// The container writes its last line and exits before the run stops
	// being active.
	writeCRI(t, logPath, "2026-11-25T12:00:02Z stdout F three")
	mu.Lock()
	running = false
	mu.Unlock()
	s.followers.Wait()
	if got := streamOutput(t, sinkOutput(t, env.storeDir), "run-1")["stdout"]; got != "one\ntwo\nthree\n" {
		t.Fatalf("stdout = %q, want all three lines", got)
	}
	if p := readPositions(t, s.PositionsFile); len(p) != 0 {
		t.Fatalf("positions after the run ended = %v, want none", p)
	}
}

func TestJobOutputResumesFromPosition(t *testing.T) {
	env := newSink(t, 0)
	env.connect()
	dir := filepath.Join(t.TempDir(), "telemetry")
	logPath := filepath.Join(t.TempDir(), "0.log")

	var first, second []string
	for i := range 10 {
		stream := []string{"stdout", "stderr"}[i%2]
		line := fmt.Sprintf("2026-11-25T12:00:%02dZ %s F line %d", i, stream, i)
		if i < 5 {
			first = append(first, line)
		} else {
			second = append(second, line)
		}
	}
	writeCRI(t, logPath, first...)

	log1, _ := testLogger(t, "first shipper")
	s1 := newShipper(t, dir, env.exp, log1)
	ctx, stop := start(t, s1)
	s1.FollowRun(ctx, "run-1", logPath, func() bool { return true })
	waitFor(t, "the first half", func() bool { return len(sinkOutput(t, env.storeDir)) == 5 })
	stop()

	saved := readPositions(t, s1.PositionsFile)["run-1"]
	if saved.LogPath != logPath || saved.From["stdout"] != int64(len("line 0\nline 2\nline 4\n")) || saved.From["stderr"] != int64(len("line 1\nline 3\n")) {
		t.Fatalf("saved position = %+v, want the end of the first half of %s", saved, logPath)
	}

	// The run ended while the runner was down.
	writeCRI(t, logPath, second...)
	log2, _ := testLogger(t, "second shipper")
	s2 := newShipper(t, dir, env.exp, log2)
	start(t, s2)
	waitFor(t, "the rest", func() bool { return len(sinkOutput(t, env.storeDir)) == 10 })
	s2.followers.Wait()

	out := streamOutput(t, sinkOutput(t, env.storeDir), "run-1")
	if want := "line 0\nline 2\nline 4\nline 6\nline 8\n"; out["stdout"] != want {
		t.Fatalf("stdout = %q, want %q", out["stdout"], want)
	}
	if want := "line 1\nline 3\nline 5\nline 7\nline 9\n"; out["stderr"] != want {
		t.Fatalf("stderr = %q, want %q", out["stderr"], want)
	}
	if p := readPositions(t, s2.PositionsFile); len(p) != 0 {
		t.Fatalf("positions after the resumed run ended = %v, want none", p)
	}
}

func TestJobOutputLogGoneDropsPosition(t *testing.T) {
	env := newSink(t, 0)
	env.connect()
	dir := filepath.Join(t.TempDir(), "telemetry")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	gone := filepath.Join(t.TempDir(), "gone.log")
	positions := map[string]position{"run-gone": {LogPath: gone, From: map[string]int64{"stdout": 12}}}
	data, err := json.Marshal(positions)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "positions.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}

	log, logs := testLogger(t, "shipper")
	s := newShipper(t, dir, env.exp, log)
	start(t, s)
	waitFor(t, "the position to be dropped", func() bool { return len(readPositions(t, s.PositionsFile)) == 0 })
	s.followers.Wait()

	got := logs.take()
	if strings.Contains(got, "level=WARN") || strings.Contains(got, "level=ERROR") ||
		!strings.Contains(got, "run_id=run-gone") || !strings.Contains(got, "gone") {
		t.Fatalf("shipper logs = %q, want one info line naming the run", got)
	}
	if got := sinkLines(t, env.storeDir, "logs"); len(got) != 0 {
		t.Fatalf("sink stored %d lines for a gone log", len(got))
	}
}

func TestPositionsFileMode(t *testing.T) {
	env := newSink(t, 0)
	env.connect()
	dir := filepath.Join(t.TempDir(), "telemetry")
	log, _ := testLogger(t, "shipper")
	s := newShipper(t, dir, env.exp, log)
	ctx, _ := start(t, s)
	logPath := filepath.Join(t.TempDir(), "0.log")
	writeCRI(t, logPath, "2026-11-25T12:00:00Z stdout F x")
	s.FollowRun(ctx, "run-1", logPath, func() bool { return false })
	s.followers.Wait()
	info, err := os.Stat(s.PositionsFile)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("positions file mode = %v, want 0600", info.Mode().Perm())
	}
}

func TestSinkBusyRetried(t *testing.T) {
	env := newSink(t, 0)
	env.connect()
	log, _ := testLogger(t, "shipper")
	s := newShipper(t, filepath.Join(t.TempDir(), "telemetry"), env.exp, log)
	ctx, _ := start(t, s)

	// A store that can't create its files answers 503: try again later.
	if err := os.Chmod(env.storeDir, 0o500); err != nil {
		t.Fatal(err)
	}
	s.Buffer.Add(Metrics, heartbeat(1))
	logPath := filepath.Join(t.TempDir(), "0.log")
	writeCRI(t, logPath, "2026-11-25T12:00:00Z stdout F hello")
	s.FollowRun(ctx, "run-1", logPath, func() bool { return false })
	waitFor(t, "the sink to refuse both", func() bool {
		return strings.Count(env.logs.String(), "storing a batch failed") >= 2
	})
	if err := os.Chmod(env.storeDir, 0o700); err != nil {
		t.Fatal(err)
	}

	waitFor(t, "the heartbeat", func() bool { return len(sinkUptimes(t, env.storeDir)) == 1 })
	s.followers.Wait()
	if got := streamOutput(t, sinkOutput(t, env.storeDir), "run-1")["stdout"]; got != "hello\n" {
		t.Fatalf("stdout = %q, want the line sent once", got)
	}
	if got := env.logs.take(); !strings.Contains(got, "permission denied") {
		t.Fatalf("collector logs = %q, want the store's write failures", got)
	}
}

func TestFollowRunTwiceSendsOnce(t *testing.T) {
	env := newSink(t, 0)
	env.connect()
	log, _ := testLogger(t, "shipper")
	s := newShipper(t, filepath.Join(t.TempDir(), "telemetry"), env.exp, log)
	ctx, _ := start(t, s)

	logPath := filepath.Join(t.TempDir(), "0.log")
	writeCRI(t, logPath, "2026-11-25T12:00:00Z stdout F once")
	s.FollowRun(ctx, "run-1", logPath, func() bool { return false })
	s.FollowRun(ctx, "run-1", logPath, func() bool { return false })
	s.followers.Wait()
	// streamOutput fails on a record sent twice.
	if got := streamOutput(t, sinkOutput(t, env.storeDir), "run-1")["stdout"]; got != "once\n" {
		t.Fatalf("stdout = %q, want the line once", got)
	}
}

func TestJobOutputUnreadableLogDropsPosition(t *testing.T) {
	for _, tc := range []struct {
		name, last, wantLog string
	}{
		{"malformed line", "garbage\n", "level=ERROR "},
		{"unterminated final line", "2026-11-25T12:00:01Z stdout F cut", "level=WARN "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newSink(t, 0)
			env.connect()
			log, logs := testLogger(t, "shipper")
			s := newShipper(t, filepath.Join(t.TempDir(), "telemetry"), env.exp, log)
			ctx, _ := start(t, s)

			logPath := filepath.Join(t.TempDir(), "0.log")
			writeCRI(t, logPath, "2026-11-25T12:00:00Z stdout F before")
			f, err := os.OpenFile(logPath, os.O_WRONLY|os.O_APPEND, 0)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.WriteString(tc.last); err != nil {
				t.Fatal(err)
			}
			f.Close()

			s.FollowRun(ctx, "run-1", logPath, func() bool { return false })
			s.followers.Wait()
			if got := streamOutput(t, sinkOutput(t, env.storeDir), "run-1")["stdout"]; got != "before\n" {
				t.Fatalf("stdout = %q, want the line before the bad one", got)
			}
			if p := readPositions(t, s.PositionsFile); len(p) != 0 {
				t.Fatalf("positions = %v, want none", p)
			}
			if got := logs.take(); strings.Count(got, "\n") != 1 || !strings.Contains(got, tc.wantLog) || !strings.Contains(got, "run_id=run-1") {
				t.Fatalf("shipper logs = %q, want one line %s", got, tc.wantLog)
			}
		})
	}
}

func TestUnreadablePositionsFile(t *testing.T) {
	env := newSink(t, 0)
	env.connect()
	dir := filepath.Join(t.TempDir(), "telemetry")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "positions.json"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	log, logs := testLogger(t, "shipper")
	s := newShipper(t, dir, env.exp, log)
	ctx, _ := start(t, s)

	logPath := filepath.Join(t.TempDir(), "0.log")
	writeCRI(t, logPath, "2026-11-25T12:00:00Z stdout F still shipped")
	s.FollowRun(ctx, "run-1", logPath, func() bool { return false })
	s.followers.Wait()
	if got := streamOutput(t, sinkOutput(t, env.storeDir), "run-1")["stdout"]; got != "still shipped\n" {
		t.Fatalf("stdout = %q", got)
	}
	if p := readPositions(t, s.PositionsFile); len(p) != 0 {
		t.Fatalf("positions = %v, want a readable empty file", p)
	}
	if got := logs.take(); strings.Count(got, "\n") != 1 || !strings.Contains(got, "cannot read the job output positions") {
		t.Fatalf("shipper logs = %q, want one warning about the positions file", got)
	}
}

// waitFollowers waits for every job output follower of s to return.
func waitFollowers(t *testing.T, s *Shipper) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		s.followers.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("job output followers still running")
	}
}

func assertNoPositionsFile(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("positions file still there: %v", err)
	}
}

// savePositionOf leaves dir's positions file holding runID part way through
// logPath, as a runner stopped while following an active run does.
func savePositionOf(t *testing.T, dir, runID, logPath string, env *sinkEnv) {
	t.Helper()
	log, _ := testLogger(t, "earlier shipper")
	s := newShipper(t, dir, env.exp, log)
	ctx, stop := start(t, s)
	s.FollowRun(ctx, runID, logPath, func() bool { return true })
	waitFor(t, "the earlier shipper to send the first line", func() bool { return len(sinkOutput(t, env.storeDir)) == 1 })
	stop()
	if _, ok := readPositions(t, s.PositionsFile)[runID]; !ok {
		t.Fatalf("no position saved for %s", runID)
	}
}

// Reset stops an active run's follower and deletes the positions file;
// output written after it is not sent.
func TestResetStopsFollowersAndForgetsPositions(t *testing.T) {
	env := newSink(t, 0)
	env.connect()
	dir := filepath.Join(t.TempDir(), "telemetry")
	log, _ := testLogger(t, "shipper")
	s := newShipper(t, dir, env.exp, log)
	ctx, _ := start(t, s)

	logPath := filepath.Join(t.TempDir(), "0.log")
	writeCRI(t, logPath, "2026-11-25T12:00:00Z stdout F one")
	s.FollowRun(ctx, "run-1", logPath, func() bool { return true })
	waitFor(t, "the first line", func() bool { return len(sinkOutput(t, env.storeDir)) == 1 })
	waitFor(t, "a checkpoint", func() bool { _, err := os.Stat(s.PositionsFile); return err == nil })

	if err := s.Reset(); err != nil {
		t.Fatal(err)
	}
	waitFollowers(t, s)
	assertNoPositionsFile(t, s.PositionsFile)
	writeCRI(t, logPath, "2026-11-25T12:00:01Z stdout F two")
	time.Sleep(100 * time.Millisecond) // several checkpoint intervals
	if got := streamOutput(t, sinkOutput(t, env.storeDir), "run-1")["stdout"]; got != "one\n" {
		t.Fatalf("stdout = %q after Reset, want only the line before it", got)
	}
	assertNoPositionsFile(t, s.PositionsFile)
}

// Reset also stops the followers Run resumed from the positions file, while
// they wait for a sink, and a later sink gets none of their output.
func TestResetStopsResumedFollowers(t *testing.T) {
	env := newSink(t, 0)
	env.connect()
	dir := filepath.Join(t.TempDir(), "telemetry")
	logPath := filepath.Join(t.TempDir(), "0.log")
	writeCRI(t, logPath, "2026-11-25T12:00:00Z stdout F one")
	savePositionOf(t, dir, "run-1", logPath, env)
	writeCRI(t, logPath, "2026-11-25T12:00:01Z stdout F two")

	// No sink is attached: the resumed follower waits to send "two".
	idle := otlplink.NewExporter()
	log, _ := testLogger(t, "shipper")
	s := newShipper(t, dir, idle, log)
	start(t, s)
	s.load() // so the check below reads maps Run's load has finished writing
	waitFor(t, "the resumed follower", func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.following["run-1"]
	})
	if err := s.Reset(); err != nil {
		t.Fatal(err)
	}
	waitFollowers(t, s)
	assertNoPositionsFile(t, s.PositionsFile)

	// A shipper started afterwards on the same directory resumes nothing.
	log2, _ := testLogger(t, "next shipper")
	s2 := newShipper(t, dir, env.exp, log2)
	start(t, s2)
	time.Sleep(100 * time.Millisecond)
	waitFollowers(t, s2)
	if got := streamOutput(t, sinkOutput(t, env.storeDir), "run-1")["stdout"]; got != "one\n" {
		t.Fatalf("stdout = %q, want only what was sent before Reset", got)
	}
}

// A Reset before Run means Run resumes nothing.
func TestResetBeforeRunResumesNothing(t *testing.T) {
	env := newSink(t, 0)
	env.connect()
	dir := filepath.Join(t.TempDir(), "telemetry")
	logPath := filepath.Join(t.TempDir(), "0.log")
	writeCRI(t, logPath, "2026-11-25T12:00:00Z stdout F one")
	savePositionOf(t, dir, "run-1", logPath, env)
	writeCRI(t, logPath, "2026-11-25T12:00:01Z stdout F two")

	log, _ := testLogger(t, "shipper")
	s := newShipper(t, dir, env.exp, log)
	if err := s.Reset(); err != nil {
		t.Fatal(err)
	}
	assertNoPositionsFile(t, s.PositionsFile)
	start(t, s)
	time.Sleep(100 * time.Millisecond)
	waitFollowers(t, s)
	if got := streamOutput(t, sinkOutput(t, env.storeDir), "run-1")["stdout"]; got != "one\n" {
		t.Fatalf("stdout = %q, want only what was sent before Reset", got)
	}
	assertNoPositionsFile(t, s.PositionsFile)
}

// A Reset while Run is starting, as the runner does when a sink record
// arrives at start, is safe: neither reads what the other writes unlocked.
func TestResetWhileRunStarts(t *testing.T) {
	log, _ := testLogger(t, "shipper")
	s := newShipper(t, filepath.Join(t.TempDir(), "telemetry"), otlplink.NewExporter(), log)
	_, stop := start(t, s)
	if err := s.Reset(); err != nil {
		t.Fatal(err)
	}
	stop()
	assertNoPositionsFile(t, s.PositionsFile)
}

// recordsPerRequest returns how many job output records each logs request
// the sink stored held, in order: the sink stores each request as a line.
func recordsPerRequest(t *testing.T, dir string) []int {
	t.Helper()
	var counts []int
	for _, line := range sinkLines(t, dir, "logs") {
		var d logspb.LogsData
		if err := protojson.Unmarshal(line, &d); err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, rl := range d.ResourceLogs {
			for _, sl := range rl.ScopeLogs {
				n += len(sl.LogRecords)
			}
		}
		counts = append(counts, n)
	}
	return counts
}

// Job output goes out in batches of up to 1000 records, in order.
func TestJobOutputBatchedByCount(t *testing.T) {
	env := newSink(t, 0)
	env.connect()
	log, _ := testLogger(t, "shipper")
	s := newShipper(t, filepath.Join(t.TempDir(), "telemetry"), env.exp, log)
	ctx, _ := start(t, s)

	logPath := filepath.Join(t.TempDir(), "0.log")
	var lines []string
	want := map[string]string{}
	for i := range 2500 {
		stream := []string{"stdout", "stderr"}[i%2]
		lines = append(lines, fmt.Sprintf("2026-11-25T12:00:00Z %s F line %d", stream, i))
		want[stream] += fmt.Sprintf("line %d\n", i)
	}
	writeCRI(t, logPath, lines...)
	s.FollowRun(ctx, "run-1", logPath, func() bool { return false })
	waitFollowers(t, s)

	if got := recordsPerRequest(t, env.storeDir); !slices.Equal(got, []int{1000, 1000, 500}) {
		t.Errorf("%d requests holding %v... records, want 3 holding [1000 1000 500]", len(got), got[:min(len(got), 5)])
	}
	// streamOutput fails on a record out of order, missing or sent twice.
	if got := streamOutput(t, sinkOutput(t, env.storeDir), "run-1"); !reflect.DeepEqual(got, want) {
		t.Errorf("job output differs from what the run wrote")
	}
}

// A batch holds at most 1 MiB of records.
func TestJobOutputBatchedBySize(t *testing.T) {
	env := newSink(t, 0)
	env.connect()
	log, _ := testLogger(t, "shipper")
	s := newShipper(t, filepath.Join(t.TempDir(), "telemetry"), env.exp, log)
	ctx, _ := start(t, s)

	logPath := filepath.Join(t.TempDir(), "0.log")
	var lines []string
	want := ""
	for i := range 40 {
		content := fmt.Sprintf("%02d", i) + strings.Repeat("x", 60<<10)
		lines = append(lines, "2026-11-25T12:00:00Z stdout F "+content)
		want += content + "\n"
	}
	writeCRI(t, logPath, lines...)
	s.FollowRun(ctx, "run-1", logPath, func() bool { return false })
	waitFollowers(t, s)

	sizes := env.requestSizes()
	if len(sizes) < 3 {
		t.Fatalf("request sizes = %v, want 2.4 MiB of output in batches of at most 1 MiB", sizes)
	}
	for i, n := range sizes {
		if n > 1<<20 {
			t.Errorf("request %d is %d bytes, over 1 MiB", i, n)
		}
	}
	// One more record would not have fit in the first batch.
	if sizes[0] < 1<<20-62<<10 {
		t.Errorf("the first request is %d bytes; it had room for another record", sizes[0])
	}
	if got := streamOutput(t, sinkOutput(t, env.storeDir), "run-1")["stdout"]; got != want {
		t.Errorf("stdout is %d bytes, want the %d the run wrote", len(got), len(want))
	}
}

// A run's read position moves only when the sink confirms a batch.
func TestJobOutputPositionAdvancesOnConfirm(t *testing.T) {
	env := newSink(t, 0)
	env.connect()
	log, _ := testLogger(t, "shipper")
	s := newShipper(t, filepath.Join(t.TempDir(), "telemetry"), env.exp, log)
	ctx, _ := start(t, s)

	// A store that can't create its files answers 503.
	if err := os.Chmod(env.storeDir, 0o500); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(t.TempDir(), "0.log")
	writeCRI(t, logPath, "2026-11-25T12:00:00Z stdout F one", "2026-11-25T12:00:00Z stdout F two")
	var mu sync.Mutex
	running := true
	s.FollowRun(ctx, "run-1", logPath, func() bool { mu.Lock(); defer mu.Unlock(); return running })
	waitFor(t, "the sink to refuse the batch", func() bool { return strings.Contains(env.logs.String(), "storing a batch failed") })
	time.Sleep(5 * s.checkpointEvery)
	if p := readPositions(t, s.PositionsFile)["run-1"]; p.From["stdout"] != 0 {
		t.Fatalf("position while the sink refuses = %+v, want the start", p)
	}

	if err := os.Chmod(env.storeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "a checkpoint after the sink took the batch", func() bool {
		return readPositions(t, s.PositionsFile)["run-1"].From["stdout"] == int64(len("one\ntwo\n"))
	})
	mu.Lock()
	running = false
	mu.Unlock()
	waitFollowers(t, s)
	if got := streamOutput(t, sinkOutput(t, env.storeDir), "run-1")["stdout"]; got != "one\ntwo\n" {
		t.Fatalf("stdout = %q", got)
	}
	if got := env.logs.take(); !strings.Contains(got, "permission denied") {
		t.Fatalf("collector logs = %q, want the store's write failures", got)
	}
}

// A batch the sink rejects is dropped and logged, and the run's position
// moves past it.
func TestJobOutputRejectedBatchSkipped(t *testing.T) {
	env := newSink(t, 1<<10)
	env.connect()
	log, logs := testLogger(t, "shipper")
	s := newShipper(t, filepath.Join(t.TempDir(), "telemetry"), env.exp, log)
	ctx, _ := start(t, s)

	logPath := filepath.Join(t.TempDir(), "0.log")
	big := strings.Repeat("x", 2<<10)
	writeCRI(t, logPath, "2026-11-25T12:00:00Z stdout F "+big)
	var mu sync.Mutex
	running := true
	s.FollowRun(ctx, "run-1", logPath, func() bool { mu.Lock(); defer mu.Unlock(); return running })
	waitFor(t, "the rejection", func() bool { return strings.Contains(logs.String(), "rejected") })
	writeCRI(t, logPath, "2026-11-25T12:00:01Z stdout F small")
	waitFor(t, "the line after the rejected batch", func() bool { return len(sinkOutput(t, env.storeDir)) == 1 })
	mu.Lock()
	running = false
	mu.Unlock()
	waitFollowers(t, s)

	got := sinkOutput(t, env.storeDir)
	if len(got) != 1 || string(got[0].data) != "small\n" || got[0].offset != int64(len(big)+1) {
		t.Fatalf("sink job output = %+v, want only the small line, at the offset past the big one", got)
	}
	if out := logs.take(); strings.Count(out, "level=WARN") != 1 || !strings.Contains(out, "413") || !strings.Contains(out, "run_id=run-1") {
		t.Fatalf("shipper logs = %q, want one warning naming the run and the 413", out)
	}
}

// countingSender passes sends to an Exporter, counting them.
type countingSender struct {
	*otlplink.Exporter
	mu    sync.Mutex
	sends int
}

func (c *countingSender) Send(ctx context.Context, kind string, body []byte) error {
	c.mu.Lock()
	c.sends++
	c.mu.Unlock()
	return c.Exporter.Send(ctx, kind, body)
}

func (c *countingSender) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.sends
}

// With no sink connected, the shipper and the job output followers wait for
// one instead of trying again every second, and send as soon as it comes.
func TestNotConnectedWaitsForSink(t *testing.T) {
	env := newSink(t, 0)
	sender := &countingSender{Exporter: env.exp}
	log, _ := testLogger(t, "shipper")
	s := newShipper(t, filepath.Join(t.TempDir(), "telemetry"), env.exp, log)
	s.Sender = sender
	ctx, _ := start(t, s)

	s.Buffer.Add(Metrics, heartbeat(1))
	logPath := filepath.Join(t.TempDir(), "0.log")
	writeCRI(t, logPath, "2026-11-25T12:00:00Z stdout F hello")
	s.FollowRun(ctx, "run-1", logPath, func() bool { return false })
	waitFor(t, "a send from each", func() bool { return sender.count() == 2 })
	time.Sleep(1500 * time.Millisecond) // past the 1 s the shipper waits after other failures
	if n := sender.count(); n != 2 {
		t.Fatalf("%d sends while no sink was connected, want 2: one from Run, one from the follower", n)
	}

	env.connect()
	waitFor(t, "the heartbeat", func() bool { return len(sinkUptimes(t, env.storeDir)) == 1 })
	waitFollowers(t, s)
	if got := streamOutput(t, sinkOutput(t, env.storeDir), "run-1")["stdout"]; got != "hello\n" {
		t.Fatalf("stdout = %q", got)
	}
}

// A sink rejecting batch after batch gets one warning, and another only
// after a batch went through.
func TestRejectedBatchesLoggedOnceUntilSuccess(t *testing.T) {
	// Room for a heartbeat, which is over 1 KiB, and not for the 2 KiB
	// records meant to be rejected.
	env := newSink(t, 3<<9)
	env.connect()
	log, logs := testLogger(t, "shipper")
	s := newShipper(t, filepath.Join(t.TempDir(), "telemetry"), env.exp, log)
	start(t, s)

	big := bytes.Repeat([]byte("x"), 2<<10)
	// Kinds alternate so each big record is a batch of its own.
	s.Buffer.Add(Logs, big)
	s.Buffer.Add(Metrics, big)
	s.Buffer.Add(Logs, big)
	waitFor(t, "the buffer to empty", func() bool { return s.Buffer.Stats().RAMBytes == 0 })
	if got := logs.take(); strings.Count(got, "level=WARN") != 1 || !strings.Contains(got, "413") {
		t.Fatalf("shipper logs after three rejected batches = %q, want one warning", got)
	}

	s.Buffer.Add(Metrics, heartbeat(7))
	waitFor(t, "the heartbeat", func() bool { return len(sinkUptimes(t, env.storeDir)) == 1 })
	s.Buffer.Add(Logs, big)
	waitFor(t, "the warning after the success", func() bool { return strings.Contains(logs.String(), "level=WARN") })
	waitFor(t, "the buffer to empty", func() bool { return s.Buffer.Stats().RAMBytes == 0 })
	if got := logs.take(); strings.Count(got, "level=WARN") != 1 {
		t.Fatalf("shipper logs after a success and another rejection = %q, want one warning", got)
	}
}

// A run whose job output the sink rejects batch after batch gets one
// warning; another run gets its own.
func TestJobOutputRejectionsLoggedOncePerRun(t *testing.T) {
	env := newSink(t, 1<<10)
	env.connect()
	// connect only starts the Collector dialling. A send before it attaches
	// gets ErrNotConnected and is tried again, and both tries are counted,
	// so the exact counts below need the connection first.
	select {
	case <-env.exp.Attached():
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for the sink to attach")
	}
	sender := &countingSender{Exporter: env.exp}
	log, logs := testLogger(t, "shipper")
	s := newShipper(t, filepath.Join(t.TempDir(), "telemetry"), env.exp, log)
	s.Sender = sender
	ctx, _ := start(t, s)

	bigLine := "2026-11-25T12:00:00Z stdout F " + strings.Repeat("x", 2<<10)
	logPath := filepath.Join(t.TempDir(), "0.log")
	writeCRI(t, logPath, bigLine)
	var mu sync.Mutex
	running := true
	s.FollowRun(ctx, "run-1", logPath, func() bool { mu.Lock(); defer mu.Unlock(); return running })
	waitFor(t, "the first rejected batch", func() bool { return sender.count() == 1 })
	writeCRI(t, logPath, bigLine)
	waitFor(t, "the second rejected batch", func() bool { return sender.count() == 2 })
	writeCRI(t, logPath, "2026-11-25T12:00:01Z stdout F small")
	waitFor(t, "the small line", func() bool { return len(sinkOutput(t, env.storeDir)) == 1 })
	mu.Lock()
	running = false
	mu.Unlock()
	waitFollowers(t, s)
	if got := logs.take(); strings.Count(got, "level=WARN") != 1 || !strings.Contains(got, "run_id=run-1") {
		t.Fatalf("shipper logs for run-1 = %q, want one warning naming it", got)
	}

	other := filepath.Join(t.TempDir(), "0.log")
	writeCRI(t, other, bigLine)
	s.FollowRun(ctx, "run-2", other, func() bool { return false })
	waitFollowers(t, s)
	if got := logs.take(); strings.Count(got, "level=WARN") != 1 || !strings.Contains(got, "run_id=run-2") {
		t.Fatalf("shipper logs for run-2 = %q, want one warning naming it", got)
	}
}

// Forget stops a run's follower while it waits for a sink, returns once the
// follower has let go of the log (the runner is about to delete it, and a
// file held open keeps its space), and forgets the run's position, so a
// later shipper does not resume it. Other runs are left alone.
func TestForgetLetsGoOfARunsLog(t *testing.T) {
	env := newSink(t, 0)
	env.connect()
	dir := filepath.Join(t.TempDir(), "telemetry")
	logPath := filepath.Join(t.TempDir(), "0.log")
	writeCRI(t, logPath, "2026-11-25T12:00:00Z stdout F one")
	savePositionOf(t, dir, "run-1", logPath, env)
	writeCRI(t, logPath, "2026-11-25T12:00:01Z stdout F two")
	otherLog := filepath.Join(t.TempDir(), "1.log")
	writeCRI(t, otherLog, "2026-11-25T12:00:00Z stdout F other")

	// No sink is attached: the resumed follower waits to send "two".
	idle := otlplink.NewExporter()
	log, _ := testLogger(t, "shipper")
	s := newShipper(t, dir, idle, log)
	ctx, _ := start(t, s)
	s.load()
	s.FollowRun(ctx, "run-2", otherLog, func() bool { return true })
	waitFor(t, "the resumed follower", func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.following["run-1"]
	})
	s.Forget(context.Background(), "run-1")
	s.mu.Lock()
	following := s.following["run-1"]
	_, kept := s.positions["run-1"]
	otherFollowed := s.following["run-2"]
	s.mu.Unlock()
	if following || kept {
		t.Errorf("after Forget: following %v, position kept %v; want neither", following, kept)
	}
	if !otherFollowed {
		t.Error("Forget stopped another run's follower")
	}
	s.save() // what the next checkpoint does
	positions := readPositions(t, s.PositionsFile)
	if _, ok := positions["run-1"]; ok {
		t.Errorf("positions file still holds run-1: %v", positions)
	}
	if _, ok := positions["run-2"]; !ok {
		t.Errorf("positions file lost run-2: %v", positions)
	}
	// Forgetting a run no follower has is no error.
	s.Forget(context.Background(), "run-1")
	s.Forget(context.Background(), "run-3")
}

// A run forgotten before Run resumes it is not resumed.
func TestForgetBeforeResume(t *testing.T) {
	env := newSink(t, 0)
	env.connect()
	dir := filepath.Join(t.TempDir(), "telemetry")
	logPath := filepath.Join(t.TempDir(), "0.log")
	writeCRI(t, logPath, "2026-11-25T12:00:00Z stdout F one")
	savePositionOf(t, dir, "run-1", logPath, env)
	writeCRI(t, logPath, "2026-11-25T12:00:01Z stdout F two")

	log, _ := testLogger(t, "shipper")
	s := newShipper(t, dir, env.exp, log)
	s.Forget(context.Background(), "run-1")
	start(t, s)
	time.Sleep(100 * time.Millisecond)
	waitFollowers(t, s)
	if got := streamOutput(t, sinkOutput(t, env.storeDir), "run-1")["stdout"]; got != "one\n" {
		t.Fatalf("stdout = %q, want only what was sent before Forget", got)
	}
}

// A follower whose run was forgotten while it ran, with no cancel to stop
// it, ends at its next batch instead of writing to a position that is gone.
func TestFollowerOfAForgottenRunStops(t *testing.T) {
	env := newSink(t, 0)
	env.connect()
	dir := filepath.Join(t.TempDir(), "telemetry")
	log, logs := testLogger(t, "shipper")
	s := newShipper(t, dir, env.exp, log)
	ctx, _ := start(t, s)
	logPath := filepath.Join(t.TempDir(), "0.log")
	writeCRI(t, logPath, "2026-11-25T12:00:00Z stdout F one")
	s.FollowRun(ctx, "run-1", logPath, func() bool { return true })
	waitFor(t, "the first line", func() bool { return len(sinkOutput(t, env.storeDir)) == 1 })
	s.mu.Lock()
	delete(s.positions, "run-1")
	s.mu.Unlock()
	writeCRI(t, logPath, "2026-11-25T12:00:01Z stdout F two")
	waitFor(t, "the follower to stop", func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return !s.following["run-1"]
	})
	if got := logs.take(); !strings.Contains(got, "stopped following job output whose log is being deleted") {
		t.Errorf("shipper logs = %q, want the follower's stop", got)
	}
}
