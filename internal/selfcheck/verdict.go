// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package selfcheck

import "regexp"

// The runner's log lines that an install waits for as its start-up verdict.
// The runner logs them with these constants, so the installers' matching
// can't drift from them.
const (
	// ReportMsg is the runner's summary line for a check; with
	// PassedKey=true the VM passed.
	ReportMsg = "egress self-check"
	PassedKey = "passed"
	// StartupCheckFailedMsg is the line for a start-up check that failed
	// even after the backend rebuilt the VM and checked again.
	StartupCheckFailedMsg = "start-up egress self-check failed"
	// CouldNotRunMsg starts the Linux runner's line for a check it could not
	// carry out.
	CouldNotRunMsg = "egress self-check could not run"
	// HostToolsRefusedMsg is the line for each host tool problem that stops
	// the runner before any check (internal/preflight). That start runs no
	// self-check, so it is that start's verdict.
	HostToolsRefusedMsg = "host tools: refusing to start"
)

// The runner logs through Go's default slog handler: "YYYY/MM/DD hh:mm:ss
// LEVEL message key=value...", quoting any value with a space or newline. So
// the verdict is matched as a line's message, and a client's string, which
// only ever appears as a value, can't pass for it.
const slogLineStart = `(?m)^\d{4}/\d{2}/\d{2} \d{2}:\d{2}:\d{2} (INFO|WARN|ERROR) `

var (
	// PassedLine matches a passing check's report.
	PassedLine = regexp.MustCompile(slogLineStart + regexp.QuoteMeta(ReportMsg+" "+PassedKey+"=true") + `( |$)`)
	// FailedLine matches the final start-up failure. A failing report alone
	// is not final: the backend rebuilds the VM and checks again.
	FailedLine = regexp.MustCompile(slogLineStart + regexp.QuoteMeta(StartupCheckFailedMsg) + `( |$)`)
	// CheckFailedLine matches the Linux runner's report of a check that ran
	// and failed, or could not run. It is that start's verdict: the runner
	// accepts no jobs and only tries again a minute later.
	CheckFailedLine = regexp.MustCompile(slogLineStart + `(` + regexp.QuoteMeta(ReportMsg+" "+PassedKey+"=false") + `( |$)|` + regexp.QuoteMeta(CouldNotRunMsg) + `)`)
	// HostToolsRefusedLine matches a host tool refusal.
	HostToolsRefusedLine = regexp.MustCompile(slogLineStart + regexp.QuoteMeta(HostToolsRefusedMsg) + `( |$)`)
)
