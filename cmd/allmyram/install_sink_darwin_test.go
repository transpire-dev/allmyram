// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"allmyram.org/internal/join"
	"allmyram.org/internal/sink"
	"allmyram.org/internal/trust"
)

// sinkEnv is installEnv's scratch HOME seen from the sink's side: where
// `allmyram install --role sink` puts things.
type sinkEnv struct {
	installEnv
	root string
}

func newSinkEnv(t *testing.T) sinkEnv {
	t.Helper()
	e := newInstallEnv(t)
	return sinkEnv{installEnv: e, root: filepath.Join(e.home, "Library", "Application Support", "allmyram-sink")}
}

func (e sinkEnv) sinkPath(parts ...string) string {
	return filepath.Join(append([]string{e.root}, parts...)...)
}

func (e sinkEnv) sinkPlist() string {
	return filepath.Join(e.home, "Library", "LaunchAgents", "name.allmyram.sink.plist")
}

// installSink runs `allmyram install --no-launchd --role sink args...`.
func (e sinkEnv) installSink(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	return runCmd(t, append([]string{"install", "--no-launchd", "--role", "sink"}, args...)...)
}

// joinSink runs `allmyram install --no-launchd --role sink --join args...`
// with the invite on stdin.
func (e sinkEnv) joinSink(t *testing.T, inv join.Invite, args ...string) (int, string, string) {
	t.Helper()
	return runCmdIn(t, inv.String()+"\n", append([]string{"install", "--no-launchd", "--role", "sink", "--join"}, args...)...)
}

// sinkJoined installs a sink named collector and joins it to h.
func sinkJoined(t *testing.T, e sinkEnv, h joinOwner) {
	t.Helper()
	joinOverPipe(t, h)
	if code, out, errs := e.joinSink(t, h.inv, "--name", "collector"); code != 0 {
		t.Fatalf("install --role sink --join = %d, want 0\nstdout: %s\nstderr: %s", code, out, errs)
	}
}

// plistValue reads one value from a plist with plutil.
func plistValue(t *testing.T, path, keyPath string) string {
	t.Helper()
	out, err := exec.Command("plutil", "-extract", keyPath, "raw", "-o", "-", path).Output()
	if err != nil {
		t.Fatalf("plutil -extract %s %s: %v", keyPath, path, err)
	}
	return strings.TrimSpace(string(out))
}

// Without a join, the sink's install puts its binary in place, says how to
// join, and exits 2, with no agent to start.
func TestSinkInstallFirstRunAwaitsJoin(t *testing.T) {
	e := newSinkEnv(t)
	code, out, errs := e.installSink(t, "--name", "collector")
	if code != 2 {
		t.Fatalf("exit %d, want 2\nstdout: %s\nstderr: %s", code, out, errs)
	}
	for _, want := range []string{"allmyram invite --sink", "allmyram install --role sink --join"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if exists(e.sinkPlist()) {
		t.Error("the sink's plist was written before the sink joined")
	}
	for path, mode := range map[string]os.FileMode{
		e.sinkPath(): 0o700, e.sinkPath("bin", "allmyram"): 0o755, e.sinkPath("state"): 0o700, e.sinkPath("data"): 0o700,
	} {
		assertMode(t, path, mode)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if readFile(t, e.sinkPath("bin", "allmyram")) != readFile(t, self) {
		t.Error("bin/allmyram is not a copy of the running binary")
	}
	if got := strings.TrimSpace(readFile(t, e.sinkPath("sink-name"))); got != "collector" {
		t.Errorf("stored name %q, want collector", got)
	}
}

// A join leaves state the sink itself accepts, and a plist that starts it
// with that state, its data directory and the same limits as the Linux unit.
func TestSinkInstallJoinWritesAgent(t *testing.T) {
	e := newSinkEnv(t)
	h := newJoinOwner(t)
	sinkJoined(t, e, h)

	st, err := loadSinkState(e.sinkPath("state"))
	if err != nil {
		t.Fatalf("the sink would refuse the state its install wrote: %v", err)
	}
	if !keysEqual(st.owner, h.owner.PublicKey()) {
		t.Errorf("the sink trusts %s, want the owner's key", authorizedLine(st.owner))
	}
	assertMode(t, e.sinkPath("state", "trust.json"), 0o600)

	p := e.sinkPlist()
	if out, err := exec.Command("plutil", "-lint", p).CombinedOutput(); err != nil {
		t.Fatalf("plutil -lint: %v: %s", err, out)
	}
	logPath := filepath.Join(e.home, "Library", "Logs", "allmyram-sink", "sink.log")
	for keyPath, want := range map[string]string{
		"Label":                     "name.allmyram.sink",
		"ProgramArguments.0":        e.sinkPath("bin", "allmyram"),
		"ProgramArguments.1":        "sink",
		"ProgramArguments.2":        "--name",
		"ProgramArguments.3":        "collector",
		"ProgramArguments.4":        "--state-dir",
		"ProgramArguments.5":        e.sinkPath("state"),
		"ProgramArguments.6":        "--dir",
		"ProgramArguments.7":        e.sinkPath("data"),
		"ProgramArguments.8":        "--max-bytes",
		"ProgramArguments.9":        "10737418240",
		"WorkingDirectory":          e.root,
		"RunAtLoad":                 "true",
		"KeepAlive":                 "true",
		"StandardOutPath":           logPath,
		"StandardErrorPath":         logPath,
		"EnvironmentVariables.PATH": sinkAgentPATH,
	} {
		if got := plistValue(t, p, keyPath); got != want {
			t.Errorf("%s = %q, want %q", keyPath, got, want)
		}
	}
	if !exists(filepath.Dir(logPath)) {
		t.Errorf("the log directory %s was not made", filepath.Dir(logPath))
	}
	// The sink finds a Homebrew DuckDB on either kind of Mac, before any
	// in the system's directories.
	if got := plistValue(t, p, "EnvironmentVariables.PATH"); !strings.HasPrefix(got, "/opt/homebrew/bin:/usr/local/bin:/usr/bin:") {
		t.Errorf("the agent's PATH %q does not start with Homebrew's directories, then /usr/bin", got)
	}
}

// Install says when the agent's PATH has no DuckDB, and installs anyway.
func TestSinkInstallWarnsWithoutDuckDB(t *testing.T) {
	e := newSinkEnv(t)
	setSinkAgentPATH(t, e.tools)
	h := newJoinOwner(t)
	joinOverPipe(t, h)
	code, out, errs := e.joinSink(t, h.inv, "--name", "collector")
	if code != 0 {
		t.Fatalf("exit %d, want 0\nstdout: %s\nstderr: %s", code, out, errs)
	}
	if !strings.Contains(out, "DuckDB") || !strings.Contains(out, "brew install duckdb") {
		t.Errorf("output does not warn that DuckDB is missing:\n%s", out)
	}

	fakeHostTool(t, e.tools, "duckdb", "v2.0.1")
	code, out, errs = e.installSink(t)
	if code != 0 {
		t.Fatalf("rerun: exit %d, want 0\nstdout: %s\nstderr: %s", code, out, errs)
	}
	if strings.Contains(out, "DuckDB") {
		t.Errorf("output warns about DuckDB, which is on the agent's PATH:\n%s", out)
	}
}

func setSinkAgentPATH(t *testing.T, path string) {
	t.Helper()
	prev := sinkAgentPATH
	sinkAgentPATH = path
	t.Cleanup(func() { sinkAgentPATH = prev })
}

// A rerun with no flags, an upgrade, keeps the name, the join, every file of
// the sink's state (its keys included) and the telemetry already collected.
func TestSinkInstallRerunKeepsNameAndJoin(t *testing.T) {
	e := newSinkEnv(t)
	sinkJoined(t, e, newJoinOwner(t))
	// An hourly file named as the sink names them, and a runner list as the
	// laptop sends one.
	collected := e.sinkPath("data", "logs-20261215T00.jsonl")
	if err := os.WriteFile(collected, []byte("{\"resourceLogs\":[]}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := sink.SaveRunners(e.sinkPath("state", sinkRunnersFile), []sink.RunnerEntry{{Name: "charlie", Address: string(testAddr(t))}}); err != nil {
		t.Fatal(err)
	}
	state, data, plist := snapshotTree(t, e.sinkPath("state")), snapshotTree(t, e.sinkPath("data")), readFile(t, e.sinkPlist())
	if len(state) == 0 || state[e.sinkPath("state", "host_key")] == "" {
		t.Fatalf("the joined sink's state has no host key to compare: %v", state)
	}
	if code, out, errs := e.installSink(t); code != 0 {
		t.Fatalf("rerun = %d, want 0\nstdout: %s\nstderr: %s", code, out, errs)
	}
	if !mapsEqual(snapshotTree(t, e.sinkPath("state")), state) {
		t.Error("a rerun changed the sink's state")
	}
	if !mapsEqual(snapshotTree(t, e.sinkPath("data")), data) {
		t.Error("a rerun changed the telemetry already collected")
	}
	if readFile(t, e.sinkPlist()) != plist {
		t.Error("a rerun changed the sink's plist")
	}
}

// A joined sink keeps its name: another one without --join would not match
// its certificate, so install refuses it before changing anything, as the
// Linux installer does. With --join it is a rename.
func TestSinkInstallRefusesARenameWithoutJoin(t *testing.T) {
	e := newSinkEnv(t)
	h := newJoinOwner(t)
	sinkJoined(t, e, h)
	plist := readFile(t, e.sinkPlist())
	code, _, errs := e.installSink(t, "--name", "other")
	if code != 1 || !strings.Contains(errs, `joined as "collector"`) || !strings.Contains(errs, "--join") {
		t.Errorf("rename without --join: exit %d, stderr %q; want 1 naming the joined name and --join", code, errs)
	}
	if readFile(t, e.sinkPlist()) != plist || strings.TrimSpace(readFile(t, e.sinkPath("sink-name"))) != "collector" {
		t.Error("a refused rename changed the plist or the stored name")
	}
	// A rename the laptop refuses keeps the old name, so a rerun with no
	// flags still matches the certificate.
	setInstallJoin(t, func(context.Context, join.Invite, join.RunnerParams, string, string, io.Writer, io.Writer) ([]byte, error) {
		return nil, join.ErrRefused
	})
	if code, _, _ := e.joinSink(t, h.inv, "--name", "other"); code != 1 {
		t.Fatalf("a refused rename: exit %d, want 1", code)
	}
	if code, out, errs := e.installSink(t); code != 0 || readFile(t, e.sinkPlist()) != plist {
		t.Errorf("rerun after a refused rename: exit %d, plist changed %v\nstdout: %s\nstderr: %s", code, readFile(t, e.sinkPlist()) != plist, out, errs)
	}

	// A rename whose certificate was saved before the join failed (the
	// laptop's last word lost) keeps the new name: it is the one the
	// certificate holds now.
	setInstallJoin(t, func(_ context.Context, _ join.Invite, _ join.RunnerParams, stateDir, _ string, _, _ io.Writer) ([]byte, error) {
		if err := os.WriteFile(filepath.Join(stateDir, "host-cert.pub"), []byte("a certificate for other\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		return nil, errors.New("the laptop did not confirm the join")
	})
	if code, _, _ := e.joinSink(t, h.inv, "--name", "renamed"); code != 1 {
		t.Fatalf("a rename that lost its confirmation: exit %d, want 1", code)
	}
	if got, _ := readStored(e.sinkPath("sink-name")); got != "renamed" {
		t.Errorf("after a rename that saved its certificate the stored name is %q, want renamed", got)
	}

	joinOverPipe(t, h)
	if code, out, errs := e.joinSink(t, h.inv, "--name", "other"); code != 0 {
		t.Fatalf("rename with --join = %d\nstdout: %s\nstderr: %s", code, out, errs)
	}
	if got := plistValue(t, e.sinkPlist(), "ProgramArguments.3"); got != "other" {
		t.Errorf("after the rename the plist names %q, want other", got)
	}
}

// A runner and a sink on one Mac keep apart: each install and join leaves
// the other's files as they were, and the sink keeps nothing where the
// runner's removal deletes.
func TestSinkAndRunnerInstallsLeaveEachOtherAlone(t *testing.T) {
	e := newSinkEnv(t)
	installJoined(t, e.installEnv, newJoinOwner(t))
	runnerFiles := snapshotTree(t, e.state)
	runnerPlist := readFile(t, e.plist())

	sinkJoined(t, e, newJoinOwner(t))
	if got := snapshotTree(t, e.state); !mapsEqual(got, runnerFiles) || readFile(t, e.plist()) != runnerPlist {
		t.Error("the sink's install changed the runner's files")
	}
	sinkFiles := snapshotTree(t, e.root)
	sinkPlist := readFile(t, e.sinkPlist())

	installJoined(t, e.installEnv, newJoinOwner(t))
	if got := snapshotTree(t, e.root); !mapsEqual(got, sinkFiles) || readFile(t, e.sinkPlist()) != sinkPlist {
		t.Error("the runner's install changed the sink's files")
	}
	for _, runnerOwned := range []string{e.state, filepath.Join(e.home, "Library", "Logs", "allmyram")} {
		if strings.HasPrefix(e.root+"/", runnerOwned+"/") {
			t.Errorf("the sink's files are under %s, which removing the runner deletes", runnerOwned)
		}
	}
}

// snapshotTree maps every regular file under dir to its contents.
func snapshotTree(t *testing.T, dir string) map[string]string {
	t.Helper()
	files := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		b, err := os.ReadFile(path)
		files[path] = string(b)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func mapsEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if w, ok := b[k]; !ok || w != v {
			return false
		}
	}
	return true
}

// A refused join leaves no trust and no agent; a refused rejoin changes
// nothing.
func TestSinkInstallJoinFailures(t *testing.T) {
	e := newSinkEnv(t)
	h := newJoinOwner(t)
	setInstallJoin(t, func(context.Context, join.Invite, join.RunnerParams, string, string, io.Writer, io.Writer) ([]byte, error) {
		return nil, join.ErrRefused
	})
	code, _, errs := e.joinSink(t, h.inv, "--name", "collector")
	if code != 1 || !strings.Contains(errs, "refused") || !strings.Contains(errs, "allmyram invite --sink") {
		t.Errorf("a refused first join: exit %d, stderr %q; want 1, the refusal, and how to try again", code, errs)
	}
	if exists(e.sinkPath("state", "trust.json")) || exists(e.sinkPlist()) {
		t.Error("a refused join left trust.json or the sink's plist")
	}
	if got, _ := readStored(e.sinkPath("sink-name")); got != "collector" {
		t.Errorf("after a refused first join the stored name is %q, want collector for the rerun", got)
	}

	sinkJoined(t, e, h)
	trustJSON := readFile(t, e.sinkPath("state", "trust.json"))
	setInstallJoin(t, func(context.Context, join.Invite, join.RunnerParams, string, string, io.Writer, io.Writer) ([]byte, error) {
		return nil, join.ErrRefused
	})
	code, _, errs = e.joinSink(t, h.inv)
	if code != 1 || !strings.Contains(errs, "nothing changed") {
		t.Errorf("a refused rejoin: exit %d, stderr %q; want 1 saying nothing changed", code, errs)
	}
	if readFile(t, e.sinkPath("state", "trust.json")) != trustJSON || !exists(e.sinkPlist()) {
		t.Error("a refused rejoin changed the sink's trust or removed its agent")
	}
}

// The sink joins in role sink, with its own host key and client key.
func TestSinkInstallJoinsAsSink(t *testing.T) {
	e := newSinkEnv(t)
	h := newJoinOwner(t)
	var got join.RunnerParams
	joinOverPipe(t, h)
	inner := installJoin
	setInstallJoin(t, func(ctx context.Context, inv join.Invite, p join.RunnerParams, stateDir, trustFile string, logOut, stderr io.Writer) ([]byte, error) {
		got = p
		if stateDir != e.sinkPath("state") || trustFile != e.sinkPath("state", "trust.json") {
			t.Errorf("joined with state %s and trust %s", stateDir, trustFile)
		}
		return inner(ctx, inv, p, stateDir, trustFile, logOut, stderr)
	})
	if code, out, errs := e.joinSink(t, h.inv, "--name", "collector"); code != 0 {
		t.Fatalf("exit %d\nstdout: %s\nstderr: %s", code, out, errs)
	}
	if got.Role != trust.RoleSink || got.Name != "collector" || got.HostKey == nil || got.ClientNodeKey.IsZero() {
		t.Errorf("joined with %+v, want role sink, name collector, a host key and a client key", got)
	}
}

// Every input is checked before anything changes; the runner's flags do not
// apply to a sink.
func TestSinkInstallRefusesBadInputs(t *testing.T) {
	for name, tc := range map[string]struct {
		args  func(e sinkEnv) []string
		stdin string
		want  string
	}{
		"limactl":          {args: func(e sinkEnv) []string { return []string{"--role", "sink", "--limactl", e.limactl} }, want: "--limactl"},
		"registries":       {args: func(e sinkEnv) []string { return []string{"--role", "sink", "--registries", "r"} }, want: "--registries"},
		"host key":         {args: func(e sinkEnv) []string { return []string{"--role", "sink", "--host-key", "k"} }, want: "--host-key"},
		"bad name":         {args: func(e sinkEnv) []string { return []string{"--role", "sink", "--name", "Collector_1"} }, want: "Collector_1"},
		"unknown role":     {args: func(e sinkEnv) []string { return []string{"--role", "laptop"} }, want: "runner or sink"},
		"join, bad invite": {args: func(e sinkEnv) []string { return []string{"--role", "sink", "--join"} }, stdin: "not an invite\n", want: "allmyram invite --sink"},
		"join, no invite":  {args: func(e sinkEnv) []string { return []string{"--role", "sink", "--join"} }, want: "no invite"},
	} {
		t.Run(name, func(t *testing.T) {
			e := newSinkEnv(t)
			code, _, errs := runCmdIn(t, tc.stdin, append([]string{"install", "--no-launchd"}, tc.args(e)...)...)
			if code != 1 || !strings.Contains(errs, tc.want) {
				t.Errorf("exit %d, stderr %q; want 1 and a message naming %q", code, errs, tc.want)
			}
			for _, dir := range []string{e.root, e.state} {
				if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
					t.Errorf("%s was made: %v", dir, err)
				}
			}
		})
	}
}

// The install's wait reads the lines the sink itself writes: slog's
// "sink collecting" once it serves, and runSink's own error line when it
// fails to start.
func TestWaitForSinkStart(t *testing.T) {
	loaded := func() bool { return true }
	const short, poll = 200 * time.Millisecond, 10 * time.Millisecond

	path, f := runnerLog(t)
	slog.Info("an earlier start", "x", 1)
	start := logSize(t, path)
	if got, _ := waitForSinkStart(path, start, loaded, short, poll); got != sinkStartTimedOut {
		t.Errorf("nothing logged: %v, want timed out", got)
	}
	slog.Info(sinkCollectingMsg, "runners", 2)
	if got, _ := waitForSinkStart(path, start, loaded, short, poll); got != sinkStarted {
		t.Errorf("after %q: %v, want started", sinkCollectingMsg, got)
	}
	if got, _ := waitForSinkStart(path, logSize(t, path), loaded, short, poll); got != sinkStartTimedOut {
		t.Errorf("an earlier start's line counted: %v", got)
	}

	start = logSize(t, path)
	runSink([]string{"--name", "collector", "--state-dir", t.TempDir(), "--dir", t.TempDir()}, f)
	got, line := waitForSinkStart(path, start, loaded, short, poll)
	if got != sinkStartFailed || !strings.Contains(line, "has not joined") {
		t.Errorf("after a failed start: %v %q, want failed with the sink's error", got, line)
	}

	if got, _ := waitForSinkStart(path, logSize(t, path), func() bool { return false }, short, poll); got != sinkAgentGone {
		t.Errorf("agent unloaded: %v, want gone", got)
	}
}
