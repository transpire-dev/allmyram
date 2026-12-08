// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

//go:build linux

package warden

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The warden installs its probe before it listens, so no Create can find
// the file missing; in a Mac runner's VM that is after the sweep that
// removes every workspace-root entry that is not a run's.
func TestServeInstallsTheProbeAfterTheVMSweep(t *testing.T) {
	cfg, _ := testConfig(t)
	cfg.InRunnerVM = true
	cfg.Probe = []byte("the probe")
	junk := filepath.Join(cfg.WorkspaceRoot, "junk")
	if err := os.WriteFile(junk, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	startFakeServer(t, cfg, newFakeCRI(false), nil)
	got, err := os.ReadFile(ProbeFile(cfg.WorkspaceRoot))
	if err != nil || string(got) != "the probe" {
		t.Errorf("probe file = %q, %v; want the config's probe", got, err)
	}
	if _, err := os.Lstat(junk); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the sweep left %s: %v", junk, err)
	}
}

func TestServeWithoutAProbeSaysSoAndRemovesAnOldOne(t *testing.T) {
	cfg, logs := testConfig(t)
	if err := os.WriteFile(ProbeFile(cfg.WorkspaceRoot), []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	startFakeServer(t, cfg, newFakeCRI(false), nil)
	if _, err := os.Lstat(ProbeFile(cfg.WorkspaceRoot)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the old probe file is still there: %v", err)
	}
	if got := logs.String(); !strings.Contains(got, "built without the probe") {
		t.Errorf("log %q does not say the warden has no probe", got)
	}
}
