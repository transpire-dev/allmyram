// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package client

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"allmyram.org/internal/ledger"
	"allmyram.org/internal/runner"
	"allmyram.org/internal/sshsrv"
)

// ledgerDir is the ledger directory beside the rig's client config.
func (g *rig) ledgerDir() string {
	return filepath.Join(filepath.Dir(g.configPath), "ledger")
}

// readLedger returns every line of every week file in the rig's ledger, in
// file and line order, and the files' bytes together.
func (g *rig) readLedger() ([]ledger.Line, []byte) {
	g.t.Helper()
	files, err := filepath.Glob(filepath.Join(g.ledgerDir(), "*.jsonl"))
	if err != nil {
		g.t.Fatal(err)
	}
	var lines []ledger.Line
	var all []byte
	for _, name := range files {
		b, err := os.ReadFile(name)
		if err != nil {
			g.t.Fatal(err)
		}
		all = append(all, b...)
		sc := bufio.NewScanner(bytes.NewReader(b))
		sc.Buffer(nil, ledger.MaxLineBytes)
		for sc.Scan() {
			var l ledger.Line
			if err := json.Unmarshal(sc.Bytes(), &l); err != nil {
				g.t.Fatalf("%s: %v: %q", name, err, sc.Text())
			}
			lines = append(lines, l)
		}
		if err := sc.Err(); err != nil {
			g.t.Fatal(err)
		}
	}
	return lines, all
}

// runnerRepo is the runner's repo for repo key rk.
func (g *rig) runnerRepo(rk string) string {
	return filepath.Join(g.runnerCfg.RepoDir, rk+".git")
}

func TestRunRecordsSubmitStartedEnded(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	g.writeLog(criLine("stdout", "F", "out"))
	g.exited(3)
	dir := workRepo(t, map[string]string{"a.txt": "a\n"})
	sub := filepath.Join(dir, "sub")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	testGit(t, dir, "checkout", "-q", "-b", "topic")
	var stdout, stderr, warn lockedBuffer
	code := g.clientWith(runnerName, Options{Warn: &warn}).Run(context.Background(), RunRequest{Dir: sub, Job: testJob(), Self: os.Args[0]}, &stdout, &stderr)
	if code != 3 {
		t.Fatalf("exit %d, want 3; stderr %q", code, stderr.String())
	}
	if warn.String() != "" {
		t.Errorf("warnings %q, want none", warn.String())
	}

	lines, _ := g.readLedger()
	if len(lines) != 3 {
		t.Fatalf("ledger has %d lines, want 3: %+v", len(lines), lines)
	}
	s, st, e := lines[0], lines[1], lines[2]
	if s.Kind != ledger.KindSubmit || st.Kind != ledger.KindStarted || e.Kind != ledger.KindEnded {
		t.Fatalf("kinds %q %q %q, want submit started ended", s.Kind, st.Kind, e.Kind)
	}
	if s.Key == "" || st.Key != s.Key || e.Key != s.Key {
		t.Errorf("keys %q %q %q, want one non-empty key", s.Key, st.Key, e.Key)
	}
	for _, l := range lines {
		if l.Time.IsZero() || l.Runner != runnerName {
			t.Errorf("%s line: time %v, runner %q; want a time and %q", l.Kind, l.Time, l.Runner, runnerName)
		}
	}
	runID := g.backend.runIDs()[0]
	if st.RunID != runID || e.RunID != runID {
		t.Errorf("run IDs %q %q, want %q", st.RunID, e.RunID, runID)
	}

	rk := testGit(t, dir, "rev-list", "--max-parents=0", "HEAD")
	snap := testGit(t, g.runnerRepo(rk), "for-each-ref", "--format=%(objectname)", "refs/allmyram/")
	j := testJob()
	want := ledger.Submit{
		RepoPath: dir, RepoKey: rk, Branch: "topic", Snapshot: snap,
		Image: j.Image, Command: j.Command, Limits: j.Limits,
	}
	if s.Submit == nil {
		t.Fatal("the submit line has no submit")
	}
	got := *s.Submit
	if got.ClientVersion == "" {
		t.Error("submit has no client_version")
	}
	got.ClientVersion = ""
	if !reflect.DeepEqual(got, want) {
		t.Errorf("submit\n got %+v\nwant %+v", got, want)
	}

	wantEnd := ledger.End{State: "Exited", Reason: "Error", ExitCode: 3, From: "client"}
	if e.End == nil || *e.End != wantEnd {
		t.Errorf("end %+v, want %+v", e.End, wantEnd)
	}
}

func TestRunRecordsSubmitBeforeSending(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	g.writeLog()
	g.exited(0)
	arrived, release := make(chan struct{}), make(chan struct{})
	var once, released sync.Once
	releaseSubmit := func() { released.Do(func() { close(release) }) }
	// Registered after newRig's cleanup, so it runs first: the rig waits for
	// its handlers, and a test that fails early must not leave this one
	// blocked.
	t.Cleanup(releaseSubmit)
	g.wrapCommands = func(cmds map[string]sshsrv.Handler) {
		submit := cmds["submit"]
		cmds["submit"] = func(ctx context.Context, s sshsrv.Session) error {
			once.Do(func() { close(arrived) })
			<-release
			return submit(ctx, s)
		}
	}
	g.mu.Lock()
	r := g.r
	g.mu.Unlock()
	g.start(r)

	dir := workRepo(t, map[string]string{"a.txt": "a\n"})
	code := make(chan int, 1)
	go func() {
		var stdout, stderr lockedBuffer
		code <- g.client(runnerName).Run(context.Background(), RunRequest{Dir: dir, Job: testJob(), Self: os.Args[0]}, &stdout, &stderr)
	}()
	select {
	case <-arrived:
	case <-time.After(10 * time.Second):
		t.Fatal("the submit never reached the runner")
	}
	lines, _ := g.readLedger()
	releaseSubmit()
	if len(lines) != 1 || lines[0].Kind != ledger.KindSubmit {
		t.Errorf("while the submit is with the runner the ledger holds %+v, want one submit line", lines)
	}
	if c := waitCode(t, code, 10*time.Second); c != 0 {
		t.Errorf("exit %d, want 0", c)
	}
}

func TestRunRecordsNoEnv(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	g.writeLog()
	g.exited(0)
	j := testJob()
	j.Env = map[string]string{"TOKEN": "s3cret"}
	dir := workRepo(t, map[string]string{"a.txt": "a\n"})
	var stdout, stderr lockedBuffer
	if code := g.client(runnerName).Run(context.Background(), RunRequest{Dir: dir, Job: j, Self: os.Args[0]}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	lines, all := g.readLedger()
	if len(lines) == 0 {
		t.Fatal("the ledger is empty")
	}
	if bytes.Contains(all, []byte("s3cret")) {
		t.Errorf("the ledger holds the job's environment value: %s", all)
	}
}

// A job from Compose records its service and Compose files; one from the
// flags alone records neither.
func TestRunRecordsComposeServiceAndFiles(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	g.writeLog()
	g.exited(0)
	dir := workRepo(t, map[string]string{"a.txt": "a\n"})
	var stdout, stderr lockedBuffer
	files := []string{"compose.yaml", "ci/compose.allmyram.yaml"}
	req := RunRequest{Dir: dir, Job: testJob(), Self: os.Args[0], Service: "web", ComposeFiles: files}
	if code := g.client(runnerName).Run(context.Background(), req, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	if code := g.client(runnerName).Run(context.Background(), RunRequest{Dir: dir, Job: testJob(), Self: os.Args[0]}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	lines, all := g.readLedger()
	var submits []ledger.Line
	for _, l := range lines {
		if l.Kind == ledger.KindSubmit {
			submits = append(submits, l)
		}
	}
	if len(submits) != 2 || submits[0].Submit == nil || submits[1].Submit == nil {
		t.Fatalf("ledger %+v; want two submit lines", lines)
	}
	if s := submits[0].Submit; s.Service != "web" || !reflect.DeepEqual(s.ComposeFiles, files) {
		t.Errorf("Compose submit: service %q, compose files %q; want web and %q", s.Service, s.ComposeFiles, files)
	}
	if s := submits[1].Submit; s.Service != "" || s.ComposeFiles != nil {
		t.Errorf("flags-only submit: service %q, compose files %q; want neither", s.Service, s.ComposeFiles)
	}
	if n := bytes.Count(all, []byte(`"service":`)); n != 1 {
		t.Errorf("the ledger names a service %d times, want once: %s", n, all)
	}
	if n := bytes.Count(all, []byte(`"compose_files":`)); n != 1 {
		t.Errorf("the ledger lists Compose files %d times, want once: %s", n, all)
	}
}

func TestRunRecordsOriginWithoutCredentials(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	g.writeLog()
	g.exited(0)
	dir := workRepo(t, map[string]string{"a.txt": "a\n"})
	testGit(t, dir, "remote", "add", "origin", "https://user:t0ken@example.org/x.git")
	var stdout, stderr lockedBuffer
	if code := g.client(runnerName).Run(context.Background(), RunRequest{Dir: dir, Job: testJob(), Self: os.Args[0]}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	lines, all := g.readLedger()
	if bytes.Contains(all, []byte("t0ken")) {
		t.Errorf("the ledger holds the origin's password: %s", all)
	}
	if len(lines) == 0 || lines[0].Submit == nil || lines[0].Submit.Origin != "https://example.org/x.git" {
		t.Errorf("ledger %+v; want a submit whose origin is https://example.org/x.git", lines)
	}
}

func TestAttachRecordsEnded(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	g.writeLog(criLine("stdout", "F", "out"))
	g.exited(3)
	dir := workRepo(t, map[string]string{"a.txt": "a\n"})
	var stdout, stderr lockedBuffer
	if code := g.client(runnerName).Run(context.Background(), RunRequest{Dir: dir, Job: testJob(), Self: os.Args[0]}, &stdout, &stderr); code != 3 {
		t.Fatalf("run exit %d: %s", code, stderr.String())
	}
	before, _ := g.readLedger()
	runID := g.backend.runIDs()[0]
	if code := g.client(runnerName).Attach(context.Background(), runID, &stdout, &stderr); code != 3 {
		t.Fatalf("attach exit %d: %s", code, stderr.String())
	}
	after, _ := g.readLedger()
	added := after[len(before):]
	if len(added) != 1 {
		t.Fatalf("attach added %d lines, want 1: %+v", len(added), added)
	}
	l := added[0]
	if l.Kind != ledger.KindEnded || l.RunID != runID || l.Key != "" || l.End == nil || l.End.ExitCode != 3 {
		t.Errorf("attach added %+v (end %+v); want an ended line for %s with exit code 3 and no key", l, l.End, runID)
	}
}

func TestUnwritableLedgerDoesNotFailARun(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	g.writeLog()
	g.exited(3)
	if err := os.WriteFile(g.ledgerDir(), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	dir := workRepo(t, map[string]string{"a.txt": "a\n"})
	var stdout, stderr, warn lockedBuffer
	code := g.clientWith(runnerName, Options{Warn: &warn}).Run(context.Background(), RunRequest{Dir: dir, Job: testJob(), Self: os.Args[0]}, &stdout, &stderr)
	if code != 3 {
		t.Errorf("exit %d, want the job's 3; stderr %q", code, stderr.String())
	}
	w := warn.String()
	prefix := "allmyram: warning: could not write the run ledger in " + g.ledgerDir() + ": "
	if strings.Count(w, "\n") != 1 || !strings.HasPrefix(w, prefix) || !strings.HasSuffix(w, "; runs are not being recorded\n") {
		t.Errorf("warnings %q; want one line starting %q and ending with runs are not being recorded", w, prefix)
	}
}

func TestLedgerCompressFailureWarnsOnce(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	g.writeLog()
	g.exited(0)
	dir := workRepo(t, map[string]string{"a.txt": "a\n"})
	var stdout, stderr, warn lockedBuffer
	c := g.clientWith(runnerName, Options{Warn: &warn})
	written := 0
	c.appendLedger = func(ledger.Line) error {
		written++
		return fmt.Errorf("2026-W50.jsonl: %w: disk full", ledger.ErrCompress)
	}
	if code := c.Run(context.Background(), RunRequest{Dir: dir, Job: testJob(), Self: os.Args[0]}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	if written != 3 {
		t.Errorf("the client appended %d lines, want 3: a compress failure must not stop recording", written)
	}
	want := "allmyram: warning: could not compress finished weeks of the run ledger in " + g.ledgerDir() +
		": 2026-W50.jsonl: compress finished weeks: disk full\n"
	if warn.String() != want {
		t.Errorf("warnings %q, want %q", warn.String(), want)
	}
}

func TestLedgerWriteFailureWarnsOnce(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	g.writeLog()
	g.exited(0)
	dir := workRepo(t, map[string]string{"a.txt": "a\n"})
	var stdout, stderr, warn lockedBuffer
	c := g.clientWith(runnerName, Options{Warn: &warn})
	c.appendLedger = func(ledger.Line) error { return fmt.Errorf("%w: 20000 bytes", ledger.ErrLineTooLong) }
	if code := c.Run(context.Background(), RunRequest{Dir: dir, Job: testJob(), Self: os.Args[0]}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	want := "allmyram: warning: could not write the run ledger in " + g.ledgerDir() +
		": ledger line too long: 20000 bytes; runs are not being recorded\n"
	if warn.String() != want {
		t.Errorf("warnings %q, want %q", warn.String(), want)
	}
}

// An interrupted follow whose cancel finds the run already ended, with its
// sandbox not yet stopped, has still seen the end.
func TestCancelOfAnEndedRunRecordsEnded(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	g.backend.mu.Lock()
	g.backend.stopErr = errors.New("warden: dial unix: connection refused")
	g.backend.mu.Unlock()
	dir := workRepo(t, map[string]string{"a.txt": "a\n"})
	g.writeLog(criLine("stdout", "F", "done"))
	g.exited(3)
	c := g.client(runnerName)
	if code := c.Run(context.Background(), RunRequest{Dir: dir, Job: testJob(), Self: os.Args[0]}, io.Discard, io.Discard); code != 3 {
		t.Fatalf("run exited %d", code)
	}
	before, _ := g.readLedger()
	runID := g.backend.runIDs()[0]
	var stderr bytes.Buffer
	f := &follower{c: c, key: before[0].Key, runID: runID, stderr: &stderr}
	if code := f.cancelRun(); code != ExitRunnerLost || !strings.Contains(stderr.String(), "has already ended") {
		t.Fatalf("exit %d, stderr %q; want 126 and that the run has already ended", code, stderr.String())
	}
	after, _ := g.readLedger()
	added := after[len(before):]
	want := ledger.End{State: "Exited", Reason: "Error", ExitCode: 3, From: "client"}
	if len(added) != 1 || added[0].Kind != ledger.KindEnded || added[0].RunID != runID || added[0].Key != before[0].Key ||
		added[0].End == nil || *added[0].End != want {
		t.Errorf("the cancel added %+v; want one ended line for %s with %+v", added, runID, want)
	}
}

// An interrupt just before the submit still sends it, so it must not blank
// the repo details the submit line records.
func TestSubmitRecordIgnoresAnInterrupt(t *testing.T) {
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_SYSTEM", "/dev/null")
	dir := workRepo(t, map[string]string{"a.txt": "a\n"})
	testGit(t, dir, "remote", "add", "origin", "https://example.org/x.git")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	s := recordingClient().submitRecord(ctx, RunRequest{Dir: dir, Job: testJob()}, "rk", "main", "sha")
	if s.RepoPath != dir || s.Origin != "https://example.org/x.git" {
		t.Errorf("repo path %q, origin %q; want %q and https://example.org/x.git", s.RepoPath, s.Origin, dir)
	}
}

// A git that hangs leaves the repo details empty after the bound, rather
// than holding up the submit.
func TestSubmitRecordBoundsAHungGit(t *testing.T) {
	// The fake git leaves a child that outlives it and holds its output
	// open. The child notes its own pid, so the test can stop it even when
	// git is killed the moment it forks.
	bin := t.TempDir()
	pids := filepath.Join(bin, "pids")
	script := "#!/bin/sh\nsh -c 'echo $$ >> \"$FAKE_GIT_PIDS\"; exec sleep 60' &\nwait\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_GIT_PIDS", pids)
	t.Cleanup(func() {
		b, _ := os.ReadFile(pids)
		for _, f := range strings.Fields(string(b)) {
			if pid, err := strconv.Atoi(f); err == nil {
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
		}
	})
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	defer func(d time.Duration) { repoDetailsTimeout = d }(repoDetailsTimeout)
	repoDetailsTimeout = time.Second // long enough for the fake git to fork
	start := time.Now()
	s := recordingClient().submitRecord(context.Background(), RunRequest{Dir: t.TempDir(), Job: testJob()}, "rk", "main", "sha")
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("submitRecord took %v with a hung git", took)
	}
	if s.RepoPath != "" || s.Origin != "" || s.RepoKey != "rk" {
		t.Errorf("repo path %q, origin %q, repo key %q; want the git details empty and the rest kept", s.RepoPath, s.Origin, s.RepoKey)
	}
	if b, _ := os.ReadFile(pids); len(strings.Fields(string(b))) == 0 {
		t.Error("the fake git's child never started, so nothing hung")
	}
}

// A submit the runner refuses, on a fresh connection too, started no run:
// the ledger ends it there, by its key.
func TestRunRecordsARefusedSubmit(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	g.wrapCommands = func(cmds map[string]sshsrv.Handler) {
		cmds["submit"] = func(ctx context.Context, s sshsrv.Session) error {
			return errors.New("egress self-check has not passed")
		}
	}
	g.mu.Lock()
	r := g.r
	g.mu.Unlock()
	g.start(r)
	dir := workRepo(t, map[string]string{"a.txt": "a\n"})
	c := g.client(runnerName)
	c.retryMin = 10 * time.Millisecond
	var stdout, stderr lockedBuffer
	if code := c.Run(context.Background(), RunRequest{Dir: dir, Job: testJob(), Self: os.Args[0]}, &stdout, &stderr); code != ExitFailed {
		t.Fatalf("exit %d, want %d; stderr %q", code, ExitFailed, stderr.String())
	}
	lines, _ := g.readLedger()
	if len(lines) != 2 || lines[0].Kind != ledger.KindSubmit || lines[1].Kind != ledger.KindEnded {
		t.Fatalf("ledger %+v; want a submit line and an ended line", lines)
	}
	e := lines[1]
	if e.Key == "" || e.Key != lines[0].Key || e.RunID != "" || e.Runner != runnerName || e.End == nil {
		t.Fatalf("ended line %+v; want the submit's key, no run ID and runner %q", e, runnerName)
	}
	if e.End.Reason != ledger.ReasonRefused || e.End.State != "" || e.End.ExitCode != 0 || e.End.From != "client" ||
		!strings.Contains(e.End.Detail, "egress self-check has not passed") {
		t.Errorf("end %+v; want reason Refused from the client, with the refusal as its detail", e.End)
	}
}

// A submit the client gave up on may or may not have started a run, so the
// ledger keeps only the submit: no reply.
func TestRunGivenUpRecordsOnlyTheSubmit(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	dir := workRepo(t, map[string]string{"a.txt": "a\n"})
	c := g.client(runnerName)
	c.retryMin, c.retryMax, c.giveUp = 10*time.Millisecond, 10*time.Millisecond, 200*time.Millisecond
	c.appendLedger = func(appendLine func(ledger.Line) error) func(ledger.Line) error {
		return func(l ledger.Line) error {
			if l.Kind == ledger.KindSubmit {
				g.failDials.Store(1 << 20) // every dial from the submit on
			}
			return appendLine(l)
		}
	}(c.appendLedger)
	var stdout, stderr lockedBuffer
	if code := c.Run(context.Background(), RunRequest{Dir: dir, Job: testJob(), Self: os.Args[0]}, &stdout, &stderr); code != ExitRunnerLost {
		t.Fatalf("exit %d, want %d; stderr %q", code, ExitRunnerLost, stderr.String())
	}
	if !strings.Contains(stderr.String(), "gave up") {
		t.Errorf("stderr %q; want the client to have given up", stderr.String())
	}
	lines, _ := g.readLedger()
	if len(lines) != 1 || lines[0].Kind != ledger.KindSubmit {
		t.Errorf("ledger %+v; want the submit line alone", lines)
	}
}

// The ended line keeps every usage figure the runner reported.
func TestLedgerUsageCopiesEveryField(t *testing.T) {
	t.Parallel()
	if ledgerUsage(nil) != nil {
		t.Error("no usage from the runner gave usage in the ledger")
	}
	if got := ledgerUsage(&runner.RunUsage{MemoryPeakBytes: 1, CPUSeconds: 2}); got == nil || got.Discarded != nil {
		t.Errorf("usage with nothing discarded measured: %+v; want no discarded", got)
	}
	in := &runner.RunUsage{MemoryPeakBytes: 1 << 30, CPUSeconds: 12.5, Discarded: &runner.Discarded{
		TmpPeakBytes: 4096, OverlayPeakBytes: 8192, LargestTruncated: true,
		Largest: []runner.DirUsage{{Path: "/tmp/x", Bytes: 4096, Memory: true}, {Path: "/var/y", Bytes: 2048}},
	}}
	want, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	got, err := json.Marshal(ledgerUsage(in))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("ledger usage\n %s\nwant the runner's\n %s", got, want)
	}
}

// recordingClient is a Client whose ledger takes every line and keeps none.
func recordingClient() *Client {
	return &Client{appendLedger: func(ledger.Line) error { return nil }, warn: io.Discard}
}

// submitRecord asks git for the repo details only when the line can be
// written: not for a Client with no ledger, nor once a write has failed. A
// failed compression wrote its line, so it does not count.
func TestSubmitRecordSkipsGitWithoutAWorkingLedger(t *testing.T) {
	// The fake git notes each call and answers nothing.
	bin := t.TempDir()
	calls := filepath.Join(bin, "calls")
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte("#!/bin/sh\necho \"$*\" >> \"$FAKE_GIT_CALLS\"\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_GIT_CALLS", calls)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	failing := func(err error) *Client {
		c := &Client{appendLedger: func(ledger.Line) error { return err }, warn: io.Discard}
		c.record(ledger.Line{Kind: ledger.KindStarted})
		return c
	}
	for _, tc := range []struct {
		name  string
		c     *Client
		calls int
	}{
		{"no ledger", &Client{}, 0},
		{"a write failed", failing(errors.New("disk full")), 0},
		{"a compression failed", failing(fmt.Errorf("%w: disk full", ledger.ErrCompress)), 2},
		{"a working ledger", recordingClient(), 2},
	} {
		_ = os.Remove(calls)
		s := tc.c.submitRecord(context.Background(), RunRequest{Dir: t.TempDir(), Job: testJob()}, "rk", "main", "sha")
		b, _ := os.ReadFile(calls)
		if got := strings.Count(string(b), "\n"); got != tc.calls {
			t.Errorf("%s: git called %d times, want %d: %q", tc.name, got, tc.calls, b)
		}
		if s.RepoKey != "rk" || s.Snapshot != "sha" || s.Image != testJob().Image {
			t.Errorf("%s: submit %+v; want the job and snapshot recorded", tc.name, s)
		}
	}
}
