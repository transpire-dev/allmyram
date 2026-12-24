// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

// Package telemetry builds the OTLP records a runner sends to the sink:
// heartbeat metrics, run-end events, job output and the runner's own log lines.
//
// Each builder returns one marshalled LogsData or MetricsData holding a single
// ResourceLogs/ResourceMetrics. Two marshalled messages of the same type
// concatenated parse as one message holding both, so batches are built by
// appending these byte slices with no re-encoding.
package telemetry

import (
	"log/slog"
	"strings"
	"time"
	"unicode/utf8"

	"allmyram.org/internal/crilog"
	"allmyram.org/internal/hostmetrics"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	"google.golang.org/protobuf/proto"
)

const scopeName = "allmyram"

// Resource identifies the runner a record came from.
type Resource struct {
	Runner, Version, Platform string
}

// ShipperStats describes the runner's outgoing telemetry buffer.
type ShipperStats struct {
	RAMBytes, SpillBytes int64
	OldestAge            time.Duration
	Dropped              int64 // records dropped since the previous heartbeat
}

// RunGauge is one running job's current resource use.
type RunGauge struct {
	RunID  string
	Memory int64
	CPU    time.Duration // cumulative CPU time
}

// Heartbeat is one periodic sample of the runner and its host. The *Minutes
// fields and Shipper.Dropped cover the interval from PrevAt to At.
type Heartbeat struct {
	At, PrevAt time.Time
	Uptime     time.Duration

	// The pressure percentages are Linux's stall averages. PressureLevel
	// is a Mac's memory pressure level instead, and PressureUnknown on
	// Linux: a heartbeat with a level has no percentages.
	MemPressureSome, MemPressureFull, CPUPressureSome float64
	PressureLevel                                     hostmetrics.PressureLevel
	// Hoardable is the memory the runner lends to jobs in all, counting
	// what they hold; AvailableForJobs is what is left of it for new jobs.
	Hoardable, AvailableForJobs          int64
	IdleCores                            float64
	HoardableGiBMinutes, IdleCoreMinutes float64

	RunnerMemory, WardenMemory int64
	Shipper                    ShipperStats
	Runs                       []RunGauge

	// NoHost marks a heartbeat taken without a host reading: the host and
	// process memory metrics are left out rather than sent as zeros.
	NoHost bool
	// NoIdleCores marks a heartbeat with no idle-cores reading: the first,
	// which has no previous sample, and one whose CPU ticks did not
	// advance since the previous sample, as macOS can give two reads under
	// about a second apart the same ticks. The gauge is left out rather
	// than sent as 0.
	NoIdleCores bool
}

// RunEnd describes a finished run. Used GiB-minutes come from the status
// polls of the runner process that watched the run and are kept only in its
// memory: a run finished by Reconcile after a runner restart has
// UsedGiBMinutes 0, which means unknown, not that it used nothing.
type RunEnd struct {
	RunID, Reason                                   string
	ExitCode                                        int
	Created, Finished                               time.Time
	MemoryPeak, MemoryLimit                         int64
	UsedGiBMinutes, ReservedGiBMinutes, CoreMinutes float64
	// Discarded is what the job held in /tmp and wrote to its root
	// filesystem at the most, both lost when it exits. It is nil when no
	// probe measured it: unknown, not zero.
	Discarded *DiscardedPeaks
	// Artifacts counts the files the run kept and its archive's size; nil
	// when no archive was kept. Never a name or a byte of content.
	Artifacts *ArtifactCounts
}

// ArtifactCounts is what the sink learns of a run's kept artifacts.
type ArtifactCounts struct{ Files, Bytes int64 }

// DiscardedPeaks are the peaks, in bytes, of what a job held in /tmp
// (memory) and wrote to the rest of its root filesystem (disk).
type DiscardedPeaks struct {
	Tmp, Overlay int64
}

// HeartbeatMetrics returns a marshalled MetricsData for h.
func HeartbeatMetrics(r Resource, h Heartbeat) []byte {
	at := nanos(h.At)
	// The first heartbeat has no predecessor; its interval starts at runner start.
	start := nanos(h.PrevAt)
	if h.PrevAt.IsZero() {
		start = nanos(h.At.Add(-h.Uptime))
	}

	gauge := func(name, unit string, pts ...*metricspb.NumberDataPoint) *metricspb.Metric {
		return &metricspb.Metric{Name: name, Unit: unit, Data: &metricspb.Metric_Gauge{
			Gauge: &metricspb.Gauge{DataPoints: pts}}}
	}
	sum := func(name, unit string, pt *metricspb.NumberDataPoint) *metricspb.Metric {
		pt.StartTimeUnixNano = start
		return &metricspb.Metric{Name: name, Unit: unit, Data: &metricspb.Metric_Sum{
			Sum: &metricspb.Sum{
				DataPoints:             []*metricspb.NumberDataPoint{pt},
				AggregationTemporality: metricspb.AggregationTemporality_AGGREGATION_TEMPORALITY_DELTA,
				IsMonotonic:            true,
			}}}
	}
	d := func(v float64, attrs ...*commonpb.KeyValue) *metricspb.NumberDataPoint {
		return &metricspb.NumberDataPoint{TimeUnixNano: at, Attributes: attrs,
			Value: &metricspb.NumberDataPoint_AsDouble{AsDouble: v}}
	}
	i := func(v int64, attrs ...*commonpb.KeyValue) *metricspb.NumberDataPoint {
		return &metricspb.NumberDataPoint{TimeUnixNano: at, Attributes: attrs,
			Value: &metricspb.NumberDataPoint_AsInt{AsInt: v}}
	}
	window := func(w string) *commonpb.KeyValue { return strAttr("window", w) }

	metrics := []*metricspb.Metric{gauge("allmyram.runner.uptime", "s", d(h.Uptime.Seconds()))}
	if !h.NoHost {
		// A host that gives a pressure level (a Mac) has no stall
		// percentages, and its warden runs inside the VM, out of the
		// host's reading: each is left out rather than sent as 0. A host
		// without a level has both.
		stallsAndWarden := h.PressureLevel == hostmetrics.PressureUnknown
		if stallsAndWarden {
			metrics = append(metrics,
				gauge("allmyram.host.memory.pressure", "%", d(h.MemPressureSome, window("some")), d(h.MemPressureFull, window("full"))),
				gauge("allmyram.host.cpu.pressure", "%", d(h.CPUPressureSome, window("some"))))
		} else {
			metrics = append(metrics, gauge("allmyram.host.memory.pressure_level", "{level}", i(int64(h.PressureLevel))))
		}
		metrics = append(metrics,
			gauge("allmyram.host.memory.hoardable", "By", i(h.Hoardable)),
			gauge("allmyram.host.memory.available_for_jobs", "By", i(h.AvailableForJobs)))
		if !h.NoIdleCores {
			metrics = append(metrics, gauge("allmyram.host.cpu.idle_cores", "{core}", d(h.IdleCores)))
		}
		metrics = append(metrics,
			sum("allmyram.host.memory.hoardable_gib_minutes", "GiBy.min", d(h.HoardableGiBMinutes)),
			sum("allmyram.host.cpu.idle_core_minutes", "{core}.min", d(h.IdleCoreMinutes)),
			gauge("allmyram.runner.memory", "By", i(h.RunnerMemory)))
		if stallsAndWarden {
			metrics = append(metrics, gauge("allmyram.warden.memory", "By", i(h.WardenMemory)))
		}
	}
	metrics = append(metrics,
		gauge("allmyram.shipper.ram", "By", i(h.Shipper.RAMBytes)),
		gauge("allmyram.shipper.spill", "By", i(h.Shipper.SpillBytes)),
		gauge("allmyram.shipper.oldest_age", "s", d(h.Shipper.OldestAge.Seconds())),
		sum("allmyram.shipper.dropped", "{record}", i(h.Shipper.Dropped)))
	if len(h.Runs) > 0 {
		var mem, cpu []*metricspb.NumberDataPoint
		for _, run := range h.Runs {
			id := strAttr("run_id", run.RunID)
			mem = append(mem, i(run.Memory, id))
			cpu = append(cpu, d(run.CPU.Seconds(), id))
		}
		metrics = append(metrics,
			gauge("allmyram.run.memory", "By", mem...),
			gauge("allmyram.run.cpu_time", "s", cpu...))
	}

	return mustMarshal(&metricspb.MetricsData{ResourceMetrics: []*metricspb.ResourceMetrics{{
		Resource:     resource(r),
		ScopeMetrics: []*metricspb.ScopeMetrics{{Scope: scope(), Metrics: metrics}},
	}}})
}

// RunEndLog returns a marshalled LogsData holding the run-end event for e.
func RunEndLog(r Resource, e RunEnd) []byte {
	attrs := []*commonpb.KeyValue{
		strAttr("event.name", "allmyram.run.end"),
		strAttr("run_id", e.RunID),
		strAttr("reason", e.Reason),
		intAttr("exit_code", int64(e.ExitCode)),
		strAttr("created", e.Created.UTC().Format(time.RFC3339Nano)),
		strAttr("finished", e.Finished.UTC().Format(time.RFC3339Nano)),
		intAttr("memory_peak", e.MemoryPeak),
		intAttr("memory_limit", e.MemoryLimit),
		doubleAttr("used_gib_minutes", e.UsedGiBMinutes),
		doubleAttr("reserved_gib_minutes", e.ReservedGiBMinutes),
		doubleAttr("core_minutes", e.CoreMinutes),
	}
	if d := e.Discarded; d != nil {
		attrs = append(attrs, intAttr("tmp_peak", d.Tmp), intAttr("overlay_peak", d.Overlay))
	}
	if a := e.Artifacts; a != nil {
		attrs = append(attrs, intAttr("artifact_files", a.Files), intAttr("artifact_bytes", a.Bytes))
	}
	return logs(r, &logspb.LogRecord{
		TimeUnixNano:         nanos(e.Finished),
		ObservedTimeUnixNano: nanos(e.Finished),
		SeverityNumber:       logspb.SeverityNumber_SEVERITY_NUMBER_INFO,
		EventName:            "allmyram.run.end",
		Attributes:           attrs,
	})
}

// JobOutputLog returns a marshalled LogsData holding one chunk of a job's
// output. The body is a string when the chunk is valid UTF-8 and bytes otherwise.
func JobOutputLog(r Resource, runID string, f crilog.Frame, at time.Time) []byte {
	body := &commonpb.AnyValue{Value: &commonpb.AnyValue_BytesValue{BytesValue: f.Data}}
	if utf8.Valid(f.Data) {
		body = &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: string(f.Data)}}
	}
	return logs(r, &logspb.LogRecord{
		TimeUnixNano:         nanos(at),
		ObservedTimeUnixNano: nanos(at),
		Body:                 body,
		Attributes: []*commonpb.KeyValue{
			strAttr("run_id", runID),
			strAttr("stream", f.Stream),
			intAttr("offset", f.Offset),
		},
	})
}

// RunnerLog returns a marshalled LogsData holding one of the runner's own log records.
func RunnerLog(r Resource, rec slog.Record) []byte {
	var attrs []*commonpb.KeyValue
	rec.Attrs(func(a slog.Attr) bool {
		attrs = append(attrs, &commonpb.KeyValue{Key: validUTF8(a.Key), Value: slogValue(a.Value)})
		return true
	})
	return logs(r, &logspb.LogRecord{
		TimeUnixNano:         nanos(rec.Time),
		ObservedTimeUnixNano: nanos(rec.Time),
		SeverityNumber:       severity(rec.Level),
		SeverityText:         rec.Level.String(),
		Body:                 &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: validUTF8(rec.Message)}},
		Attributes:           attrs,
	})
}

func logs(r Resource, rec *logspb.LogRecord) []byte {
	return mustMarshal(&logspb.LogsData{ResourceLogs: []*logspb.ResourceLogs{{
		Resource:  resource(r),
		ScopeLogs: []*logspb.ScopeLogs{{Scope: scope(), LogRecords: []*logspb.LogRecord{rec}}},
	}}})
}

func resource(r Resource) *resourcepb.Resource {
	return &resourcepb.Resource{Attributes: []*commonpb.KeyValue{
		strAttr("service.name", "allmyram-runner"),
		strAttr("service.version", r.Version),
		strAttr("host.name", r.Runner),
		strAttr("os.type", r.Platform),
	}}
}

func scope() *commonpb.InstrumentationScope {
	return &commonpb.InstrumentationScope{Name: scopeName}
}

// severity maps slog's levels onto the first OTLP severity number of each range
// (DEBUG 5, INFO 9, WARN 13, ERROR 17).
func severity(l slog.Level) logspb.SeverityNumber {
	switch {
	case l >= slog.LevelError:
		return logspb.SeverityNumber_SEVERITY_NUMBER_ERROR
	case l >= slog.LevelWarn:
		return logspb.SeverityNumber_SEVERITY_NUMBER_WARN
	case l >= slog.LevelInfo:
		return logspb.SeverityNumber_SEVERITY_NUMBER_INFO
	default:
		return logspb.SeverityNumber_SEVERITY_NUMBER_DEBUG
	}
}

func slogValue(v slog.Value) *commonpb.AnyValue {
	v = v.Resolve()
	switch v.Kind() {
	case slog.KindInt64:
		return &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: v.Int64()}}
	case slog.KindBool:
		return &commonpb.AnyValue{Value: &commonpb.AnyValue_BoolValue{BoolValue: v.Bool()}}
	case slog.KindFloat64:
		return &commonpb.AnyValue{Value: &commonpb.AnyValue_DoubleValue{DoubleValue: v.Float64()}}
	default:
		return &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: validUTF8(v.String())}}
	}
}

func strAttr(k, v string) *commonpb.KeyValue {
	return &commonpb.KeyValue{Key: k, Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: validUTF8(v)}}}
}

func intAttr(k string, v int64) *commonpb.KeyValue {
	return &commonpb.KeyValue{Key: k, Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: v}}}
}

func doubleAttr(k string, v float64) *commonpb.KeyValue {
	return &commonpb.KeyValue{Key: k, Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_DoubleValue{DoubleValue: v}}}
}

func nanos(t time.Time) uint64 {
	if t.IsZero() {
		return 0
	}
	return uint64(t.UnixNano())
}

// validUTF8 replaces invalid bytes, because proto3 string fields reject them
// and a bad byte in a log message must not stop the runner from logging.
func validUTF8(s string) string {
	return strings.ToValidUTF8(s, "�")
}

func mustMarshal(m proto.Message) []byte {
	b, err := proto.Marshal(m)
	if err != nil {
		panic("telemetry: marshal: " + err.Error())
	}
	return b
}
