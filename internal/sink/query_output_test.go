// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package sink

import (
	"bytes"
	"context"
	"flag"
	"testing"
	"time"

	"allmyram.org/internal/crilog"
	"allmyram.org/internal/sinkquery"
	"allmyram.org/internal/telemetry"
)

var (
	verboseOutputMiB = flag.Int("verbose-output-mib", 0, "how much output TestMeasureVerboseRunOutput's run prints, in MiB")
	verboseBatch     = flag.Int("verbose-batch", 1000, "records a request in TestMeasureVerboseRunOutput's run; the shipper sends up to 1000")
)

// verboseRun writes a run that prints size bytes in lines of lineBytes,
// every tenth line on stderr, a frame a line, batch records a request as
// the shipper sends them, one frame a microsecond from start. It returns
// how many frames it wrote.
func (d *telemetryDir) verboseRun(runner, runID string, size, lineBytes, batch int, start time.Time) int {
	d.t.Helper()
	line := append(bytes.Repeat([]byte{'v'}, lineBytes-1), '\n')
	offsets := map[string]int64{}
	var body []byte
	frames := 0
	for written := 0; written < size; written += lineBytes {
		stream := "stdout"
		if frames%10 == 9 {
			stream = "stderr"
		}
		at := start.Add(time.Duration(frames) * time.Microsecond)
		f := crilog.Frame{Stream: stream, Offset: offsets[stream], Data: line}
		body = append(body, telemetry.JobOutputLog(telemetry.Resource{Runner: runner}, runID, f, at)...)
		offsets[stream] += int64(len(line))
		frames++
		if frames%batch == 0 {
			d.clock.t = at
			must(d.t, d.Append(runner, "logs", body))
			body = body[:0]
		}
	}
	if len(body) > 0 {
		d.clock.t = start.Add(time.Duration(frames) * time.Microsecond)
		must(d.t, d.Append(runner, "logs", body))
	}
	return frames
}

// TestMeasureVerboseRunOutput writes a run that printed -verbose-output-mib
// MiB in 400-byte lines, -verbose-batch records a request, and asks for its
// first page and one from the middle with the production limits, its time
// limit included, logging the time and DuckDB's peak memory. It writes
// about 2.7 times the output to a temporary directory.
//
//	go test ./internal/sink -run TestMeasureVerboseRunOutput -v -verbose-output-mib 32
func TestMeasureVerboseRunOutput(t *testing.T) {
	if *verboseOutputMiB == 0 {
		t.Skip("no -verbose-output-mib")
	}
	if *verboseBatch < 1 || *verboseBatch > 1000 {
		t.Fatalf("-verbose-batch %d is not from 1 to 1000, the most the shipper sends", *verboseBatch)
	}
	d := newTelemetryDir(t)
	size, lineBytes := *verboseOutputMiB<<20, 400
	frames := d.verboseRun("alpha", runID(1), size, lineBytes, *verboseBatch, time.Now().Add(-time.Hour))
	q := d.querier()

	// Every tenth line is on stderr: the middle of each stream.
	for _, from := range [][2]int64{{0, 0}, {int64(size) * 9 / 20, int64(size) / 20}} {
		// The sink's own limit on a query's time.
		ctx, cancel := context.WithTimeout(context.Background(), QueryTimeLimit)
		began := time.Now()
		r, err := q.run(ctx, outputRequest(1, from[0], from[1]))
		cancel()
		if err != nil {
			t.Errorf("%d frames, %d a request; from %v: after %.2fs: %v", frames, *verboseBatch, from, time.Since(began).Seconds(), err)
			continue
		}
		rows, err := sinkquery.Decode[sinkquery.OutputFrame](r.out)
		must(t, err)
		t.Logf("%d frames, %d a request; from %v: %d rows in %.2fs, peak RSS %s",
			frames, *verboseBatch, from, len(rows), time.Since(began).Seconds(), peakRSS(r.state))
	}
}
