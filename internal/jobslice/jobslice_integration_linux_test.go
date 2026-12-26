// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

//go:build integration

package jobslice

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"allmyram.org/job"
)

const wardenConfigPath = "/etc/allmyram/warden.json"

// configuredParent reads the parent slice the polkit rule on this host covers.
func configuredParent(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(wardenConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		JobSlice string `json:"job_slice"`
	}
	if err := json.Unmarshal(b, &cfg); err != nil {
		t.Fatalf("%s: %v", wardenConfigPath, err)
	}
	if cfg.JobSlice == "" {
		t.Fatalf("%s has no job_slice", wardenConfigPath)
	}
	return cfg.JobSlice
}

func openSlices(t *testing.T, parent string) *Slices {
	t.Helper()
	s, err := Open(context.Background(), parent)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

// newRunID returns a fresh run ID so tests never collide with each other or
// with a slice leaked by an earlier run.
func newRunID(t *testing.T) string {
	t.Helper()
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return "r-" + hex.EncodeToString(b)
}

func readTrim(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(b))
}

func TestSliceCarriesLimits(t *testing.T) {
	s := openSlices(t, configuredParent(t))
	ctx := context.Background()
	runID := newRunID(t)
	if err := s.Start(ctx, runID, job.Limits{MemoryBytes: 268435456, CPUMillis: 500, Pids: 128}); err != nil {
		t.Fatal(err)
	}
	stopped := false
	t.Cleanup(func() {
		if !stopped {
			s.Stop(ctx, runID)
		}
	})
	dir := s.Dir(runID)
	for file, want := range map[string]string{
		"memory.max":      "268435456",
		"memory.swap.max": "0",
		"cpu.max":         "50000 100000",
		"cpu.idle":        "1",
		"pids.max":        "128",
	} {
		if got := readTrim(t, filepath.Join(dir, file)); got != want {
			t.Errorf("%s = %q, want %q", file, got, want)
		}
	}
	if err := s.Stop(ctx, runID); err != nil {
		t.Fatal(err)
	}
	stopped = true
	if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("after Stop, stat %s = %v, want not exist", dir, err)
	}
}

// At job's maximum limits systemd and the kernel take every value as given:
// none wraps, and pids.max is a number rather than "max".
func TestSliceCarriesMaximumLimits(t *testing.T) {
	s := openSlices(t, configuredParent(t))
	ctx := context.Background()
	runID := newRunID(t)
	if err := s.Start(ctx, runID, job.Limits{MemoryBytes: job.MaxMemoryBytes, CPUMillis: job.MaxCPUMillis, Pids: job.MaxPids}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Stop(ctx, runID) })
	dir := s.Dir(runID)
	for file, want := range map[string]string{
		"memory.max": "1125899906842624",
		"cpu.max":    "10000000000 100000",
		"pids.max":   "4194304",
	} {
		if got := readTrim(t, filepath.Join(dir, file)); got != want {
			t.Errorf("%s = %q, want %q", file, got, want)
		}
	}
}

func TestStopAbsentSliceIsNil(t *testing.T) {
	s := openSlices(t, configuredParent(t))
	if err := s.Stop(context.Background(), newRunID(t)); err != nil {
		t.Fatal(err)
	}
}

// A slice outside the polkit rule's pattern is refused rather than made.
func TestStartOutsideRuleRefused(t *testing.T) {
	s := openSlices(t, "allmyram-other.slice")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	runID := newRunID(t)
	err := s.Start(ctx, runID, job.Limits{MemoryBytes: 268435456, CPUMillis: 500, Pids: 128})
	if err == nil {
		s.Stop(context.Background(), runID)
		t.Fatal("Start outside the polkit rule succeeded")
	}
	if !strings.Contains(err.Error(), s.Name(runID)) {
		t.Errorf("err = %v, want one naming %s", err, s.Name(runID))
	}
}
