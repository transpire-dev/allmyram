// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"allmyram.org/internal/clilink"
	"allmyram.org/internal/version"
)

// loginShellTimeout and commandVersionTimeout limit the subprocesses link-cli
// runs: the owner's login shell and each allmyram it asks for a version.
var (
	loginShellTimeout     = 5 * time.Second
	commandVersionTimeout = 5 * time.Second
)

// selfPath and versionOf are variables so tests need not run the test binary.
var (
	selfPath  = runningBinary
	versionOf = commandVersion
)

// runLinkCLI makes ~/.local/bin/allmyram a link to this binary, or with
// --check only reports what is there.
func runLinkCLI(args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("link-cli", "to make ~/.local/bin/allmyram a link to this binary, so a shell finds it as allmyram. It reports where the command is, whether the shell's PATH has the directory, and other allmyram commands that come first.", stderr)
	dir := fs.String("dir", "", "the directory for the link (default ~/.local/bin)")
	check := fs.Bool("check", false, "only report; change nothing")
	replace := fs.Bool("replace", false, "replace a regular file that is where the link goes")
	asJSON := fs.Bool("json", false, "print one JSON object (see docs/reference/link-cli.md)")
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}

	fail := func(err error) int {
		fmt.Fprintf(stderr, "allmyram link-cli: %v\n", err)
		return 1
	}
	if *dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return fail(err)
		}
		*dir = filepath.Join(home, ".local", "bin")
	}
	self, err := selfPath()
	if err != nil {
		return fail(fmt.Errorf("find the running binary: %w", err))
	}
	o := clilink.Options{Dir: *dir, Self: self, Version: versionOf, RereadPATH: loginPATH}
	o.PATH, o.PATHErr = loginPATH()

	var s clilink.State
	if *check {
		s, err = clilink.Inspect(o)
	} else {
		s, err = clilink.Link(o, *replace)
	}
	s.SelfVersion = version.Version()
	if err != nil {
		s.Error = err.Error()
	}

	if *asJSON {
		if encErr := json.NewEncoder(stdout).Encode(s); encErr != nil {
			return fail(encErr)
		}
	} else {
		printLinkState(stdout, s)
		if err != nil {
			fmt.Fprintf(stderr, "allmyram link-cli: %v\n", err)
		}
	}
	if err != nil {
		return 1
	}
	return 0
}

// printLinkState writes one line per fact.
func printLinkState(w io.Writer, s clilink.State) {
	fmt.Fprintf(w, "this binary: %s (%s)\n", s.Self, s.SelfVersion)
	switch s.Installed.Kind {
	case "none":
		fmt.Fprintf(w, "%s: nothing there\n", s.Path)
	case "link":
		fmt.Fprintf(w, "%s: a link to %s (%s)\n", s.Path, s.Installed.PointsTo, s.Installed.Version)
	case "broken":
		fmt.Fprintf(w, "%s: a link to %s, which is gone\n", s.Path, s.Installed.PointsTo)
	case "file":
		fmt.Fprintf(w, "%s: a file that is not a link (%s)\n", s.Path, s.Installed.Version)
	}
	switch {
	case s.Changed:
		fmt.Fprintln(w, "linked it to this binary")
	case s.LinksHere && s.Installed.Kind == "file":
		fmt.Fprintln(w, "it is this binary, so it is installed already")
	case s.LinksHere:
		fmt.Fprintln(w, "it already links to this binary")
	}
	switch {
	case s.OnPath == nil:
		fmt.Fprintf(w, "the login shell's PATH is unknown: %s\n", s.PathUnknownReason)
	case *s.OnPath:
		fmt.Fprintf(w, "%s is on the login shell's PATH\n", filepath.Dir(s.Path))
	default:
		fmt.Fprintf(w, "%s is not on the login shell's PATH\n", filepath.Dir(s.Path))
	}
	for _, sh := range s.ShadowedBy {
		fmt.Fprintf(w, "%s (%s) comes first on PATH\n", sh.Path, sh.Version)
	}
}

// runningBinary is the path of this binary with symlinks resolved.
func runningBinary() (string, error) {
	p, err := os.Executable()
	if err != nil {
		return "", err
	}
	return resolveBinary(p)
}

// resolveBinary is runningBinary for a given executable path.
func resolveBinary(p string) (string, error) { return filepath.EvalSymlinks(p) }

// loginPATH asks the owner's login shell for its PATH. It reads the PATH=
// line of env's output, so a greeting or other noise the shell prints (fish
// does) is ignored. When the shell does not answer in time or at all it
// returns "" and why.
func loginPATH() (path, reason string) {
	shell := os.Getenv("SHELL")
	if shell == "" {
		shell = "/bin/zsh"
	}
	ctx, cancel := context.WithTimeout(context.Background(), loginShellTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, shell, "-l", "-c", "env")
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return "", fmt.Sprintf("the login shell %s did not answer within the 5 s limit", shell)
	}
	if err != nil {
		return "", fmt.Sprintf("the login shell %s failed: %v", shell, err)
	}
	sc := bufio.NewScanner(bytes.NewReader(out))
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		if v, ok := strings.CutPrefix(sc.Text(), "PATH="); ok && v != "" {
			return v, ""
		}
	}
	return "", fmt.Sprintf("the login shell %s printed no PATH", shell)
}

// commandVersion asks the allmyram at path for its version, as
// "allmyram v0.1.3" on the first line of `--version`, or of `version`, which
// is what v0.1.2 and older take. It returns "unknown" when both fail, hang
// past the limit or answer otherwise.
func commandVersion(path string) string {
	ctx, cancel := context.WithTimeout(context.Background(), commandVersionTimeout)
	defer cancel()
	for _, arg := range []string{"--version", "version"} {
		cmd := exec.CommandContext(ctx, path, arg)
		cmd.WaitDelay = time.Second
		out, err := cmd.Output()
		if err != nil {
			continue
		}
		line, _, _ := strings.Cut(string(out), "\n")
		if f := strings.Fields(line); len(f) >= 2 && f[0] == "allmyram" {
			return f[1]
		}
	}
	return "unknown"
}
