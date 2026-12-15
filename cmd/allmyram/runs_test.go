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
	"strings"
	"testing"
	"time"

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

func runsCmd(t *testing.T, config string, args ...string) (int, string, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code := run(append([]string{"runs", "--config", config}, args...), nil, &out, &errOut)
	return code, out.String(), errOut.String()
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
	for _, col := range []string{"WHEN", "RUNNER", "STATE", "RUN", "REPO", "COMMAND"} {
		if !strings.Contains(rows[0], col) {
			t.Errorf("header %q lacks %s", rows[0], col)
		}
	}
	for i, want := range [][]string{
		{"alpha", "Completed 0", "run-ok", "make test"},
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
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	if len(lines) != 3 {
		t.Fatalf("want three lines, got:\n%s", out)
	}
	for i, state := range []string{ledger.StateEnded, ledger.StateEnded, ledger.StateNoReply} {
		var r ledger.Run
		if err := json.Unmarshal([]byte(lines[i]), &r); err != nil {
			t.Fatalf("line %d: %v", i, err)
		}
		if r.State != state {
			t.Errorf("line %d state %q, want %q", i, r.State, state)
		}
	}
}

func TestRunsFilters(t *testing.T) {
	config := ledgerConfig(t)
	threeRuns(t, config)
	appendLines(t, config, submitted(26*time.Hour, "k-old", "alpha", "rk1", "old"))
	appendLines(t, config, submitted(50*time.Hour, "k-older", "alpha", "rk1", "older"))
	startedOnly := startedLine(10*time.Minute, "k-live", "run-live", "alpha")
	appendLines(t, config, startedOnly)

	count := func(args ...string) int {
		t.Helper()
		code, out, errs := runsCmd(t, config, append(args, "--json")...)
		if code != 0 {
			t.Fatalf("%v: code %d, stderr %q", args, code, errs)
		}
		return len(strings.Fields(out))
	}
	if got := count("--runner", "bravo"); got != 1 {
		t.Errorf("--runner bravo lists %d runs, want 1", got)
	}
	if got := count("--state", "no-reply"); got != 1 {
		t.Errorf("--state no-reply lists %d runs, want 1", got)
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
		if got := len(strings.Fields(out)); got != c.want {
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
		// WHEN and STATE are two fields each; then RUNNER, RUN, REPO, COMMAND.
		if len(f) != 8 || f[5] != "run-other" || f[6] != "-" || f[7] != "-" {
			t.Errorf("row %q; want run-other with - for repo and command", rows[0])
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
	// WHEN is two fields; then RUNNER, STATE, RUN, REPO, COMMAND.
	if len(f) != 8 || f[3] != "Refused" || f[4] != "-" || f[5] != "k-no" || f[6] != "make" {
		t.Errorf("row %q; want STATE Refused and RUN -", rows[1])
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
	if code != 0 || out != "" || !strings.Contains(errs, "no runs in the last 24h") {
		t.Errorf("code %d, stdout %q, stderr %q", code, out, errs)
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
			// WHEN is two fields; then RUNNER, STATE, RUN, REPO, COMMAND.
			if len(f) != 7 || f[3] != "TimedOut" || f[5] != "-" || f[6] != "-" {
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
	var r ledger.Run
	if err := json.Unmarshal([]byte(strings.Split(out, "\n")[1]), &r); err != nil {
		t.Fatal(err)
	}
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
