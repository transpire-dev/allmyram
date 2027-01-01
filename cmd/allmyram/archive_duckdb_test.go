// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"allmyram.org/internal/crilog"
	"allmyram.org/internal/sink"
	"allmyram.org/internal/sink/sinktest"
	"allmyram.org/internal/telemetry"
)

func TestArchiveOfflineQuery(t *testing.T) {
	config := ledgerConfig(t)
	threeRuns(t, config)
	src := t.TempDir()
	store, err := sink.OpenStore(sink.StoreOptions{Dir: src})
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now()
	res := telemetry.Resource{Runner: "alpha"}
	beat := telemetry.Heartbeat{At: at, Hoardable: 1 << 30}
	end := telemetry.RunEnd{RunID: "run-ok", Created: at.Add(-time.Minute), Finished: at, Reason: "exited"}
	frame := crilog.Frame{Stream: "stdout", Data: []byte("built")}
	if err := store.Append("alpha", "metrics", telemetry.HeartbeatMetrics(res, beat)); err != nil {
		t.Fatal(err)
	}
	if err := store.Append("alpha", "logs", telemetry.RunEndLog(res, end)); err != nil {
		t.Fatal(err)
	}
	if err := store.Append("alpha", "logs", telemetry.JobOutputLog(res, end.RunID, frame, at)); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(t.TempDir(), "archive")
	if warning := archiveCommand(t, 0, "--config", config, "--sink-dir", src, dest); warning != "" {
		t.Fatal(warning)
	}
	got := archiveQuery(t, dest, `set variable sink_dir = '.';
.read sink.sql
select h.run_id, e.reason, o.text
from read_json_auto('runs.json') h
join run_ends e using (runner, run_id)
join job_output o using (runner, run_id)
join runners r using (runner);
`)
	if got != "run-ok,exited,built" {
		t.Fatalf("offline query: %q", got)
	}
}

func TestArchiveDocumentedJoin(t *testing.T) {
	config := ledgerConfig(t)
	appendLines(t, config, submitted(time.Minute, "k-lost", "alpha", "rk1", "sleep"))
	base, src := t.TempDir(), t.TempDir()
	archiveSource(t, src, "logs-20261230T18.jsonl", "{\"resourceLogs\":[]}\n")
	archiveSource(t, src, "metrics-20261230T18.jsonl", "{\"resourceMetrics\":[]}\n")
	for _, args := range [][]string{
		{"--config", config, filepath.Join(base, "history")},
		{"--sink-dir", src, filepath.Join(base, "telemetry")},
	} {
		if warning := archiveCommand(t, 0, args...); warning != "" {
			t.Fatal(warning)
		}
	}
	doc, err := os.ReadFile("../../docs/how-to/collect-telemetry-with-a-sink.md")
	if err != nil {
		t.Fatal(err)
	}
	_, join, ok := strings.Cut(string(doc), "```sql\nselect h.run_id")
	if !ok {
		t.Fatal("missing documented archive join")
	}
	join, _, _ = strings.Cut(join, "```")
	got := archiveQuery(t, base, "set variable sink_dir = 'telemetry';\n.read telemetry/sink.sql\nselect h.run_id"+join)
	if got != "NULL,alpha,no_reply,NULL,NULL" {
		t.Fatalf("unanswered submission: %q", got)
	}
}

func TestArchiveOneTelemetryKind(t *testing.T) {
	for _, kind := range []string{"metrics", "logs"} {
		t.Run(kind, func(t *testing.T) {
			src, dest := t.TempDir(), filepath.Join(t.TempDir(), "copy")
			store, err := sink.OpenStore(sink.StoreOptions{Dir: src})
			if err != nil {
				t.Fatal(err)
			}
			res := telemetry.Resource{Runner: "alpha"}
			at := time.Now()
			data := telemetry.HeartbeatMetrics(res, telemetry.Heartbeat{At: at, Hoardable: 1 << 30})
			want := "1,0"
			if kind == "logs" {
				data = telemetry.RunEndLog(res, telemetry.RunEnd{RunID: "run-ok", Created: at.Add(-time.Minute), Finished: at, Reason: "exited"})
				want = "0,1"
			}
			if err := store.Append("alpha", kind, data); err != nil {
				t.Fatal(err)
			}
			if warning := archiveCommand(t, 0, "--sink-dir", src, dest); warning != "" {
				t.Fatal(warning)
			}
			got := archiveQuery(t, dest, "set variable sink_dir = '.';\n.read sink.sql\nselect (select count(*) from runners), (select count(*) from run_ends);")
			if got != want {
				t.Fatalf("runners and endings: %q, want %q", got, want)
			}
		})
	}
}

func archiveQuery(t *testing.T, dest, sql string) string {
	t.Helper()
	bin, err := exec.LookPath(sinktest.DuckDB(t))
	if err != nil {
		t.Fatal(err)
	}
	bin, err = filepath.Abs(bin)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "-no-init", "-bail", "-csv", "-noheader", "-nullvalue", "NULL")
	cmd.Dir = dest
	cmd.Stdin = strings.NewReader(sql)
	out, err := cmd.Output()
	if exit, ok := err.(*exec.ExitError); ok {
		t.Fatalf("duckdb: %v: %s", err, exit.Stderr)
	}
	if err != nil {
		t.Fatalf("offline query: %q, %v", out, err)
	}
	return strings.TrimSpace(string(out))
}
