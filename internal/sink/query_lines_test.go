// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package sink

import (
	"bufio"
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"allmyram.org/internal/crilog"
	"allmyram.org/internal/sinkquery"
	"allmyram.org/internal/telemetry"
)

// The tests here cover how sink.sql reads the lines of the logs files: each
// line is one request a runner sent, stored as OTLP JSON.

// The limits that bound a logs line, as the code that sends them sets them.
const (
	// The most job output records the shipper puts in one request
	// (maxJobOutputBatchBytes in internal/shipper).
	outputBatchBytes = 1 << 20
	// The largest frame crilog emits: a CRI log line is at most 64 KiB
	// (maxLine in internal/crilog), counting a prefix of at least
	// "2006-01-02T15:04:05Z stdout F " and its newline, and a full line's
	// frame gets the newline back.
	largestFrame = 64<<10 - len("2006-01-02T15:04:05Z stdout F ")
)

// logsBatch stores records, marshalled LogsData, as one request: one line,
// the way the shipper and the sink batch them.
func (d *telemetryDir) logsBatch(runner string, at time.Time, records ...[]byte) {
	d.t.Helper()
	d.clock.t = at
	must(d.t, d.Append(runner, "logs", bytes.Join(records, nil)))
}

// longestLogsLine is the length of the longest line in dir's logs files.
func longestLogsLine(t *testing.T, dir string) int {
	t.Helper()
	names, err := filepath.Glob(filepath.Join(dir, "logs-*.jsonl"))
	must(t, err)
	longest := 0
	for _, name := range names {
		b, err := os.ReadFile(name)
		must(t, err)
		for line := range bytes.SplitSeq(b, []byte("\n")) {
			longest = max(longest, len(line))
		}
	}
	return longest
}

// allOutput pages through run n's output from the start and returns each
// stream's text, joined, and every frame's offset.
func allOutput(t *testing.T, q *Querier, n int) (text map[string]string, offsets []int64) {
	t.Helper()
	text = map[string]string{}
	from := map[string]int64{}
	for answer := 1; ; answer++ {
		if answer > 100 {
			t.Fatalf("still more after 100 answers; offsets so far %v", offsets)
		}
		rows := query[sinkquery.OutputFrame](t, q, outputRequest(n, from["stdout"], from["stderr"]))
		if len(rows) == 0 {
			return text, offsets
		}
		for _, r := range rows {
			text[r.Stream] += r.Text
			offsets = append(offsets, r.Offset)
			from[r.Stream] = r.Offset + r.Bytes
		}
		if !rows[len(rows)-1].More {
			return text, offsets
		}
	}
}

// The longest logs line a runner can cause is a request of job output full
// of control characters, which JSON writes six bytes each (\u0001). It is
// longer than DuckDB's default maximum line size.
func TestQueryLongestOutputLine(t *testing.T) {
	d := newTelemetryDir(t)
	at := time.Now().Add(-time.Minute)
	r := telemetry.Resource{Runner: "alpha"}
	d.runEnd("alpha", runEnd(2, at))

	var batch [][]byte
	var size int
	var want []byte
	for offset := int64(0); ; {
		data := bytes.Repeat([]byte{1}, largestFrame)
		record := telemetry.JobOutputLog(r, runID(1), crilog.Frame{Stream: "stdout", Offset: offset, Data: data}, at)
		if size+len(record) > outputBatchBytes {
			break
		}
		batch = append(batch, record)
		size += len(record)
		want = append(want, data...)
		offset += int64(len(data))
	}
	d.logsBatch("alpha", at, batch...)
	d.runEnd("alpha", runEnd(1, at.Add(time.Second)))

	longest := longestLogsLine(t, d.dir)
	t.Logf("%d frames of %d bytes in a %d-byte request: a %d-byte logs line", len(batch), largestFrame, size, longest)
	if longest <= 2_000_000 {
		t.Fatalf("the longest line is %d bytes, want it past DuckDB's default maximum of 2,000,000", longest)
	}
	q := d.querier()

	text, offsets := allOutput(t, q, 1)
	if text["stdout"] != string(want) || len(offsets) != len(batch) {
		t.Errorf("output = %d frames, %d bytes of stdout; want %d frames, the %d bytes as written",
			len(offsets), len(text["stdout"]), len(batch), len(want))
	}
	rows := query[sinkquery.RunEnd](t, q, sinkquery.Request{Name: sinkquery.Runs, RunIDs: []string{runID(1), runID(2)}})
	if len(rows) != 2 {
		t.Errorf("runs = %+v, want runs 1 and 2", rows)
	}
}

// A runner back from a long time without its sink sends its backlog in
// requests of up to 4 MiB, the sink's limit: thousands of run ends in one line.
func TestQueryRunEndsInAFullRequest(t *testing.T) {
	d := newTelemetryDir(t)
	at := time.Now().Add(-time.Minute)
	r := telemetry.Resource{Runner: "alpha"}
	const requestMax = 4 << 20 // the collector's defaultMaxBody in internal/otlplink
	var batch [][]byte
	size := 0
	for n := 1; ; n++ {
		record := telemetry.RunEndLog(r, runEnd(n, at))
		if size+len(record) > requestMax {
			break
		}
		batch = append(batch, record)
		size += len(record)
	}
	d.logsBatch("alpha", at, batch...)
	t.Logf("%d run ends in a %d-byte request: a %d-byte logs line", len(batch), size, longestLogsLine(t, d.dir))

	ids := []string{runID(1), runID(len(batch))}
	if rows := query[sinkquery.RunEnd](t, d.querier(), sinkquery.Request{Name: sinkquery.Runs, RunIDs: ids}); len(rows) != 2 {
		t.Errorf("runs = %+v, want the first and last run in the request", rows)
	}
}

// firstLogsLine is the first line of the only logs file in a directory
// that holds what write stored, without its newline.
func firstLogsLine(t *testing.T, write func(d *telemetryDir)) string {
	t.Helper()
	d := newTelemetryDir(t)
	write(d)
	names, err := filepath.Glob(filepath.Join(d.dir, "logs-*.jsonl"))
	if err != nil || len(names) != 1 {
		t.Fatalf("want one logs file, have %v (%v)", names, err)
	}
	f, err := os.Open(names[0])
	must(t, err)
	defer f.Close()
	s := bufio.NewScanner(f)
	if !s.Scan() {
		t.Fatalf("no line in %s: %v", names[0], s.Err())
	}
	return s.Text()
}

// A logs line that is not JSON, and one cut off part way through an object
// as when the sink is writing it, leave the other lines' answers whole. The
// cut-off lines hold what the queries look for, so they are not passed over
// by a match on the text alone, and the last is cut inside a character, so
// it is not even UTF-8.
func TestQueryBadLogsLines(t *testing.T) {
	d := newTelemetryDir(t)
	at := time.Now().Add(-time.Minute)
	frame := func(offset int64, s string) crilog.Frame {
		return crilog.Frame{Stream: "stdout", Offset: offset, Data: []byte(s)}
	}
	d.output("alpha", runID(1), frame(0, "one\n"), at)
	d.runEnd("alpha", runEnd(1, at))
	appendTo(t, d.dir, "logs", "not json\n")
	appendTo(t, d.dir, "logs", `{"resourceLogs":[{"resource":{"attributes":[]},"scopeLogs":[`+"\n")
	d.output("alpha", runID(1), frame(4, "two\n"), at)
	d.runEnd("alpha", runEnd(2, at))

	cutEnd := firstLogsLine(t, func(d *telemetryDir) { d.runEnd("alpha", runEnd(3, at)) })
	cutOutput := firstLogsLine(t, func(d *telemetryDir) { d.output("alpha", runID(1), frame(8, "three €\n"), at) })
	appendTo(t, d.dir, "logs", cutEnd[:len(cutEnd)-20]+"\n")
	euro := strings.Index(cutOutput, "€")
	if euro < 0 {
		t.Fatalf("no € in %s", cutOutput)
	}
	appendTo(t, d.dir, "logs", cutOutput[:euro+1])
	q := d.querier()

	rows := query[sinkquery.RunEnd](t, q, sinkquery.Request{Name: sinkquery.Runs, RunIDs: []string{runID(1), runID(2), runID(3)}})
	if len(rows) != 2 || rows[0].RunID != runID(1) || rows[1].RunID != runID(2) {
		t.Errorf("runs = %+v, want runs 1 and 2", rows)
	}
	if text, _ := allOutput(t, q, 1); text["stdout"] != "one\ntwo\n" {
		t.Errorf("output = %q, want one and two", text["stdout"])
	}
}

// Job output and runner logs can hold any text, the name of the run-end event
// and other runs' IDs among it. Only a real run end is one, and a run's
// output is only its own.
func TestQueryTextThatLooksLikeARunEnd(t *testing.T) {
	d := newTelemetryDir(t)
	at := time.Now().Add(-time.Minute)
	r := telemetry.Resource{Runner: "alpha"}
	marker := `allmyram.run.end "allmyram.run.end" {"event.name":"allmyram.run.end","run_id":"` + runID(2) + `"}` + "\n"
	d.output("alpha", runID(1), crilog.Frame{Stream: "stdout", Offset: 0, Data: []byte(marker)}, at)
	d.output("alpha", runID(2), crilog.Frame{Stream: "stdout", Offset: 0, Data: []byte(runID(1) + "\n")}, at)
	// A runner log whose message is the event's name, with run 2's ID, is
	// stored as text that matches them exactly. (run_ends tells a run end by
	// its event.name attribute, which only the run-end record carries.)
	rec := slog.NewRecord(at, slog.LevelInfo, "allmyram.run.end", 0)
	rec.AddAttrs(slog.String("run_id", runID(2)))
	d.logsBatch("alpha", at, telemetry.RunnerLog(r, rec))
	d.runEnd("alpha", runEnd(1, at))
	q := d.querier()

	rows := query[sinkquery.RunEnd](t, q, sinkquery.Request{Name: sinkquery.Runs, RunIDs: []string{runID(1), runID(2)}})
	if len(rows) != 1 || rows[0].RunID != runID(1) {
		t.Errorf("runs = %+v, want run 1's real end alone", rows)
	}
	text, offsets := allOutput(t, q, 1)
	if text["stdout"] != marker || len(offsets) != 1 {
		t.Errorf("run 1's output = %q in %d frames, want %q in one", text["stdout"], len(offsets), marker)
	}
}

// The characters a line reader could take for a delimiter, a quote or an
// escape come back as the job wrote them.
func TestQueryOutputKeepsEveryCharacter(t *testing.T) {
	d := newTelemetryDir(t)
	at := time.Now().Add(-time.Minute)
	data := "a\"b\\c\td,e\rf;g|h'i\x1fj\x00k l\n"
	if !strings.Contains(data, "\x1f") {
		t.Fatal("the data has no unit separator")
	}
	d.output("alpha", runID(1), crilog.Frame{Stream: "stderr", Offset: 0, Data: []byte(data)}, at)

	text, offsets := allOutput(t, d.querier(), 1)
	if text["stderr"] != data || len(offsets) != 1 {
		t.Errorf("output = %q in %d frames, want %q in one", text["stderr"], len(offsets), data)
	}
}

// usage keeps a row for a runner that reported in the window without the
// host readings it sums, as it always has.
func TestQueryUsageWithoutAHostReading(t *testing.T) {
	d := newTelemetryDir(t)
	d.heartbeat("alpha", telemetry.Heartbeat{At: time.Now().Add(-time.Minute), Uptime: time.Hour, NoHost: true})
	h := hb(time.Now().Add(-time.Minute), 1<<30)
	h.HoardableGiBMinutes, h.IdleCoreMinutes = 60, 30
	d.heartbeat("bravo", h)

	rows := query[sinkquery.UsageRow](t, d.querier(), sinkquery.Request{Name: sinkquery.Usage, Hours: 1})
	if len(rows) != 2 || rows[0].Runner != "alpha" || rows[1].Runner != "bravo" {
		t.Fatalf("rows = %+v, want alpha and bravo", rows)
	}
	if a := rows[0]; a.Jobs != 0 || a.HoardableGiBHours != nil || a.IdleCoreHours != nil {
		t.Errorf("alpha = %+v, want no jobs and no hoardable or idle hours", a)
	}
	if b := rows[1]; b.HoardableGiBHours == nil || !near(*b.HoardableGiBHours, 1) || b.IdleCoreHours == nil || !near(*b.IdleCoreHours, 0.5) {
		t.Errorf("bravo = %+v, want 1 hoardable GiB-hour and 0.5 idle core-hours", b)
	}
}
