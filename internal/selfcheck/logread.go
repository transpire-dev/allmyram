// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package selfcheck

import (
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
)

// ResultMsg is the runner's message for one check's result line; the lines
// of a report follow its ReportMsg line and carry its run_id. A passing
// check's line has no detail.
const ResultMsg = "egress self-check result"

var logLine = regexp.MustCompile(slogLineStart + `(.*)$`)

// WriteSummary writes what an install shows of the runner's log: one line
// per check of the last report, "✓ name" for a pass and for a failure its
// expected and actual outcome and detail, then the log's other error lines.
// Older runners logged detail for passing checks too; it is ignored.
func WriteSummary(w io.Writer, log []byte) {
	type line struct{ level, rest string }
	var lines []line
	for _, m := range logLine.FindAllSubmatch(log, -1) {
		lines = append(lines, line{string(m[1]), string(m[2])})
	}
	runID := ""
	for _, l := range lines {
		if strings.HasPrefix(l.rest, ReportMsg+" "+PassedKey+"=") {
			runID = attrs(strings.TrimPrefix(l.rest, ReportMsg+" "))["run_id"]
		}
	}
	for _, l := range lines {
		if !strings.HasPrefix(l.rest, ResultMsg+" ") {
			continue
		}
		a := attrs(strings.TrimPrefix(l.rest, ResultMsg+" "))
		if runID == "" || a["run_id"] != runID {
			continue
		}
		if a["ok"] == "true" {
			fmt.Fprintf(w, "✓ %s\n", a["check"])
			continue
		}
		fmt.Fprintf(w, "✗ %s: expected %s, got %s", a["check"], a["expected"], a["outcome"])
		if a["detail"] != "" {
			fmt.Fprintf(w, " (%s)", a["detail"])
		}
		fmt.Fprintln(w)
	}
	for _, m := range logLine.FindAllSubmatch(log, -1) {
		rest := string(m[2])
		if string(m[1]) == "ERROR" && !strings.HasPrefix(rest, ReportMsg+" "+PassedKey+"=") && !strings.HasPrefix(rest, ResultMsg+" ") {
			fmt.Fprintf(w, "%s\n", m[0])
		}
	}
}

// attrs reads the key=value pairs of a slog text line's attributes; a value
// with a space or newline is quoted.
func attrs(s string) map[string]string {
	out := map[string]string{}
	for {
		s = strings.TrimLeft(s, " ")
		k, rest, ok := strings.Cut(s, "=")
		if !ok || strings.ContainsAny(k, " \"") {
			return out
		}
		var v string
		if q, err := strconv.QuotedPrefix(rest); err == nil {
			v, _ = strconv.Unquote(q)
			rest = rest[len(q):]
		} else {
			v, rest, _ = strings.Cut(rest, " ")
		}
		out[k] = v
		s = rest
	}
}
