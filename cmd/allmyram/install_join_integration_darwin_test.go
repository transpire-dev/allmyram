// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

//go:build integration

// This test reaches Tailscale's public DERP relays, so it needs the internet.
package main

import (
	"bytes"
	"log"
	"os"
	"strings"
	"testing"
	"time"

	"allmyram.org/internal/laptopdir"
)

// `allmyram invite` and `allmyram install --join` over real tailcat: the Mac
// install joins as `allmyram join` does, writes a config whose identity and
// trust the runner accepts, and the laptop records the runner.
func TestInstallJoinOverTailcat(t *testing.T) {
	configPath, _ := laptopWithDayKey(t, time.Hour)
	e := newInstallEnv(t)
	inv := startCLIInvite(t, configPath, "y\n")
	// The join makes the runner's tailcat identity, which logs to the
	// standard logger.
	var logged bytes.Buffer
	log.SetOutput(&logged)
	defer log.SetOutput(os.Stderr)
	code, out, errs := runCmdIn(t, inv.invite+"\n", "install", "--no-launchd", "--join", "--limactl", e.limactl, "--name", "mac")
	if code != 0 {
		t.Fatalf("install --join: code=%d\nstdout: %s\nstderr: %s", code, out, errs)
	}
	if c := <-inv.code; c != 0 {
		t.Fatalf("invite: code=%d stderr=%q", c, inv.stderr.String())
	}
	if rest := strings.Join(<-inv.rest, "\n"); !strings.Contains(rest, "mac joined") {
		t.Errorf("invite's output %q does not say mac joined", rest)
	}
	if !strings.Contains(errs, "fingerprint: ") {
		t.Errorf("install showed no fingerprint: %q", errs)
	}
	cfg := loadWrittenConfig(t, e.path("runner.json"))
	if cfg.EgressCheckTailnetPeer != "100.64.1.2" {
		t.Errorf("tailnet peer %q, want the laptop's 100.64.1.2", cfg.EgressCheckTailnetPeer)
	}
	if _, err := loadRunnerIdentity(cfg); err != nil {
		t.Errorf("the runner would refuse its identity: %v", err)
	}
	laptop, err := laptopdir.ReadConfig(configPath)
	if err != nil {
		t.Fatal(err)
	}
	entry, ok := laptop.Runners["mac"]
	if !ok || entry.HostKey != authorizedLine(parsePub(t, e.path("runner-host-key.pub"))) {
		t.Errorf("client.json mac = %+v, want the runner's host key", entry)
	}
}
