// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package preflight

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Real `--version` output, as the tools printed it on the hosts named.
var realVersions = map[string]string{
	"git version 2.39.5 (Apple Git-154)": "2.39.5", // the Mac mini's stale /Library/Developer/CommandLineTools
	"git version 2.54.0 (Apple Git-157)": "2.54.0", // Xcode 27.2's, on the MacBook and the mini
	"git version 2.47.3":                 "2.47.3", // Debian 13 (smaug), package 1:2.47.3-0+deb13u1
	"git version 2.56.1":                 "2.56.1", // Bazzite (onyx)
	"limactl version 2.3.0":              "2.3.0",  // Homebrew's Lima, on the MacBook and the mini
}

func TestParseVersionReadsRealOutput(t *testing.T) {
	for out, want := range realVersions {
		v, err := parseVersion(out + "\n")
		if err != nil {
			t.Errorf("parseVersion(%q): %v", out, err)
			continue
		}
		if v.String() != want {
			t.Errorf("parseVersion(%q) = %s, want %s", out, v, want)
		}
	}
}

func TestParseVersionRefusesWhatIsNotAVersion(t *testing.T) {
	for _, out := range []string{"", "usage: git [-v | --version]", "git version", "version two"} {
		if v, err := parseVersion(out); err == nil {
			t.Errorf("parseVersion(%q) = %s, want an error", out, v)
		}
	}
}

func TestVersionOrder(t *testing.T) {
	min := mustVersion(t, "2.40.0")
	for s, wantOld := range map[string]bool{"2.39.5": true, "2.40.0": false, "2.40.1": false, "2.47.3": false, "1.99.99": true, "3.0.0": false} {
		if got := mustVersion(t, s).less(min); got != wantOld {
			t.Errorf("%s older than 2.40.0 = %v, want %v", s, got, wantOld)
		}
	}
}

func mustVersion(t *testing.T, s string) version {
	t.Helper()
	v, err := parseVersion("x version " + s)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// fakeTool writes an executable shell script named name into dir that runs
// body, and returns its path. It stands in for the host's real tool.
func fakeTool(t *testing.T, dir, name, body string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

// printing is a script body that prints out as its --version answer.
func printing(out string) string { return "echo '" + out + "'" }

func pathEnv(dirs ...string) []string { return []string{"PATH=" + strings.Join(dirs, ":")} }

func TestCheckPassesCurrentTools(t *testing.T) {
	dir := t.TempDir()
	fakeTool(t, dir, "git", printing("git version 2.47.3"))
	limactl := fakeTool(t, dir, "limactl", printing("limactl version 2.3.0"))
	if ps := check(context.Background(), "darwin", pathEnv(dir), limactl); len(ps) != 0 {
		t.Errorf("problems %q, want none", ps)
	}
}

// The failure that started this: launchd's PATH finds the stale Command Line
// Tools' Apple Git 2.39.5.
func TestCheckRefusesAppleGit2395WithTheXcodeSelectHint(t *testing.T) {
	dir := t.TempDir()
	git := fakeTool(t, dir, "git", printing("git version 2.39.5 (Apple Git-154)"))
	ps := check(context.Background(), "darwin", pathEnv(dir), "")
	if len(ps) != 1 || !ps[0].Refuse {
		t.Fatalf("problems %q, want one refusal", ps)
	}
	for _, want := range []string{"git 2.39.5", git, "2.40.0 or later", "check-attr --source", "sudo xcode-select -s /Applications/Xcode.app/Contents/Developer"} {
		if !strings.Contains(ps[0].Message, want) {
			t.Errorf("message %q lacks %q", ps[0].Message, want)
		}
	}
}

func TestCheckRefusesOldGitOnLinuxWithAPackageHint(t *testing.T) {
	dir := t.TempDir()
	fakeTool(t, dir, "git", printing("git version 2.39.5"))
	ps := check(context.Background(), "linux", pathEnv(dir), "")
	if len(ps) != 1 || !ps[0].Refuse {
		t.Fatalf("problems %q, want one refusal", ps)
	}
	if strings.Contains(ps[0].Message, "xcode-select") || !strings.Contains(ps[0].Message, "package manager") {
		t.Errorf("message %q: want the Linux hint", ps[0].Message)
	}
}

func TestCheckRefusesMissingGitNamingThePATH(t *testing.T) {
	empty := t.TempDir()
	ps := check(context.Background(), "linux", pathEnv(empty, "/nonexistent"), "")
	if len(ps) != 1 || !ps[0].Refuse {
		t.Fatalf("problems %q, want one refusal", ps)
	}
	for _, want := range []string{"git", "not found", empty + ":/nonexistent", "2.40.0 or later"} {
		if !strings.Contains(ps[0].Message, want) {
			t.Errorf("message %q lacks %q", ps[0].Message, want)
		}
	}
}

// A git that can't say its version can't receive a snapshot either; on a Mac
// that is /usr/bin/git with no developer directory to run.
func TestCheckRefusesAGitThatFails(t *testing.T) {
	dir := t.TempDir()
	fakeTool(t, dir, "git", "echo 'xcrun: error: invalid active developer path' >&2; exit 1")
	ps := check(context.Background(), "darwin", pathEnv(dir), "")
	if len(ps) != 1 || !ps[0].Refuse {
		t.Fatalf("problems %q, want one refusal", ps)
	}
	if !strings.Contains(ps[0].Message, "invalid active developer path") || !strings.Contains(ps[0].Message, "xcode-select --install") {
		t.Errorf("message %q: want git's own error and the install hint", ps[0].Message)
	}
}

// A version string the check can't read is a warning: the tool runs, and may
// well be new enough.
func TestCheckWarnsOnAnUnreadableVersion(t *testing.T) {
	dir := t.TempDir()
	fakeTool(t, dir, "git", printing("git, a build of our own"))
	ps := check(context.Background(), "linux", pathEnv(dir), "")
	if len(ps) != 1 || ps[0].Refuse {
		t.Fatalf("problems %q, want one warning", ps)
	}
	if !strings.Contains(ps[0].Message, "git, a build of our own") || !strings.Contains(ps[0].Message, "2.40.0 or later") {
		t.Errorf("message %q", ps[0].Message)
	}
}

// git is found and run with the environment given, never the caller's: an
// install checks what the service will see.
func TestCheckRunsInTheGivenEnvironment(t *testing.T) {
	dir := t.TempDir()
	fakeTool(t, dir, "git", `if [ -n "$DEVELOPER_DIR" ]; then echo 'git version 2.39.5'; else echo 'git version 2.54.0'; fi`)
	t.Setenv("DEVELOPER_DIR", "/Library/Developer/CommandLineTools")
	t.Setenv("PATH", "/nonexistent")
	if ps := check(context.Background(), "darwin", pathEnv(dir), ""); len(ps) != 0 {
		t.Errorf("problems %q, want none", ps)
	}
}

func TestCheckRefusesOldLima(t *testing.T) {
	dir := t.TempDir()
	fakeTool(t, dir, "git", printing("git version 2.54.0 (Apple Git-157)"))
	limactl := fakeTool(t, dir, "limactl", printing("limactl version 2.2.1"))
	ps := check(context.Background(), "darwin", pathEnv(dir), limactl)
	if len(ps) != 1 || !ps[0].Refuse {
		t.Fatalf("problems %q, want one refusal", ps)
	}
	for _, want := range []string{"limactl 2.2.1", limactl, "Lima 2.3.0 or later", "brew upgrade lima"} {
		if !strings.Contains(ps[0].Message, want) {
			t.Errorf("message %q lacks %q", ps[0].Message, want)
		}
	}
}

func TestCheckRefusesMissingLimactl(t *testing.T) {
	dir := t.TempDir()
	fakeTool(t, dir, "git", printing("git version 2.54.0 (Apple Git-157)"))
	missing := filepath.Join(dir, "no-limactl")
	ps := check(context.Background(), "darwin", pathEnv(dir), missing)
	if len(ps) != 1 || !ps[0].Refuse || !strings.Contains(ps[0].Message, missing) || !strings.Contains(ps[0].Message, "brew install lima") {
		t.Fatalf("problems %q, want one refusal naming %s", ps, missing)
	}
}

// A refusal carries the warnings too, so a refused install still shows them.
func TestRefusalCarriesTheWarnings(t *testing.T) {
	ps := []Problem{{Message: "a warning"}, {Message: "first", Refuse: true}, {Message: "second", Refuse: true}}
	err := Refusal(ps)
	if err == nil || err.Error() != "first\nsecond\nwarning: a warning" {
		t.Errorf("Refusal = %v", err)
	}
	if err := Refusal([]Problem{{Message: "a warning"}}); err != nil {
		t.Errorf("Refusal of a warning = %v, want nil", err)
	}
}

// The runner runs git by name, and Go won't run a program it finds through a
// relative PATH entry (exec.ErrDot), so neither does the check: it reports
// that git rather than one later on the PATH.
func TestCheckRefusesGitFoundThroughARelativePATHEntry(t *testing.T) {
	work := t.TempDir()
	t.Chdir(work)
	if err := os.Mkdir("tools", 0o755); err != nil {
		t.Fatal(err)
	}
	fakeTool(t, "tools", "git", printing("git version 2.54.0"))
	abs := t.TempDir()
	fakeTool(t, abs, "git", printing("git version 2.54.0"))
	ps := check(context.Background(), "linux", pathEnv("tools", abs), "")
	if len(ps) != 1 || !ps[0].Refuse || !strings.Contains(ps[0].Message, "relative") {
		t.Fatalf("problems %q, want one refusal for the relative entry", ps)
	}
}

// The version is read from what the tool prints on stdout; a wrapper's
// diagnostics on stderr don't count.
func TestCheckReadsTheVersionFromStdout(t *testing.T) {
	dir := t.TempDir()
	fakeTool(t, dir, "git", "echo 'wrapper version 1.2.3' >&2; echo 'git version 2.54.0 (Apple Git-157)'")
	if ps := check(context.Background(), "darwin", pathEnv(dir), ""); len(ps) != 0 {
		t.Errorf("problems %q, want none", ps)
	}
}

// A child that holds the output open past the wait, before the tool printed
// its version, leaves no answer: that is a failure, not a warning.
func TestCheckRefusesAToolCutOffBeforeItsVersion(t *testing.T) {
	prev := waitDelay
	waitDelay = 200 * time.Millisecond
	t.Cleanup(func() { waitDelay = prev })
	dir := t.TempDir()
	fakeTool(t, dir, "git", printing("git version 2.54.0"))
	limactl := fakeTool(t, dir, "limactl", "(/bin/sleep 2; echo 'limactl version 2.2.1') &")
	ps := check(context.Background(), "darwin", pathEnv(dir), limactl)
	if len(ps) != 1 || !ps[0].Refuse {
		t.Errorf("problems %q, want one refusal", ps)
	}
}

// A relative PATH entry is fixed in the PATH, not by installing another git.
func TestCheckRelativePATHEntryHasItsOwnFix(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.Mkdir("tools", 0o755); err != nil {
		t.Fatal(err)
	}
	fakeTool(t, "tools", "git", printing("git version 2.54.0"))
	ps := check(context.Background(), "linux", pathEnv("tools"), "")
	if len(ps) != 1 || strings.Contains(ps[0].Message, "package manager") || !strings.Contains(ps[0].Message, "absolute") {
		t.Errorf("problems %q, want the PATH fix alone", ps)
	}
}

// A tool that answers and exits 0, but leaves a child holding its output
// open, has still answered.
func TestCheckReadsAToolWhoseChildHoldsItsOutput(t *testing.T) {
	prev := waitDelay
	waitDelay = 200 * time.Millisecond
	t.Cleanup(func() { waitDelay = prev })
	dir := t.TempDir()
	fakeTool(t, dir, "git", "echo 'git version 2.54.0'; /bin/sleep 3 &")
	if ps := check(context.Background(), "linux", pathEnv(dir), ""); len(ps) != 0 {
		t.Errorf("problems %q, want none", ps)
	}
}
