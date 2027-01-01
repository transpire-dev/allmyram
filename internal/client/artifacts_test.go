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
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"allmyram.org/internal/artifacts"
	"allmyram.org/internal/laptopdir"
	"allmyram.org/internal/ledger"
	"allmyram.org/internal/runner"
	"allmyram.org/internal/snapshot"
	"allmyram.org/internal/sshsrv"
)

// archivePath is where the rig's runner keeps a run's archive.
func (g *rig) archivePath(runID string) string {
	return filepath.Join(g.runnerCfg.ArtifactsRoot, runID+".age")
}

// wrapRunnerCommands replaces the running rig's handlers through wrap.
func (g *rig) wrapRunnerCommands(wrap func(map[string]sshsrv.Handler)) {
	g.wrapCommands = wrap
	g.mu.Lock()
	r := g.r
	g.mu.Unlock()
	g.start(r)
}

// readOnlyDir is a directory nothing can be made in.
func readOnlyDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o755) })
	return dir
}

// runWithArtifacts runs a job that writes out.txt to its artifacts and
// exits 3, with c, and returns its exit status, run ID and stderr.
func runWithArtifacts(t *testing.T, g *rig, c *Client) (int, string, string) {
	t.Helper()
	g.backend.setArtifacts(map[string]string{"out.txt": "hello\n"})
	dir := workRepo(t, map[string]string{"a.txt": "a\n"})
	g.writeLog(criLine("stdout", "F", "out"))
	g.exited(3)
	var stdout, stderr bytes.Buffer
	code := c.Run(context.Background(), RunRequest{Dir: dir, Job: testJob(), Self: os.Args[0]}, &stdout, &stderr)
	ids := g.backend.runIDs()
	if len(ids) == 0 {
		t.Fatalf("no run; exit %d, stderr %q", code, stderr.String())
	}
	return code, ids[len(ids)-1], stderr.String()
}

// runLeavingArtifacts runs a job with artifacts whose fetch fails, so the
// runner keeps them, and returns the run's ID.
func runLeavingArtifacts(t *testing.T, g *rig) string {
	t.Helper()
	c := g.client(runnerName)
	c.SetArtifactsDir(filepath.Join(readOnlyDir(t), "arts"))
	code, runID, stderr := runWithArtifacts(t, g, c)
	if code != 3 || !strings.Contains(stderr, "could not fetch") {
		t.Fatalf("exit %d, stderr %q; want 3 and a failed fetch", code, stderr)
	}
	if _, err := os.Stat(g.archivePath(runID)); err != nil {
		t.Fatalf("the runner's archive: %v", err)
	}
	return runID
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestRunFetchesArtifacts(t *testing.T) {
	g := newRig(t)
	work := t.TempDir()
	t.Chdir(work)
	code, runID, stderr := runWithArtifacts(t, g, g.client(runnerName))
	if code != 3 {
		t.Fatalf("exit %d, want the job's 3; stderr %q", code, stderr)
	}
	if got := readFile(t, filepath.Join(work, DefaultArtifactsDir, runID, "out.txt")); got != "hello\n" {
		t.Errorf("out.txt = %q", got)
	}
	want := fmt.Sprintf("allmyram: run %s's artifacts (1 files, 6 B) are in %s\n", runID, filepath.Join(DefaultArtifactsDir, runID))
	if !strings.Contains(stderr, want) || strings.Contains(stderr, "left out") {
		t.Errorf("stderr %q; want %q", stderr, want)
	}
	if _, err := os.Stat(g.archivePath(runID)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the runner's archive is still there (%v); want it deleted on confirmation", err)
	}
	lines, _ := g.readLedger()
	var end *ledger.End
	for _, l := range lines {
		if l.Kind == ledger.KindEnded {
			end = l.End
		}
	}
	if end == nil || end.Artifacts == nil || end.Artifacts.Files != 1 || end.Artifacts.Bytes <= 0 || end.Artifacts.Expires.IsZero() {
		t.Errorf("ledger end %+v; want its artifacts, 1 file", end)
	}
}

func TestAttachFetchesArtifacts(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	runID := runLeavingArtifacts(t, g)
	dir := t.TempDir()
	c := g.client(runnerName)
	c.SetArtifactsDir(dir)
	var stdout, stderr bytes.Buffer
	if code := c.Attach(context.Background(), runID, &stdout, &stderr); code != 3 {
		t.Fatalf("exit %d, want 3; stderr %q", code, stderr.String())
	}
	if got := readFile(t, filepath.Join(dir, runID, "out.txt")); got != "hello\n" {
		t.Errorf("out.txt = %q", got)
	}
	if !strings.Contains(stderr.String(), "are in "+filepath.Join(dir, runID)) {
		t.Errorf("stderr %q; want where the artifacts are", stderr.String())
	}
	if _, err := os.Stat(g.archivePath(runID)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the runner's archive is still there (%v)", err)
	}
}

func TestFetchFailureKeepsExitStatus(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	parent := readOnlyDir(t)
	c := g.client(runnerName)
	c.SetArtifactsDir(filepath.Join(parent, "arts"))
	code, runID, stderr := runWithArtifacts(t, g, c)
	if code != 3 {
		t.Errorf("exit %d, want the job's 3", code)
	}
	hint := "; fetch them until "
	cmd := "allmyram artifacts" + g.cfg() + " --runner " + runnerName + " " + runID
	if !strings.Contains(stderr, "allmyram: could not fetch run "+runID+"'s artifacts: ") || !strings.Contains(stderr, hint) || !strings.Contains(stderr, " with: "+cmd+"\n") {
		t.Errorf("stderr %q; want the failure and the hint %q", stderr, cmd)
	}
	if _, err := os.Stat(g.archivePath(runID)); err != nil {
		t.Errorf("the runner's archive: %v; want it kept", err)
	}
	if entries, _ := os.ReadDir(parent); len(entries) != 0 {
		t.Errorf("the destination's parent holds %v; want nothing", entries)
	}
}

func TestFetchRefusesExistingDestination(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	runID := runLeavingArtifacts(t, g)
	dir := t.TempDir()
	dst := filepath.Join(dir, runID)
	if err := os.Mkdir(dst, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dst, "mine.txt"), []byte("mine\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	c := g.client(runnerName)
	c.SetArtifactsDir(dir)
	_, err := c.FetchArtifacts(context.Background(), runID)
	if err == nil || !strings.Contains(err.Error(), dst) {
		t.Errorf("err %v; want one naming %s", err, dst)
	}
	if got := readFile(t, filepath.Join(dst, "mine.txt")); got != "mine\n" {
		t.Errorf("mine.txt = %q; want it untouched", got)
	}
	if entries, _ := os.ReadDir(dst); len(entries) != 1 {
		t.Errorf("%s holds %v; want only mine.txt", dst, entries)
	}
	if _, err := os.Stat(g.archivePath(runID)); err != nil {
		t.Errorf("the runner's archive: %v; want it kept", err)
	}
}

func TestFetchLater(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	runID := runLeavingArtifacts(t, g)
	// Rotate in another process before a fresh client collects the archive.
	next := g.client(runnerName)
	next.now = func() time.Time { return time.Now().Add(artifactWeek) }
	if ids, _, err := next.artifactKeys(true); err != nil || len(ids) != 2 {
		t.Fatalf("rotate: %d keys, %v", len(ids), err)
	}
	dir := t.TempDir()
	c := g.client(runnerName)
	c.SetArtifactsDir(dir)
	got, err := c.FetchArtifacts(context.Background(), runID)
	if err != nil {
		t.Fatal(err)
	}
	if want := (Fetched{Path: filepath.Join(dir, runID), Files: 1, Bytes: 6}); got != want {
		t.Errorf("fetched %+v, want %+v", got, want)
	}
	if out := readFile(t, filepath.Join(dir, runID, "out.txt")); out != "hello\n" {
		t.Errorf("out.txt = %q", out)
	}
	if _, err := os.Stat(g.archivePath(runID)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the runner's archive is still there (%v)", err)
	}
}

func TestFetchGone(t *testing.T) {
	g := newRig(t)
	t.Chdir(t.TempDir())
	code, runID, stderr := runWithArtifacts(t, g, g.client(runnerName))
	if code != 3 || !strings.Contains(stderr, "are in") {
		t.Fatalf("exit %d, stderr %q; want 3 and a fetch", code, stderr)
	}
	dir := t.TempDir()
	c := g.client(runnerName)
	c.SetArtifactsDir(dir)
	_, err := c.FetchArtifacts(context.Background(), runID)
	var gone *GoneError
	if !errors.As(err, &gone) || !strings.HasPrefix(err.Error(), "fetched already at ") {
		t.Errorf("err %v; want a GoneError, fetched already", err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Errorf("%s holds %v; want nothing", dir, entries)
	}
}

func TestGoneErrorText(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 17, 9, 30, 0, 0, time.UTC)
	when := at.Local().Format(time.DateTime + " MST")
	for _, tc := range []struct {
		h    runner.ArtifactsHeader
		want string
	}{
		{runner.ArtifactsHeader{Gone: runner.GoneFetched, GoneAt: at}, "fetched already at " + when},
		{runner.ArtifactsHeader{Gone: runner.GoneExpired, GoneAt: at}, "expired at " + when},
		{runner.ArtifactsHeader{Gone: runner.GoneDisk, GoneAt: at}, "removed at " + when + " to free the runner's disk"},
		{runner.ArtifactsHeader{Gone: runner.GoneRevoked, GoneAt: at}, "removed at " + when + ": the client key that ran it was revoked"},
		{runner.ArtifactsHeader{Gone: runner.GoneMissing, GoneAt: at}, "missing from the runner since " + when},
		{runner.ArtifactsHeader{Gone: "eaten", GoneAt: at}, "gone from the runner (eaten) since " + when},
		{runner.ArtifactsHeader{NotKept: artifacts.NotKeptTooLarge}, artifacts.NotKeptTooLarge},
	} {
		if got := (&GoneError{Header: tc.h}).Error(); got != tc.want {
			t.Errorf("%+v: %q, want %q", tc.h, got, tc.want)
		}
	}
}

func TestFetchNoArtifacts(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	dir := workRepo(t, map[string]string{"a.txt": "a\n"})
	g.writeLog(criLine("stdout", "F", "out"))
	g.exited(0)
	c := g.client(runnerName)
	var stderr bytes.Buffer
	if code := c.Run(context.Background(), RunRequest{Dir: dir, Job: testJob(), Self: os.Args[0]}, io.Discard, &stderr); code != 0 {
		t.Fatalf("exit %d, stderr %q", code, stderr.String())
	}
	if strings.Contains(stderr.String(), "artifacts") {
		t.Errorf("stderr %q; want nothing of artifacts for a run with none", stderr.String())
	}
	c.SetArtifactsDir(t.TempDir())
	if _, err := c.FetchArtifacts(context.Background(), g.backend.runIDs()[0]); !errors.Is(err, ErrNoArtifacts) {
		t.Errorf("err %v, want ErrNoArtifacts", err)
	}
}

func TestNotKeptReported(t *testing.T) {
	g := newRig(t)
	g.backend.mu.Lock()
	g.backend.artifactsNotKept = artifacts.NotKeptTooLarge
	g.backend.mu.Unlock()
	t.Chdir(t.TempDir())
	code, runID, stderr := runWithArtifacts(t, g, g.client(runnerName))
	want := "allmyram: run " + runID + "'s artifacts were not kept: " + artifacts.NotKeptTooLarge + "\n"
	if code != 3 || !strings.Contains(stderr, want) || strings.Contains(stderr, "could not fetch") {
		t.Errorf("exit %d, stderr %q; want 3 and %q", code, stderr, want)
	}
	lines, _ := g.readLedger()
	last := lines[len(lines)-1]
	if last.End == nil || last.End.Artifacts == nil || last.End.Artifacts.NotKept != artifacts.NotKeptTooLarge {
		t.Errorf("ledger end %+v; want the reason none were kept", last.End)
	}
}

func TestArtifactsPendingReported(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	c := g.client(runnerName)
	var stderr bytes.Buffer
	f := &follower{c: c, runID: "r-0123456789abcdef", stderr: &stderr}
	code := f.conclude(context.Background(), finalLine{State: runner.Exited, ExitCode: 4, Reason: "Error", ArtifactsPending: true})
	want := "allmyram: run r-0123456789abcdef's artifacts are still being archived; fetch them with: allmyram artifacts" + g.cfg() + " --runner " + runnerName + " r-0123456789abcdef\n"
	if code != 4 || !strings.Contains(stderr.String(), want) {
		t.Errorf("exit %d, stderr %q; want 4 and %q", code, stderr.String(), want)
	}
}

func TestSkippedEntriesReported(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	runID := runLeavingArtifacts(t, g)
	c := g.client(runnerName)
	c.SetArtifactsDir(t.TempDir())
	var stderr bytes.Buffer
	f := &follower{c: c, runID: runID, stderr: &stderr}
	a := &runner.ArtifactsResult{Files: 1, Bytes: 100, Skipped: 2, Expires: time.Now().Add(time.Hour)}
	if code := f.conclude(context.Background(), finalLine{State: runner.Exited, ExitCode: 3, Reason: "Error", Artifacts: a}); code != 3 {
		t.Errorf("exit %d, want 3", code)
	}
	if !strings.Contains(stderr.String(), "are in") || !strings.Contains(stderr.String(), "allmyram: 2 entries were left out (links, special files or unreadable)\n") {
		t.Errorf("stderr %q; want the fetch and the entries left out", stderr.String())
	}
}

func TestOldRunnerHasNoArtifactsCommand(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	runID := runLeavingArtifacts(t, g)
	g.wrapRunnerCommands(func(cmds map[string]sshsrv.Handler) {
		delete(cmds, "artifacts")
		delete(cmds, "artifacts-done")
	})
	c := g.client(runnerName)
	c.SetArtifactsDir(t.TempDir())
	_, err := c.FetchArtifacts(context.Background(), runID)
	if err == nil || err.Error() != `runner "smaug" is older than this client and keeps no artifacts` {
		t.Errorf("err %v; want that the runner is too old", err)
	}
}

// capturedSession keeps what a handler writes to stdout.
type capturedSession struct {
	sshsrv.Session
	out *bytes.Buffer
}

func (c capturedSession) Stdout() io.Writer { return c.out }

// A fetch that does not deliver exactly the archive the header announced,
// or ends with the runner's failure, leaves nothing at the destination and
// is not confirmed, so the runner keeps the archive.
func TestFetchChecksWhatArrived(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		body   func(header []byte, body []byte) []byte
		fail   bool // the command fails after sending
		inText string
	}{
		"short, exit 0":        {body: func(h, b []byte) []byte { return append(h, b[:len(b)-10]...) }, inText: "artifacts"},
		"whole, then failed":   {body: func(h, b []byte) []byte { return append(h, b...) }, fail: true, inText: "could not send"},
		"whole, then more":     {body: func(h, b []byte) []byte { return append(append(h, b...), "extra"...) }, inText: "more than"},
		"flipped byte, exit 0": {body: func(h, b []byte) []byte { b[len(b)-20] ^= 1; return append(h, b...) }, inText: "artifacts"},
	} {
		t.Run(name, func(t *testing.T) {
			g := newRig(t)
			runID := runLeavingArtifacts(t, g)
			g.wrapRunnerCommands(func(cmds map[string]sshsrv.Handler) {
				serve := cmds["artifacts"]
				cmds["artifacts"] = func(ctx context.Context, s sshsrv.Session) error {
					var out bytes.Buffer
					if err := serve(ctx, capturedSession{s, &out}); err != nil {
						return err
					}
					header, err := bufio.NewReader(bytes.NewReader(out.Bytes())).ReadBytes('\n')
					if err != nil {
						return err
					}
					body := bytes.Clone(out.Bytes()[len(header):])
					if _, err := s.Stdout().Write(tc.body(header, body)); err != nil {
						return err
					}
					if tc.fail {
						return errors.New("could not send the archive")
					}
					return nil
				}
			})
			dir := t.TempDir()
			c := g.client(runnerName)
			c.SetArtifactsDir(dir)
			_, err := c.FetchArtifacts(context.Background(), runID)
			if err == nil || !strings.Contains(err.Error(), tc.inText) {
				t.Errorf("err %v; want one containing %q", err, tc.inText)
			}
			if entries, _ := os.ReadDir(dir); len(entries) != 0 {
				t.Errorf("%s holds %v; want nothing", dir, entries)
			}
			if _, err := os.Stat(g.archivePath(runID)); err != nil {
				t.Errorf("the runner's archive: %v; want it kept", err)
			}
		})
	}
}

// An interrupt that comes after the job has exited on its own, while the
// runner is still archiving its artifacts, reports the job's own status:
// the attach after the cancel may run out of time waiting for the archive,
// and the status asked for then must not share its expired deadline.
func TestInterruptDuringSlowArchiveReportsTheJobsStatus(t *testing.T) {
	g := newRig(t)
	entered, release := make(chan struct{}), make(chan struct{})
	t.Cleanup(func() { close(release) })
	g.backend.mu.Lock()
	g.backend.onArtifacts = func(ctx context.Context) error {
		close(entered)
		select {
		case <-release:
		case <-ctx.Done():
		}
		return nil
	}
	g.backend.mu.Unlock()
	g.backend.setArtifacts(map[string]string{"out.txt": "hello\n"})
	dir := workRepo(t, map[string]string{"a.txt": "a\n"})
	g.writeLog(criLine("stdout", "F", "out"))
	g.exited(3)
	t.Chdir(t.TempDir())
	intr := NotifyInterrupts()
	t.Cleanup(intr.Stop)
	c := g.client(runnerName)
	c.AbortWaitOn(intr.Abort)
	c.finalOutputTimeout = 500 * time.Millisecond
	var stderr lockedBuffer
	code := make(chan int, 1)
	go func() {
		code <- c.Run(intr.Cancel, RunRequest{Dir: dir, Job: testJob(), Self: os.Args[0]}, io.Discard, &stderr)
	}()
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatalf("the runner never began archiving; stderr %q", stderr.String())
	}
	time.Sleep(200 * time.Millisecond) // the client waits in attach for the archive
	signalSelf(t, syscall.SIGINT)
	got := waitCode(t, code, 10*time.Second)
	runID := g.backend.runIDs()[0]
	hint := "allmyram artifacts" + g.cfg() + " --runner " + runnerName + " " + runID
	if got != 3 || strings.Contains(stderr.String(), "was cancelled") || !strings.Contains(stderr.String(), hint) {
		t.Errorf("exit %d, stderr %q; want the job's own 3 and how to fetch the artifacts later", got, stderr.String())
	}
}

// The ledger's End carries the artifacts as JSON the brief names.
func TestLedgerArtifactsJSON(t *testing.T) {
	t.Parallel()
	a := ledgerArtifacts(&runner.ArtifactsResult{Files: 2, Bytes: 300, Skipped: 1, Expires: time.Date(2026, 12, 17, 10, 0, 0, 123456789, time.UTC)})
	b, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"files":2,"bytes":300,"skipped":1,"expires":"2026-12-17T10:00:00.123456789Z"}`; string(b) != want {
		t.Errorf("%s, want %s", b, want)
	}
	if ledgerArtifacts(nil) != nil {
		t.Error("no artifacts recorded as some")
	}
}

// Artifacts fetched into a working tree stay out of the next run's
// snapshot: they are another run's output, and may not be meant for the
// runner the next run goes to.
func TestFetchedArtifactsStayOutOfSnapshots(t *testing.T) {
	g := newRig(t)
	g.backend.setArtifacts(map[string]string{"out.txt": "hello\n"})
	dir := workRepo(t, map[string]string{"a.txt": "a\n"})
	t.Chdir(dir)
	g.writeLog(criLine("stdout", "F", "out"))
	g.exited(3)
	var stderr bytes.Buffer
	if code := g.client(runnerName).Run(context.Background(), RunRequest{Dir: dir, Job: testJob(), Self: os.Args[0]}, io.Discard, &stderr); code != 3 || !strings.Contains(stderr.String(), "are in") {
		t.Fatalf("exit %d, stderr %q; want 3 and a fetch", code, stderr.String())
	}
	sha, err := snapshot.Take(context.Background(), dir, "test")
	if err != nil {
		t.Fatal(err)
	}
	if files := testGit(t, dir, "ls-tree", "-r", "--name-only", sha); files != "a.txt" {
		t.Errorf("the next snapshot holds %q; want only a.txt", files)
	}
}

// A run ID that is not one is refused before anything is asked of the
// runner or made on the laptop.
func TestFetchRefusesABadRunID(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	runID := runLeavingArtifacts(t, g)
	dir := t.TempDir()
	c := g.client(runnerName)
	c.SetArtifactsDir(dir)
	for _, bad := range []string{runID + " ", "../" + runID, "", "r-xyz"} {
		if _, err := c.FetchArtifacts(context.Background(), bad); err == nil || !strings.Contains(err.Error(), "is not a run ID") {
			t.Errorf("%q: err %v; want it refused", bad, err)
		}
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Errorf("%s holds %v; want nothing", dir, entries)
	}
	if _, err := os.Stat(g.archivePath(runID)); err != nil {
		t.Errorf("the runner's archive: %v; want it kept", err)
	}
}

// An archive that fails to unpack on the laptop ends the transfer at once,
// rather than reading the rest of it.
func TestFetchStopsAtABadArchive(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	runID := runLeavingArtifacts(t, g)
	g.wrapRunnerCommands(func(cmds map[string]sshsrv.Handler) {
		serve := cmds["artifacts"]
		cmds["artifacts"] = func(ctx context.Context, s sshsrv.Session) error {
			var out bytes.Buffer
			if err := serve(ctx, capturedSession{s, &out}); err != nil {
				return err
			}
			b := out.Bytes()
			b[len(b)-1] ^= 1 // the header line's newline stays; the archive's last byte does not
			if _, err := s.Stdout().Write(b); err != nil {
				return err
			}
			<-ctx.Done() // a runner still sending
			return ctx.Err()
		}
	})
	dir := t.TempDir()
	c := g.client(runnerName)
	c.SetArtifactsDir(dir)
	done := make(chan error, 1)
	go func() {
		_, err := c.FetchArtifacts(context.Background(), runID)
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "artifacts") {
			t.Errorf("err %v; want the archive's failure", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the fetch went on reading after the archive failed")
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Errorf("%s holds %v; want nothing", dir, entries)
	}
}

// When the archive is gone by the time of the fetch, the client says what
// became of it, and does not offer a fetch that can't work.
func TestGoneAtFetchHasNoHint(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	runID := runLeavingArtifacts(t, g)
	c := g.client(runnerName)
	c.SetArtifactsDir(t.TempDir())
	if _, err := c.FetchArtifacts(context.Background(), runID); err != nil {
		t.Fatal(err)
	}
	c.SetArtifactsDir(t.TempDir())
	var stderr bytes.Buffer
	f := &follower{c: c, runID: runID, stderr: &stderr}
	a := &runner.ArtifactsResult{Files: 1, Bytes: 100, Expires: time.Now().Add(time.Hour)}
	if code := f.conclude(context.Background(), finalLine{State: runner.Exited, ExitCode: 3, Reason: "Error", Artifacts: a}); code != 3 {
		t.Errorf("exit %d, want 3", code)
	}
	if want := "allmyram: could not fetch run " + runID + "'s artifacts: fetched already at "; !strings.Contains(stderr.String(), want) || strings.Contains(stderr.String(), "fetch them until") {
		t.Errorf("stderr %q; want %q and no fetch hint", stderr.String(), want)
	}
}

// An allmyram-artifacts directory that is already there without a
// .gitignore (made by hand, or left by a fetch that failed to write one)
// gets one; another directory the user named is left as it is.
func TestDefaultArtifactsDirIsIgnoredWhenItIsThere(t *testing.T) {
	g := newRig(t)
	g.backend.setArtifacts(map[string]string{"out.txt": "hello\n"})
	dir := workRepo(t, map[string]string{"a.txt": "a\n"})
	t.Chdir(dir)
	if err := os.Mkdir(DefaultArtifactsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	g.writeLog(criLine("stdout", "F", "out"))
	g.exited(3)
	var stderr bytes.Buffer
	if code := g.client(runnerName).Run(context.Background(), RunRequest{Dir: dir, Job: testJob(), Self: os.Args[0]}, io.Discard, &stderr); code != 3 || !strings.Contains(stderr.String(), "are in") {
		t.Fatalf("exit %d, stderr %q; want 3 and a fetch", code, stderr.String())
	}
	sha, err := snapshot.Take(context.Background(), dir, "test")
	if err != nil {
		t.Fatal(err)
	}
	if files := testGit(t, dir, "ls-tree", "-r", "--name-only", sha); files != "a.txt" {
		t.Errorf("the next snapshot holds %q; want only a.txt", files)
	}

	mine := t.TempDir()
	c := g.client(runnerName)
	c.SetArtifactsDir(mine)
	runID := runLeavingArtifacts(t, g)
	if _, err := c.FetchArtifacts(context.Background(), runID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(mine, ".gitignore")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a .gitignore in the directory the user named (%v); want none", err)
	}
}

// A user's own .gitignore in allmyram-artifacts is kept as it is.
func TestMakeArtifactsDirKeepsAGitignore(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), DefaultArtifactsDir)
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".gitignore"), []byte("mine\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := makeArtifactsDir(dir); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, filepath.Join(dir, ".gitignore")); got != "mine\n" {
		t.Errorf(".gitignore = %q; want it kept", got)
	}
}

// Fetched artifacts are the submitter's alone: their directory is
// readable by its owner only, whatever the directory it is in allows.
func TestFetchedArtifactsAreTheOwnersOnly(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	runID := runLeavingArtifacts(t, g)
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	c := g.client(runnerName)
	c.SetArtifactsDir(dir)
	got, err := c.FetchArtifacts(context.Background(), runID)
	if err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(got.Path)
	if err != nil {
		t.Fatal(err)
	}
	if perm := fi.Mode().Perm(); perm != 0o700 {
		t.Errorf("%s has mode %v; want 0700", got.Path, perm)
	}
}

// submittedSnapshot is the snapshot the rig's last submit sent.
func (g *rig) submittedSnapshot() string {
	g.t.Helper()
	lines, _ := g.readLedger()
	for i := len(lines) - 1; i >= 0; i-- {
		if lines[i].Submit != nil {
			return lines[i].Submit.Snapshot
		}
	}
	g.t.Fatal("no submit in the ledger")
	return ""
}

func TestRunRefusesPrivateKeyInSnapshotHistory(t *testing.T) {
	for _, name := range []string{"client", "tailcat"} {
		t.Run(name, func(t *testing.T) {
			g := newRig(t)
			c := g.client(runnerName)
			path := c.keyPath
			if name == "tailcat" {
				path = c.tailcatKey
			}
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			dir := workRepo(t, map[string]string{"old-key": string(data), "safe": "hello"})
			testGit(t, dir, "rm", "old-key")
			testGit(t, dir, "-c", "user.name=T", "-c", "user.email=t@example.com", "commit", "-qm", "remove key")
			g.writeLog(criLine("stdout", "F", "out"))
			g.exited(0)
			var stderr bytes.Buffer
			code := c.Run(t.Context(), RunRequest{Dir: dir, Job: testJob(), Self: os.Args[0]}, io.Discard, &stderr)
			if code != ExitFailed || !strings.Contains(stderr.String(), "private key in snapshot history") {
				t.Fatalf("run returned %d: %s", code, stderr.String())
			}
		})
	}
}

func TestSnapshotLeavesOutLaptopSecrets(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	dir := workRepo(t, map[string]string{"a.txt": "a\n"})
	g.configPath = g.writeClientConfig(dir, nil)
	for i := range 2 {
		if i == 1 {
			d, err := laptopdir.Open(g.configPath)
			if err != nil {
				t.Fatal(err)
			}
			if err := d.UpdateConfig(func(cfg *laptopdir.Config) error {
				cfg.ClientKey = filepath.Join(dir, "custom-client")
				cfg.TailcatKey = filepath.Join(dir, "custom-tailcat")
				if err := os.Rename(d.File(laptopdir.ClientKeyFile), cfg.ClientKey); err != nil {
					return err
				}
				return os.Rename(d.File(laptopdir.TailcatKeyFile), cfg.TailcatKey)
			}); err != nil {
				t.Fatal(err)
			}
			// Staging writes both blobs locally, but the excluded files are
			// unreachable from the snapshot and must not block submission.
			testGit(t, dir, "add", "--", "custom-client", "custom-tailcat")
		}
		if err := os.WriteFile(filepath.Join(dir, "untracked.txt"), []byte{byte(i)}, 0600); err != nil {
			t.Fatal(err)
		}
		g.writeLog(criLine("stdout", "F", "out"))
		g.exited(0)
		c := g.client(runnerName)
		var stderr bytes.Buffer
		if code := c.Run(t.Context(), RunRequest{Dir: dir, Job: testJob(), Self: os.Args[0]}, io.Discard, &stderr); code != 0 {
			t.Fatalf("run %d: %s", i, stderr.String())
		}
		if _, err := os.Stat(c.dir.File("artifact-keys.json")); err != nil {
			t.Fatal(err)
		}
		if names := testGit(t, dir, "ls-tree", "-r", "--name-only", g.submittedSnapshot()); names != "a.txt\nuntracked.txt" {
			t.Errorf("run %d snapshot contains %q", i, names)
		}
	}
}

// A run leaves the artifacts directory out of its snapshot, even one the
// user named, holds no .gitignore and tracks files in.
func TestRunLeavesTheArtifactsDirOutOfTheSnapshot(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	dir := workRepo(t, map[string]string{"a.txt": "a\n", "fetched/tracked.txt": "t\n"})
	if err := os.WriteFile(filepath.Join(dir, "fetched", "untracked.txt"), []byte("u\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	g.writeLog(criLine("stdout", "F", "out"))
	g.exited(3)
	c := g.client(runnerName)
	c.SetArtifactsDir(filepath.Join(dir, "fetched"))
	var stderr bytes.Buffer
	if code := c.Run(context.Background(), RunRequest{Dir: dir, Job: testJob(), Self: os.Args[0]}, io.Discard, &stderr); code != 3 {
		t.Fatalf("exit %d, stderr %q; want 3", code, stderr.String())
	}
	if files := testGit(t, dir, "ls-tree", "-r", "--name-only", g.submittedSnapshot()); files != "a.txt" {
		t.Errorf("the snapshot holds %q; want only a.txt", files)
	}
}

// The default artifacts directory is the current directory's
// allmyram-artifacts, and is left out when that is in the tree.
func TestRunLeavesTheDefaultArtifactsDirOut(t *testing.T) {
	g := newRig(t)
	dir := workRepo(t, map[string]string{"a.txt": "a\n", "sub/b.txt": "b\n", "sub/" + DefaultArtifactsDir + "/tracked.txt": "t\n"})
	t.Chdir(filepath.Join(dir, "sub"))
	g.writeLog(criLine("stdout", "F", "out"))
	g.exited(3)
	var stderr bytes.Buffer
	if code := g.client(runnerName).Run(context.Background(), RunRequest{Dir: filepath.Join(dir, "sub"), Job: testJob(), Self: os.Args[0]}, io.Discard, &stderr); code != 3 {
		t.Fatalf("exit %d, stderr %q; want 3", code, stderr.String())
	}
	if files := testGit(t, dir, "ls-tree", "-r", "--name-only", g.submittedSnapshot()); files != "a.txt\nsub/b.txt" {
		t.Errorf("the snapshot holds %q; want a.txt and sub/b.txt", files)
	}
}

// `allmyram artifacts` fetches a run's artifacts later: exit 0 and where
// they are; then, with the archive fetched, 1 and what became of it.
func TestArtifactsCommandFetches(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	runID := runLeavingArtifacts(t, g)
	dir := t.TempDir()
	c := g.client(runnerName)
	c.SetArtifactsDir(dir)
	var stdout, stderr bytes.Buffer
	if code := c.Artifacts(context.Background(), runID, &stdout, &stderr); code != 0 || stderr.Len() != 0 {
		t.Fatalf("exit %d, stderr %q; want 0 and nothing", code, stderr.String())
	}
	dst := filepath.Join(dir, runID)
	if want := "run " + runID + "'s artifacts (1 files, 6 B) are in " + dst + "\n"; stdout.String() != want {
		t.Errorf("stdout %q, want %q", stdout.String(), want)
	}
	if out := readFile(t, filepath.Join(dst, "out.txt")); out != "hello\n" {
		t.Errorf("out.txt = %q", out)
	}

	stdout.Reset()
	c.SetArtifactsDir(t.TempDir())
	code := c.Artifacts(context.Background(), runID, &stdout, &stderr)
	want := "allmyram artifacts: could not fetch run " + runID + "'s artifacts: fetched already at "
	if code != 1 || stdout.Len() != 0 || !strings.HasPrefix(stderr.String(), want) {
		t.Errorf("again: exit %d, stdout %q, stderr %q; want 1 and %q", code, stdout.String(), stderr.String(), want)
	}
}

// A run with none, and a run whose entries were partly left out.
func TestArtifactsCommandSaysWhatThereIs(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	dir := workRepo(t, map[string]string{"a.txt": "a\n"})
	g.writeLog(criLine("stdout", "F", "out"))
	g.exited(0)
	c := g.client(runnerName)
	if code := c.Run(context.Background(), RunRequest{Dir: dir, Job: testJob(), Self: os.Args[0]}, io.Discard, io.Discard); code != 0 {
		t.Fatalf("exit %d", code)
	}
	runID := g.backend.runIDs()[0]
	c.SetArtifactsDir(t.TempDir())
	var stdout, stderr bytes.Buffer
	code := c.Artifacts(context.Background(), runID, &stdout, &stderr)
	want := "allmyram artifacts: runner \"" + runnerName + "\" holds no artifacts of run " + runID + " for this laptop\n"
	if code != 1 || stdout.Len() != 0 || stderr.String() != want {
		t.Errorf("none: exit %d, stdout %q, stderr %q; want 1 and %q", code, stdout.String(), stderr.String(), want)
	}

	g.backend.mu.Lock()
	g.backend.artifactsSkipped = 2
	g.backend.mu.Unlock()
	runID = runLeavingArtifacts(t, g)
	stdout.Reset()
	stderr.Reset()
	if code := c.Artifacts(context.Background(), runID, &stdout, &stderr); code != 0 || !strings.Contains(stdout.String(), "are in") {
		t.Fatalf("exit %d, stdout %q, stderr %q; want 0 and a fetch", code, stdout.String(), stderr.String())
	}
	if want := "allmyram artifacts: 2 entries were left out (links, special files or unreadable)\n"; stderr.String() != want {
		t.Errorf("stderr %q, want %q", stderr.String(), want)
	}
}

// An allmyram-artifacts that is a symlink is the user's own arrangement:
// no .gitignore is written through it into wherever it leads.
func TestMakeArtifactsDirWritesNoGitignoreThroughASymlink(t *testing.T) {
	t.Parallel()
	target := t.TempDir()
	link := filepath.Join(t.TempDir(), DefaultArtifactsDir)
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if err := makeArtifactsDir(link); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(target, ".gitignore")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a .gitignore where the link leads (%v); want none", err)
	}
}
