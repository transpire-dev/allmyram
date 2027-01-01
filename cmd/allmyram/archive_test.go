// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"allmyram.org/deploy"
	"allmyram.org/internal/ledger"
)

func archiveCommand(t *testing.T, want int, args ...string) string {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := run(append([]string{"archive"}, args...), nil, &stdout, &stderr)
	if code != want || (want == 0 && stdout.Len() == 0) || (want != 0 && stdout.Len() != 0) {
		t.Fatalf("archive: exit %d, stdout %q, stderr %q", code, stdout.String(), stderr.String())
	}
	return stderr.String()
}

func archiveSource(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestArchive(t *testing.T) {
	config := ledgerConfig(t)
	appendLines(t, config, submitted(28*24*time.Hour, "old", "alpha", "rk1", "make"))
	threeRuns(t, config)
	archiveSource(t, filepath.Dir(config), "client.json", "secret")
	archiveSource(t, filepath.Dir(config), "client", "secret")
	src, dest := t.TempDir(), filepath.Join(t.TempDir(), "copy")
	files := map[string]string{
		"logs-20261230T18.jsonl":    "{\"resourceLogs\":[]}\n",
		"logs-20261230T19.jsonl":    "{\"resourceLogs\":[]}\n",
		"metrics-20261230T18.jsonl": "{\"resourceMetrics\":[]}\n",
	}
	for name, data := range files {
		archiveSource(t, src, name, data)
	}
	archiveSource(t, src, "logs-secret.jsonl", "secret")
	archiveSource(t, src, "logs-20261230T1.jsonl", "secret")
	archiveSource(t, src, "tailcat-key.json", "secret")
	archiveSource(t, src, "other-20261230T18.jsonl", "secret")
	if err := archiveCommand(t, 0, "--config", config, "--sink-dir", src, dest); err != "" {
		t.Fatal(err)
	}
	if info, err := os.Stat(dest); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("archive directory: %v %v", info, err)
	}
	files["sink.sql"] = deploy.SinkSQL
	entries, err := os.ReadDir(dest)
	if err != nil || len(entries) != len(files)+1 {
		t.Fatalf("archive entries: %v %v", entries, err)
	}
	for _, e := range entries {
		info, err := e.Info()
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("archive file: %v %v", info, err)
		}
		data, err := os.ReadFile(filepath.Join(dest, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if e.Name() == "runs.json" {
			var runs []ledger.Run
			if err := json.Unmarshal(data, &runs); err != nil || len(runs) != 4 || runs[3].Key != "old" || runs[0].End == nil || runs[0].End.Reason != "Completed" {
				t.Fatalf("history %s, error %v", data, err)
			}
		} else if want, ok := files[e.Name()]; !ok || string(data) != want {
			t.Errorf("unexpected copy of %s", e.Name())
		}
	}
	if err := archiveCommand(t, 1, "--config", config, dest); !strings.Contains(err, "file exists") {
		t.Fatal(err)
	}
}

func TestArchiveLaptop(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := filepath.Join(home, ".config", "allmyram")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	threeRuns(t, filepath.Join(dir, "client.json"))
	dest := filepath.Join(t.TempDir(), "copy")
	if err := archiveCommand(t, 0, dest); err != "" {
		t.Fatal(err)
	}
	if files, err := os.ReadDir(dest); err != nil || len(files) != 1 || files[0].Name() != "runs.json" {
		t.Fatalf("laptop archive: %v %v", files, err)
	}
}

func TestArchivePartialBatch(t *testing.T) {
	src, dest := t.TempDir(), filepath.Join(t.TempDir(), "copy")
	const name = "logs-20261230T18.jsonl"
	archiveSource(t, src, name, "{}\n"+strings.Repeat("x", 100000))
	archiveSource(t, src, "metrics-20261230T18.jsonl", "{}\n")
	if err := archiveCommand(t, 0, "--sink-dir", src, dest); !strings.Contains(err, "unfinished") || !strings.Contains(err, name) {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dest, name))
	if err != nil || string(data) != "{}\n" {
		t.Fatalf("log copy %q %v", data, err)
	}
	if _, err := os.Stat(filepath.Join(dest, "runs.json")); !os.IsNotExist(err) {
		t.Fatalf("sink-only archive has laptop history: %v", err)
	}
}

func TestArchiveFailures(t *testing.T) {
	if err := archiveCommand(t, 2); !strings.Contains(err, "usage: allmyram archive") {
		t.Fatal(err)
	}
	for _, flag := range []string{"--config", "--sink-dir"} {
		if err := archiveCommand(t, 2, flag, "", t.TempDir()); !strings.Contains(err, flag+" needs a path") {
			t.Fatal(err)
		}
	}
	src := t.TempDir()
	config := ledgerConfig(t)
	threeRuns(t, config)
	weeks := filepath.Join(filepath.Dir(config), "ledger")
	archiveSource(t, weeks, "2024-W01.jsonl", "broken\n")
	archiveSource(t, src, "logs-20261230T18.jsonl", "{}\n")
	fail := func(want string, args ...string) {
		t.Helper()
		dest := filepath.Join(t.TempDir(), "copy")
		if err := archiveCommand(t, 1, append(args, dest)...); !strings.Contains(err, want) {
			t.Fatalf("want %q, stderr %q", want, err)
		}
		if _, err := os.Stat(filepath.Join(dest, "INCOMPLETE")); err != nil {
			t.Fatal(err)
		}
	}
	fail("unreadable", "--config", config)
	fail("metrics", "--sink-dir", t.TempDir())
	for _, path := range []string{filepath.Join(weeks, "2024-W02.jsonl"), filepath.Join(src, "metrics-20261230T18.jsonl")} {
		if err := os.Symlink(filepath.Join(src, "logs-20261230T18.jsonl"), path); err != nil {
			t.Fatal(err)
		}
	}
	fail("2024-W02", "--config", config)
	fail("metrics-20261230T18.jsonl", "--sink-dir", src)
	missing := ledgerConfig(t)
	fail("client.json", "--config", missing)
	archiveSource(t, filepath.Dir(missing), "ledger", "")
	fail("not a ledger directory", "--config", missing)
	linked := ledgerConfig(t)
	if err := os.Symlink(weeks, filepath.Join(filepath.Dir(linked), "ledger")); err != nil {
		t.Fatal(err)
	}
	fail("not a ledger directory", "--config", linked)
	link := filepath.Join(t.TempDir(), "data-link")
	if err := os.Symlink(src, link); err != nil {
		t.Fatal(err)
	}
	fail("data-link", "--sink-dir", link+"/")
}

func TestArchivePathResolution(t *testing.T) {
	base := t.TempDir()
	nested := filepath.Join(base, "nested")
	child := filepath.Join(nested, "child")
	if err := os.MkdirAll(child, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "link")
	if err := os.Symlink(child, link); err != nil {
		t.Fatal(err)
	}
	// link/.. means nested. filepath.Join would remove both components.
	t.Run("config", func(t *testing.T) {
		if err := os.Chmod(base, 0700); err != nil {
			t.Fatal(err)
		}
		for dir, key := range map[string]string{base: "wrong", nested: "intended"} {
			archiveSource(t, dir, "client.json", "{}")
			appendLines(t, filepath.Join(dir, "client.json"), submitted(time.Hour, key, "mac", "rk", "make"))
		}
		for name, path := range map[string]string{"slash": nested + "/", "dot": nested + "/.", "dotdot": child + "/..", "directory": nested} {
			t.Run(name, func(t *testing.T) {
				dest := filepath.Join(t.TempDir(), "copy")
				if msg := archiveCommand(t, 1, "--config", path, dest); !strings.Contains(msg, "--config must name a file") {
					t.Fatal(msg)
				}
				if _, err := os.Stat(filepath.Join(dest, "runs.json")); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("unexpected runs.json for %q: %v", path, err)
				}
			})
		}
		dest := filepath.Join(t.TempDir(), "copy")
		if warning := archiveCommand(t, 0, "--config", link+"/../client.json", dest); warning != "" {
			t.Fatal(warning)
		}
		data, err := os.ReadFile(filepath.Join(dest, "runs.json"))
		if err != nil {
			t.Fatal(err)
		}
		var runs []ledger.Run
		if err := json.Unmarshal(data, &runs); err != nil || len(runs) != 1 || runs[0].Key != "intended" {
			t.Fatalf("wrong ledger: %s, %v", data, err)
		}
	})
	t.Run("destination", func(t *testing.T) {
		config := ledgerConfig(t)
		threeRuns(t, config)
		prev := filepath.Join(base, "backup")
		if err := os.Mkdir(prev, 0o700); err != nil {
			t.Fatal(err)
		}
		archiveSource(t, prev, "runs.json", "original")
		if warning := archiveCommand(t, 0, "--config", config, link+"/../backup"); warning != "" {
			t.Fatal(warning)
		}
		if original, err := os.ReadFile(filepath.Join(prev, "runs.json")); err != nil || string(original) != "original" {
			t.Fatalf("previous archive changed: %q, %v", original, err)
		}
		if _, err := os.Stat(filepath.Join(nested, "backup", "runs.json")); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("source", func(t *testing.T) {
		const log = "logs-20261230T18.jsonl"
		for _, dir := range []string{base, nested} {
			path := filepath.Join(dir, "data")
			if err := os.Mkdir(path, 0o700); err != nil {
				t.Fatal(err)
			}
			archiveSource(t, path, log, filepath.Base(dir)+"\n")
			archiveSource(t, path, "metrics-20261230T18.jsonl", "{}\n")
		}
		dest := filepath.Join(t.TempDir(), "copy")
		if warning := archiveCommand(t, 0, "--sink-dir", link+"/../data", dest); warning != "" {
			t.Fatal(warning)
		}
		if got, err := os.ReadFile(filepath.Join(dest, log)); err != nil || string(got) != "nested\n" {
			t.Fatalf("wrong source %q, %v", got, err)
		}
	})
}

func TestArchiveBeforeFirstSubmission(t *testing.T) {
	config := ledgerConfig(t)
	archiveSource(t, filepath.Dir(config), "client.json", "{}")
	src, dest := t.TempDir(), filepath.Join(t.TempDir(), "copy")
	archiveSource(t, src, "metrics-20261230T18.jsonl", "{}\n")
	archiveSource(t, src, "logs-20261230T18.jsonl", "{}\n")
	if warning := archiveCommand(t, 0, "--config", config, "--sink-dir", src, dest); warning != "" {
		t.Fatal(warning)
	}
	if got, err := os.ReadFile(filepath.Join(dest, "runs.json")); err != nil || string(got) != "[]\n" {
		t.Fatalf("history %q, %v", got, err)
	}
	if _, err := os.Stat(filepath.Join(dest, "sink.sql")); err != nil {
		t.Fatal(err)
	}
}

func TestArchiveHourBoundaries(t *testing.T) {
	// Even if an append has completed by the time the file is read, keep
	// only the whole batches present at the size we observed.
	for end, want := range map[int64]int64{0: 0, 2: 0, 3: 3, 4: 3, 6: 6} {
		got, err := completeBatches(strings.NewReader("{}\n{}\n"), end)
		if err != nil || got != want {
			t.Errorf("snapshot at byte %d: got %d, %v, want %d", end, got, err, want)
		}
	}
	src, err := os.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	dest, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer dest.Close()
	if _, err := archiveHour(dest, src, "logs-20261230T18.jsonl"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("file pruned after listing: %v", err)
	}
}
