// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package sink

import (
	"bytes"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"allmyram.org/internal/telemetry"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	"google.golang.org/protobuf/proto"
)

type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func strAttr(k, v string) *commonpb.KeyValue {
	return &commonpb.KeyValue{Key: k, Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: v}}}
}

func resource(attrs ...*commonpb.KeyValue) *resourcepb.Resource {
	return &resourcepb.Resource{Attributes: attrs}
}

func metricsBody(t *testing.T, res *resourcepb.Resource) []byte {
	t.Helper()
	b, err := proto.Marshal(&metricspb.MetricsData{ResourceMetrics: []*metricspb.ResourceMetrics{{
		Resource: res,
		ScopeMetrics: []*metricspb.ScopeMetrics{{Metrics: []*metricspb.Metric{{
			Name: "allmyram.host.memory.hoardable_gib_minutes",
			Data: &metricspb.Metric_Sum{Sum: &metricspb.Sum{
				AggregationTemporality: metricspb.AggregationTemporality_AGGREGATION_TEMPORALITY_DELTA,
				DataPoints: []*metricspb.NumberDataPoint{{
					TimeUnixNano: 1700000000000000000,
					Value:        &metricspb.NumberDataPoint_AsDouble{AsDouble: 1.5},
				}},
			}},
		}}}},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func logsBody(t *testing.T, res *resourcepb.Resource, body *commonpb.AnyValue) []byte {
	t.Helper()
	b, err := proto.Marshal(&logspb.LogsData{ResourceLogs: []*logspb.ResourceLogs{{
		Resource: res,
		ScopeLogs: []*logspb.ScopeLogs{{LogRecords: []*logspb.LogRecord{{
			TimeUnixNano: 1700000000000000000,
			Body:         body,
		}}}},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func stringBody(s string) *commonpb.AnyValue {
	return &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: s}}
}

type testStore struct {
	*Store
	dir   string
	clock *clock
}

func open(t *testing.T) testStore {
	return openWith(t, StoreOptions{})
}

func openWith(t *testing.T, o StoreOptions) testStore {
	t.Helper()
	c := &clock{t: time.Date(2026, 11, 25, 10, 15, 0, 0, time.UTC)}
	o.Dir = t.TempDir()
	o.Now = c.now
	s, err := OpenStore(o)
	if err != nil {
		t.Fatal(err)
	}
	return testStore{Store: s, dir: o.Dir, clock: c}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func files(t *testing.T, dir string) []string {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range ents {
		names = append(names, e.Name())
	}
	return names
}

func onlyLine(t *testing.T, dir, prefix string) string {
	t.Helper()
	var found []string
	for _, n := range files(t, dir) {
		if strings.HasPrefix(n, prefix) {
			found = append(found, n)
		}
	}
	if len(found) != 1 {
		t.Fatalf("want one %s file, have %v", prefix, found)
	}
	data, err := os.ReadFile(filepath.Join(dir, found[0]))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	if len(lines) != 1 {
		t.Fatalf("want one line, have %d: %q", len(lines), data)
	}
	return lines[0]
}

func TestJSONFollowsOTLPRules(t *testing.T) {
	s := open(t)
	must(t, s.Append("smaug", "metrics", metricsBody(t, resource(strAttr("host.name", "smaug")))))
	line := onlyLine(t, s.dir, "metrics-")
	for _, want := range []string{`"resourceMetrics"`, `"timeUnixNano":"1700000000000000000"`, `"aggregationTemporality":1`} {
		if !strings.Contains(line, want) {
			t.Errorf("line lacks %s: %s", want, line)
		}
	}
	if strings.Contains(line, "AGGREGATION_TEMPORALITY") {
		t.Errorf("line has the enum's name, not its number: %s", line)
	}
}

func TestRunnerAttributeOverrides(t *testing.T) {
	s := open(t)
	must(t, s.Append("smaug", "metrics", metricsBody(t, resource(strAttr("allmyram.runner", "other")))))
	line := onlyLine(t, s.dir, "metrics-")
	if !strings.Contains(line, `{"key":"allmyram.runner","value":{"stringValue":"smaug"}}`) {
		t.Errorf("runner attribute not set: %s", line)
	}
	if strings.Contains(line, "other") {
		t.Errorf("claimed runner name survived: %s", line)
	}
}

func TestRunnerAttributeAddedWithoutResource(t *testing.T) {
	s := open(t)
	must(t, s.Append("smaug", "logs", logsBody(t, nil, stringBody("hi"))))
	line := onlyLine(t, s.dir, "logs-")
	if !strings.Contains(line, `"allmyram.runner"`) || !strings.Contains(line, `"smaug"`) {
		t.Errorf("runner attribute missing: %s", line)
	}
}

func TestAppendMalformed(t *testing.T) {
	s := open(t)
	err := s.Append("smaug", "logs", []byte("this is not protobuf"))
	if !errors.Is(err, ErrMalformed) {
		t.Fatalf("err = %v, want ErrMalformed", err)
	}
	if got := files(t, s.dir); len(got) != 0 {
		t.Errorf("files written: %v", got)
	}
}

func TestAppendUnknownKind(t *testing.T) {
	s := open(t)
	if err := s.Append("smaug", "traces", nil); err == nil || errors.Is(err, ErrMalformed) {
		t.Fatalf("err = %v, want a non-ErrMalformed error", err)
	}
	if got := files(t, s.dir); len(got) != 0 {
		t.Errorf("files written: %v", got)
	}
}

func TestAppendWriteFailure(t *testing.T) {
	s := open(t)
	must(t, os.RemoveAll(s.dir))
	err := s.Append("smaug", "logs", logsBody(t, nil, stringBody("hi")))
	if err == nil || errors.Is(err, ErrMalformed) {
		t.Fatalf("err = %v, want a write error that is not ErrMalformed", err)
	}
}

func TestAppendsLinesToSameFile(t *testing.T) {
	s := open(t)
	for range 3 {
		must(t, s.Append("smaug", "logs", logsBody(t, nil, stringBody("hi"))))
	}
	got := files(t, s.dir)
	if len(got) != 1 || got[0] != "logs-20261125T10.jsonl" {
		t.Fatalf("files = %v", got)
	}
	data, err := os.ReadFile(filepath.Join(s.dir, got[0]))
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(data), "\n"); n != 3 {
		t.Errorf("%d lines, want 3", n)
	}
}

func TestRotatesHourly(t *testing.T) {
	s := open(t)
	s.clock.t = time.Date(2026, 11, 25, 10, 59, 59, 0, time.UTC)
	must(t, s.Append("smaug", "logs", logsBody(t, nil, stringBody("a"))))
	s.clock.t = time.Date(2026, 11, 25, 11, 0, 0, 0, time.UTC)
	must(t, s.Append("smaug", "logs", logsBody(t, nil, stringBody("b"))))
	got := files(t, s.dir)
	if len(got) != 2 || got[0] != "logs-20261125T10.jsonl" || got[1] != "logs-20261125T11.jsonl" {
		t.Fatalf("files = %v", got)
	}
}

func TestRotationUsesUTC(t *testing.T) {
	s := open(t)
	s.clock.t = time.Date(2026, 11, 25, 23, 30, 0, 0, time.FixedZone("far", 5*3600))
	must(t, s.Append("smaug", "logs", logsBody(t, nil, stringBody("a"))))
	if got := files(t, s.dir); len(got) != 1 || got[0] != "logs-20261125T18.jsonl" {
		t.Fatalf("files = %v", got)
	}
}

func writeFile(t *testing.T, dir, name string, size int) {
	t.Helper()
	must(t, os.WriteFile(filepath.Join(dir, name), []byte(strings.Repeat("x", size)), 0o600))
}

func TestPruneRetention(t *testing.T) {
	s := openWith(t, StoreOptions{Retention: 48 * time.Hour})
	writeFile(t, s.dir, "logs-20261120T10.jsonl", 10)    // 5 days old
	writeFile(t, s.dir, "metrics-20261120T10.jsonl", 10) // 5 days old
	writeFile(t, s.dir, "logs-20261125T09.jsonl", 10)    // recent
	writeFile(t, s.dir, "notes.txt", 10)                 // not the sink's
	must(t, s.Prune())
	got := files(t, s.dir)
	if len(got) != 2 || got[0] != "logs-20261125T09.jsonl" || got[1] != "notes.txt" {
		t.Fatalf("files = %v", got)
	}
}

func TestDefaultRetentionIsThirtyDays(t *testing.T) {
	s := open(t)
	writeFile(t, s.dir, "logs-20261020T10.jsonl", 10) // 36 days old
	writeFile(t, s.dir, "logs-20261101T10.jsonl", 10) // 24 days old
	must(t, s.Prune())
	if got := files(t, s.dir); len(got) != 1 || got[0] != "logs-20261101T10.jsonl" {
		t.Fatalf("files = %v", got)
	}
}

func TestPruneMaxBytes(t *testing.T) {
	s := openWith(t, StoreOptions{MaxBytes: 25})
	writeFile(t, s.dir, "logs-20261125T07.jsonl", 10)
	writeFile(t, s.dir, "metrics-20261125T07.jsonl", 10)
	writeFile(t, s.dir, "logs-20261125T08.jsonl", 10)
	writeFile(t, s.dir, "metrics-20261125T09.jsonl", 10)
	must(t, s.Prune())
	got := files(t, s.dir)
	if len(got) != 2 || got[0] != "logs-20261125T08.jsonl" || got[1] != "metrics-20261125T09.jsonl" {
		t.Fatalf("files = %v", got)
	}
}

func TestPruneNoBudgetKeepsRecentFiles(t *testing.T) {
	s := open(t)
	writeFile(t, s.dir, "logs-20261125T07.jsonl", 1000)
	must(t, s.Prune())
	if got := files(t, s.dir); len(got) != 1 {
		t.Fatalf("files = %v", got)
	}
}

func TestLogBytesBodyIsBase64(t *testing.T) {
	s := open(t)
	raw := []byte{0xff, 0xfe, 0x00, 'a'}
	body := &commonpb.AnyValue{Value: &commonpb.AnyValue_BytesValue{BytesValue: raw}}
	must(t, s.Append("smaug", "logs", logsBody(t, nil, body)))
	line := onlyLine(t, s.dir, "logs-")
	want := `"bytesValue":"` + base64.StdEncoding.EncodeToString(raw) + `"`
	if !strings.Contains(line, want) {
		t.Errorf("line lacks %s: %s", want, line)
	}
}

func mode(t *testing.T, path string) os.FileMode {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Mode().Perm()
}

// The owner reads the telemetry as a member of the sink's group, so the
// directory and its files are group-readable and closed to everyone else.
func TestStoreIsGroupReadable(t *testing.T) {
	s := open(t)
	must(t, s.Append("smaug", "logs", logsBody(t, nil, stringBody("hi"))))
	if m := mode(t, s.dir); m != 0o750 {
		t.Errorf("directory mode = %o, want 750", m)
	}
	if m := mode(t, filepath.Join(s.dir, "logs-20261125T10.jsonl")); m != 0o640 {
		t.Errorf("file mode = %o, want 640", m)
	}
}

// The modes are set outright: a stricter umask, which would leave the
// directory 0700 and the files 0600, does not close them to the group. The
// umask is the process's, so this test must not run in parallel.
func TestStoreIsGroupReadableDespiteUmask(t *testing.T) {
	old := syscall.Umask(0o077)
	t.Cleanup(func() { syscall.Umask(old) })
	dir := filepath.Join(t.TempDir(), "data")
	s, err := OpenStore(StoreOptions{Dir: dir, Now: func() time.Time { return time.Date(2026, 11, 25, 10, 0, 0, 0, time.UTC) }})
	if err != nil {
		t.Fatal(err)
	}
	must(t, s.Append("smaug", "logs", logsBody(t, nil, stringBody("hi"))))
	if m := mode(t, dir); m != 0o750 {
		t.Errorf("directory mode = %o, want 750", m)
	}
	if m := mode(t, filepath.Join(dir, "logs-20261125T10.jsonl")); m != 0o640 {
		t.Errorf("file mode = %o, want 640", m)
	}
}

// A hub only reads what the store writes: the files are the same with one.
func TestAppendWithAHubWritesTheSameLines(t *testing.T) {
	plain := open(t)
	withHub := openWith(t, StoreOptions{Hub: NewHub(HubOptions{})})
	at := time.Date(2026, 11, 25, 10, 15, 0, 0, time.UTC)
	h := telemetry.Heartbeat{At: at, Uptime: time.Hour, Hoardable: 1 << 30,
		Runs: []telemetry.RunGauge{{RunID: "r-1", Memory: 1 << 20, CPU: time.Second}}}
	batches := []struct {
		kind string
		body []byte
	}{
		{"metrics", telemetry.HeartbeatMetrics(telemetry.Resource{Runner: "alpha"}, h)},
		{"logs", telemetry.RunEndLog(telemetry.Resource{Runner: "alpha"}, telemetry.RunEnd{RunID: "r-1", Finished: at})},
		{"logs", logsBody(t, nil, stringBody("hi"))},
		{"metrics", metricsBody(t, nil)},
	}
	for _, b := range batches {
		must(t, plain.Append("alpha", b.kind, b.body))
		must(t, withHub.Append("alpha", b.kind, b.body))
	}
	names := files(t, plain.dir)
	if got := files(t, withHub.dir); !slices.Equal(got, names) {
		t.Fatalf("files with a hub = %v, without = %v", got, names)
	}
	for _, n := range names {
		a, err := os.ReadFile(filepath.Join(plain.dir, n))
		must(t, err)
		b, err := os.ReadFile(filepath.Join(withHub.dir, n))
		must(t, err)
		if !bytes.Equal(a, b) {
			t.Errorf("%s with a hub:\n%s\nwithout:\n%s", n, b, a)
		}
	}
}
