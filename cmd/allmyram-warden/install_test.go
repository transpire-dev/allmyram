// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

//go:build linux

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// These run the binary's entry point as the user running the tests, never
// root, so nothing they reach changes the host.

func TestInstallRefusesWithoutRoot(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("runs as a user other than root")
	}
	var stdout, stderr bytes.Buffer
	code := run([]string{"install"}, strings.NewReader(""), &stdout, &stderr)
	if code != 1 {
		t.Fatalf("exit %d, want 1; stderr: %s", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "run with sudo") {
		t.Fatalf("stderr does not say to run with sudo: %q", stderr.String())
	}
	if stdout.Len() != 0 {
		t.Fatalf("stdout = %q, want nothing", stdout.String())
	}
}

func TestInstallHelpListsFlags(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run([]string{"install", "-h"}, strings.NewReader(""), &stdout, &stderr)
	if code != 0 {
		t.Fatalf("exit %d, want 0; stderr: %s", code, stderr.String())
	}
	// The flag package lists each flag as "  -name"; Go takes -name and --name
	// alike.
	for _, f := range []string{"role", "join", "gpu", "auto-update"} {
		if !strings.Contains(stderr.String(), "\n  -"+f+" ") && !strings.Contains(stderr.String(), "\n  -"+f+"\n") {
			t.Errorf("help does not list -%s:\n%s", f, stderr.String())
		}
	}
	// The hidden test hook is not something an owner should see.
	if strings.Contains(stderr.String(), "die-after") {
		t.Errorf("help shows the test hook:\n%s", stderr.String())
	}
}

func TestBareWardenStillServes(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "warden.json")
	var stdout, stderr bytes.Buffer
	code := run([]string{"-config", missing}, strings.NewReader(""), &stdout, &stderr)
	if code != 1 {
		t.Fatalf("exit %d, want 1; stderr: %s", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), missing) {
		t.Fatalf("stderr does not name the config path %s: %q", missing, stderr.String())
	}
}

func TestUnknownSubcommandIsUsageError(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run([]string{"frobnicate"}, strings.NewReader(""), &stdout, &stderr)
	if code != 2 {
		t.Fatalf("exit %d, want 2; stderr: %s", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "usage:") || !strings.Contains(stderr.String(), "allmyram-warden install") {
		t.Fatalf("stderr has no usage: %q", stderr.String())
	}
}

func TestInstallRefusesUnknownDieAfterStep(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run([]string{"install", "--test-die-after=everything"}, strings.NewReader(""), &stdout, &stderr)
	if code != 2 {
		t.Fatalf("exit %d, want 2; stderr: %s", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "binaries, files") {
		t.Fatalf("stderr does not list the known steps: %q", stderr.String())
	}
}

func TestUninstallUnknownRoleIsUsageError(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run([]string{"uninstall", "--role", "bogus"}, strings.NewReader(""), &stdout, &stderr)
	if code != 2 || !strings.Contains(stderr.String(), "--role must be runner or sink") {
		t.Fatalf("exit %d, stderr %q; want 2 naming the valid roles", code, stderr.String())
	}
}
