// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

//go:build linux

package hostinstall

import (
	"fmt"
	"io"
	"os/exec"
	"regexp"
	"time"

	"allmyram.org/internal/selfcheck"
)

// selfCheckLimit bounds the wait for the runner's start-up egress self-check;
// the first one pulls the probe image.
const selfCheckLimit = 5 * time.Minute

// The verdicts waitForSelfCheck returns. Only selfCheckPassed lets install
// exit 0; each is printed as "egress self-check: <verdict>".
const (
	selfCheckPassed  = "passed"
	selfCheckFailed  = "failed"
	selfCheckStopped = "not reached: the runner stopped or restarted"
	selfCheckTimeout = "did not report within 5 minutes"
	// The runner refused to start over its host tools, so ran no check.
	selfCheckToolsRefused = "not reached: the runner refused to start over its host tools"
)

var (
	invocationID = regexp.MustCompile(`^[0-9a-f]{32}$`)
)

// waitForSelfCheck waits up to limit for the verdict of the running
// allmyram-runner's egress self-check. Only this start of the runner counts:
// earlier ones logged their own checks, so its journal is read by this
// start's _SYSTEMD_INVOCATION_ID.
func waitForSelfCheck(limit time.Duration) string {
	id, err := runnerInvocation()
	if err != nil {
		return "not read: " + err.Error()
	}
	deadline := time.Now().Add(limit)
	for {
		v, done := selfCheckVerdict(runnerLog(id))
		// A pass counts only from a runner still serving in the start that
		// logged it: one that exited since, even if systemd restarted it,
		// crashed after its check.
		if done && v == selfCheckPassed && !stillRunning(id) {
			return selfCheckStopped
		}
		if done {
			return v
		}
		if !stillRunning(id) {
			return selfCheckStopped
		}
		if time.Now().After(deadline) {
			return selfCheckTimeout
		}
		time.Sleep(time.Second)
	}
}

// selfCheckVerdict reads the latest verdict out of the runner's journal:
// a runner that install did not restart has run its periodic check since its
// start, and only the last one says whether it takes jobs now. Verdicts are
// matched as a line's message so a client's string, which only ever appears
// as a value, can't pass for it.
func selfCheckVerdict(log []byte) (verdict string, done bool) {
	if selfcheck.HostToolsRefusedLine.Match(log) {
		return selfCheckToolsRefused, true
	}
	last := func(re *regexp.Regexp) int {
		m := re.FindAllIndex(log, -1)
		if len(m) == 0 {
			return -1
		}
		return m[len(m)-1][0]
	}
	passed := last(selfcheck.PassedLine)
	failed := max(last(selfcheck.CheckFailedLine), last(selfcheck.FailedLine))
	switch {
	case passed < 0 && failed < 0:
		return "", false
	case passed > failed:
		return selfCheckPassed, true
	default:
		return selfCheckFailed, true
	}
}

// printSelfCheckLines writes a mark for each check of the runner's last
// self-check in its current start, with the detail of any that failed, and
// the start's error lines.
func printSelfCheckLines(w io.Writer) {
	id, err := runnerInvocation()
	if err != nil {
		return
	}
	selfcheck.WriteSummary(w, runnerLog(id))
}

// stillRunning reports whether allmyram-runner is active in the start whose
// invocation ID is id.
func stillRunning(id string) bool {
	now, err := runnerInvocation()
	return err == nil && now == id && unitActive("allmyram-runner")
}

func runnerInvocation() (string, error) {
	id, err := unitProperty("allmyram-runner", "InvocationID")
	if err != nil {
		return "", err
	}
	if !invocationID.MatchString(id) {
		return "", fmt.Errorf("allmyram-runner has no invocation ID after its start (%q)", id)
	}
	return id, nil
}

// runnerLog is the journal of one start of the runner, read whole rather
// than piped, so nothing is cut off mid-line.
func runnerLog(invocation string) []byte {
	out, _ := exec.Command("journalctl", "_SYSTEMD_INVOCATION_ID="+invocation, "--no-pager", "-o", "cat").Output()
	return out
}
