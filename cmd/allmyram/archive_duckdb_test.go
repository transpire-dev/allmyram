// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package main

import (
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
	cmd := exec.Command(sinktest.DuckDB(t), "-no-init", "-bail", "-csv", "-noheader")
	cmd.Dir = dest
	cmd.Stdin = strings.NewReader(`set variable sink_dir = '.';
.read sink.sql
select h.run_id, e.reason, o.text
from read_json_auto('runs.json') h
join run_ends e using (runner, run_id)
join job_output o using (runner, run_id)
join runners r using (runner);
`)
	out, err := cmd.Output()
	if exit, ok := err.(*exec.ExitError); ok {
		t.Fatalf("duckdb: %v: %s", err, exit.Stderr)
	}
	if err != nil || strings.TrimSpace(string(out)) != "run-ok,exited,built" {
		t.Fatalf("offline query: %q, %v", out, err)
	}
}
