// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"allmyram.org/internal/clilink"
	"allmyram.org/internal/version"
)

// linkCLIEnv points HOME at a temp dir, SHELL at a script that prints the
// given PATH (after a greeting) and the running binary at a fake file, and
// stops link-cli running real commands. It returns the home dir.
func linkCLIEnv(t *testing.T, shellPATH string) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	shell := filepath.Join(home, "shell")
	script := "#!/bin/sh\necho 'Welcome to the shell'\nexec /usr/bin/env -i PATH='" + shellPATH + "' /usr/bin/env\n"
	if err := os.WriteFile(shell, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SHELL", shell)

	self := filepath.Join(home, "app", "allmyram")
	if err := os.MkdirAll(filepath.Dir(self), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(self, []byte("v0.1.3"), 0o755); err != nil {
		t.Fatal(err)
	}
	oldSelf, oldVersion := selfPath, versionOf
	selfPath = func() (string, error) { return self, nil }
	versionOf = func(string) string { return "v0.1.3" }
	t.Cleanup(func() { selfPath, versionOf = oldSelf, oldVersion })
	return home
}

func decodeState(t *testing.T, out string) clilink.State {
	t.Helper()
	var s clilink.State
	if err := json.Unmarshal([]byte(out), &s); err != nil {
		t.Fatalf("output is not one JSON object: %v\n%s", err, out)
	}
	return s
}

func TestLinkCLIJSONInstalls(t *testing.T) {
	home := linkCLIEnv(t, "/usr/bin")
	code, out, errs := runCmd(t, "link-cli", "--json")
	if code != 0 || errs != "" {
		t.Fatalf("exit %d, stderr %q", code, errs)
	}
	s := decodeState(t, out)
	if !s.Changed || s.Installed.Kind != "link" || s.SelfVersion != version.Version() {
		t.Fatalf("state = %+v", s)
	}
	if _, err := os.Readlink(filepath.Join(home, ".local", "bin", "allmyram")); err != nil {
		t.Fatalf("no link: %v", err)
	}
}

func TestLinkCLICheckJSON(t *testing.T) {
	home := linkCLIEnv(t, "/usr/bin")
	code, out, _ := runCmd(t, "link-cli", "--check", "--json")
	s := decodeState(t, out)
	if code != 0 || s.Installed.Kind != "none" || s.Changed {
		t.Fatalf("exit %d, state %+v", code, s)
	}
	if _, err := os.Lstat(filepath.Join(home, ".local")); !os.IsNotExist(err) {
		t.Fatalf("--check created something: %v", err)
	}
}

func TestLinkCLIRefusalJSON(t *testing.T) {
	home := linkCLIEnv(t, "/usr/bin")
	bin := filepath.Join(home, ".local", "bin")
	os.MkdirAll(bin, 0o755)
	os.WriteFile(filepath.Join(bin, "allmyram"), []byte("v0.0.1"), 0o755)
	code, out, _ := runCmd(t, "link-cli", "--json")
	s := decodeState(t, out)
	if code != 1 || s.Error == "" || s.Installed.Kind != "file" {
		t.Fatalf("exit %d, state %+v", code, s)
	}
}

func TestLinkCLIPlainOutput(t *testing.T) {
	linkCLIEnv(t, "/usr/bin")
	code, out, _ := runCmd(t, "link-cli")
	if code != 0 || !strings.Contains(out, "allmyram") || strings.HasPrefix(out, "{") {
		t.Fatalf("exit %d, out %q", code, out)
	}
}

func TestLoginPATHNoisyAndSlowShell(t *testing.T) {
	home := linkCLIEnv(t, "")
	// Dir is under the temp home, so name it in the shell's PATH.
	bin := filepath.Join(home, ".local", "bin")
	script := "#!/bin/sh\necho 'Welcome to the shell'\nexec /usr/bin/env -i PATH='/usr/bin:" + bin + "' /usr/bin/env\n"
	os.WriteFile(os.Getenv("SHELL"), []byte(script), 0o755)
	code, out, _ := runCmd(t, "link-cli", "--check", "--json")
	s := decodeState(t, out)
	if code != 0 || s.OnPath == nil || !*s.OnPath {
		t.Fatalf("exit %d, state %+v", code, s)
	}

	os.WriteFile(os.Getenv("SHELL"), []byte("#!/bin/sh\nexec sleep 10\n"), 0o755)
	start := time.Now()
	code, out, _ = runCmd(t, "link-cli", "--check", "--json")
	if took := time.Since(start); took > 7*time.Second {
		t.Fatalf("took %v, want about 5 s", took)
	}
	s = decodeState(t, out)
	if code != 0 || s.OnPath != nil || !strings.Contains(s.PathUnknownReason, "5 s") {
		t.Fatalf("exit %d, state %+v", code, s)
	}
	if strings.Contains(out, `"on_path"`) {
		t.Fatalf("on_path present: %s", out)
	}
}

func TestLinkCLIUsage(t *testing.T) {
	linkCLIEnv(t, "/usr/bin")
	if code, _, _ := runCmd(t, "link-cli", "extra"); code != 2 {
		t.Fatalf("exit %d, want 2", code)
	}
}
