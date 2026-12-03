// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

//go:build linux

package hostinstall

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestSinkJoinedNeedsTrustAndCertificate(t *testing.T) {
	dir := t.TempDir()
	if sinkJoined(dir) {
		t.Fatal("an empty state directory is joined")
	}
	if err := os.WriteFile(filepath.Join(dir, "trust.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if sinkJoined(dir) {
		t.Fatal("trust.json alone is joined; a half-finished join has no host certificate")
	}
	if err := os.WriteFile(filepath.Join(dir, hostCertName), []byte("cert"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !sinkJoined(dir) {
		t.Fatal("trust.json and host-cert.pub are not joined")
	}
}

// The sink restarts when it is down, or when its unit, binary or join changed
// after it started, and not otherwise.
func TestSinkUnitsToRestart(t *testing.T) {
	started := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	unit := []string{sinkUnit}
	mod := func(files map[string]time.Time) func(string) (time.Time, bool) {
		return func(p string) (time.Time, bool) { t, ok := files[p]; return t, ok }
	}
	up := func(string) (time.Time, bool) { return started, true }
	down := func(string) (time.Time, bool) { return time.Time{}, false }

	old := mod(map[string]time.Time{unitDir + "allmyram-sink.service": started.Add(-time.Hour)})
	if got := unitsToRestartIn(sinkUnits, unit, up, old); len(got) != 0 {
		t.Errorf("unchanged sink restarts: %v", got)
	}
	if got := unitsToRestartIn(sinkUnits, unit, down, old); !slices.Equal(got, unit) {
		t.Errorf("stopped sink restarts: %v, want %v", got, unit)
	}
	for _, f := range []string{unitDir + "allmyram-sink.service", installedAllmyram, sinkStateDir + "/trust.json", sinkStateDir + "/host-cert.pub"} {
		newer := mod(map[string]time.Time{f: started.Add(time.Second)})
		if got := unitsToRestartIn(sinkUnits, unit, up, newer); !slices.Equal(got, unit) {
			t.Errorf("a newer %s: restarts %v, want %v", f, got, unit)
		}
	}
	// A runner-only table never names the sink.
	if got := unitsToRestart(unit, down, old); len(got) != 0 {
		t.Errorf("the runner's table restarts %v", got)
	}
}

// A refused join's files go, so the sink reads as not joined; its keys stay.
func TestJoinLeftoversUndoAJoin(t *testing.T) {
	dir := t.TempDir()
	if got := joinLeftovers(dir); len(got) != 0 {
		t.Fatalf("empty state directory lists %v", got)
	}
	for _, name := range []string{"trust.json", hostCertName, "revocations", "host_key", "host_key.pub", "tailcat-client.json"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	got := joinLeftovers(dir)
	want := []string{filepath.Join(dir, "trust.json"), filepath.Join(dir, hostCertName), filepath.Join(dir, "revocations")}
	if !slices.Equal(got, want) {
		t.Fatalf("leftovers = %v, want %v", got, want)
	}
	for _, p := range got {
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
	}
	if sinkJoined(dir) {
		t.Fatal("still joined after removing the leftovers")
	}
	if !exists(filepath.Join(dir, "host_key")) {
		t.Fatal("the host key was removed")
	}
}

func TestJoinFailureOutcome(t *testing.T) {
	joined := sinkJoinState{trust: "t1", cert: "c1"}
	tests := []struct {
		name          string
		before, after sinkJoinState
		want          joinOutcome
	}{
		{"failed before writing, joined sink", joined, joined, joinKept},
		{"failed before writing, never joined", sinkJoinState{}, sinkJoinState{}, joinKept},
		{"refused after writing a first join", sinkJoinState{}, joined, joinUndone},
		{"refused after replacing a join", joined, sinkJoinState{trust: "t2", cert: "c2"}, joinUndone},
		{"unconfirmed after saving only the certificate", joined, sinkJoinState{trust: "t1", cert: "c2"}, joinUndone},
	}
	for _, tc := range tests {
		if got := joinFailureOutcome(tc.before, tc.after); got != tc.want {
			t.Errorf("%s: outcome %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestReadSinkJoinStateReadsTrust(t *testing.T) {
	dir := t.TempDir()
	if s, err := readSinkJoinState(dir); err != nil || s != (sinkJoinState{}) {
		t.Fatalf("empty dir: %v, %v", s, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "trust.json"), []byte("T"), 0o600); err != nil {
		t.Fatal(err)
	}
	if s, err := readSinkJoinState(dir); err != nil || s != (sinkJoinState{trust: "T"}) {
		t.Fatalf("trust only: %v, %v", s, err)
	}
}
