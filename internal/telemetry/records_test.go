// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package telemetry

import (
	"bytes"
	"log/slog"
	"testing"
	"time"

	"allmyram.org/internal/crilog"
	"allmyram.org/internal/hostmetrics"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"
	"google.golang.org/protobuf/proto"
)

var (
	res = Resource{Runner: "smaug", Version: "v1.2.3", Platform: "linux"}
	now = time.Date(2026, 11, 25, 12, 0, 30, 0, time.UTC)
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func attrMap(kvs []*commonpb.KeyValue) map[string]*commonpb.AnyValue {
	m := map[string]*commonpb.AnyValue{}
	for _, kv := range kvs {
		m[kv.Key] = kv.Value
	}
	return m
}

func unmarshalLogs(t *testing.T, b []byte) *logspb.LogsData {
	t.Helper()
	var ld logspb.LogsData
	must(t, proto.Unmarshal(b, &ld))
	return &ld
}

func unmarshalMetrics(t *testing.T, b []byte) *metricspb.MetricsData {
	t.Helper()
	var md metricspb.MetricsData
	must(t, proto.Unmarshal(b, &md))
	return &md
}

func testHeartbeat() Heartbeat {
	return Heartbeat{
		At: now, PrevAt: now.Add(-30 * time.Second), Uptime: 90 * time.Second,
		MemPressureSome: 1.5, MemPressureFull: 0.25, CPUPressureSome: 3.5,
		Hoardable: 8 << 30, AvailableForJobs: 3 << 30, IdleCores: 2.5,
		HoardableGiBMinutes: 4, IdleCoreMinutes: 1.25,
		RunnerMemory: 100, WardenMemory: 200,
		Shipper: ShipperStats{RAMBytes: 300, SpillBytes: 400, OldestAge: 5 * time.Second, Dropped: 7},
		Runs: []RunGauge{
			{RunID: "r-a", Memory: 11, CPU: 2 * time.Second},
			{RunID: "r-b", Memory: 22, CPU: 3500 * time.Millisecond},
		},
	}
}

func metricsByName(t *testing.T, b []byte) map[string]*metricspb.Metric {
	t.Helper()
	md := unmarshalMetrics(t, b)
	if len(md.ResourceMetrics) != 1 || len(md.ResourceMetrics[0].ScopeMetrics) != 1 {
		t.Fatalf("want one ResourceMetrics with one ScopeMetrics, got %v", md)
	}
	sm := md.ResourceMetrics[0].ScopeMetrics[0]
	if sm.Scope.Name != "allmyram" {
		t.Errorf("scope = %q, want allmyram", sm.Scope.Name)
	}
	out := map[string]*metricspb.Metric{}
	for _, m := range sm.Metrics {
		if out[m.Name] != nil {
			t.Errorf("metric %s appears twice", m.Name)
		}
		out[m.Name] = m
	}
	return out
}

func TestJobOutputInvalidUTF8UsesBytes(t *testing.T) {
	b := JobOutputLog(res, "r-0123456789abcdef", crilog.Frame{Stream: "stdout", Offset: 7, Data: []byte{0xff, 'h', 'i'}}, now)
	ld := unmarshalLogs(t, b)
	body := ld.ResourceLogs[0].ScopeLogs[0].LogRecords[0].Body
	if got := body.GetBytesValue(); !bytes.Equal(got, []byte{0xff, 'h', 'i'}) {
		t.Fatalf("body = %v, want bytes", body)
	}
}

func TestJobOutputUTF8UsesString(t *testing.T) {
	b := JobOutputLog(res, "r-0123456789abcdef", crilog.Frame{Stream: "stderr", Offset: 42, Data: []byte("hello\n")}, now)
	rec := unmarshalLogs(t, b).ResourceLogs[0].ScopeLogs[0].LogRecords[0]
	if got := rec.Body.GetStringValue(); got != "hello\n" {
		t.Fatalf("body = %v, want string hello", rec.Body)
	}
	a := attrMap(rec.Attributes)
	if a["run_id"].GetStringValue() != "r-0123456789abcdef" || a["stream"].GetStringValue() != "stderr" || a["offset"].GetIntValue() != 42 {
		t.Fatalf("attributes = %v", rec.Attributes)
	}
	if rec.TimeUnixNano != uint64(now.UnixNano()) {
		t.Fatalf("time = %d, want %d", rec.TimeUnixNano, now.UnixNano())
	}
}

func TestHeartbeatNamesAndValues(t *testing.T) {
	h := testHeartbeat()
	ms := metricsByName(t, HeartbeatMetrics(res, h))

	units := map[string]string{
		"allmyram.runner.uptime":                     "s",
		"allmyram.host.memory.pressure":              "%",
		"allmyram.host.cpu.pressure":                 "%",
		"allmyram.host.memory.hoardable":             "By",
		"allmyram.host.memory.available_for_jobs":    "By",
		"allmyram.host.cpu.idle_cores":               "{core}",
		"allmyram.host.memory.hoardable_gib_minutes": "GiBy.min",
		"allmyram.host.cpu.idle_core_minutes":        "{core}.min",
		"allmyram.runner.memory":                     "By",
		"allmyram.warden.memory":                     "By",
		"allmyram.shipper.ram":                       "By",
		"allmyram.shipper.spill":                     "By",
		"allmyram.shipper.oldest_age":                "s",
		"allmyram.shipper.dropped":                   "{record}",
		"allmyram.run.memory":                        "By",
		"allmyram.run.cpu_time":                      "s",
	}
	for name, unit := range units {
		m := ms[name]
		if m == nil {
			t.Errorf("metric %s missing", name)
			continue
		}
		if m.Unit != unit {
			t.Errorf("%s unit = %q, want %q", name, m.Unit, unit)
		}
	}
	if len(ms) != len(units) {
		t.Errorf("got %d metrics, want %d", len(ms), len(units))
	}

	if got := ms["allmyram.host.memory.hoardable"].GetGauge().DataPoints[0].GetAsInt(); got != 8<<30 {
		t.Errorf("hoardable = %d", got)
	}
	if got := ms["allmyram.host.memory.available_for_jobs"].GetGauge().DataPoints[0].GetAsInt(); got != 3<<30 {
		t.Errorf("available_for_jobs = %d", got)
	}
	if got := ms["allmyram.runner.uptime"].GetGauge().DataPoints[0].GetAsDouble(); got != 90 {
		t.Errorf("uptime = %v", got)
	}
	if got := ms["allmyram.shipper.oldest_age"].GetGauge().DataPoints[0].GetAsDouble(); got != 5 {
		t.Errorf("oldest_age = %v", got)
	}
	if got := ms["allmyram.host.cpu.idle_cores"].GetGauge().DataPoints[0].GetAsDouble(); got != 2.5 {
		t.Errorf("idle_cores = %v", got)
	}

	for name, want := range map[string]int64{
		"allmyram.runner.memory": 100, "allmyram.warden.memory": 200,
		"allmyram.shipper.ram": 300, "allmyram.shipper.spill": 400,
	} {
		g := ms[name].GetGauge()
		if g == nil || len(g.DataPoints) != 1 {
			t.Errorf("%s is %v, want a gauge of one point", name, ms[name])
			continue
		}
		if got := g.DataPoints[0].GetAsInt(); got != want {
			t.Errorf("%s = %d, want %d", name, got, want)
		}
	}
	for name, m := range ms {
		if g := m.GetGauge(); g != nil {
			for _, p := range g.DataPoints {
				if p.TimeUnixNano != uint64(h.At.UnixNano()) {
					t.Errorf("%s point at %d, want %d", name, p.TimeUnixNano, h.At.UnixNano())
				}
			}
		}
	}

	press := ms["allmyram.host.memory.pressure"].GetGauge().DataPoints
	if len(press) != 2 {
		t.Fatalf("memory pressure points = %d, want 2", len(press))
	}
	byWindow := map[string]float64{}
	for _, p := range press {
		byWindow[attrMap(p.Attributes)["window"].GetStringValue()] = p.GetAsDouble()
	}
	if byWindow["some"] != 1.5 || byWindow["full"] != 0.25 {
		t.Errorf("memory pressure by window = %v", byWindow)
	}
	cpu := ms["allmyram.host.cpu.pressure"].GetGauge().DataPoints
	if len(cpu) != 1 || attrMap(cpu[0].Attributes)["window"].GetStringValue() != "some" || cpu[0].GetAsDouble() != 3.5 {
		t.Errorf("cpu pressure = %v", cpu)
	}

	wantSums := map[string]float64{
		"allmyram.host.memory.hoardable_gib_minutes": 4,
		"allmyram.host.cpu.idle_core_minutes":        1.25,
		"allmyram.shipper.dropped":                   7,
	}
	for name, want := range wantSums {
		s := ms[name].GetSum()
		if s == nil {
			t.Errorf("%s is not a Sum", name)
			continue
		}
		if s.AggregationTemporality != metricspb.AggregationTemporality_AGGREGATION_TEMPORALITY_DELTA || !s.IsMonotonic {
			t.Errorf("%s temporality = %v, monotonic %v; want a monotonic DELTA", name, s.AggregationTemporality, s.IsMonotonic)
		}
		p := s.DataPoints[0]
		if p.StartTimeUnixNano != uint64(h.PrevAt.UnixNano()) || p.TimeUnixNano != uint64(h.At.UnixNano()) {
			t.Errorf("%s runs %d..%d, want %d..%d", name, p.StartTimeUnixNano, p.TimeUnixNano, h.PrevAt.UnixNano(), h.At.UnixNano())
		}
		got := p.GetAsDouble()
		if _, isInt := p.Value.(*metricspb.NumberDataPoint_AsInt); isInt {
			got = float64(p.GetAsInt())
		}
		if got != want {
			t.Errorf("%s = %v, want %v", name, got, want)
		}
	}
	for name, m := range ms {
		if _, isSum := wantSums[name]; !isSum && m.GetGauge() == nil {
			t.Errorf("%s should be a Gauge", name)
		}
	}
}

func TestHeartbeatFirstIntervalStartsAtRunnerStart(t *testing.T) {
	h := testHeartbeat()
	h.PrevAt = time.Time{}
	ms := metricsByName(t, HeartbeatMetrics(res, h))
	p := ms["allmyram.shipper.dropped"].GetSum().DataPoints[0]
	if want := uint64(h.At.Add(-h.Uptime).UnixNano()); p.StartTimeUnixNano != want {
		t.Fatalf("start = %d, want %d", p.StartTimeUnixNano, want)
	}
}

func TestHeartbeatWithoutRunsOmitsRunMetrics(t *testing.T) {
	h := testHeartbeat()
	h.Runs = nil
	ms := metricsByName(t, HeartbeatMetrics(res, h))
	if ms["allmyram.run.memory"] != nil || ms["allmyram.run.cpu_time"] != nil {
		t.Fatalf("run metrics present with no runs")
	}
}

// A heartbeat taken without a host reading carries the runner's uptime and
// runs and the shipper's state, and no host or process memory figures, which
// would otherwise read as zeros.
func TestHeartbeatWithoutHostOmitsHostMetrics(t *testing.T) {
	h := testHeartbeat()
	h.NoHost = true
	ms := metricsByName(t, HeartbeatMetrics(res, h))
	for _, name := range []string{
		"allmyram.runner.uptime", "allmyram.run.memory", "allmyram.run.cpu_time",
		"allmyram.shipper.ram", "allmyram.shipper.spill", "allmyram.shipper.oldest_age", "allmyram.shipper.dropped",
	} {
		if ms[name] == nil {
			t.Errorf("metric %s missing", name)
		}
	}
	for _, name := range []string{
		"allmyram.host.memory.pressure", "allmyram.host.cpu.pressure", "allmyram.host.memory.hoardable",
		"allmyram.host.memory.available_for_jobs", "allmyram.host.cpu.idle_cores", "allmyram.host.memory.hoardable_gib_minutes", "allmyram.host.cpu.idle_core_minutes",
		"allmyram.runner.memory", "allmyram.warden.memory",
	} {
		if ms[name] != nil {
			t.Errorf("metric %s present without a host reading", name)
		}
	}
}

// A Mac's heartbeat carries its pressure level in place of Linux's stall
// percentages, which it has none of, and no warden memory, as its warden
// runs inside the VM. Linux's carries the percentages and warden memory and
// no level.
func TestHeartbeatPressureLevel(t *testing.T) {
	mac := testHeartbeat()
	mac.PressureLevel = hostmetrics.PressureWarn
	ms := metricsByName(t, HeartbeatMetrics(res, mac))
	m := ms["allmyram.host.memory.pressure_level"]
	if m == nil {
		t.Fatal("metric allmyram.host.memory.pressure_level missing")
	}
	if m.Unit != "{level}" {
		t.Errorf("pressure_level unit = %q, want {level}", m.Unit)
	}
	if g := m.GetGauge(); g == nil || len(g.DataPoints) != 1 || g.DataPoints[0].GetAsInt() != 2 ||
		g.DataPoints[0].TimeUnixNano != uint64(mac.At.UnixNano()) {
		t.Errorf("pressure_level = %v, want a gauge of one int point 2 at the heartbeat's time", m)
	}
	for _, name := range []string{"allmyram.host.memory.pressure", "allmyram.host.cpu.pressure", "allmyram.warden.memory"} {
		if ms[name] != nil {
			t.Errorf("metric %s present on a heartbeat with a pressure level", name)
		}
	}
	for _, name := range []string{"allmyram.host.memory.hoardable", "allmyram.host.memory.available_for_jobs",
		"allmyram.host.cpu.idle_cores", "allmyram.runner.memory"} {
		if ms[name] == nil {
			t.Errorf("metric %s missing from a heartbeat with a pressure level", name)
		}
	}

	linux := metricsByName(t, HeartbeatMetrics(res, testHeartbeat()))
	for _, name := range []string{"allmyram.host.memory.pressure", "allmyram.host.cpu.pressure", "allmyram.warden.memory"} {
		if linux[name] == nil {
			t.Errorf("metric %s missing from a heartbeat without a pressure level", name)
		}
	}
	if linux["allmyram.host.memory.pressure_level"] != nil {
		t.Error("pressure_level present on a heartbeat without a pressure level")
	}
}

// A heartbeat with no idle-cores reading leaves the gauge out, rather than
// sending 0 idle cores, and adds 0 idle core-minutes.
func TestHeartbeatWithoutIdleCores(t *testing.T) {
	h := testHeartbeat()
	h.IdleCores, h.IdleCoreMinutes, h.NoIdleCores = 0, 0, true
	ms := metricsByName(t, HeartbeatMetrics(res, h))
	if ms["allmyram.host.cpu.idle_cores"] != nil {
		t.Error("idle_cores present on a heartbeat with no idle-cores reading")
	}
	s := ms["allmyram.host.cpu.idle_core_minutes"].GetSum()
	if s == nil || len(s.DataPoints) != 1 || s.DataPoints[0].GetAsDouble() != 0 {
		t.Errorf("idle_core_minutes = %v, want a sum of 0", ms["allmyram.host.cpu.idle_core_minutes"])
	}
	if ms["allmyram.host.memory.hoardable"] == nil {
		t.Error("hoardable missing from a heartbeat with no idle-cores reading")
	}
}

func TestHeartbeatRunGauges(t *testing.T) {
	ms := metricsByName(t, HeartbeatMetrics(res, testHeartbeat()))
	mem := map[string]int64{}
	for _, p := range ms["allmyram.run.memory"].GetGauge().DataPoints {
		mem[attrMap(p.Attributes)["run_id"].GetStringValue()] = p.GetAsInt()
	}
	if len(mem) != 2 || mem["r-a"] != 11 || mem["r-b"] != 22 {
		t.Errorf("run.memory = %v", mem)
	}
	cpu := map[string]float64{}
	for _, p := range ms["allmyram.run.cpu_time"].GetGauge().DataPoints {
		cpu[attrMap(p.Attributes)["run_id"].GetStringValue()] = p.GetAsDouble()
	}
	if len(cpu) != 2 || cpu["r-a"] != 2 || cpu["r-b"] != 3.5 {
		t.Errorf("run.cpu_time = %v", cpu)
	}
}

func testRunEnd() RunEnd {
	return RunEnd{
		RunID: "r-0123456789abcdef", Reason: "oom", ExitCode: 137,
		Created: now.Add(-time.Hour), Finished: now,
		MemoryPeak: 1 << 30, MemoryLimit: 2 << 30,
		UsedGiBMinutes: 12.5, ReservedGiBMinutes: 20, CoreMinutes: 3.25,
	}
}

func TestRunEndLog(t *testing.T) {
	e := testRunEnd()
	rec := unmarshalLogs(t, RunEndLog(res, e)).ResourceLogs[0].ScopeLogs[0].LogRecords[0]
	a := attrMap(rec.Attributes)

	if a["event.name"].GetStringValue() != "allmyram.run.end" || rec.EventName != "allmyram.run.end" {
		t.Errorf("event name: attribute %v, field %q", a["event.name"], rec.EventName)
	}
	if a["run_id"].GetStringValue() != e.RunID || a["reason"].GetStringValue() != "oom" {
		t.Errorf("run_id/reason = %v / %v", a["run_id"], a["reason"])
	}
	if a["exit_code"].GetIntValue() != 137 || a["memory_peak"].GetIntValue() != 1<<30 || a["memory_limit"].GetIntValue() != 2<<30 {
		t.Errorf("ints: %v", rec.Attributes)
	}
	if a["used_gib_minutes"].GetDoubleValue() != 12.5 || a["reserved_gib_minutes"].GetDoubleValue() != 20 || a["core_minutes"].GetDoubleValue() != 3.25 {
		t.Errorf("doubles: %v", rec.Attributes)
	}
	for k, want := range map[string]time.Time{"created": e.Created, "finished": e.Finished} {
		got, err := time.Parse(time.RFC3339Nano, a[k].GetStringValue())
		if err != nil || !got.Equal(want) {
			t.Errorf("%s = %v (%v), want %v", k, a[k], err, want)
		}
	}
	if len(a) != 11 {
		t.Errorf("got %d attributes, want 11: %v", len(a), rec.Attributes)
	}
	if rec.TimeUnixNano != uint64(e.Finished.UnixNano()) {
		t.Errorf("time = %d, want finish time", rec.TimeUnixNano)
	}
}

// The peaks are sent only when a probe measured them, and never with a
// directory name: names can reveal what a job is.
func TestRunEndLogCarriesTheDiscardedPeaksWhenKnown(t *testing.T) {
	e := testRunEnd()
	e.Discarded = &DiscardedPeaks{Tmp: 1300 << 20, Overlay: 5 << 20}
	rec := unmarshalLogs(t, RunEndLog(res, e)).ResourceLogs[0].ScopeLogs[0].LogRecords[0]
	a := attrMap(rec.Attributes)
	if a["tmp_peak"].GetIntValue() != 1300<<20 || a["overlay_peak"].GetIntValue() != 5<<20 {
		t.Errorf("peaks: %v", rec.Attributes)
	}
	if len(a) != 13 {
		t.Errorf("got %d attributes, want the 11 and the 2 peaks: %v", len(a), rec.Attributes)
	}
}

// The sink learns whether artifacts were kept, how many files and how big
// the archive is, only when an archive was kept.
func TestRunEndLogArtifacts(t *testing.T) {
	e := testRunEnd()
	e.Artifacts = &ArtifactCounts{Files: 12, Bytes: 3 << 20}
	rec := unmarshalLogs(t, RunEndLog(res, e)).ResourceLogs[0].ScopeLogs[0].LogRecords[0]
	a := attrMap(rec.Attributes)
	if a["artifact_files"].GetIntValue() != 12 || a["artifact_bytes"].GetIntValue() != 3<<20 {
		t.Errorf("artifact counts: %v", rec.Attributes)
	}
	if len(a) != 13 {
		t.Errorf("got %d attributes, want the 11 and the 2 counts: %v", len(a), rec.Attributes)
	}

	e.Artifacts = nil
	rec = unmarshalLogs(t, RunEndLog(res, e)).ResourceLogs[0].ScopeLogs[0].LogRecords[0]
	a = attrMap(rec.Attributes)
	if _, ok := a["artifact_files"]; ok {
		t.Errorf("artifact_files present without an archive: %v", rec.Attributes)
	}
	if _, ok := a["artifact_bytes"]; ok {
		t.Errorf("artifact_bytes present without an archive: %v", rec.Attributes)
	}
}

func TestRunnerLog(t *testing.T) {
	cases := []struct {
		level slog.Level
		want  logspb.SeverityNumber
		text  string
	}{
		{slog.LevelDebug, logspb.SeverityNumber_SEVERITY_NUMBER_DEBUG, "DEBUG"},
		{slog.LevelInfo, logspb.SeverityNumber_SEVERITY_NUMBER_INFO, "INFO"},
		{slog.LevelWarn, logspb.SeverityNumber_SEVERITY_NUMBER_WARN, "WARN"},
		{slog.LevelError, logspb.SeverityNumber_SEVERITY_NUMBER_ERROR, "ERROR"},
	}
	for _, c := range cases {
		rec := slog.NewRecord(now, c.level, "something happened", 0)
		rec.AddAttrs(slog.String("run_id", "r-1"), slog.Int("n", 3), slog.Bool("ok", true),
			slog.Float64("f", 1.5), slog.Duration("took", 2*time.Second))
		lr := unmarshalLogs(t, RunnerLog(res, rec)).ResourceLogs[0].ScopeLogs[0].LogRecords[0]
		if lr.SeverityNumber != c.want || lr.SeverityText != c.text {
			t.Errorf("%v: severity %v %q, want %v %q", c.level, lr.SeverityNumber, lr.SeverityText, c.want, c.text)
		}
		if lr.Body.GetStringValue() != "something happened" {
			t.Errorf("body = %v", lr.Body)
		}
		a := attrMap(lr.Attributes)
		if a["run_id"].GetStringValue() != "r-1" || a["n"].GetIntValue() != 3 || !a["ok"].GetBoolValue() ||
			a["f"].GetDoubleValue() != 1.5 || a["took"].GetStringValue() != "2s" {
			t.Errorf("attributes = %v", lr.Attributes)
		}
	}
}

func TestRunnerLogInvalidUTF8IsReplaced(t *testing.T) {
	rec := slog.NewRecord(now, slog.LevelInfo, "bad \xff byte", 0)
	rec.AddAttrs(slog.String("k", "v\xfe"))
	lr := unmarshalLogs(t, RunnerLog(res, rec)).ResourceLogs[0].ScopeLogs[0].LogRecords[0]
	if got := lr.Body.GetStringValue(); got != "bad � byte" {
		t.Errorf("body = %q", got)
	}
	if got := attrMap(lr.Attributes)["k"].GetStringValue(); got != "v�" {
		t.Errorf("attribute = %q", got)
	}
}

func TestResourceAttributes(t *testing.T) {
	rec := slog.NewRecord(now, slog.LevelInfo, "m", 0)
	frame := crilog.Frame{Stream: "stdout", Data: []byte("x")}
	kinds := map[string][]*commonpb.KeyValue{
		"run end":    unmarshalLogs(t, RunEndLog(res, testRunEnd())).ResourceLogs[0].Resource.Attributes,
		"job output": unmarshalLogs(t, JobOutputLog(res, "r-1", frame, now)).ResourceLogs[0].Resource.Attributes,
		"runner log": unmarshalLogs(t, RunnerLog(res, rec)).ResourceLogs[0].Resource.Attributes,
		"heartbeat":  unmarshalMetrics(t, HeartbeatMetrics(res, testHeartbeat())).ResourceMetrics[0].Resource.Attributes,
	}
	want := map[string]string{"service.name": "allmyram-runner", "service.version": "v1.2.3", "host.name": "smaug", "os.type": "linux"}
	for kind, attrs := range kinds {
		a := attrMap(attrs)
		for k, v := range want {
			if a[k].GetStringValue() != v {
				t.Errorf("%s: %s = %v, want %s", kind, k, a[k], v)
			}
		}
	}
}
