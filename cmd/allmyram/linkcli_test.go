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

func setTimeout(t *testing.T, target *time.Duration, d time.Duration) {
	t.Helper()
	prev := *target
	if prev != 5*time.Second {
		t.Fatalf("default timeout = %v, want 5s", prev)
	}
	*target = d
	t.Cleanup(func() { *target = prev })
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

	setTimeout(t, &loginShellTimeout, 300*time.Millisecond)
	os.WriteFile(os.Getenv("SHELL"), []byte("#!/bin/sh\nexec sleep 10\n"), 0o755)
	start := time.Now()
	code, out, _ = runCmd(t, "link-cli", "--check", "--json")
	if took := time.Since(start); took > 2*time.Second {
		t.Fatalf("took %v, want under 2 s", took)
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

func writeScript(t *testing.T, body string, mode os.FileMode) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "allmyram")
	if err := os.WriteFile(p, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestCommandVersion(t *testing.T) {
	cases := []struct {
		name string
		body string
		mode os.FileMode
		want string
	}{
		{"answers", "#!/bin/sh\necho 'allmyram v9.9.9'\necho 'go1.27'\n", 0o755, "v9.9.9"},
		{"no output", "#!/bin/sh\nexit 0\n", 0o755, "unknown"},
		{"garbage", "#!/bin/sh\necho garbage\n", 0o755, "unknown"},
		{"fails", "#!/bin/sh\necho 'allmyram v1.0.0'\nexit 3\n", 0o755, "unknown"},
		{"not executable", "#!/bin/sh\necho 'allmyram v9.9.9'\n", 0o644, "unknown"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := commandVersion(writeScript(t, c.body, c.mode)); got != c.want {
				t.Fatalf("commandVersion = %q, want %q", got, c.want)
			}
		})
	}
	t.Run("missing", func(t *testing.T) {
		if got := commandVersion(filepath.Join(t.TempDir(), "nope")); got != "unknown" {
			t.Fatalf("commandVersion = %q", got)
		}
	})
}

// Up to v0.1.2, allmyram had a version command and no --version flag.
func TestCommandVersionOfEitherKind(t *testing.T) {
	for arg, want := range map[string]string{"--version": "v0.1.3", "version": "v0.1.2"} {
		p := writeScript(t, "#!/bin/sh\n[ \"$1\" = "+arg+" ] || { echo usage >&2; exit 2; }\necho allmyram "+want+"\n", 0o755)
		if got := commandVersion(p); got != want {
			t.Errorf("commandVersion of one that takes %s = %q, want %s", arg, got, want)
		}
	}
}

// A wrapper may print its usage and exit 0 for a flag it does not know.
func TestCommandVersionSkipsUsageText(t *testing.T) {
	p := writeScript(t, "#!/bin/sh\n[ \"$1\" = version ] && echo allmyram v0.1.2 || echo Usage: allmyram COMMAND\n", 0o755)
	if got := commandVersion(p); got != "v0.1.2" {
		t.Errorf("commandVersion = %q, want v0.1.2", got)
	}
}

func TestCommandVersionHangs(t *testing.T) {
	setTimeout(t, &commandVersionTimeout, 300*time.Millisecond)
	p := writeScript(t, "#!/bin/sh\nexec sleep 10\n", 0o755)
	start := time.Now()
	got := commandVersion(p)
	if took := time.Since(start); got != "unknown" || took > 2*time.Second {
		t.Fatalf("commandVersion = %q after %v, want unknown within 2 s", got, took)
	}
}

func TestShadowThatHangsOrBabblesIsUnknown(t *testing.T) {
	setTimeout(t, &commandVersionTimeout, 300*time.Millisecond)
	home := linkCLIEnv(t, "")
	versionOf = commandVersion
	bin := filepath.Join(home, ".local", "bin")
	hang, babble := filepath.Join(home, "hang"), filepath.Join(home, "babble")
	for dir, body := range map[string]string{hang: "#!/bin/sh\nexec sleep 10\n", babble: "#!/bin/sh\necho garbage\n"} {
		os.MkdirAll(dir, 0o755)
		os.WriteFile(filepath.Join(dir, "allmyram"), []byte(body), 0o755)
	}
	shell := "#!/bin/sh\nexec /usr/bin/env -i PATH='" + hang + ":" + babble + ":" + bin + "' /usr/bin/env\n"
	os.WriteFile(os.Getenv("SHELL"), []byte(shell), 0o755)
	start := time.Now()
	code, out, _ := runCmd(t, "link-cli", "--check", "--json")
	s := decodeState(t, out)
	if code != 0 || len(s.ShadowedBy) != 2 || s.ShadowedBy[0].Version != "unknown" || s.ShadowedBy[1].Version != "unknown" {
		t.Fatalf("exit %d, state %+v", code, s)
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Fatalf("took %v", took)
	}
}

func TestResolveBinaryFollowsSymlinks(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dir, "real")
	os.WriteFile(target, []byte("x"), 0o755)
	link := filepath.Join(dir, "link")
	os.Symlink(target, link)
	if got, err := resolveBinary(link); err != nil || got != target {
		t.Fatalf("resolveBinary = %q, %v; want %q", got, err, target)
	}
	if got, err := runningBinary(); err != nil || !filepath.IsAbs(got) {
		t.Fatalf("runningBinary = %q, %v", got, err)
	}
}

// Run from ~/.local/bin/allmyram itself, link-cli --replace leaves the
// binary alone and says it is installed here.
func TestLinkCLIRunFromTheLinkPath(t *testing.T) {
	home := linkCLIEnv(t, "/usr/bin")
	self := filepath.Join(home, ".local", "bin", "allmyram")
	if err := os.MkdirAll(filepath.Dir(self), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(self, []byte("v0.1.3"), 0o755); err != nil {
		t.Fatal(err)
	}
	selfPath = func() (string, error) { return self, nil }
	code, out, errs := runCmd(t, "link-cli", "--replace", "--json")
	s := decodeState(t, out)
	if code != 0 || errs != "" || s.Error != "" || s.Changed || !s.LinksHere || s.Installed.Kind != "file" {
		t.Fatalf("exit %d, stderr %q, state %+v", code, errs, s)
	}
	fi, err := os.Lstat(self)
	if err != nil || !fi.Mode().IsRegular() || fi.Mode()&0o111 == 0 {
		t.Fatalf("binary is now %v, %v", fi, err)
	}
	code, out, _ = runCmd(t, "link-cli", "--replace")
	if code != 0 || !strings.Contains(out, "it is this binary") || strings.Contains(out, "links to this binary") {
		t.Fatalf("exit %d, out %q", code, out)
	}
}

// A login shell that puts ~/.local/bin on PATH only when it exists: after
// link-cli makes the directory, it reports the directory on PATH.
func TestLinkCLIReadsPATHAfterMakingDir(t *testing.T) {
	home := linkCLIEnv(t, "")
	bin := filepath.Join(home, ".local", "bin")
	shell := "#!/bin/sh\nP=/usr/bin\nif [ -d '" + bin + "' ]; then P=\"/usr/bin:" + bin + "\"; fi\nexec /usr/bin/env -i PATH=\"$P\" /usr/bin/env\n"
	if err := os.WriteFile(os.Getenv("SHELL"), []byte(shell), 0o755); err != nil {
		t.Fatal(err)
	}
	code, out, errs := runCmd(t, "link-cli", "--json")
	s := decodeState(t, out)
	if code != 0 || errs != "" || !s.Changed || s.OnPath == nil || !*s.OnPath {
		t.Fatalf("exit %d, stderr %q, state %+v", code, errs, s)
	}
}
