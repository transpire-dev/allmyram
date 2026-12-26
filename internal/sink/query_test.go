// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package sink

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"

	"allmyram.org/deploy"
	"allmyram.org/internal/crilog"
	"allmyram.org/internal/hostmetrics"
	"allmyram.org/internal/sink/sinktest"
	"allmyram.org/internal/sinkquery"
	"allmyram.org/internal/telemetry"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"
	"google.golang.org/protobuf/proto"
)

var sinkData = flag.String("sink-data", "", "a copy of a sink's data directory for TestMeasureRealData to read")

// telemetryDir writes telemetry the way runners and the sink do: through a
// real Store, whose clock each record sets to its own time, so it lands in
// that hour's file.
type telemetryDir struct {
	t *testing.T
	testStore
}

func newTelemetryDir(t *testing.T) *telemetryDir {
	return &telemetryDir{t: t, testStore: openWith(t, StoreOptions{})}
}

func (d *telemetryDir) heartbeat(runner string, h telemetry.Heartbeat) {
	d.t.Helper()
	d.clock.t = h.At
	must(d.t, d.Append(runner, "metrics", telemetry.HeartbeatMetrics(telemetry.Resource{Runner: runner}, h)))
}

func (d *telemetryDir) runEnd(runner string, e telemetry.RunEnd) {
	d.t.Helper()
	d.clock.t = e.Finished
	must(d.t, d.Append(runner, "logs", telemetry.RunEndLog(telemetry.Resource{Runner: runner}, e)))
}

func (d *telemetryDir) output(runner, runID string, f crilog.Frame, at time.Time) {
	d.t.Helper()
	d.clock.t = at
	must(d.t, d.Append(runner, "logs", telemetry.JobOutputLog(telemetry.Resource{Runner: runner}, runID, f, at)))
}

func (d *telemetryDir) querier() *Querier {
	return &Querier{Dir: d.dir, DuckDB: sinktest.DuckDB(d.t)}
}

func runID(n int) string { return fmt.Sprintf("r-%016x", n) }

// hb is a heartbeat at at with a host reading: hoardable in all, a quarter
// of it left for new jobs.
func hb(at time.Time, hoardable int64) telemetry.Heartbeat {
	return telemetry.Heartbeat{At: at, Uptime: time.Hour, Hoardable: hoardable, AvailableForJobs: hoardable / 4, IdleCores: 3}
}

// olderRunnerHeartbeat is h as a runner from before
// allmyram.host.memory.available_for_jobs sends it.
func olderRunnerHeartbeat(t *testing.T, runner string, h telemetry.Heartbeat) []byte {
	t.Helper()
	var md metricspb.MetricsData
	must(t, proto.Unmarshal(telemetry.HeartbeatMetrics(telemetry.Resource{Runner: runner}, h), &md))
	sm := md.ResourceMetrics[0].ScopeMetrics[0]
	sm.Metrics = slices.DeleteFunc(sm.Metrics, func(m *metricspb.Metric) bool {
		return m.Name == "allmyram.host.memory.available_for_jobs"
	})
	b, err := proto.Marshal(&md)
	must(t, err)
	return b
}

func runEnd(n int, finished time.Time) telemetry.RunEnd {
	return telemetry.RunEnd{
		RunID: runID(n), Reason: "exited", Created: finished.Add(-time.Minute), Finished: finished,
		MemoryPeak: 1 << 30, MemoryLimit: 4 << 30,
	}
}

func query[T any](t *testing.T, q *Querier, req sinkquery.Request) []T {
	t.Helper()
	out, err := q.Run(context.Background(), req)
	if err != nil {
		t.Fatalf("%s: %v", req.Name, err)
	}
	rows, err := sinkquery.Decode[T](out)
	if err != nil {
		t.Fatalf("%s: %v\n%s", req.Name, err, out)
	}
	return rows
}

// rowTimep is t as a row of the sink gives it, for a field that may be null.
func rowTimep(t time.Time) *sinkquery.Time { return &sinkquery.Time{Time: t} }

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

func TestQueryRunners(t *testing.T) {
	d := newTelemetryDir(t)
	newer := time.Now().Add(-10 * time.Second)
	d.heartbeat("alpha", hb(newer.Add(-time.Minute), 10<<30))
	d.heartbeat("alpha", hb(newer, 40<<30))
	mac := hb(time.Now().Add(-5*time.Minute), 1<<30)
	mac.PressureLevel = hostmetrics.PressureCritical
	d.heartbeat("bravo", mac)

	rows := query[sinkquery.Runner](t, d.querier(), sinkquery.Request{Name: sinkquery.Runners})
	if len(rows) != 2 || rows[0].Runner != "alpha" || rows[1].Runner != "bravo" {
		t.Fatalf("rows = %+v, want alpha then bravo", rows)
	}
	a := rows[0]
	if want := newer; !a.LastHeartbeat.Equal(want) {
		t.Errorf("alpha last_heartbeat = %v, want %v", a.LastHeartbeat, want)
	}
	if a.AgeSeconds <= 5 || a.AgeSeconds >= 60 {
		t.Errorf("alpha age_seconds = %v, want between 5 and 60", a.AgeSeconds)
	}
	if a.HoardableBytes == nil || *a.HoardableBytes != 40<<30 {
		t.Errorf("alpha hoardable_bytes = %v, want %d", a.HoardableBytes, int64(40<<30))
	}
	if a.AvailableForJobsBytes == nil || *a.AvailableForJobsBytes != 10<<30 {
		t.Errorf("alpha available_for_jobs_bytes = %v, want %d", a.AvailableForJobsBytes, int64(10<<30))
	}
	if a.UptimeSeconds != 3600 {
		t.Errorf("alpha uptime_seconds = %v, want 3600", a.UptimeSeconds)
	}
	if a.MemoryPressureSome == nil || a.MemoryPressureLevel != nil {
		t.Errorf("alpha memory_pressure_some = %v, memory_pressure_level = %v; want a percentage and no level", a.MemoryPressureSome, a.MemoryPressureLevel)
	}
	b := rows[1]
	if b.AgeSeconds <= 290 || b.AgeSeconds >= 400 {
		t.Errorf("bravo age_seconds = %v, want between 290 and 400", b.AgeSeconds)
	}
	if b.MemoryPressureLevel == nil || *b.MemoryPressureLevel != "critical" || b.MemoryPressureSome != nil || b.CPUPressureSome != nil {
		t.Errorf("bravo memory_pressure_level = %v, memory_pressure_some = %v, cpu_pressure_some = %v; want critical and no percentages",
			b.MemoryPressureLevel, b.MemoryPressureSome, b.CPUPressureSome)
	}
}

func TestQueryRunnersWithoutAHostReading(t *testing.T) {
	// An earlier heartbeat's readings are not the latest's: the latest had
	// none, as the hub gives it. The earlier may be only nanoseconds
	// before, within one microsecond, and a Linux runner's or a Mac's.
	latest := time.Now().UTC().Truncate(time.Microsecond).Add(600 * time.Nanosecond)
	for _, c := range []struct {
		earlier time.Duration
		level   hostmetrics.PressureLevel
	}{
		{30 * time.Second, hostmetrics.PressureUnknown},
		{400 * time.Nanosecond, hostmetrics.PressureUnknown},
		{30 * time.Second, hostmetrics.PressureWarn},
		{400 * time.Nanosecond, hostmetrics.PressureWarn},
	} {
		earlier := c.earlier
		d := newTelemetryDir(t)
		older := hb(latest.Add(-earlier), 8<<30)
		older.Uptime = time.Hour - time.Second
		older.PressureLevel = c.level
		d.heartbeat("alpha", older)
		d.heartbeat("alpha", telemetry.Heartbeat{At: latest, Uptime: time.Hour, NoHost: true})

		rows := query[sinkquery.Runner](t, d.querier(), sinkquery.Request{Name: sinkquery.Runners})
		if len(rows) != 1 {
			t.Fatalf("rows = %+v, want one", rows)
		}
		r := rows[0]
		if !r.LastHeartbeat.Equal(latest) {
			t.Errorf("%v earlier: last_heartbeat = %v, want %v", earlier, r.LastHeartbeat, latest)
		}
		if r.HoardableBytes != nil || r.AvailableForJobsBytes != nil || r.IdleCores != nil || r.MemoryPressureSome != nil || r.CPUPressureSome != nil || r.MemoryPressureLevel != nil {
			t.Errorf("%v earlier, level %d: readings = %v, %v, %v, %v, %v, %v; want all null", earlier, c.level, r.HoardableBytes, r.AvailableForJobsBytes, r.IdleCores, r.MemoryPressureSome, r.CPUPressureSome, r.MemoryPressureLevel)
		}
		if r.UptimeSeconds != 3600 {
			t.Errorf("%v earlier: uptime_seconds = %v, want 3600", earlier, r.UptimeSeconds)
		}
	}
}

// A level other than 1, 2 or 4 is no level.
func TestQueryRunnersPressureLevelThatIsNoLevel(t *testing.T) {
	d := newTelemetryDir(t)
	h := hb(time.Now(), 1<<30)
	h.PressureLevel = 3
	d.heartbeat("alpha", h)

	rows := query[sinkquery.Runner](t, d.querier(), sinkquery.Request{Name: sinkquery.Runners})
	if len(rows) != 1 {
		t.Fatalf("rows = %+v, want one", rows)
	}
	if r := rows[0]; r.MemoryPressureLevel != nil || r.HoardableBytes == nil {
		t.Errorf("memory_pressure_level = %v, hoardable_bytes = %v; want null and the reading", r.MemoryPressureLevel, r.HoardableBytes)
	}
}

// A latest heartbeat with no idle-cores reading gives null idle_cores,
// never the reading of an earlier heartbeat.
func TestQueryRunnersWithoutIdleCores(t *testing.T) {
	d := newTelemetryDir(t)
	latest := time.Now().UTC()
	d.heartbeat("alpha", hb(latest.Add(-30*time.Second), 8<<30))
	h := hb(latest, 8<<30)
	h.IdleCores, h.NoIdleCores = 0, true
	d.heartbeat("alpha", h)

	rows := query[sinkquery.Runner](t, d.querier(), sinkquery.Request{Name: sinkquery.Runners})
	if len(rows) != 1 {
		t.Fatalf("rows = %+v, want one", rows)
	}
	if r := rows[0]; r.IdleCores != nil || r.HoardableBytes == nil {
		t.Errorf("idle_cores = %v, hoardable_bytes = %v; want null and the reading", r.IdleCores, r.HoardableBytes)
	}
}

func TestQueryRunnersWithoutAnyHostReading(t *testing.T) {
	d := newTelemetryDir(t)
	d.heartbeat("alpha", telemetry.Heartbeat{At: time.Now(), Uptime: time.Hour, NoHost: true})

	rows := query[sinkquery.Runner](t, d.querier(), sinkquery.Request{Name: sinkquery.Runners})
	if len(rows) != 1 {
		t.Fatalf("rows = %+v, want one", rows)
	}
	if rows[0].HoardableBytes != nil {
		t.Errorf("hoardable_bytes = %d, want null", *rows[0].HoardableBytes)
	}
	if rows[0].UptimeSeconds != 3600 {
		t.Errorf("uptime_seconds = %v, want 3600", rows[0].UptimeSeconds)
	}
}

// A runner from before available_for_jobs gives its hoardable memory and
// no figure for what is left for new jobs, even when an earlier heartbeat,
// from a newer build it ran before, gave one.
func TestQueryRunnersFromAnOlderRunner(t *testing.T) {
	d := newTelemetryDir(t)
	at := time.Now().Add(-10 * time.Second)
	d.heartbeat("alpha", hb(at.Add(-time.Minute), 8<<30))
	d.clock.t = at
	must(t, d.Append("alpha", "metrics", olderRunnerHeartbeat(t, "alpha", hb(at, 40<<30))))

	rows := query[sinkquery.Runner](t, d.querier(), sinkquery.Request{Name: sinkquery.Runners})
	if len(rows) != 1 {
		t.Fatalf("rows = %+v, want one", rows)
	}
	if r := rows[0]; r.HoardableBytes == nil || *r.HoardableBytes != 40<<30 || r.AvailableForJobsBytes != nil {
		t.Errorf("hoardable_bytes %v, available_for_jobs_bytes %v; want 40 GiB and null", r.HoardableBytes, r.AvailableForJobsBytes)
	}
}

func TestQueryActive(t *testing.T) {
	d := newTelemetryDir(t)
	latest := time.Now().UTC().Add(-10 * time.Second)
	earlier := hb(latest.Add(-time.Minute), 1<<30)
	earlier.Runs = []telemetry.RunGauge{{RunID: runID(3), Memory: 3 << 20, CPU: time.Second}}
	d.heartbeat("alpha", earlier)
	h := hb(latest, 1<<30)
	h.Runs = []telemetry.RunGauge{
		{RunID: runID(1), Memory: 512 << 20, CPU: 90 * time.Second},
		{RunID: runID(2), Memory: 256 << 20, CPU: 5 * time.Second},
	}
	d.heartbeat("alpha", h)
	d.runEnd("alpha", runEnd(2, latest.Add(-time.Second)))

	rows := query[sinkquery.ActiveRun](t, d.querier(), sinkquery.Request{Name: sinkquery.Active})
	if len(rows) != 1 {
		t.Fatalf("rows = %+v, want run 1 alone", rows)
	}
	r := rows[0]
	if r.Runner != "alpha" || r.RunID != runID(1) || r.MemoryBytes != 512<<20 || r.CPUSeconds != 90 || !r.Seen.Equal(latest) {
		t.Errorf("row = %+v, want alpha's run 1 with 512 MiB, 90 s and seen %v", r, latest)
	}
	if r.AgeSeconds <= 5 || r.AgeSeconds >= 60 {
		t.Errorf("age_seconds = %v, want between 5 and 60", r.AgeSeconds)
	}
}

func TestQueryRuns(t *testing.T) {
	d := newTelemetryDir(t)
	t0 := time.Now().UTC().Add(-time.Hour)
	one := telemetry.RunEnd{
		RunID: runID(1), Reason: "oom", ExitCode: 137,
		Created: t0, Finished: t0.Add(90 * time.Second),
		MemoryPeak: 3 << 30, MemoryLimit: 4 << 30,
		UsedGiBMinutes: 4.5, ReservedGiBMinutes: 6, CoreMinutes: 2.25,
		Discarded: &telemetry.DiscardedPeaks{Tmp: 5 << 20, Overlay: 7 << 20},
		Artifacts: &telemetry.ArtifactCounts{Files: 3, Bytes: 4096},
	}
	d.runEnd("alpha", one)
	d.runEnd("alpha", one)
	d.runEnd("bravo", runEnd(2, t0.Add(2*time.Minute)))
	d.runEnd("alpha", runEnd(3, t0.Add(3*time.Minute)))

	rows := query[sinkquery.RunEnd](t, d.querier(), sinkquery.Request{
		Name: sinkquery.Runs, RunIDs: []string{runID(1), runID(2), "r-00000000000000ff"}})
	if len(rows) != 2 {
		t.Fatalf("rows = %+v, want runs 1 and 2 once each", rows)
	}
	byID := map[string]sinkquery.RunEnd{rows[0].RunID: rows[0], rows[1].RunID: rows[1]}
	tmp, overlay, files, size := int64(5<<20), int64(7<<20), int64(3), int64(4096)
	want := sinkquery.RunEnd{
		Runner: "alpha", RunID: runID(1), Reason: "oom", ExitCode: 137,
		Created: rowTimep(one.Created), Finished: rowTimep(one.Finished),
		MemoryPeakBytes: 3 << 30, MemoryLimitBytes: 4 << 30,
		UsedGiBMinutes: 4.5, ReservedGiBMinutes: 6, CoreMinutes: 2.25,
		TmpPeakBytes: &tmp, OverlayPeakBytes: &overlay,
		ArtifactFiles: &files, ArtifactBytes: &size,
	}
	if got := byID[runID(1)]; !reflect.DeepEqual(got, want) {
		t.Errorf("run 1 = %+v\nwant    %+v", got, want)
	}
	two, ok := byID[runID(2)]
	if !ok || two.Runner != "bravo" {
		t.Fatalf("run 2 = %+v, want bravo's", two)
	}
	if two.TmpPeakBytes != nil || two.OverlayPeakBytes != nil {
		t.Errorf("run 2 peaks = %v, %v, want null", two.TmpPeakBytes, two.OverlayPeakBytes)
	}
	if two.ArtifactFiles != nil || two.ArtifactBytes != nil {
		t.Errorf("run 2 artifacts = %v, %v, want null", two.ArtifactFiles, two.ArtifactBytes)
	}
}

// runEndWithout stores e's run-end record with its attribute named attr
// taken out, as a record from a runner that did not send it.
func (d *telemetryDir) runEndWithout(runner string, e telemetry.RunEnd, attr string) {
	d.t.Helper()
	var data logspb.LogsData
	must(d.t, proto.Unmarshal(telemetry.RunEndLog(telemetry.Resource{Runner: runner}, e), &data))
	r := data.ResourceLogs[0].ScopeLogs[0].LogRecords[0]
	r.Attributes = slices.DeleteFunc(r.Attributes, func(a *commonpb.KeyValue) bool { return a.Key == attr })
	b, err := proto.Marshal(&data)
	must(d.t, err)
	d.clock.t = e.Finished
	must(d.t, d.Append(runner, "logs", b))
}

// A record without a created or a finished time, or with the zero time for
// one, answers with it null.
func TestQueryRunsMissingATime(t *testing.T) {
	d := newTelemetryDir(t)
	t0 := time.Now().UTC().Add(-time.Hour)
	d.runEndWithout("alpha", runEnd(1, t0), "created")
	d.runEndWithout("alpha", runEnd(2, t0), "finished")
	// A runner that never set the finished time sends the zero time, year 1.
	zero := runEnd(3, time.Time{})
	zero.Created = t0
	d.runEnd("alpha", zero)

	rows := query[sinkquery.RunEnd](t, d.querier(), sinkquery.Request{Name: sinkquery.Runs, RunIDs: []string{runID(1), runID(2), runID(3)}})
	if len(rows) != 3 || rows[0].RunID != runID(1) || rows[1].RunID != runID(2) || rows[2].RunID != runID(3) {
		t.Fatalf("rows = %+v, want runs 1, 2 and 3", rows)
	}
	if three := rows[2]; three.Finished != nil || three.Created == nil || !three.Created.Equal(t0) {
		t.Errorf("run 3 created %v, finished %v; want created %v and no finished", three.Created, three.Finished, t0)
	}
	if one := rows[0]; one.Created != nil || one.Finished == nil || !one.Finished.Equal(t0) {
		t.Errorf("run 1 created %v, finished %v; want no created and finished %v", one.Created, one.Finished, t0)
	}
	if two := rows[1]; two.Finished != nil || two.Created == nil || !two.Created.Equal(t0.Add(-time.Minute)) {
		t.Errorf("run 2 created %v, finished %v; want created %v and no finished", two.Created, two.Finished, t0.Add(-time.Minute))
	}
}

// The runners record nanoseconds, and every time a query reports comes back
// with all of them.
func TestQueryTimesKeepTheirNanoseconds(t *testing.T) {
	d := newTelemetryDir(t)
	// 789 nanoseconds past a microsecond: a microsecond timestamp loses them.
	at := time.Now().UTC().Add(-time.Minute).Truncate(time.Second).Add(123_456_789 * time.Nanosecond)
	h := hb(at, 1<<30)
	h.Runs = []telemetry.RunGauge{{RunID: runID(1), Memory: 1 << 20, CPU: time.Second}}
	d.heartbeat("alpha", h)
	end := runEnd(2, at.Add(-30*time.Second))
	end.Created = end.Created.Add(-333 * time.Nanosecond)
	d.runEnd("alpha", end)
	frameAt := at.Add(-10*time.Second + 7)
	d.output("alpha", runID(3), crilog.Frame{Stream: "stdout", Data: []byte("hello\n")}, frameAt)
	q := d.querier()

	if rows := query[sinkquery.Runner](t, q, sinkquery.Request{Name: sinkquery.Runners}); len(rows) != 1 || !rows[0].LastHeartbeat.Equal(at) {
		t.Errorf("runners = %+v; want alpha's last_heartbeat %v", rows, at)
	}
	if rows := query[sinkquery.ActiveRun](t, q, sinkquery.Request{Name: sinkquery.Active}); len(rows) != 1 || !rows[0].Seen.Equal(at) {
		t.Errorf("active = %+v; want run 1 seen %v", rows, at)
	}
	rows := query[sinkquery.RunEnd](t, q, sinkquery.Request{Name: sinkquery.Runs, RunIDs: []string{runID(2)}})
	if len(rows) != 1 || rows[0].Created == nil || !rows[0].Created.Equal(end.Created) ||
		rows[0].Finished == nil || !rows[0].Finished.Equal(end.Finished) {
		t.Errorf("runs = %+v; want created %v and finished %v", rows, end.Created, end.Finished)
	}
	if rows := query[sinkquery.OutputFrame](t, q, outputRequest(3, 0, 0)); len(rows) != 1 || !rows[0].Time.Equal(frameAt) {
		t.Errorf("output = %+v; want one frame at %v", rows, frameAt)
	}
}

// Two heartbeats, or two frames, within one microsecond are told apart and
// ordered by their nanoseconds.
func TestQueryOrdersWithinAMicrosecond(t *testing.T) {
	d := newTelemetryDir(t)
	at := time.Now().UTC().Add(-time.Minute).Truncate(time.Microsecond)
	earlier := hb(at.Add(100), 1<<30)
	earlier.Runs = []telemetry.RunGauge{{RunID: runID(3), Memory: 3 << 20, CPU: time.Second}}
	d.heartbeat("alpha", earlier)
	latest := hb(at.Add(500), 1<<30)
	latest.Runs = []telemetry.RunGauge{{RunID: runID(1), Memory: 1 << 20, CPU: time.Second}}
	d.heartbeat("alpha", latest)
	d.output("alpha", runID(2), crilog.Frame{Stream: "stdout", Data: []byte("first\n")}, at.Add(100))
	d.output("alpha", runID(2), crilog.Frame{Stream: "stderr", Data: []byte("second\n")}, at.Add(500))
	q := d.querier()

	if rows := query[sinkquery.ActiveRun](t, q, sinkquery.Request{Name: sinkquery.Active}); len(rows) != 1 || rows[0].RunID != runID(1) {
		t.Errorf("active = %+v; want run 1 alone, from the later heartbeat", rows)
	}
	rows := query[sinkquery.OutputFrame](t, q, outputRequest(2, 0, 0))
	if len(rows) != 2 || rows[0].Text != "first\n" || rows[1].Text != "second\n" {
		t.Errorf("output = %+v; want stdout's frame, then stderr's", rows)
	}
}

func TestQueryRunsWithNoIDs(t *testing.T) {
	q := &Querier{Dir: t.TempDir(), DuckDB: "/nonexistent/duckdb"}
	out, err := q.Run(context.Background(), sinkquery.Request{Name: sinkquery.Runs})
	if err != nil || len(out) != 0 {
		t.Fatalf("Run = %q, %v; want no rows and no error", out, err)
	}
}

func TestQueryUsage(t *testing.T) {
	d := newTelemetryDir(t)
	for _, ago := range []time.Duration{20 * time.Minute, 10 * time.Minute} {
		h := hb(time.Now().Add(-ago), 1<<30)
		h.HoardableGiBMinutes, h.IdleCoreMinutes = 60, 30
		d.heartbeat("alpha", h)
		// A runner restarting with a backlog sends batches the sink already
		// stored; a record stored twice counts once.
		d.heartbeat("alpha", h)
	}
	e := runEnd(1, time.Now().Add(-5*time.Minute))
	e.UsedGiBMinutes, e.ReservedGiBMinutes, e.CoreMinutes = 30, 60, 15
	d.runEnd("alpha", e)
	d.runEnd("alpha", e)

	rows := query[sinkquery.UsageRow](t, d.querier(), sinkquery.Request{Name: sinkquery.Usage, Hours: 1})
	if len(rows) != 1 {
		t.Fatalf("rows = %+v, want alpha's", rows)
	}
	r := rows[0]
	ok := r.Runner == "alpha" && r.Jobs == 1 &&
		r.HoardableGiBHours != nil && near(*r.HoardableGiBHours, 2) &&
		near(r.UsedGiBHours, 0.5) && near(r.ReservedGiBHours, 1) &&
		r.UsedOfHoardable != nil && near(*r.UsedOfHoardable, 0.25) &&
		r.IdleCoreHours != nil && near(*r.IdleCoreHours, 1) &&
		near(r.UsedCoreHours, 0.25) &&
		r.UsedOfIdleCPU != nil && near(*r.UsedOfIdleCPU, 0.25)
	if !ok {
		b, _ := json.Marshal(r)
		t.Errorf("row = %s, want jobs 1, 2 hoardable GiB-h, 0.5 used, 1 reserved, 0.25 of it, 1 idle core-h, 0.25 used, 0.25 of it", b)
	}
}

func outputRequest(n int, stdout, stderr int64) sinkquery.Request {
	return sinkquery.Request{Name: sinkquery.Output, RunIDs: []string{runID(n)}, StdoutOffset: stdout, StderrOffset: stderr}
}

func TestQueryOutput(t *testing.T) {
	d := newTelemetryDir(t)
	t0 := time.Now().Add(-time.Minute)
	d.output("alpha", runID(1), crilog.Frame{Stream: "stdout", Offset: 0, Data: []byte("hello\n")}, t0)
	d.output("alpha", runID(1), crilog.Frame{Stream: "stderr", Offset: 0, Data: []byte("oops\n")}, t0.Add(time.Second))
	d.output("alpha", runID(2), crilog.Frame{Stream: "stdout", Offset: 0, Data: []byte("another run\n")}, t0.Add(time.Second))
	d.output("alpha", runID(1), crilog.Frame{Stream: "stdout", Offset: 6, Data: []byte("world\n")}, t0.Add(2*time.Second))
	q := d.querier()

	rows := query[sinkquery.OutputFrame](t, q, outputRequest(1, 0, 0))
	var got []string
	for _, r := range rows {
		got = append(got, fmt.Sprintf("%s %d %d %q more=%v", r.Stream, r.Offset, r.Bytes, r.Text, r.More))
	}
	want := []string{
		`stdout 0 6 "hello\n" more=false`,
		`stderr 0 5 "oops\n" more=false`,
		`stdout 6 6 "world\n" more=false`,
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("from 0 and 0:\n got %q\nwant %q", got, want)
	}
	if len(rows) > 0 && !rows[0].Time.Equal(t0) {
		t.Errorf("first frame's time = %v, want %v", rows[0].Time, t0)
	}

	rows = query[sinkquery.OutputFrame](t, q, outputRequest(1, 6, 5))
	if len(rows) != 1 || rows[0].Text != "world\n" {
		t.Errorf("from stdout 6 and stderr 5: %+v, want world alone", rows)
	}
}

// A runner whose clock steps backward stamps a later frame of a stream with
// an earlier time. Paging must still hand out each stream in offset order,
// or resuming at offset + bytes skips the frames it passed over.
func TestQueryOutputPagesAcrossABackwardClockStep(t *testing.T) {
	d := newTelemetryDir(t)
	t0 := time.Now().Add(-time.Minute)
	frame := func(offset, size int, at time.Duration) {
		data := bytes.Repeat([]byte{'x'}, size)
		d.output("alpha", runID(1), crilog.Frame{Stream: "stdout", Offset: int64(offset), Data: data}, t0.Add(at))
	}
	const k = 1 << 10
	frame(0, 200*k, 10*time.Second)
	frame(200*k, 100*k, 20*time.Second)
	frame(300*k, 100*k, 5*time.Second) // the clock stepped back
	q := d.querier()

	var offsets []int64
	var stdout int64
	for answer := 1; ; answer++ {
		if answer > 4 {
			t.Fatalf("still more after 4 answers; offsets so far %v", offsets)
		}
		rows := query[sinkquery.OutputFrame](t, q, outputRequest(1, stdout, 0))
		if len(rows) == 0 {
			t.Fatalf("answer %d has no rows; offsets so far %v", answer, offsets)
		}
		for _, r := range rows {
			offsets = append(offsets, r.Offset)
		}
		last := rows[len(rows)-1]
		stdout = last.Offset + last.Bytes
		if !last.More {
			break
		}
	}
	if want := []int64{0, 200 * k, 300 * k}; !reflect.DeepEqual(offsets, want) {
		t.Errorf("offsets over every answer = %v, want each frame once, %v", offsets, want)
	}
}

func TestQueryOutputPages(t *testing.T) {
	d := newTelemetryDir(t)
	t0 := time.Now().Add(-time.Minute)
	const size = 100 << 10
	for i := range 5 {
		data := bytes.Repeat([]byte{byte('a' + i)}, size)
		d.output("alpha", runID(1), crilog.Frame{Stream: "stdout", Offset: int64(i * size), Data: data}, t0.Add(time.Duration(i)*time.Second))
	}
	q := d.querier()

	var offsets []int64
	var stdout int64
	for answer := 1; answer <= 3; answer++ {
		rows := query[sinkquery.OutputFrame](t, q, outputRequest(1, stdout, 0))
		if len(rows) == 0 {
			t.Fatalf("answer %d has no rows", answer)
		}
		if answer == 1 && len(rows) != 2 {
			t.Errorf("first answer has %d frames, want 2", len(rows))
		}
		for _, r := range rows {
			offsets = append(offsets, r.Offset)
			if r.More != (answer < 3) {
				t.Errorf("answer %d: more = %v", answer, r.More)
			}
		}
		last := rows[len(rows)-1]
		stdout = last.Offset + last.Bytes
	}
	if want := []int64{0, size, 2 * size, 3 * size, 4 * size}; !reflect.DeepEqual(offsets, want) {
		t.Errorf("offsets over three answers = %v, want %v", offsets, want)
	}
}

func TestQueryOutputBinaryAndDuplicate(t *testing.T) {
	d := newTelemetryDir(t)
	t0 := time.Now().Add(-time.Minute)
	d.output("alpha", runID(1), crilog.Frame{Stream: "stdout", Offset: 0, Data: []byte("\xff\xfe\x00")}, t0)
	text := crilog.Frame{Stream: "stdout", Offset: 3, Data: []byte("text\n")}
	d.output("alpha", runID(1), text, t0.Add(time.Second))
	d.output("alpha", runID(1), text, t0.Add(time.Second))

	out, err := d.querier().Run(context.Background(), outputRequest(1, 0, 0))
	if err != nil {
		t.Fatal(err)
	}
	if !utf8.Valid(out) {
		t.Errorf("the answer is not valid UTF-8: %q", out)
	}
	rows, err := sinkquery.Decode[sinkquery.OutputFrame](out)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("rows = %+v, want two", rows)
	}
	if !rows[0].Binary || rows[0].Bytes != 3 {
		t.Errorf("first row = %+v, want binary with 3 bytes", rows[0])
	}
	if rows[1].Binary || rows[1].Text != "text\n" {
		t.Errorf("second row = %+v, want the text frame", rows[1])
	}
}

func TestQueryNoFiles(t *testing.T) {
	q := &Querier{Dir: t.TempDir(), DuckDB: sinktest.DuckDB(t)}
	for _, req := range []sinkquery.Request{
		{Name: sinkquery.Runners},
		{Name: sinkquery.Active},
		{Name: sinkquery.Usage, Hours: 24},
		{Name: sinkquery.Runs, RunIDs: []string{runID(1)}},
		outputRequest(1, 0, 0),
	} {
		// No rows is an empty answer: no bytes, not a blank line.
		out, err := q.Run(context.Background(), req)
		if err != nil || len(out) != 0 {
			t.Errorf("%s = %q, %v; want no bytes and no error", req.Name, out, err)
		}
	}
}

func TestQueryOnlyMetrics(t *testing.T) {
	d := newTelemetryDir(t)
	h := hb(time.Now().Add(-time.Minute), 1<<30)
	h.HoardableGiBMinutes = 1
	h.Runs = []telemetry.RunGauge{{RunID: runID(1), Memory: 1 << 20, CPU: time.Second}}
	d.heartbeat("alpha", h)
	q := d.querier()

	usage := query[sinkquery.UsageRow](t, q, sinkquery.Request{Name: sinkquery.Usage, Hours: 1})
	if len(usage) != 1 || usage[0].Runner != "alpha" || usage[0].Jobs != 0 {
		t.Errorf("usage = %+v, want alpha with no jobs", usage)
	}
	active := query[sinkquery.ActiveRun](t, q, sinkquery.Request{Name: sinkquery.Active})
	if len(active) != 1 || active[0].RunID != runID(1) {
		t.Errorf("active = %+v, want run 1", active)
	}
}

func appendTo(t *testing.T, dir, prefix, text string) {
	t.Helper()
	names, err := filepath.Glob(filepath.Join(dir, prefix+"-*.jsonl"))
	if err != nil || len(names) != 1 {
		t.Fatalf("want one %s file, have %v (%v)", prefix, names, err)
	}
	f, err := os.OpenFile(names[0], os.O_WRONLY|os.O_APPEND, 0)
	must(t, err)
	_, err = f.WriteString(text)
	must(t, err)
	must(t, f.Close())
}

func TestQueryTornLastLine(t *testing.T) {
	d := newTelemetryDir(t)
	at := time.Now().Add(-time.Minute)
	d.heartbeat("alpha", hb(at, 1<<30))
	d.runEnd("alpha", runEnd(1, at))
	appendTo(t, d.dir, "metrics", `{"resourceMetrics":[{"reso`)
	appendTo(t, d.dir, "logs", "not json\n")
	q := d.querier()

	if rows := query[sinkquery.Runner](t, q, sinkquery.Request{Name: sinkquery.Runners}); len(rows) != 1 || rows[0].Runner != "alpha" {
		t.Errorf("runners = %+v, want alpha", rows)
	}
	if rows := query[sinkquery.RunEnd](t, q, sinkquery.Request{Name: sinkquery.Runs, RunIDs: []string{runID(1)}}); len(rows) != 1 {
		t.Errorf("runs = %+v, want run 1", rows)
	}
}

func TestQueryReadsOnlyItsWindow(t *testing.T) {
	d := newTelemetryDir(t)
	d.heartbeat("alpha", hb(time.Now(), 1<<30))
	d.heartbeat("bravo", hb(time.Now().Add(-10*24*time.Hour), 1<<30))
	d.runEnd("alpha", runEnd(1, time.Now().Add(-50*time.Hour)))
	q := d.querier()

	rows := query[sinkquery.Runner](t, q, sinkquery.Request{Name: sinkquery.Runners})
	if len(rows) != 1 || rows[0].Runner != "alpha" {
		t.Errorf("runners = %+v, want alpha alone", rows)
	}
	ids := []string{runID(1)}
	if rows := query[sinkquery.RunEnd](t, q, sinkquery.Request{Name: sinkquery.Runs, RunIDs: ids, Hours: 48}); len(rows) != 0 {
		t.Errorf("runs in the last 48 hours = %+v, want none", rows)
	}
	if rows := query[sinkquery.RunEnd](t, q, sinkquery.Request{Name: sinkquery.Runs, RunIDs: ids}); len(rows) != 1 {
		t.Errorf("runs in every file = %+v, want run 1", rows)
	}
}

func TestQueryRefusesAnInvalidRequest(t *testing.T) {
	q := &Querier{Dir: t.TempDir(), DuckDB: "/nonexistent/duckdb"}
	req := sinkquery.Request{Name: sinkquery.Runs, RunIDs: []string{"x'); select 1; --"}}
	want := req.Validate()
	if want == nil {
		t.Fatal("Validate accepts the request")
	}
	_, err := q.Run(context.Background(), req)
	if err == nil || err.Error() != want.Error() {
		t.Errorf("Run = %v, want Validate's %v", err, want)
	}
}

func TestPreludeLocksDuckDBDown(t *testing.T) {
	q := &Querier{Dir: t.TempDir(), DuckDB: sinktest.DuckDB(t)}
	req := sinkquery.Request{Name: sinkquery.Runners}
	files, err := q.window(req)
	must(t, err)

	_, err = q.runScript(context.Background(), req, files, "select count(*) from read_csv('/etc/hosts');\n")
	if err == nil || !strings.Contains(err.Error(), "disabled by configuration") {
		t.Errorf("reading /etc/hosts: %v, want DuckDB's disabled by configuration", err)
	}

	run, err := q.runScript(context.Background(), req, files,
		"select current_setting('threads') as threads, current_setting('temp_directory') as temp, current_setting('memory_limit') as mem;\n")
	must(t, err)
	var got struct {
		Threads int64  `json:"threads"`
		Temp    string `json:"temp"`
		Mem     string `json:"mem"`
	}
	must(t, json.Unmarshal(run.out, &got))
	if got.Threads != 2 || got.Temp != "" || !strings.Contains(got.Mem, "256") || !strings.Contains(got.Mem, "MiB") {
		t.Errorf("settings = %+v, want 2 threads, no temp directory and 256 MiB", got)
	}
}

func TestQueryNoDuckDB(t *testing.T) {
	const path = "/nonexistent/duckdb"
	q := &Querier{Dir: t.TempDir(), DuckDB: path}
	_, err := q.Run(context.Background(), sinkquery.Request{Name: sinkquery.Runners})
	if !errors.Is(err, ErrNoDuckDB) {
		t.Fatalf("Run = %v, want ErrNoDuckDB", err)
	}
	if msg := err.Error(); strings.Contains(msg, "\n") || !strings.Contains(msg, path) || !strings.Contains(msg, "--duckdb") {
		t.Errorf("error %q, want one line naming %s and --duckdb", msg, path)
	}
	check := q.CheckDuckDB()
	if !errors.Is(check, ErrNoDuckDB) || check.Error() != err.Error() {
		t.Errorf("CheckDuckDB = %v, want %v", check, err)
	}
}

func TestQueryStopsWithItsContext(t *testing.T) {
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "pid")
	script := filepath.Join(dir, "duckdb")
	// exec, so no child outlives the killed process holding its stdout; the
	// full path, since DuckDB's environment has no PATH.
	must(t, os.WriteFile(script, []byte("#!/bin/sh\necho $$ > '"+pidFile+"'\nexec /bin/sleep 30\n"), 0o755))
	q := &Querier{Dir: t.TempDir(), DuckDB: script}

	// The deadline is long enough for the shell to start and write its PID
	// (a cold start on macOS can take over 100 ms), so there is always a
	// process to check.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	start := time.Now()
	done := make(chan error, 1)
	go func() {
		_, err := q.Run(ctx, sinkquery.Request{Name: sinkquery.Runners})
		done <- err
	}()

	// The PID is there once the file holds a whole line.
	readPID := func() int {
		b, err := os.ReadFile(pidFile)
		if err != nil || !strings.HasSuffix(string(b), "\n") {
			return 0
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
		must(t, err)
		return pid
	}
	pid := 0
	for pid == 0 && ctx.Err() == nil {
		if pid = readPID(); pid == 0 {
			time.Sleep(10 * time.Millisecond)
		}
	}

	err := <-done
	if pid == 0 {
		// The shell may have written it just as the deadline passed.
		pid = readPID()
	}
	if pid == 0 {
		t.Fatal("the script did not write its PID before the deadline")
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Errorf("Run took %v, want under 3 s with a 2 s deadline", elapsed)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Run = %v, want context.DeadlineExceeded", err)
	}
	if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
		t.Errorf("signalling the script's process %d: %v, want no such process", pid, err)
	}
}

func TestQueryRefusesAnOversizedAnswer(t *testing.T) {
	saved := answerCap
	answerCap = 1 << 10
	t.Cleanup(func() { answerCap = saved })
	d := newTelemetryDir(t)
	var ids []string
	for n := 1; n <= 50; n++ {
		d.runEnd("alpha", runEnd(n, time.Now().Add(-time.Minute)))
		ids = append(ids, runID(n))
	}

	out, err := d.querier().Run(context.Background(), sinkquery.Request{Name: sinkquery.Runs, RunIDs: ids})
	if err == nil || !strings.Contains(err.Error(), "too large") {
		t.Errorf("Run = %d bytes, %v; want an error saying the answer was too large", len(out), err)
	}
	if out != nil {
		t.Errorf("Run returned %d bytes with its error", len(out))
	}
}

func TestSinkSQLByHand(t *testing.T) {
	d := newTelemetryDir(t)
	at := time.Now().Add(-time.Minute)
	h := hb(at, 1<<30)
	h.Runs = []telemetry.RunGauge{{RunID: runID(2), Memory: 1 << 20, CPU: time.Second}}
	d.heartbeat("alpha", h)
	d.runEnd("alpha", runEnd(1, at))

	script := "set variable sink_dir = " + sqlString(d.dir) + ";\n" + deploy.SinkSQL +
		"\nfrom runners; from jobs(24); from usage(24); from active;\n"
	cmd := exec.Command(sinktest.DuckDB(t), "-no-init", "-bail")
	cmd.Stdin = strings.NewReader(script)
	out, err := cmd.Output() // stdout only: with AI_AGENT set DuckDB prints a banner on stderr
	if err != nil {
		var stderr []byte
		if ee, ok := err.(*exec.ExitError); ok {
			stderr = ee.Stderr
		}
		t.Fatalf("duckdb: %v\n%s", err, stderr)
	}
	if !bytes.Contains(out, []byte("alpha")) {
		t.Errorf("the output does not name alpha:\n%s", out)
	}
}

// TestMeasureRealData times each query against a copy of a real sink's data
// with the production limits. It reads DIR and writes nothing.
//
//	go test ./internal/sink -run TestMeasureRealData -v -sink-data DIR
func TestMeasureRealData(t *testing.T) {
	if *sinkData == "" {
		t.Skip("no -sink-data DIR")
	}
	q := &Querier{Dir: *sinkData, DuckDB: sinktest.DuckDB(t)}
	ctx := context.Background()

	all := sinkquery.Request{Name: sinkquery.Runs}
	files, err := q.window(all)
	must(t, err)
	found, err := q.runScript(ctx, all, files, deploy.SinkSQL+
		"\nselect run_id from run_ends group by run_id order by max(finished) desc limit 500;\n")
	must(t, err)
	type idRow struct {
		RunID string `json:"run_id"`
	}
	newest, err := sinkquery.Decode[idRow](found.out)
	must(t, err)
	var ids []string
	for _, r := range newest {
		ids = append(ids, r.RunID)
	}
	t.Logf("%d run IDs found", len(ids))

	reqs := []sinkquery.Request{
		{Name: sinkquery.Runners},
		{Name: sinkquery.Active},
		{Name: sinkquery.Usage, Hours: 24},
		{Name: sinkquery.Usage, Hours: 720},
	}
	if len(ids) > 0 {
		reqs = append(reqs,
			sinkquery.Request{Name: sinkquery.Runs, RunIDs: ids},
			sinkquery.Request{Name: sinkquery.Runs, RunIDs: ids, Hours: 24},
			sinkquery.Request{Name: sinkquery.Output, RunIDs: ids[:1]})
	}
	for _, req := range reqs {
		label := strings.Join(req.Args(), " ")
		if req.Name == sinkquery.Runs {
			label += fmt.Sprintf(" (%d IDs)", len(req.RunIDs))
		}
		start := time.Now()
		run, err := q.run(ctx, req)
		wall := time.Since(start)
		if err != nil {
			t.Errorf("%s: %v", label, err)
			continue
		}
		rows, err := sinkquery.Decode[map[string]any](run.out)
		if err != nil {
			t.Errorf("%s: %v", label, err)
		}
		var n int
		var size int64
		for _, f := range append(run.files.metrics, run.files.logs...) {
			if info, err := os.Stat(f); err == nil && f != os.DevNull {
				n++
				size += info.Size()
			}
		}
		t.Logf("%-40s %6.2fs  peak RSS %s  %4d rows  %8d answer bytes  %4d files of %d bytes",
			label, wall.Seconds(), peakRSS(run.state), len(rows), len(run.out), n, size)
	}
}

// peakRSS is a finished process's peak resident memory, which getrusage
// gives in KiB on Linux and in bytes on macOS.
func peakRSS(state *os.ProcessState) string {
	ru, ok := state.SysUsage().(*syscall.Rusage)
	if !ok {
		return "unknown"
	}
	kib := ru.Maxrss
	if runtime.GOOS == "darwin" {
		kib /= 1024
	}
	return fmt.Sprintf("%d MiB", kib/1024)
}
