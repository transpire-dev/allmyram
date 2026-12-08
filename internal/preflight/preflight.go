// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

// Package preflight checks the host tools a runner runs, so that install and
// the runner's start refuse a host where every job would fail, saying which
// tool, the version found, the version needed and how to fix it.
package preflight

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"allmyram.org/internal/limavm"
)

// Problem is one tool the runner can't rely on. Refuse is true when the
// runner could not run any job with it; a problem that doesn't refuse is a
// warning.
type Problem struct {
	Message string
	Refuse  bool
}

func (p Problem) String() string { return p.Message }

// Refusal joins the problems that refuse into one error, followed by the
// warnings, so that a refusal shows everything found; it returns nil when no
// problem refuses.
func Refusal(ps []Problem) error {
	var msgs, warnings []string
	for _, p := range ps {
		if p.Refuse {
			msgs = append(msgs, p.Message)
		} else {
			warnings = append(warnings, "warning: "+p.Message)
		}
	}
	if len(msgs) == 0 {
		return nil
	}
	return errors.New(strings.Join(append(msgs, warnings...), "\n"))
}

// tool is one row of what the runner needs of the host.
type tool struct {
	name    string
	product string // what the version is of, in messages: "git", "Lima"
	min     string
	why     string
	fix     map[string]string // by GOOS
}

// git is run by the runner from its PATH for every snapshot. Every git
// subcommand and option the runner and internal/snapshot's runner side use is
// in git 2.39.0's documentation except `check-attr --source`, which git 2.40.0
// added (RelNotes/2.40.0: "git check-attr learned to take an optional
// tree-ish to read the .gitattributes file from"; git-check-attr.txt at
// v2.39.0 has no --source).
var git = tool{
	name:    "git",
	product: "git",
	min:     "2.40.0",
	why:     "it receives each snapshot with git receive-pack and checks it for Git LFS paths with `git check-attr --source`, which git 2.40 added",
	fix: map[string]string{
		"darwin": "/usr/bin/git runs the git of the developer directory that `xcode-select -p` prints. Point it at an Xcode with a newer git: `sudo xcode-select -s /Applications/Xcode.app/Contents/Developer`; without Xcode, install the Command Line Tools: `xcode-select --install`",
		"linux":  "install git 2.40 or later with the distribution's package manager",
	},
}

// limactl is run by a Mac runner at its configured absolute path, never from
// PATH.
var limactl = tool{
	name:    "limactl",
	product: "Lima",
	min:     limavm.MinimumLimaVersion,
	why:     "the runner's VM template sets minimumLimaVersion " + limavm.MinimumLimaVersion + ", the only Lima it is verified with",
	fix: map[string]string{
		"darwin": "install Lima " + limavm.MinimumLimaVersion + " or later (`brew upgrade lima`, or `brew install lima`) and, if its limactl is not at the path above, rerun `allmyram install --limactl` with the path it is at",
	},
}

// Check checks the tools the runner runs, as it runs them: git found on env's
// PATH and run with env alone, and, when limactlPath isn't empty (a Mac
// runner), limactl at that path.
func Check(ctx context.Context, env []string, limactlPath string) []Problem {
	return check(ctx, runtime.GOOS, env, limactlPath)
}

func check(ctx context.Context, goos string, env []string, limactlPath string) []Problem {
	var ps []Problem
	pathList := envValue(env, "PATH")
	switch p, ok := lookPath("git", pathList); {
	case !ok:
		ps = append(ps, git.problem(goos, true, "git: not found on the runner's PATH (%s)", pathList))
	case !filepath.IsAbs(p):
		ps = append(ps, Problem{Refuse: true, Message: fmt.Sprintf("git: the runner's PATH (%s) finds %s through a relative entry, "+
			"which the runner won't run. To fix it: make every entry of the runner's PATH absolute", pathList, p)})
	default:
		ps = append(ps, checkVersion(ctx, goos, git, p, env)...)
	}
	if limactlPath != "" {
		if isExecutable(limactlPath) {
			ps = append(ps, checkVersion(ctx, goos, limactl, limactlPath, env)...)
		} else {
			ps = append(ps, limactl.problem(goos, true, "limactl: %s is not an executable file", limactlPath))
		}
	}
	return ps
}

// versionTimeout bounds one `--version`. On a Mac /usr/bin/git is a shim that
// finds the developer directory's git first.
const versionTimeout = 30 * time.Second

// waitDelay is how long a tool's output is waited for after it exits or is
// killed: a child it leaves holding the output open mustn't hold the check.
// Tests shorten it.
var waitDelay = 5 * time.Second

// checkVersion runs path --version in env and compares what it prints with
// t's minimum.
func checkVersion(ctx context.Context, goos string, t tool, path string, env []string) []Problem {
	ctx, cancel := context.WithTimeout(ctx, versionTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "--version")
	cmd.Env = env
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	cmd.WaitDelay = waitDelay
	err := cmd.Run()
	// A tool that exited 0 and printed its version has answered, whatever
	// its children still hold.
	if errors.Is(err, exec.ErrWaitDelay) && cmd.ProcessState.Success() {
		if _, perr := parseVersion(stdout.String()); perr == nil {
			err = nil
		}
	}
	text := strings.TrimSpace(stdout.String())
	if err != nil {
		return []Problem{t.problem(goos, true, "%s at %s: `%s --version` failed (%v): %s", t.name, path, t.name, err,
			strings.TrimSpace(stderr.String()+"\n"+text))}
	}
	v, err := parseVersion(text)
	if err != nil {
		return []Problem{t.problem(goos, false, "%s at %s: could not read its version from %q, so it may be too old", t.name, path, text)}
	}
	min, err := parseVersion("version " + t.min)
	if err != nil {
		panic(err) // the table's minimums are constants
	}
	if v.less(min) {
		return []Problem{t.problem(goos, true, "%s %s at %s is too old", t.name, v, path)}
	}
	return nil
}

// problem is what's wrong, then what the runner needs and why, then the fix
// for goos.
func (t tool) problem(goos string, refuse bool, format string, args ...any) Problem {
	msg := fmt.Sprintf(format, args...) + fmt.Sprintf(". The runner needs %s %s or later: %s.", t.product, t.min, t.why)
	if fix := t.fix[goos]; fix != "" {
		msg += " To fix it: " + fix + "."
	}
	return Problem{Message: msg, Refuse: refuse}
}

// version is a dotted release number; a missing part is 0.
type version [3]int

// versionPattern finds the release in `git --version` ("git version 2.39.5
// (Apple Git-154)") and `limactl --version` ("limactl version 2.3.0").
var versionPattern = regexp.MustCompile(`\bversion (\d+)\.(\d+)(?:\.(\d+))?`)

func parseVersion(out string) (version, error) {
	m := versionPattern.FindStringSubmatch(out)
	if m == nil {
		return version{}, fmt.Errorf("no version in %q", out)
	}
	var v version
	for i, s := range m[1:] {
		if s == "" {
			continue
		}
		n, err := strconv.Atoi(s)
		if err != nil {
			return version{}, err
		}
		v[i] = n
	}
	return v, nil
}

func (v version) less(w version) bool {
	for i := range v {
		if v[i] != w[i] {
			return v[i] < w[i]
		}
	}
	return false
}

func (v version) String() string { return fmt.Sprintf("%d.%d.%d", v[0], v[1], v[2]) }

// lookPath finds name in pathList as exec.LookPath does on Unix, but in the
// PATH given rather than this process's: the first executable match, with an
// empty entry read as the current directory. Like exec.LookPath it stops at
// a match through a relative entry, which exec.Command then refuses to run
// (exec.ErrDot); the caller reports that.
func lookPath(name, pathList string) (string, bool) {
	for _, dir := range filepath.SplitList(pathList) {
		if dir == "" {
			dir = "."
		}
		p := filepath.Join(dir, name)
		if isExecutable(p) {
			return p, true
		}
	}
	return "", false
}

func isExecutable(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && fi.Mode().IsRegular() && fi.Mode().Perm()&0o111 != 0
}

// envValue is key's value in env, the last one if it is set more than once,
// as exec.Cmd uses it.
func envValue(env []string, key string) string {
	v := ""
	for _, kv := range env {
		if k, val, ok := strings.Cut(kv, "="); ok && k == key {
			v = val
		}
	}
	return v
}
