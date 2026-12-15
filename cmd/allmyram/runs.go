// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"math"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"
	"unicode"

	"allmyram.org/internal/laptopdir"
	"allmyram.org/internal/ledger"
	"allmyram.org/internal/snapshot"
)

// runsStates maps the --state values to the ledger's states.
var runsStates = map[string]string{
	"no-reply": ledger.StateNoReply,
	"started":  ledger.StateStarted,
	"ended":    ledger.StateEnded,
}

// maxCommandColumn is the width the table gives a run's command.
const maxCommandColumn = 40

// parseSince reads a Go duration, or a whole number of days such as 7d.
func parseSince(s string) (time.Duration, error) {
	if days, ok := strings.CutSuffix(s, "d"); ok {
		n, err := strconv.Atoi(days)
		if err != nil || n < 0 || n > math.MaxInt64/int(24*time.Hour) {
			return 0, fmt.Errorf("%q is neither a duration nor a number of days", s)
		}
		return time.Duration(n) * 24 * time.Hour, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil || d < 0 {
		return 0, fmt.Errorf("%q is neither a duration nor a number of days", s)
	}
	return d, nil
}

// runRuns lists the runs this laptop's ledger holds.
func runRuns(args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("runs", "to list the runs this laptop submitted, newest first, from the ledger in the config directory. It needs no runner and makes no connection.", stderr)
	configPath := configFlag(fs)
	since := fs.String("since", "24h", "list runs from this long ago: a duration such as 90m or 36h, or whole days such as 7d")
	repo := fs.String("repo", "", "list only runs of the repo at this path, from any clone or worktree of it")
	runnerName := fs.String("runner", "", "list only runs on this runner")
	state := fs.String("state", "", "list only runs in this state: no-reply, started or ended")
	asJSON := fs.Bool("json", false, "print one JSON object per run, one per line")
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	window, err := parseSince(*since)
	if err != nil {
		fmt.Fprintf(stderr, "allmyram runs: --since: %v\n", err)
		return 2
	}
	wantState := ""
	if *state != "" {
		var ok bool
		if wantState, ok = runsStates[*state]; !ok {
			fmt.Fprintf(stderr, "allmyram runs: --state: %q is not no-reply, started or ended\n", *state)
			return 2
		}
	}
	repoGiven := false
	fs.Visit(func(f *flag.Flag) { repoGiven = repoGiven || f.Name == "repo" })
	wantRepoKey := ""
	if repoGiven {
		if *repo == "" {
			fmt.Fprintln(stderr, "allmyram runs: --repo: the path is empty")
			return 2
		}
		if wantRepoKey, err = snapshot.RepoKey(context.Background(), *repo); err != nil {
			fmt.Fprintf(stderr, "allmyram runs: --repo: %v\n", err)
			return 2
		}
	}

	if *configPath == "" {
		p, err := laptopdir.DefaultConfigPath()
		if err != nil {
			fmt.Fprintf(stderr, "allmyram runs: %v\n", err)
			return 1
		}
		*configPath = p
	}
	dir, err := laptopdir.Open(*configPath)
	if err != nil {
		fmt.Fprintf(stderr, "allmyram runs: %v\n", err)
		return 1
	}
	cutoff := time.Now().Add(-window)
	l := ledger.Open(dir)
	lines, skipped, unread, err := l.Read(cutoff)
	if err != nil {
		fmt.Fprintf(stderr, "allmyram runs: %v\n", err)
		return 1
	}
	inWindow := func(lines []ledger.Line) []ledger.Run {
		var runs []ledger.Run
		for _, r := range ledger.Runs(lines) {
			if !r.Earliest().Before(cutoff) {
				runs = append(runs, r)
			}
		}
		return runs
	}
	runs := inWindow(lines)
	// A run's submit can be in a week before the cutoff's, which Read
	// leaves out, while its end is in the window: a run in flight as the
	// week turned, or one attached to later. Folded without its submit, it
	// would count from its end. Every week holds the run's real start.
	if slices.ContainsFunc(runs, func(r ledger.Run) bool { return r.Submit == nil }) {
		if lines, skipped, unread, err = l.Read(time.Time{}); err != nil {
			fmt.Fprintf(stderr, "allmyram runs: %v\n", err)
			return 1
		}
		runs = inWindow(lines)
	}
	if skipped > 0 {
		fmt.Fprintf(stderr, "allmyram runs: skipped %d unreadable ledger lines\n", skipped)
	}

	if len(unread) > 0 {
		names := make([]string, len(unread))
		for i, n := range unread {
			names[i] = displayText(n)
		}
		fmt.Fprintf(stderr, "allmyram runs: could not read %d ledger files: %s\n", len(unread), strings.Join(names, ", "))
	}

	runs = slices.DeleteFunc(runs, func(r ledger.Run) bool {
		return *runnerName != "" && r.Runner != *runnerName ||
			wantState != "" && r.State != wantState ||
			wantRepoKey != "" && (r.Submit == nil || r.Submit.RepoKey != wantRepoKey)
	})
	if len(runs) == 0 {
		fmt.Fprintf(stderr, "no runs in the last %s\n", *since)
		return 0
	}

	if *asJSON {
		enc := json.NewEncoder(stdout)
		for _, r := range runs {
			if err := enc.Encode(r); err != nil {
				fmt.Fprintf(stderr, "allmyram runs: %v\n", err)
				return 1
			}
		}
		return 0
	}
	tw := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "WHEN\tRUNNER\tSTATE\tRUN\tREPO\tCOMMAND")
	for _, r := range runs {
		command := "-"
		if r.Submit != nil {
			command = strings.Join(r.Submit.Command, " ")
		}
		cells := []string{
			r.Earliest().Local().Format("2006-01-02 15:04"),
			orDash(r.Runner), runStateText(r), runIDText(r), repoName(r.Submit), shortCommand(command),
		}
		for i := range cells {
			cells[i] = displayText(cells[i])
		}
		fmt.Fprintln(tw, strings.Join(cells, "\t"))
	}
	if err := tw.Flush(); err != nil {
		fmt.Fprintf(stderr, "allmyram runs: %v\n", err)
		return 1
	}
	return 0
}

// repoName is the table's REPO: the last element of the origin's path
// without a trailing .git, so that every clone shows the same name; else the
// last element of the repo's path on this laptop; else "-".
func repoName(s *ledger.Submit) string {
	if s == nil {
		return "-"
	}
	if name := strings.TrimSuffix(path.Base(originPath(s.Origin)), ".git"); name != "" && name != "." && name != "/" {
		return name
	}
	if base := path.Base(s.RepoPath); base != "." && base != "/" {
		return base
	}
	return "-"
}

// originPath is the repository path in a git origin, without its transport
// or host: team/x.git from https://example.org/team/x.git,
// git@example.org:team/x.git or helper::https://example.org/team/x.git.
// It is "" for an origin with no path.
func originPath(origin string) string {
	// The forms are git's, read as snapshot.OriginURL reads them.
	if helper, inner, ok := strings.Cut(origin, "::"); ok && remoteHelperName.MatchString(helper) {
		origin = inner
	}
	if urlScheme.MatchString(origin) {
		u, err := url.Parse(origin)
		if err != nil {
			return ""
		}
		return u.Path
	}
	// scp-like, [user@]host:path, has its ":" before any "/"; a host in
	// brackets, [user@][host]:path, may hold ":" itself. Anything else is a
	// local path.
	hostEnd := 0
	// A user comes before the first ":", which a bracketed host can hold, so
	// an origin that starts with "[" has no user.
	host := origin
	if at, colon := strings.Index(origin, "@"), strings.Index(origin, ":"); !strings.HasPrefix(origin, "[") && at >= 0 && at < colon {
		host = origin[at+1:]
	}
	if close := strings.Index(host, "]:"); strings.HasPrefix(host, "[") && close > 0 {
		hostEnd = len(origin) - len(host) + close
	}
	if i := strings.Index(origin[hostEnd:], ":"); i >= 0 && !strings.Contains(origin[:hostEnd+i], "/") {
		return origin[hostEnd+i+1:]
	}
	return origin
}

// remoteHelperName and urlScheme start a remote helper's address,
// helper::address, and a URL, as git reads them.
var (
	remoteHelperName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9+.-]*$`)
	urlScheme        = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]*://`)
)

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// runStateText is the table's STATE: "no reply", "started", or for an ended
// run its reason, with the exit code when the job itself ran to its end.
func runStateText(r ledger.Run) string {
	switch r.State {
	case ledger.StateNoReply:
		return "no reply"
	case ledger.StateEnded:
		if r.End == nil {
			return "ended"
		}
		switch r.End.Reason {
		case "Completed", "Error", "OOMKilled":
			return fmt.Sprintf("%s %d", r.End.Reason, r.End.ExitCode)
		}
		return r.End.Reason
	}
	return r.State
}

// runIDText is the run's ID; "-" for a refused submit, which has none; or
// its idempotency key when no runner answered.
func runIDText(r ledger.Run) string {
	switch {
	case r.RunID != "":
		return r.RunID
	case r.End != nil && r.End.Reason == ledger.ReasonRefused:
		return "-"
	}
	return "key " + r.Key
}

// displayText shows a control character, such as a newline or an escape, as a
// space, so no cell can break its row or send the terminal an escape
// sequence. Runner replies and directory names are not ours to trust.
func displayText(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
}

// shortCommand cuts a command to the column's width.
func shortCommand(s string) string {
	if r := []rune(displayText(s)); len(r) > maxCommandColumn {
		return string(r[:maxCommandColumn-1]) + "…"
	}
	return s
}
