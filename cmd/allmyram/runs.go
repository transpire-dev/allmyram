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
	"strconv"
	"strings"
	"text/tabwriter"
	"time"
	"unicode"

	"allmyram.org/internal/client"
	"allmyram.org/internal/hoard"
	"allmyram.org/internal/laptopdir"
	"allmyram.org/internal/ledger"
	"allmyram.org/internal/snapshot"
)

// runsStates maps the --state values to the runs' states: each state's own
// spelling, and no-reply for no_reply.
var runsStates = map[string]string{
	"no_reply": ledger.StateNoReply,
	"no-reply": ledger.StateNoReply,
	"started":  ledger.StateStarted,
	"running":  hoard.StateRunning,
	"unknown":  hoard.StateUnknown,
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

// runRuns lists the runs this laptop submitted, with what the sink knows of
// them.
func runRuns(args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("runs", fmt.Sprintf("to list the runs this laptop submitted, newest first, from the ledger in the config directory, with each run's duration and peak memory from the sink, whether it is still running, and the runs sent from another machine that are running now. It asks the sink for at most %s and never prompts; when the sink cannot answer, it lists the ledger alone and says why.", hoard.SinkBudget), stderr)
	configPath := configFlag(fs)
	since := fs.String("since", "24h", "list runs from this long ago: a duration such as 90m or 36h, or whole days such as 7d")
	repo := fs.String("repo", "", "list only runs of the repo at this path, from any clone or worktree of it")
	runnerName := fs.String("runner", "", "list only runs on this runner")
	state := fs.String("state", "", "list only runs in this state: no_reply (or no-reply), started, running, unknown or ended")
	noSink := fs.Bool("no-sink", false, "read the ledger alone, and make no connection")
	asJSON := fs.Bool("json", false, "print the list as one JSON object")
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
			fmt.Fprintf(stderr, "allmyram runs: --state: %q is not no_reply, started, running, unknown or ended\n", *state)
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

	h, err := openHoard(*configPath)
	if err != nil {
		fmt.Fprintf(stderr, "allmyram runs: %v\n", err)
		return 1
	}
	list := h.Runs(context.Background(), hoard.RunsFilter{
		Since: time.Now().Add(-window), RepoKey: wantRepoKey, Runner: *runnerName, State: wantState, NoSink: *noSink,
	})
	code := printRuns(stdout, stderr, list, *asJSON)
	if code == 0 && !*asJSON && len(list.Runs) == 0 {
		fmt.Fprintf(stderr, "no runs in the last %s\n", *since)
	}
	return code
}

// openHoard opens the Hoard of the laptop whose client config is
// configPath, or the default config when configPath is empty.
func openHoard(configPath string) (*hoard.Hoard, error) {
	if configPath == "" {
		var err error
		if configPath, err = laptopdir.DefaultConfigPath(); err != nil {
			return nil, err
		}
	}
	return hoard.Open(configPath)
}

// printRuns writes list as one JSON object, or as a table with a line on
// stderr for each part of the picture that is missing. An empty list prints
// no table.
func printRuns(stdout, stderr io.Writer, list hoard.RunList, asJSON bool) int {
	if list.Sink.DayKeyBusy {
		fmt.Fprintf(stderr, "allmyram runs: the sink could not be asked, so this is the ledger alone: %s\n", displayText(list.Sink.Error))
	} else if list.Sink.Asked && !list.Sink.Answered {
		fmt.Fprintf(stderr, "allmyram runs: the sink did not answer, so this is the ledger alone: %s\n", displayText(list.Sink.Error))
	}
	if list.Ledger.CacheError != "" {
		fmt.Fprintf(stderr, "allmyram runs: could not keep the sink's endings in the ledger: %s\n", displayText(list.Ledger.CacheError))
	}
	if list.Ledger.Error != "" {
		fmt.Fprintf(stderr, "allmyram runs: could not read the ledger, so this is the sink alone: %s\n", displayText(list.Ledger.Error))
	}
	if list.Ledger.SkippedLines > 0 {
		fmt.Fprintf(stderr, "allmyram runs: skipped %d unreadable ledger lines\n", list.Ledger.SkippedLines)
	}
	if unread := list.Ledger.UnreadFiles; len(unread) > 0 {
		names := make([]string, len(unread))
		for i, n := range unread {
			names[i] = displayText(n)
		}
		fmt.Fprintf(stderr, "allmyram runs: could not read %d ledger files: %s\n", len(unread), strings.Join(names, ", "))
	}

	if asJSON {
		if err := json.NewEncoder(stdout).Encode(list); err != nil {
			fmt.Fprintf(stderr, "allmyram runs: %v\n", err)
			return 1
		}
		return 0
	}
	if len(list.Runs) == 0 {
		return 0
	}
	tw := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "WHEN\tRUNNER\tSTATE\tRUN\tTIME\tMEMORY\tREPO\tCOMMAND")
	for _, r := range list.Runs {
		repo, command := repoName(r.Submit), "-"
		switch {
		case r.Elsewhere:
			repo, command = "-", "sent from elsewhere"
		case r.Submit != nil:
			command = strings.Join(r.Submit.Command, " ")
		}
		// An ended run's peak, or a running or unknown one's memory so far.
		memory := "-"
		switch {
		case r.PeakMemoryBytes != nil:
			memory = client.FormatBytes(*r.PeakMemoryBytes)
		case r.Live != nil:
			memory = client.FormatBytes(r.Live.MemoryBytes)
		}
		cells := []string{
			runWhenText(r), orDash(r.Runner), runStateText(r), runIDText(r.Run),
			durationText(r.DurationSeconds), memory, repo, shortCommand(command),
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

// runWhenText is the table's WHEN: the run's earliest time in the ledger,
// or for a run the ledger does not hold, when the sink last saw it.
func runWhenText(r hoard.Run) string {
	t := r.Earliest()
	if t.IsZero() && r.Live != nil {
		t = r.Live.Seen.Time
	}
	if t.IsZero() {
		return "-"
	}
	return t.Local().Format("2006-01-02 15:04")
}

// durationText is the table's TIME: 45s, 12m or 1h04m, cut down to the
// whole second or minute; "-" for none.
func durationText(seconds *float64) string {
	if seconds == nil {
		return "-"
	}
	d := time.Duration(*seconds * float64(time.Second))
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d/time.Second))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d/time.Minute))
	}
	return fmt.Sprintf("%dh%02dm", int(d/time.Hour), int(d%time.Hour/time.Minute))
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

// runStateText is the table's STATE: "no reply", "started", "running",
// "unknown since 15:04" (when the sink last saw it), or for an ended run its
// reason, with the exit code when the job itself ran to its end.
func runStateText(r hoard.Run) string {
	switch r.State {
	case ledger.StateNoReply:
		return "no reply"
	case hoard.StateUnknown:
		if r.Live == nil {
			return "unknown"
		}
		return "unknown since " + r.Live.Seen.Local().Format("15:04")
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
