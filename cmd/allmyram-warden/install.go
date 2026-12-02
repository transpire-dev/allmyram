// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

//go:build linux

package main

import (
	"fmt"
	"io"
	"os"
	"strings"

	"golang.org/x/term"

	"allmyram.org/internal/hostinstall"
)

// dieAfterFlag is a test hook, never shown in the help: --test-die-after=STEP
// makes install exit with status 137, as if killed by SIGKILL, right after
// STEP: "binaries", or "files" (the rendered files written, no unit
// restarted). The acceptance test uses it to interrupt
// an install at a known point and check that a rerun recovers. It is a flag,
// not an environment variable, because sudo's env_reset drops the
// environment and the test host's sudo grant names this binary alone.
const dieAfterFlag = "--test-die-after="

// install runs `allmyram-warden install`: it checks every input and host fact
// first, so a bad flag or invite fails before anything changes, then applies
// the plan.
func install(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	var rest []string
	for _, a := range args {
		if step, ok := strings.CutPrefix(a, dieAfterFlag); ok {
			if err := hostinstall.SetDieAfter(step); err != nil {
				fmt.Fprintf(stderr, "allmyram-warden install: %v\n", err)
				return 2
			}
			continue
		}
		rest = append(rest, a)
	}
	in, code, ok := hostinstall.ParseInstallFlags(rest, stderr)
	if !ok {
		return code
	}
	fail := func(err error) int {
		fmt.Fprintf(stderr, "allmyram-warden install: %v\n", err)
		return 1
	}
	facts, err := hostinstall.GatherFacts()
	if err != nil {
		return fail(err)
	}
	// The invite is read last of all the inputs, so the prompt only appears
	// once every other check has passed.
	var invite io.Reader
	if in.Join {
		invite = &promptReader{r: stdin, prompt: "Invite: ", out: stderr, show: stdinIsTerminal(stdin)}
	}
	plan, err := hostinstall.PlanInstall(in, facts, invite)
	if err != nil {
		return fail(err)
	}
	if plan.Role != hostinstall.RoleRunner {
		return fail(fmt.Errorf("--role %s is not installed by this build yet", plan.Role))
	}
	return hostinstall.ApplyRunner(plan, facts, stdout, stderr)
}

// promptReader writes prompt to out before its first read, when show is set.
type promptReader struct {
	r      io.Reader
	prompt string
	out    io.Writer
	show   bool
	shown  bool
}

func (p *promptReader) Read(b []byte) (int, error) {
	if p.show && !p.shown {
		fmt.Fprint(p.out, p.prompt)
		p.shown = true
	}
	return p.r.Read(b)
}

func stdinIsTerminal(stdin io.Reader) bool {
	f, ok := stdin.(*os.File)
	return ok && term.IsTerminal(int(f.Fd()))
}
