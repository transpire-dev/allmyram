// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"allmyram.org/internal/hoard"
	"allmyram.org/internal/laptopdir"
	"allmyram.org/internal/ledger"
	"allmyram.org/internal/snapshot"
)

// ledgerConfig returns the path of a client config in a fresh config
// directory; the file itself does not exist.
func ledgerConfig(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "allmyram")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(dir, "client.json")
}

func appendLines(t *testing.T, config string, lines ...ledger.Line) {
	t.Helper()
	d, err := laptopdir.Open(config)
	if err != nil {
		t.Fatal(err)
	}
	l := ledger.Open(d)
	for _, line := range lines {
		if err := l.Append(line); err != nil {
			t.Fatal(err)
		}
	}
}

// submitted is a submit line at ago before now.
func submitted(ago time.Duration, key, runner, repoKey string, command ...string) ledger.Line {
	return ledger.Line{
		Kind: ledger.KindSubmit, Time: time.Now().Add(-ago), Key: key, Runner: runner,
		Submit: &ledger.Submit{RepoPath: "/home/me/src/" + key, RepoKey: repoKey, Command: command},
	}
}

func startedLine(ago time.Duration, key, runID, runner string) ledger.Line {
	return ledger.Line{Kind: ledger.KindStarted, Time: time.Now().Add(-ago), Key: key, RunID: runID, Runner: runner}
}

func endedLine(ago time.Duration, runID, reason string, exit int) ledger.Line {
	return ledger.Line{
		Kind: ledger.KindEnded, Time: time.Now().Add(-ago), RunID: runID,
		End: &ledger.End{State: "Exited", Reason: reason, ExitCode: exit, From: "client"},
	}
}

// threeRuns writes an ended run that exited 0 (alpha), an ended run that
// exited 3 (bravo) and a run with no reply, newest first in that order.
func threeRuns(t *testing.T, config string) {
	t.Helper()
	appendLines(t, config,
		submitted(30*time.Minute, "k-ok", "alpha", "rk1", "make", "test"),
		startedLine(29*time.Minute, "k-ok", "run-ok", "alpha"),
		endedLine(20*time.Minute, "run-ok", "Completed", 0),
		submitted(2*time.Hour, "k-bad", "bravo", "rk1", "go", "test", "./..."),
		startedLine(2*time.Hour, "k-bad", "run-bad", "bravo"),
		endedLine(time.Hour, "run-bad", "Error", 3),
		submitted(3*time.Hour, "k-lost", "alpha", "rk1", "sleep", "9"),
	)
}

// runsCmd runs `allmyram runs --no-sink` against config.
func runsCmd(t *testing.T, config string, args ...string) (int, string, string) {
	t.Helper()
	return runsCmdAsking(t, config, append([]string{"--no-sink"}, args...)...)
}

// runsCmdAsking runs `allmyram runs` against config, letting it ask the sink.
func runsCmdAsking(t *testing.T, config string, args ...string) (int, string, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code := run(append([]string{"runs", "--config", config}, args...), nil, &out, &errOut)
	return code, out.String(), errOut.String()
}

// decodeRunList reads `runs --json`'s output: one RunList and a newline.
func decodeRunList(t *testing.T, out string) hoard.RunList {
	t.Helper()
	if strings.Count(out, "\n") != 1 || !strings.HasSuffix(out, "\n") {
		t.Fatalf("want one JSON object and a newline, got %q", out)
	}
	var list hoard.RunList
	if err := json.Unmarshal([]byte(out), &list); err != nil {
		t.Fatalf("decoding %q: %v", out, err)
	}
	return list
}

func TestRunsTable(t *testing.T) {
	config := ledgerConfig(t)
	threeRuns(t, config)
	code, out, errs := runsCmd(t, config)
	if code != 0 || errs != "" {
		t.Fatalf("code %d, stderr %q", code, errs)
	}
	rows := strings.Split(strings.TrimRight(out, "\n"), "\n")
	if len(rows) != 4 {
		t.Fatalf("want header and three rows, got:\n%s", out)
	}
	if f := strings.Fields(rows[0]); strings.Join(f, " ") != "WHEN RUNNER STATE RUN TIME MEMORY ARTIFACTS REPO COMMAND" {
		t.Errorf("header %q", rows[0])
	}
	for _, col := range []string{"WHEN", "RUNNER", "STATE", "RUN", "TIME", "MEMORY", "ARTIFACTS", "REPO", "COMMAND"} {
		if !strings.Contains(rows[0], col) {
			t.Errorf("header %q lacks %s", rows[0], col)
		}
	}
	for i, want := range [][]string{
		{"alpha", "Completed 0", "run-ok", " 9m ", "make test"},
		{"bravo", "Error 3", "run-bad", "go test ./..."},
		{"alpha", "no reply", "key k-lost", "sleep 9"},
	} {
		for _, w := range want {
			if !strings.Contains(rows[i+1], w) {
				t.Errorf("row %d %q lacks %q", i+1, rows[i+1], w)
			}
		}
	}
}

func TestRunsJSON(t *testing.T) {
	config := ledgerConfig(t)
	threeRuns(t, config)
	code, out, errs := runsCmd(t, config, "--json")
	if code != 0 || errs != "" {
		t.Fatalf("code %d, stderr %q", code, errs)
	}
	list := decodeRunList(t, out)
	if len(list.Runs) != 3 {
		t.Fatalf("want three runs, got:\n%s", out)
	}
	for i, state := range []string{ledger.StateEnded, ledger.StateEnded, ledger.StateNoReply} {
		if r := list.Runs[i]; r.State != state {
			t.Errorf("run %d state %q, want %q", i, r.State, state)
		}
	}
	// This laptop has no sink, which the ledger's list says whatever
	// --no-sink asks.
	if list.Sink.Asked || list.Sink.Error != "" || list.Sink.Skipped != "the laptop has no sink" {
		t.Errorf("sink %+v, want the laptop has no sink", list.Sink)
	}
}

func TestRunsFilters(t *testing.T) {
	config := ledgerConfig(t)
	threeRuns(t, config)
	appendLines(t, config, submitted(26*time.Hour, "k-old", "alpha", "rk1", "old"))
	appendLines(t, config, submitted(50*time.Hour, "k-older", "alpha", "rk1", "older"))
	appendLines(t, config, submitted(60*24*time.Hour, "k-oldest", "alpha", "rk1", "oldest"))
	startedOnly := startedLine(10*time.Minute, "k-live", "run-live", "alpha")
	appendLines(t, config, startedOnly)

	count := func(args ...string) int {
		t.Helper()
		code, out, errs := runsCmd(t, config, append(args, "--json")...)
		if code != 0 {
			t.Fatalf("%v: code %d, stderr %q", args, code, errs)
		}
		return len(decodeRunList(t, out).Runs)
	}
	if got := count("--runner", "bravo"); got != 1 {
		t.Errorf("--runner bravo lists %d runs, want 1", got)
	}
	// no_reply is the JSON's spelling; no-reply is accepted too.
	for _, s := range []string{"no_reply", "no-reply"} {
		if got := count("--state", s); got != 1 {
			t.Errorf("--state %s lists %d runs, want 1", s, got)
		}
	}
	if got := count("--state", "started"); got != 1 {
		t.Errorf("--state started lists %d runs, want 1", got)
	}
	if got := count("--state", "ended"); got != 2 {
		t.Errorf("--state ended lists %d runs, want 2", got)
	}
	if got := count("--since", "1h"); got != 2 { // k-ok and k-live
		t.Errorf("--since 1h lists %d runs, want 2", got)
	}
	if got := count(); got != 4 { // the default 24h leaves out k-old and k-older
		t.Errorf("default lists %d runs, want 4", got)
	}
	if got := count("--since", "2d"); got != 5 {
		t.Errorf("--since 2d lists %d runs, want 5", got)
	}
	if got := count("--since", "all"); got != 7 { // k-oldest too, from a week months back
		t.Errorf("--since all lists %d runs, want 7", got)
	}
}

func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir,
		"-c", "user.name=T", "-c", "user.email=t@example.org"}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func newRepo(t *testing.T, name string) string {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_SYSTEM", "/dev/null")
	dir := filepath.Join(t.TempDir(), name)
	cmd := exec.Command("git", "init", "-q", dir)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	gitIn(t, dir, "commit", "-q", "--allow-empty", "-m", name)
	return dir
}

func TestRunsRepoMatchesAWorktree(t *testing.T) {
	first, second := newRepo(t, "first"), newRepo(t, "second")
	worktree := filepath.Join(t.TempDir(), "wt")
	gitIn(t, first, "worktree", "add", "-q", "-b", "other", worktree)
	key, err := snapshot.RepoKey(context.Background(), first)
	if err != nil {
		t.Fatal(err)
	}
	config := ledgerConfig(t)
	appendLines(t, config, submitted(time.Minute, "k1", "alpha", key, "make"))

	for _, c := range []struct {
		repo string
		want int
	}{{first, 1}, {worktree, 1}, {second, 0}} {
		code, out, errs := runsCmd(t, config, "--json", "--repo", c.repo)
		if code != 0 {
			t.Fatalf("--repo %s: code %d, stderr %q", c.repo, code, errs)
		}
		if got := len(decodeRunList(t, out).Runs); got != c.want {
			t.Errorf("--repo %s lists %d runs, want %d", c.repo, got, c.want)
		}
	}
}

func isoWeekFile(t time.Time) string {
	y, w := t.UTC().ISOWeek()
	return fmt.Sprintf("%04d-W%02d.jsonl", y, w)
}

func appendRaw(t *testing.T, name, text string) {
	t.Helper()
	f, err := os.OpenFile(name, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(text); err != nil {
		t.Fatal(err)
	}
}

// writeWeek writes lines to the named week's file in config's ledger,
// whatever their times, so a test can put a run's lines in two weeks on any
// weekday.
func writeWeek(t *testing.T, config string, week time.Time, lines ...ledger.Line) {
	t.Helper()
	d, err := laptopdir.Open(config)
	if err != nil {
		t.Fatal(err)
	}
	dir := d.File("ledger")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(filepath.Join(dir, isoWeekFile(week)), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	enc := json.NewEncoder(f)
	for _, l := range lines {
		if err := enc.Encode(l); err != nil {
			t.Fatal(err)
		}
	}
}

// A run whose submit is in a week before the --since cutoff's week, and
// whose end is in a later one, is one run with its submit: listed when the
// submit is in the window, and left out when it is not.
func TestRunsRunAcrossWeeks(t *testing.T) {
	now := time.Now()
	// Read picks weeks by file name. A file named for two weeks back is
	// before the cutoff's week of every window below, on any weekday, so
	// only reading every week finds the submit it holds.
	spanning := func(t *testing.T) string {
		config := ledgerConfig(t)
		writeWeek(t, config, now.AddDate(0, 0, -14),
			submitted(48*time.Hour, "k-span", "alpha", "rk", "make", "span"),
			startedLine(48*time.Hour-time.Minute, "k-span", "run-span", "alpha"),
		)
		writeWeek(t, config, now, endedLine(time.Hour, "run-span", "Completed", 0))
		return config
	}
	rowsOf := func(t *testing.T, config string, args ...string) []string {
		t.Helper()
		code, out, errs := runsCmd(t, config, args...)
		if code != 0 {
			t.Fatalf("%v: code %d, stderr %q", args, code, errs)
		}
		var rows []string
		for _, r := range strings.Split(strings.TrimRight(out, "\n"), "\n") {
			if r != "" && !strings.HasPrefix(r, "WHEN") {
				rows = append(rows, r)
			}
		}
		return rows
	}

	t.Run("in the window", func(t *testing.T) {
		config := spanning(t)
		rows := rowsOf(t, config, "--since", "3d")
		when := now.Add(-48 * time.Hour).Local().Format("2006-01-02 15:04")
		if len(rows) != 1 || !strings.Contains(rows[0], "run-span") || !strings.Contains(rows[0], "make span") ||
			!strings.Contains(rows[0], "k-span") || !strings.HasPrefix(rows[0], when) {
			t.Errorf("--since 3d rows %q; want one row for run-span at %s with its repo and command", rows, when)
		}
	})
	t.Run("started before the window", func(t *testing.T) {
		config := spanning(t)
		if rows := rowsOf(t, config); len(rows) != 0 {
			t.Errorf("rows %q; want none, the run began two days ago", rows)
		}
	})
	t.Run("attached since", func(t *testing.T) {
		config := spanning(t)
		writeWeek(t, config, now, endedLine(10*time.Minute, "run-span", "Completed", 0))
		if rows := rowsOf(t, config); len(rows) != 0 {
			t.Errorf("rows %q; want none, the run began two days ago", rows)
		}
	})
	t.Run("no submit anywhere", func(t *testing.T) {
		config := spanning(t)
		writeWeek(t, config, now, endedLine(10*time.Minute, "run-other", "Completed", 0))
		rows := rowsOf(t, config)
		if len(rows) != 1 {
			t.Fatalf("rows %q; want one, for run-other", rows)
		}
		f := strings.Fields(rows[0])
		// WHEN and STATE are two fields each; then RUNNER, RUN, TIME, MEMORY,
		// ARTIFACTS, REPO, COMMAND.
		if len(f) != 11 || f[5] != "run-other" || f[6] != "-" || f[7] != "-" || f[8] != "-" || f[9] != "-" || f[10] != "-" {
			t.Errorf("row %q; want run-other with - for time, memory, artifacts, repo and command", rows[0])
		}
	})
}

func TestRunsRefusedSubmit(t *testing.T) {
	config := ledgerConfig(t)
	appendLines(t, config,
		submitted(5*time.Minute, "k-no", "alpha", "rk", "make", "test"),
		ledger.Line{Kind: ledger.KindEnded, Time: time.Now().Add(-4 * time.Minute), Key: "k-no", Runner: "alpha",
			End: &ledger.End{Reason: ledger.ReasonRefused, Detail: `runner "alpha": no`, From: "client"}},
	)
	code, out, errs := runsCmd(t, config)
	if code != 0 || errs != "" {
		t.Fatalf("code %d, stderr %q", code, errs)
	}
	rows := strings.Split(strings.TrimRight(out, "\n"), "\n")
	if len(rows) != 2 {
		t.Fatalf("want a header and one row:\n%s", out)
	}
	f := strings.Fields(rows[1])
	// WHEN is two fields; then RUNNER, STATE, RUN, TIME, MEMORY, ARTIFACTS,
	// REPO, COMMAND.
	if len(f) != 11 || f[3] != "Refused" || f[4] != "-" || f[8] != "k-no" || f[9] != "make" {
		t.Errorf("row %q; want STATE Refused and RUN -", rows[1])
	}
}

// A run whose ending has usage with a peak of 0 measured nothing: its
// MEMORY is -, never 0 B.
func TestRunsShowsNoMemoryForARunThatMeasuredNone(t *testing.T) {
	config := ledgerConfig(t)
	end := endedLine(4*time.Minute, "run-mac", "Completed", 0)
	end.End.Usage = &ledger.Usage{}
	appendLines(t, config,
		submitted(6*time.Minute, "k-mac", "macbook", "rk", "swift", "test"),
		startedLine(5*time.Minute, "k-mac", "run-mac", "macbook"),
		end,
	)
	code, out, errs := runsCmd(t, config)
	if code != 0 || errs != "" {
		t.Fatalf("code %d, stderr %q", code, errs)
	}
	rows := strings.Split(strings.TrimRight(out, "\n"), "\n")
	if len(rows) != 2 {
		t.Fatalf("want a header and one row:\n%s", out)
	}
	f := strings.Fields(rows[1])
	// WHEN is two fields; then RUNNER, STATE two, RUN, TIME, MEMORY,
	// ARTIFACTS, REPO, COMMAND two.
	if len(f) != 12 || f[7] != "-" {
		t.Errorf("row %q; want MEMORY -", rows[1])
	}
}

// REPO is the repo's name from its origin, else from its path, else -.
func TestRunsRepoName(t *testing.T) {
	for _, c := range []struct {
		origin, repoPath, want string
	}{
		{"https://example.org/team/x.git", "/home/me/src/y", "x"},
		{"git@example.org:team/x.git", "/home/me/src/y", "x"},
		{"git@example.org:x.git", "", "x"},
		{"https://example.org/team/x/", "", "x"},
		{"https://example.org/team/x", "", "x"},
		{"https://example.org/team/a::b.git", "", "a::b"},
		{"ssh://git@example.org:2222/team/x.git", "", "x"},
		{"https://example.org:8443/", "/home/me/src/y", "y"},
		{"https://example.org", "/home/me/src/y", "y"},
		{"/srv/git/x.git", "", "x"},
		{"file:///srv/git/x.git", "", "x"},
		{"ext::", "/home/me/src/y", "y"},
		{"remote-helper::https://example.org/team/x.git", "", "x"},
		{"git@example.org:a::b.git", "", "a::b"},
		{"/srv/git/team://x.git", "", "x"},
		{"git@[2001:db8::1]:x.git", "", "x"},
		{"[2001:db8::1]:team/x.git", "", "x"},
		{"git@example.org:project[old].git", "", "project[old]"},
		{"[2001:db8::1]:project@old.git", "", "project@old"},
		{"git@example.org:project@old.git", "", "project@old"},
		{"/srv/project/.git", "/home/me/src/y", "y"},
		{"", "/home/me/src/y", "y"},
		{"", "", "-"},
		{"", "/", "-"},
	} {
		if got := repoName(&ledger.Submit{Origin: c.origin, RepoPath: c.repoPath}); got != c.want {
			t.Errorf("origin %q, repo path %q: REPO %q, want %q", c.origin, c.repoPath, got, c.want)
		}
	}
	if got := repoName(nil); got != "-" {
		t.Errorf("no submit: REPO %q, want -", got)
	}

	config := ledgerConfig(t)
	s := submitted(time.Minute, "k1", "alpha", "rk", "make")
	s.Submit.Origin = "git@example.org:team/from-origin.git"
	appendLines(t, config, s)
	if code, out, errs := runsCmd(t, config); code != 0 || !strings.Contains(out, "from-origin") || strings.Contains(out, "/home/me") {
		t.Errorf("code %d, stderr %q; table\n%s\nwant REPO from-origin", code, errs, out)
	}
}

func TestRunsEmpty(t *testing.T) {
	code, out, errs := runsCmd(t, ledgerConfig(t))
	if code != 0 || out != "" || errs != "no runs in the last 24h\n" {
		t.Errorf("code %d, stdout %q, stderr %q", code, out, errs)
	}
	code, out, errs = runsCmd(t, ledgerConfig(t), "--since", "all")
	if code != 0 || out != "" || errs != "no runs\n" {
		t.Errorf("--since all: code %d, stdout %q, stderr %q; want no runs", code, out, errs)
	}
}

func TestRunsMissingConfigDirectory(t *testing.T) {
	config := filepath.Join(t.TempDir(), "absent", "client.json")
	code, out, errs := runsCmd(t, config)
	if code != 1 || out != "" || !strings.Contains(errs, "allmyram runs:") {
		t.Errorf("code %d, stdout %q, stderr %q", code, out, errs)
	}
}

func TestRunsSkipsBrokenLines(t *testing.T) {
	config := ledgerConfig(t)
	first := submitted(time.Hour, "k1", "alpha", "rk", "one")
	appendLines(t, config, first)
	d, err := laptopdir.Open(config)
	if err != nil {
		t.Fatal(err)
	}
	// Write the garbage line straight into the current week's file.
	name := filepath.Join(d.File("ledger"), isoWeekFile(first.Time))
	appendRaw(t, name, "this is not json\n")
	appendLines(t, config, submitted(2*time.Hour, "k2", "alpha", "rk", "two"))

	code, out, errs := runsCmd(t, config)
	if code != 0 {
		t.Fatalf("code %d, stderr %q", code, errs)
	}
	if got := len(strings.Split(strings.TrimRight(out, "\n"), "\n")); got != 3 {
		t.Errorf("want header and two rows, got:\n%s", out)
	}
	if !strings.Contains(errs, "skipped 1 unreadable ledger lines") {
		t.Errorf("stderr %q", errs)
	}
}

func TestRunsBadFlag(t *testing.T) {
	config := ledgerConfig(t)
	for _, c := range []struct{ flag, value string }{{"--state", "bogus"}, {"--since", "soon"}, {"--since", "999999999d"}} {
		code, _, errs := runsCmd(t, config, c.flag, c.value)
		if code != 2 || !strings.Contains(errs, c.flag) {
			t.Errorf("%s %s: code %d, stderr %q", c.flag, c.value, code, errs)
		}
	}
}

func TestRunsNoSubmitAndLongCommand(t *testing.T) {
	config := ledgerConfig(t)
	long := strings.Repeat("x", 60)
	script := "echo one\n\techo two"
	appendLines(t, config,
		endedLine(time.Minute, "run-away", "TimedOut", 124),
		submitted(2*time.Minute, "k1", "alpha", "rk", long),
		submitted(3*time.Minute, "k2", "alpha", "rk", "sh", "-c", script),
	)
	code, out, errs := runsCmd(t, config)
	if code != 0 || errs != "" {
		t.Fatalf("code %d, stderr %q", code, errs)
	}
	if !strings.Contains(out, strings.Repeat("x", 39)+"…") || strings.Contains(out, strings.Repeat("x", 41)) {
		t.Errorf("command not cut to 40 characters:\n%s", out)
	}
	if !strings.Contains(out, "sh -c echo one  echo two") {
		t.Errorf("a newline or tab in a command splits its cell:\n%s", out)
	}
	var found bool
	for _, row := range strings.Split(out, "\n") {
		if strings.Contains(row, "run-away") {
			found = true
			f := strings.Fields(row)
			// WHEN is two fields; then RUNNER, STATE, RUN, TIME, MEMORY,
			// ARTIFACTS, REPO, COMMAND.
			if len(f) != 10 || f[3] != "TimedOut" || f[8] != "-" || f[9] != "-" {
				t.Errorf("row %q: want TimedOut alone, and - for runner, repo and command", row)
			}
		}
	}
	if !found {
		t.Errorf("no row for run-away:\n%s", out)
	}
}

func TestRunsTableShowsOnlyPrintableCells(t *testing.T) {
	config := ledgerConfig(t)
	const esc = "\x1b[31m"
	submit := submitted(5*time.Minute, "k1", "al"+esc+"pha\nx", "rk", "true")
	submit.Submit.RepoPath = "/home/me/src/re\npo" + esc
	appendLines(t, config,
		submit,
		startedLine(4*time.Minute, "k1", "run"+esc+"\n1", "al"+esc+"pha\nx"),
		endedLine(3*time.Minute, "run"+esc+"\n1", "Tim"+esc+"\ned", 1),
		submitted(2*time.Minute, "k"+esc+"\n2", "alpha", "rk", "true"),
	)
	code, out, errs := runsCmd(t, config)
	if code != 0 || errs != "" {
		t.Fatalf("code %d, stderr %q", code, errs)
	}
	if strings.ContainsRune(out, 0x1b) {
		t.Errorf("table holds an escape byte: %q", out)
	}
	if got := strings.Count(out, "\n"); got != 3 {
		t.Errorf("want a header and two one-line rows, got %d lines:\n%s", got, out)
	}

	code, out, _ = runsCmd(t, config, "--json")
	if code != 0 {
		t.Fatalf("--json code %d", code)
	}
	if !strings.Contains(out, `"run_id":"run\u001b[31m\n1"`) {
		t.Errorf("--json does not round-trip the run ID: %s", out)
	}
	list := decodeRunList(t, out)
	if len(list.Runs) != 2 {
		t.Fatalf("want two runs: %s", out)
	}
	r := list.Runs[1]
	if r.Runner != "al"+esc+"pha\nx" || r.End.Reason != "Tim"+esc+"\ned" || r.Submit.RepoPath != "/home/me/src/re\npo"+esc {
		t.Errorf("--json changed the values: %+v", r)
	}
}

func TestRunsListsWhatItCanReadAndNamesUnreadableFiles(t *testing.T) {
	config := ledgerConfig(t)
	appendLines(t, config, submitted(time.Hour, "k1", "alpha", "rk", "good"))
	d, err := laptopdir.Open(config)
	if err != nil {
		t.Fatal(err)
	}
	bad := isoWeekFile(time.Now().AddDate(0, 0, -7)) + ".zst"
	if err := os.WriteFile(filepath.Join(d.File("ledger"), bad), []byte("not zstd at all"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, errs := runsCmd(t, config, "--since", "14d")
	if code != 0 {
		t.Fatalf("code %d, stderr %q", code, errs)
	}
	if !strings.Contains(out, "good") {
		t.Errorf("the readable week's run is missing:\n%s", out)
	}
	if want := "allmyram runs: could not read 1 ledger files: " + bad + "\n"; !strings.Contains(errs, want) {
		t.Errorf("stderr %q lacks %q", errs, want)
	}
}

func TestRunsRepoThatIsNotAGitRepository(t *testing.T) {
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_SYSTEM", "/dev/null")
	t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(t.TempDir()))
	for _, repo := range []string{t.TempDir(), ""} {
		code, _, errs := runsCmd(t, ledgerConfig(t), "--repo", repo)
		if code != 2 || !strings.Contains(errs, "--repo") {
			t.Errorf("--repo %q: code %d, stderr %q", repo, code, errs)
		}
	}
}

func TestUsageListsRuns(t *testing.T) {
	var errOut bytes.Buffer
	run(nil, nil, &bytes.Buffer{}, &errOut)
	if !strings.Contains(errOut.String(), "runs") {
		t.Errorf("usage lacks runs:\n%s", errOut.String())
	}
}

func TestRunsNoSinkMakesNoConnection(t *testing.T) {
	config := ledgerConfig(t) // no owner.pub, so no sink could be asked
	threeRuns(t, config)
	code, out, errs := runsCmd(t, config)
	if code != 0 || errs != "" {
		t.Fatalf("code %d, stderr %q", code, errs)
	}
	if got := strings.Count(out, "\n"); got != 4 {
		t.Errorf("want a header and three rows:\n%s", out)
	}
}

// A directory with a ledger and no client config has no sink: runs lists
// the ledger and says nothing of a sink not answering.
func TestRunsWithoutNoSinkOnABareDirectory(t *testing.T) {
	config := ledgerConfig(t)
	threeRuns(t, config)
	code, out, errs := runsCmdAsking(t, config)
	if code != 0 || errs != "" {
		t.Fatalf("code %d, stderr %q; want 0 and nothing", code, errs)
	}
	if got := strings.Count(out, "\n"); got != 4 {
		t.Errorf("want a header and three rows:\n%s", out)
	}
}

// fixedSeen is when the sink last saw the running and unknown runs of
// tableRunList.
var fixedSeen = time.Date(2026, 12, 15, 14, 7, 0, 0, time.UTC)

func ptr[T any](v T) *T { return &v }

// tableRunList holds an ended run, a running run, an unknown run and a run
// from elsewhere.
func tableRunList() hoard.RunList {
	submitted := time.Date(2026, 12, 15, 13, 0, 0, 0, time.UTC)
	started := submitted.Add(time.Minute)
	ended := started.Add(12 * time.Minute)
	submit := &ledger.Submit{RepoPath: "/home/me/src/proj", RepoKey: "rk", Command: []string{"make", "test"}}
	return hoard.RunList{
		Runs: []hoard.Run{
			{
				Run: ledger.Run{Key: "k-end", RunID: "r-00000000000000e1", Runner: "alpha", State: ledger.StateEnded,
					Submitted: &submitted, Started: &started, Ended: &ended, Submit: submit,
					End: &ledger.End{Reason: "Completed", From: ledger.FromSink, Usage: &ledger.Usage{MemoryPeakBytes: 33_344_716}}},
				DurationSeconds: ptr(720.0), PeakMemoryBytes: ptr(int64(33_344_716)),
			},
			{
				Run: ledger.Run{Key: "k-run", RunID: "r-00000000000000a1", Runner: "bravo", State: hoard.StateRunning,
					Submitted: &submitted, Started: &started, Submit: submit},
				Live:            &hoard.Live{Seen: hoard.Time{Time: fixedSeen}, AgeSeconds: 5, MemoryBytes: 1 << 20, CPUSeconds: 3},
				DurationSeconds: ptr(120.0),
			},
			{
				Run: ledger.Run{Key: "k-unk", RunID: "r-00000000000000b1", Runner: "charlie", State: hoard.StateUnknown,
					Submitted: &submitted, Submit: submit},
				Live: &hoard.Live{Seen: hoard.Time{Time: fixedSeen}, AgeSeconds: 600, MemoryBytes: 2 << 20},
			},
			{
				Run:       ledger.Run{RunID: "r-00000000000000c1", Runner: "delta", State: hoard.StateRunning},
				Elsewhere: true,
				Live:      &hoard.Live{Seen: hoard.Time{Time: fixedSeen}, AgeSeconds: 5, MemoryBytes: 3 << 20},
			},
		},
		Ledger: hoard.LedgerStatus{UnreadFiles: []string{}},
		Sink:   hoard.SinkStatus{Name: "collector", Asked: true, Answered: true},
	}
}

// printedRows prints list as a table and returns its rows by run ID.
func printedRows(t *testing.T, list hoard.RunList) (map[string]string, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	if code := printRuns(&out, &errOut, list, false, fixedSeen); code != 0 {
		t.Fatalf("code %d, stderr %q", code, errOut.String())
	}
	rows := map[string]string{}
	for _, row := range strings.Split(strings.TrimRight(out.String(), "\n"), "\n")[1:] {
		for _, r := range list.Runs {
			if r.RunID != "" && strings.Contains(row, displayText(r.RunID)) {
				rows[r.RunID] = row
			}
		}
	}
	return rows, errOut.String()
}

func TestPrintRunsTable(t *testing.T) {
	list := tableRunList()
	rows, errs := printedRows(t, list)
	if errs != "" {
		t.Errorf("stderr %q", errs)
	}
	seen := fixedSeen.Local().Format("15:04")
	for id, want := range map[string][]string{
		"r-00000000000000e1": {"Completed 0", " 12m ", "31.8 MiB", "proj", "make test"},
		"r-00000000000000a1": {" running ", " 2m ", "1.0 MiB"},
		"r-00000000000000b1": {"unknown since " + seen + " ", "2.0 MiB"},
		"r-00000000000000c1": {" running ", "3.0 MiB", "sent from elsewhere"},
	} {
		for _, w := range want {
			if !strings.Contains(rows[id], w) {
				t.Errorf("row %q lacks %q", rows[id], w)
			}
		}
	}
	f := strings.Fields(rows["r-00000000000000b1"])
	// WHEN two fields, RUNNER, STATE three, RUN, TIME, MEMORY two, ...
	if len(f) < 8 || f[7] != "-" {
		t.Errorf("unknown run's row %q; want - for its time", rows["r-00000000000000b1"])
	}
	f = strings.Fields(rows["r-00000000000000c1"])
	// WHEN two fields, RUNNER, STATE, RUN, TIME, MEMORY two, ARTIFACTS, REPO,
	// COMMAND.
	if len(f) != 13 || f[2] != "delta" || f[8] != "-" || f[9] != "-" || strings.Join(f[10:], " ") != "sent from elsewhere" {
		t.Errorf("elsewhere run's row %q; want - for its repo and sent from elsewhere", rows["r-00000000000000c1"])
	}
	if !strings.HasPrefix(rows["r-00000000000000c1"], fixedSeen.Local().Format("2006-01-02 15:04")) {
		t.Errorf("elsewhere run's row %q; want WHEN from when the sink saw it", rows["r-00000000000000c1"])
	}
}

// A running run whose live memory is 0 has not been measured yet, as a
// native macOS run before its first sample: its MEMORY is -, never 0 B.
func TestPrintRunsShowsNoLiveMemoryBeforeTheFirstMeasurement(t *testing.T) {
	list := tableRunList()
	list.Runs[1].Live.MemoryBytes = 0
	rows, _ := printedRows(t, list)
	f := strings.Fields(rows["r-00000000000000a1"])
	// WHEN two fields, RUNNER, STATE, RUN, TIME, MEMORY, ...
	if len(f) < 7 || f[6] != "-" {
		t.Errorf("running run's row %q; want - for its memory", rows["r-00000000000000a1"])
	}
}

func TestRunDuration(t *testing.T) {
	for _, c := range []struct {
		seconds float64
		want    string
	}{{0, "0s"}, {45, "45s"}, {59.9, "59s"}, {60, "1m"}, {720, "12m"}, {3599, "59m"}, {3600, "1h00m"}, {3840, "1h04m"}, {26 * 3600, "26h00m"}} {
		if got := durationText(&c.seconds); got != c.want {
			t.Errorf("%v s: %q, want %q", c.seconds, got, c.want)
		}
	}
	if got := durationText(nil); got != "-" {
		t.Errorf("no duration: %q, want -", got)
	}
}

func TestPrintRunsEmptyJSON(t *testing.T) {
	var out, errOut bytes.Buffer
	list := hoard.RunList{Runs: []hoard.Run{}, Ledger: hoard.LedgerStatus{UnreadFiles: []string{}}, Sink: hoard.SinkStatus{Skipped: "the laptop has no sink"}}
	if code := printRuns(&out, &errOut, list, true, fixedSeen); code != 0 || errOut.String() != "" {
		t.Fatalf("code %d, stderr %q", code, errOut.String())
	}
	if !strings.Contains(out.String(), `"runs":[]`) {
		t.Errorf("stdout %q lacks \"runs\":[]", out.String())
	}
	decodeRunList(t, out.String())
}

func TestPrintRunsUnreadableLedger(t *testing.T) {
	list := hoard.RunList{
		Runs: []hoard.Run{{
			Run:  ledger.Run{RunID: "r-00000000000000d1", Runner: "alpha", State: hoard.StateRunning},
			Live: &hoard.Live{Seen: hoard.Time{Time: fixedSeen}},
		}},
		Ledger: hoard.LedgerStatus{Error: "open ledger: permission denied", UnreadFiles: []string{}},
		Sink:   hoard.SinkStatus{Name: "collector", Asked: true, Answered: true},
	}
	var out, errOut bytes.Buffer
	if code := printRuns(&out, &errOut, list, false, fixedSeen); code != 0 {
		t.Fatalf("code %d", code)
	}
	if !strings.Contains(out.String(), "r-00000000000000d1") {
		t.Errorf("the sink's run is missing:\n%s", out.String())
	}
	if want := "allmyram runs: could not read the ledger, so this is the sink alone: open ledger: permission denied\n"; errOut.String() != want {
		t.Errorf("stderr %q, want %q", errOut.String(), want)
	}
}

func TestPrintRunsSaysWhenTheSinkDidNotAnswer(t *testing.T) {
	stderrOf := func(list hoard.RunList) string {
		t.Helper()
		var out, errOut bytes.Buffer
		if code := printRuns(&out, &errOut, list, false, fixedSeen); code != 0 {
			t.Fatalf("code %d", code)
		}
		return errOut.String()
	}
	list := tableRunList()
	tooOld := "sink \"collector\": the sink is too old to answer queries; upgrade it"
	list.Sink = hoard.SinkStatus{Name: "collector", Asked: true, Answered: false, Error: tooOld}
	if got, want := stderrOf(list), "allmyram runs: the sink did not answer, so this is the ledger alone: "+tooOld+"\n"; got != want {
		t.Errorf("stderr %q, want %q", got, want)
	}

	busy := "the day key is in use by another allmyram process, which may be waiting for you to approve a signature; 100 runs were not asked about"
	list.Sink = hoard.SinkStatus{Name: "collector", Asked: true, DayKeyBusy: true, Error: busy}
	if got, want := stderrOf(list), "allmyram runs: the sink could not be asked, so this is the ledger alone: "+busy+"\n"; got != want {
		t.Errorf("day key busy: stderr %q, want %q", got, want)
	}

	list.Sink = hoard.SinkStatus{Asked: false, Answered: false, Skipped: "the laptop has no sink"}
	if got := stderrOf(list); got != "" {
		t.Errorf("no sink: stderr %q, want none", got)
	}

	list.Sink = hoard.SinkStatus{Name: "collector", Asked: true, Answered: true}
	list.Ledger.CacheError = "ledger: disk full"
	if got, want := stderrOf(list), "allmyram runs: could not keep the sink's endings in the ledger: ledger: disk full\n"; got != want {
		t.Errorf("stderr %q, want %q", got, want)
	}
}

func TestPrintRunsJSON(t *testing.T) {
	list := tableRunList()
	list.Sink = hoard.SinkStatus{Name: "collector", Asked: true, Error: "the sink did not answer within 10s"}
	var out, errOut bytes.Buffer
	if code := printRuns(&out, &errOut, list, true, fixedSeen); code != 0 {
		t.Fatalf("code %d", code)
	}
	got := decodeRunList(t, out.String())
	if !reflect.DeepEqual(got, list) {
		t.Errorf("decoded\n%+v\nwant\n%+v", got, list)
	}
	if !strings.Contains(out.String(), "did not answer within 10s") {
		t.Errorf("stdout lacks the reason: %s", out.String())
	}
	if !strings.HasPrefix(errOut.String(), "allmyram runs: the sink did not answer") {
		t.Errorf("stderr %q", errOut.String())
	}
}

// With no client config there is no sink: runs says nothing of one not
// answering, and its JSON has the sink skipped.
func TestRunsWithoutAClientConfig(t *testing.T) {
	config := ledgerConfig(t)
	code, out, errs := runsCmdAsking(t, config, "--json")
	if code != 0 || errs != "" {
		t.Fatalf("code %d, stderr %q; want 0 and nothing", code, errs)
	}
	if s := decodeRunList(t, out).Sink; s.Asked || s.Error != "" || s.Skipped != "the laptop has no sink" {
		t.Errorf("sink %+v; want skipped, the laptop has no sink", s)
	}
}

func TestRunsStateFlag(t *testing.T) {
	config := ledgerConfig(t)
	for _, s := range []string{"running", "unknown", "no_reply", "no-reply", "started", "ended"} {
		if code, _, errs := runsCmd(t, config, "--state", s); code != 0 {
			t.Errorf("--state %s: code %d, stderr %q", s, code, errs)
		}
	}
	code, _, errs := runsCmd(t, config, "--state", "bogus")
	if code != 2 {
		t.Errorf("--state bogus: code %d", code)
	}
	for _, s := range []string{"no_reply", "started", "running", "unknown", "ended"} {
		if !strings.Contains(errs, s) {
			t.Errorf("--state bogus: stderr %q does not name %s", errs, s)
		}
	}
}

func TestPrintRunsCleansCells(t *testing.T) {
	list := hoard.RunList{
		Runs: []hoard.Run{{
			Run:       ledger.Run{RunID: "r-00000000000000f1", Runner: "al\x1bpha", State: hoard.StateRunning},
			Elsewhere: true,
			Live:      &hoard.Live{Seen: hoard.Time{Time: fixedSeen}},
		}},
		Ledger: hoard.LedgerStatus{UnreadFiles: []string{}},
		Sink:   hoard.SinkStatus{Name: "collector", Asked: true, Answered: true},
	}
	var out, errOut bytes.Buffer
	printRuns(&out, &errOut, list, false, fixedSeen)
	if strings.ContainsRune(out.String(), 0x1b) || !strings.Contains(out.String(), "al pha") {
		t.Errorf("table %q; want the escape shown as a space", out.String())
	}
}

// ARTIFACTS, between MEMORY and REPO: what was kept and until when, that
// none were, or "-".
func TestRunsShowsArtifacts(t *testing.T) {
	list := tableRunList()
	expires := time.Date(2026, 12, 16, 13, 30, 0, 123456789, time.UTC)
	list.Runs[0].End.Artifacts = &ledger.Artifacts{Files: 3, Bytes: 2048, Expires: expires}
	notKept := list.Runs[0]
	notKept.RunID = "r-00000000000000e2"
	end := *notKept.End
	end.Artifacts = &ledger.Artifacts{NotKept: "artifacts over 1 GiB, not kept"}
	notKept.End = &end
	list.Runs = append(list.Runs, notKept)
	rows, errs := printedRows(t, list)
	if errs != "" {
		t.Errorf("stderr %q", errs)
	}
	for id, want := range map[string]string{
		"r-00000000000000e1": "31.8 MiB  3 files, 2.0 KiB, until " + expires.Local().Format("2006-01-02 15:04") + "  proj ",
		"r-00000000000000e2": "31.8 MiB  none kept ",
		"r-00000000000000a1": "1.0 MiB ",
	} {
		if !strings.Contains(rows[id], want) {
			t.Errorf("row %q lacks %q", rows[id], want)
		}
	}
	// The running run has none: its MEMORY, then "-", then REPO.
	if f := strings.Fields(rows["r-00000000000000a1"]); len(f) < 10 || f[8] != "-" || f[9] != "proj" {
		t.Errorf("running run's row %q; want - for its artifacts", rows["r-00000000000000a1"])
	}

	var out, errOut bytes.Buffer
	if code := printRuns(&out, &errOut, list, true, fixedSeen); code != 0 {
		t.Fatalf("code %d, stderr %q", code, errOut.String())
	}
	if want := `"artifacts":{"files":3,"bytes":2048,"expires":"2026-12-16T13:30:00.123456789Z"}`; !strings.Contains(out.String(), want) {
		t.Errorf("--json lacks %s: %s", want, out.String())
	}
}

// usualRunList holds four runs whose usual time is 2m, at fixedSeen: one
// running past its overdue_at, one running not yet past it, one the ledger
// alone has as started past it, and one ended.
func usualRunList() hoard.RunList {
	submit := &ledger.Submit{RepoPath: "/home/me/src/proj", RepoKey: "rk", Command: []string{"make", "test"}}
	run := func(id, state string, started time.Time) hoard.Run {
		submitted := started.Add(-10 * time.Second)
		return hoard.Run{
			Run:          ledger.Run{Key: "k-" + id, RunID: id, Runner: "alpha", State: state, Submitted: &submitted, Started: &started, Submit: submit},
			UsualSeconds: ptr(120.0), OverdueAt: &hoard.Time{Time: started.Add(7 * time.Minute)},
		}
	}
	over := run("r-0000000000000001", hoard.StateRunning, fixedSeen.Add(-36*time.Minute))
	over.DurationSeconds = ptr(36 * 60.0)
	under := run("r-0000000000000002", hoard.StateRunning, fixedSeen.Add(-6*time.Minute))
	under.DurationSeconds = ptr(6 * 60.0)
	started := run("r-0000000000000003", ledger.StateStarted, fixedSeen.Add(-36*time.Minute))
	ended := run("r-0000000000000004", ledger.StateEnded, fixedSeen.Add(-time.Hour))
	ended.OverdueAt, ended.DurationSeconds = nil, ptr(40*60.0)
	ended.End = &ledger.End{Reason: "Completed", From: ledger.FromClient}
	return hoard.RunList{
		Runs:   []hoard.Run{over, under, started, ended},
		Ledger: hoard.LedgerStatus{UnreadFiles: []string{}},
		Sink:   hoard.SinkStatus{Name: "collector", Asked: true, Answered: true},
	}
}

func TestPrintRunsUsualTime(t *testing.T) {
	rows, errs := printedRows(t, usualRunList())
	if errs != "" {
		t.Errorf("stderr %q", errs)
	}
	// TIME is the cell after the run ID.
	timeOf := func(id string) string {
		_, after, _ := strings.Cut(rows[id], id)
		cells := regexp.MustCompile(`\s{2,}`).Split(strings.TrimSpace(after), -1)
		return cells[0]
	}
	for id, want := range map[string]string{
		"r-0000000000000001": "36m (usually 2m)",
		"r-0000000000000002": "6m",
		// The sink has not said it runs: it may have ended unseen.
		"r-0000000000000003": "-",
		"r-0000000000000004": "40m",
	} {
		if got := timeOf(id); got != want {
			t.Errorf("%s: TIME %q; want %q, in row %q", id, got, want, rows[id])
		}
	}
	for _, row := range rows {
		for _, word := range []string{"overdue", "warning", "attention", "slow"} {
			if strings.Contains(row, word) {
				t.Errorf("row %q says %q", row, word)
			}
		}
	}
}

func TestPrintRunsUsualTimeJSON(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := printRuns(&out, &errOut, usualRunList(), true, fixedSeen); code != 0 || errOut.String() != "" {
		t.Fatalf("code %d, stderr %q", code, errOut.String())
	}
	// 14:07 less 36m is 13:31; with 7m, 13:38.
	if want := `"usual_seconds":120,"overdue_at":"2026-12-15T13:38:00.000000000Z"`; !strings.Contains(out.String(), want) {
		t.Errorf("stdout %s lacks %s", out.String(), want)
	}
	if want := `"duration_seconds":2400,"usual_seconds":120}`; !strings.Contains(out.String(), want) {
		t.Errorf("stdout %s lacks the ended run's %s", out.String(), want)
	}
}
