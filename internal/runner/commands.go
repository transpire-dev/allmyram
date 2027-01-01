// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"

	"allmyram.org/internal/crilog"
	"allmyram.org/internal/sshsrv"
	"allmyram.org/internal/version"
)

// maxSubmitBytes bounds a submit request read from a client.
const maxSubmitBytes = 1 << 20

// Commands returns the SSH commands the runner serves:
//
//	submit                                 SubmitRequest JSON on stdin; prints {"run_id": ...}
//	attach RUN [STDOUT_OFFSET STDERR_OFFSET]  output frames as JSON lines, then the final status
//	status RUN                             the run's state as JSON
//	cancel RUN                             stops the run
//	artifacts RUN                          an ArtifactsHeader line, then, when available, exactly Bytes bytes of the encrypted archive
//	artifacts-done RUN                     confirms a fetch: the archive is deleted
//	forward RUN PORT                       a byte stream to a port the run serves, after a line "ok"; exits 75 while it is not ready
//	git-receive-pack REPO                  receives a snapshot into the repo keyed REPO
func (r *Runner) Commands() map[string]sshsrv.Handler {
	return map[string]sshsrv.Handler{
		"submit":           r.cmdSubmit,
		"attach":           r.cmdAttach,
		"status":           r.cmdStatus,
		"cancel":           r.cmdCancel,
		"artifacts":        r.cmdArtifacts,
		"artifacts-done":   r.cmdArtifactsDone,
		"forward":          r.cmdForward,
		"git-receive-pack": r.cmdReceivePack,
	}
}

func (r *Runner) cmdSubmit(ctx context.Context, s sshsrv.Session) error {
	if len(s.Args()) != 0 {
		return errors.New("usage: submit (with the request as JSON on stdin)")
	}
	var req SubmitRequest
	dec := json.NewDecoder(io.LimitReader(s.Stdin(), maxSubmitBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		return fmt.Errorf("submit: %w", version.CantRead("the request", err))
	}
	req.ClientKey = s.ClientKey()
	id, err := r.Submit(ctx, req)
	if err != nil {
		r.log.Info("submit refused", "client", s.KeyID(), "run_id", id, "err", err)
		return err
	}
	r.log.Info("submitted", "client", s.KeyID(), "run_id", id)
	return json.NewEncoder(s.Stdout()).Encode(struct {
		RunID string `json:"run_id"`
	}{id})
}

// statusLine is what `status` prints.
type statusLine struct {
	RunID    string `json:"run_id"`
	State    State  `json:"state"`
	ExitCode int    `json:"exit_code"`
	Reason   string `json:"reason"`
	Detail   string `json:"detail,omitempty"` // why a StartFailed run did not start, or an Idle one was stopped
	// WaitingFor lists the services whose health a WaitingForServices run
	// still waits on.
	WaitingFor []string  `json:"waiting_for,omitempty"`
	Created    time.Time `json:"created"`
	Finished   time.Time `json:"finished,omitzero"`
	// TeardownPending: the run has ended, but its sandbox is not stopped yet.
	TeardownPending bool `json:"teardown_pending,omitempty"`
	// Pads says what became of the run's pads, once it is stopped.
	Pads []PadResult `json:"pads,omitempty"`
	// Usage is what the run used: so far for a run that is going, in all for
	// one that has ended. It is absent for a run nothing was measured for, as
	// one an older runner finished, or one this runner has not yet sampled.
	Usage *RunUsage `json:"usage,omitempty"`
	// Artifacts is what became of the run's artifacts, for the session of
	// the laptop that submitted it alone.
	Artifacts *ArtifactsResult `json:"artifacts,omitempty"`
	// Serve is the ports a serving run serves and its idle length.
	Serve *Serve `json:"serve,omitempty"`
	// IdleStopAt is when a serving run stops if nothing uses a forward
	// before then.
	IdleStopAt *time.Time `json:"idle_stop_at,omitempty"`
}

func (r *Runner) cmdStatus(ctx context.Context, s sshsrv.Session) error {
	if len(s.Args()) != 1 {
		return errors.New("usage: status RUN")
	}
	rec, err := r.getRun(s.Args()[0])
	if err != nil {
		return err
	}
	usage := rec.Usage
	if usage == nil && rec.State != Exited && rec.State != Stopped {
		// A run still going has no record of its use yet: show the figures so far.
		usage = r.usage.report(rec.RunID)
	}
	line := statusLine{
		RunID: rec.RunID, State: rec.State, ExitCode: rec.ExitCode, Reason: rec.Reason,
		Detail: rec.FailureDetail, WaitingFor: rec.WaitingFor, Created: rec.Created, Finished: rec.Finished,
		TeardownPending: rec.TeardownPending, Pads: rec.PadResults, Usage: usage,
		Serve: rec.Serve,
	}
	if active(rec.State) {
		if stopAt := r.idleStopAt(rec.RunID); !stopAt.IsZero() {
			// Told by the clock as it reads now: it may have been set since
			// the idle clock started, which what is left does not depend on.
			now := r.now()
			at := now.Add(stopAt.Sub(now)).UTC()
			line.IdleStopAt = &at
		}
	}
	if ownsRun(rec, s) {
		line.Artifacts = rec.Artifacts
	}
	return json.NewEncoder(s.Stdout()).Encode(line)
}

// ownsRun reports whether the session's client key submitted the run.
func ownsRun(rec Record, s sshsrv.Session) bool {
	k := s.ClientKey()
	return rec.ClientKeyID != "" && k != nil && rec.ClientKeyID == ssh.FingerprintSHA256(k)
}

// artifactsToCome reports whether the run may yet record what became of its
// artifacts: it holds a key to archive them to, it is going or its ending
// is under way, and that has not settled them yet. A run that left none
// records nothing, so its ending notes that in noArtifacts until the
// teardown is done.
//
// The note goes once the final end is written, so a record read before
// then may find it gone: when there is none, the record is read again
// after looking, and the answer, and the record returned, are from that
// read. A record that cannot be read again leaves the one given.
func (r *Runner) artifactsToCome(rec Record) (Record, bool) {
	toCome := func(rec Record) bool {
		return rec.ArtifactRecipient != "" && rec.Reason != "StartFailed" && rec.Artifacts == nil &&
			(active(rec.State) || rec.TeardownPending)
	}
	if _, none := r.noArtifacts.Load(rec.RunID); none || !toCome(rec) {
		return rec, false
	}
	if cur, err := r.store.Get(rec.RunID); err == nil {
		rec = cur
	}
	return rec, toCome(rec)
}

func (r *Runner) cmdCancel(ctx context.Context, s sshsrv.Session) error {
	if len(s.Args()) != 1 {
		return errors.New("usage: cancel RUN")
	}
	if err := r.Cancel(ctx, s.Args()[0]); err != nil {
		return err
	}
	r.log.Info("cancelled", "client", s.KeyID(), "run_id", s.Args()[0])
	return nil
}

// cmdArtifacts serves a run's artifacts archive to the laptop that submitted
// the run: an ArtifactsHeader line, then, when it is available, exactly
// Bytes bytes of ciphertext. Any other key gets the header of a run with
// none, so the answer tells it nothing. Only an archive the record says is
// available is served: a file in the store with no recorded success is
// never read.
func (r *Runner) cmdArtifacts(ctx context.Context, s sshsrv.Session) error {
	if len(s.Args()) != 1 {
		return errors.New("usage: artifacts RUN")
	}
	rec, err := r.getRun(s.Args()[0])
	if err != nil {
		return err
	}
	enc := json.NewEncoder(s.Stdout())
	if !ownsRun(rec, s) {
		return enc.Encode(ArtifactsHeader{})
	}
	// A record read as the run's ending settles its artifacts may be read
	// again (see artifactsToCome): every answer below is from that one.
	rec, toCome := r.artifactsToCome(rec)
	if !rec.Artifacts.Available() {
		return enc.Encode(artifactsHeader(rec, toCome))
	}
	// One past its expiry that the sweep has yet to reach is not served.
	if now := time.Now(); !now.Before(rec.Artifacts.Expires) {
		if _, err := r.expireArchive(rec.RunID, now); err != nil {
			return fmt.Errorf("could not read run %s's artifacts (details in the runner's log)", rec.RunID)
		}
		if rec, err = r.getRun(rec.RunID); err != nil {
			return err
		}
		return enc.Encode(artifactsHeader(rec, false))
	}
	f, err := os.Open(r.artifactPath(rec.RunID))
	if errors.Is(err, fs.ErrNotExist) {
		return enc.Encode(artifactsHeader(r.artifactsMissing(rec.RunID), false))
	}
	var fi os.FileInfo
	if err == nil {
		defer f.Close()
		fi, err = f.Stat()
	}
	if err != nil {
		r.log.Error("open the run's artifacts archive", "run_id", rec.RunID, "err", err)
		return fmt.Errorf("could not read run %s's artifacts (details in the runner's log)", rec.RunID)
	}
	a := rec.Artifacts
	h := ArtifactsHeader{Available: true, Bytes: fi.Size(), Files: a.Files, Skipped: a.Skipped, Expires: a.Expires}
	if err := enc.Encode(h); err != nil {
		return err
	}
	// A file removed meanwhile (on expiry, say) is still read whole
	// through f.
	if _, err := io.CopyN(s.Stdout(), f, h.Bytes); err != nil {
		r.log.Error("send the run's artifacts", "client", s.KeyID(), "run_id", rec.RunID, "err", err)
		return fmt.Errorf("could not send run %s's artifacts (details in the runner's log)", rec.RunID)
	}
	r.log.Info("artifacts sent", "client", s.KeyID(), "run_id", rec.RunID, "bytes", h.Bytes)
	return nil
}

// artifactsHeader is the header of a fetch of a run whose archive is not
// available: why, or, when it records nothing yet, whether it is still to
// come, as artifactsToCome said of the same record.
func artifactsHeader(rec Record, toCome bool) ArtifactsHeader {
	if a := rec.Artifacts; a != nil {
		if a.Gone != "" {
			return ArtifactsHeader{Gone: a.Gone, GoneAt: a.GoneAt}
		}
		return ArtifactsHeader{NotKept: a.NotKept, Skipped: a.Skipped}
	}
	return ArtifactsHeader{Pending: toCome}
}

// artifactsMissing records that the run's archive, which its record says is
// available, is not in the store, and returns the record as it then stands.
func (r *Runner) artifactsMissing(runID string) Record {
	var rec Record
	recorded, err := r.update(runID, func(cur *Record) bool {
		defer func() { rec = *cur }()
		if !cur.Artifacts.Available() {
			return false
		}
		a := *cur.Artifacts
		a.Gone, a.GoneAt = GoneMissing, time.Now().UTC()
		cur.Artifacts = &a
		return true
	})
	// One no longer available went another way (an expiry, say) between
	// reading the record and opening the file: nothing is missing.
	if recorded {
		r.log.Error("the run's artifacts archive missing from the store", "run_id", runID)
	}
	if err != nil {
		r.log.Error("record the run's artifacts missing", "run_id", runID, "err", err)
		rec.Artifacts = &ArtifactsResult{Gone: GoneMissing, GoneAt: time.Now().UTC()}
	}
	return rec
}

// cmdArtifactsDone confirms a fetch by the laptop that submitted the run:
// the record says the archive was fetched, and then it is deleted. From
// anyone else, or for a run with no archive available, it changes nothing,
// and succeeds all the same.
func (r *Runner) cmdArtifactsDone(ctx context.Context, s sshsrv.Session) error {
	if len(s.Args()) != 1 {
		return errors.New("usage: artifacts-done RUN")
	}
	rec, err := r.getRun(s.Args()[0])
	if err != nil {
		return err
	}
	if !ownsRun(rec, s) {
		return nil
	}
	fetched, err := r.dropArchiveNow(rec.RunID, GoneFetched)
	if err != nil {
		r.log.Error("record the run's artifacts fetched", "run_id", rec.RunID, "err", err)
		return fmt.Errorf("could not record that run %s's artifacts were fetched (details in the runner's log)", rec.RunID)
	}
	if !fetched {
		return nil
	}
	r.log.Info("artifacts fetched", "client", s.KeyID(), "run_id", rec.RunID)
	return nil
}

// finalLine ends attach's output.
type finalLine struct {
	State    State  `json:"state"`
	ExitCode int    `json:"exit_code"`
	Reason   string `json:"reason"`
	Detail   string `json:"detail,omitempty"` // why a StartFailed run did not start, or an Idle one was stopped
	// OutputTruncated reports that the output ended mid-line, as when the job
	// was stopped mid-write; the unterminated piece was not delivered.
	OutputTruncated bool `json:"output_truncated"`
	// OutputMayBeIncomplete reports that the run's sandbox could not be torn
	// down within outputWait, so it may have written more than was sent.
	OutputMayBeIncomplete bool `json:"output_may_be_incomplete,omitempty"`
	// OutputRemoved reports that the runner deleted the run's output to
	// free disk space (see freeLogsForFloor), so none was sent.
	OutputRemoved bool `json:"output_removed,omitempty"`
	// Pads says what became of the run's pads. PadsPending reports that
	// they were not published within padResultWait, so Pads is missing.
	Pads        []PadResult `json:"pads,omitempty"`
	PadsPending bool        `json:"pads_pending,omitempty"`
	// Usage is what the run used, as in statusLine.
	Usage *RunUsage `json:"usage,omitempty"`
	// Artifacts is what became of the run's artifacts, for the session of
	// the laptop that submitted it alone. ArtifactsPending reports that
	// they were not settled within artifactsWait, so Artifacts is missing.
	Artifacts        *ArtifactsResult `json:"artifacts,omitempty"`
	ArtifactsPending bool             `json:"artifacts_pending,omitempty"`
}

// ArtifactsHeader is the first line of `artifacts`. To anyone but the
// submitter, and for a run with no artifacts, it is exactly {"available":false}.
type ArtifactsHeader struct {
	Available bool      `json:"available"`
	Bytes     int64     `json:"bytes,omitempty"`
	Files     int       `json:"files,omitempty"`
	Skipped   int       `json:"skipped,omitempty"`
	Expires   time.Time `json:"expires,omitzero"`
	Pending   bool      `json:"pending,omitempty"` // the run's teardown, and so its archive, is not done yet
	NotKept   string    `json:"not_kept,omitempty"`
	Gone      string    `json:"gone,omitempty"`
	GoneAt    time.Time `json:"gone_at,omitzero"`
}

// defaultPadResultWait is how long attach waits for a run's pads to be
// published once its output is read.
const defaultPadResultWait = 30 * time.Second

// publishesPads reports whether the run's outcome publishes a pad of its job.
// Whether its job started is known once its Stop has worked; until then it
// may have.
func publishesPads(rec Record) bool {
	if !publishes(rec.State, rec.Reason, rec.TeardownPending || rec.JobStarted) {
		return false
	}
	for _, p := range rec.Job.Pads {
		if !p.ReadOnly {
			return true
		}
	}
	return false
}

// waitForTeardownResults returns the run's record once what its teardown
// settles for the session has been recorded: its pads' results, waited for
// up to padResultWait, and, for the laptop that submitted it, its
// artifacts, waited for up to artifactsWait. After the longer of the two
// it returns the record as it stands. A run that is not native is archived
// only once its Stop has worked, so once a Stop has failed its artifacts
// are not waited for.
func (r *Runner) waitForTeardownResults(ctx context.Context, rec Record, owner bool) (Record, error) {
	if active(rec.State) {
		return rec, nil
	}
	// What is awaited can shrink (a Stop fails), so the deadline is
	// worked out again on each look, from one look at the artifacts.
	// Artifacts settled while waiting for them (on any look), whether
	// recorded or found to be none, keep their deadline for the pads
	// published after them.
	start := time.Now()
	awaitedArchive := false
	tick := time.NewTicker(r.poll)
	defer tick.Stop()
	for {
		if !rec.TeardownPending {
			return rec, nil
		}
		var toCome bool
		rec, toCome = r.artifactsToCome(rec)
		_, stopFailed := r.stopFailed.Load(rec.RunID)
		archive := owner && toCome && !stopFailed
		pads := rec.TeardownPending && publishesPads(rec)
		if !pads && !archive {
			return rec, nil
		}
		awaitedArchive = awaitedArchive || archive
		var wait time.Duration
		if pads {
			wait = r.padResultWait
		}
		if archive || (awaitedArchive && !toCome) {
			wait = max(wait, r.artifactsWait)
		}
		if time.Since(start) >= wait {
			return rec, nil
		}
		select {
		case <-ctx.Done():
			return rec, ctx.Err()
		case <-tick.C:
		}
		var err error
		if rec, err = r.getRun(rec.RunID); err != nil {
			return rec, err
		}
	}
}

// cmdAttach streams a run's output from the given offsets, following it until
// the run ends, then prints the final status.
func (r *Runner) cmdAttach(ctx context.Context, s sshsrv.Session) error {
	args := s.Args()
	if len(args) != 1 && len(args) != 3 {
		return errors.New("usage: attach RUN [STDOUT_OFFSET STDERR_OFFSET]")
	}
	from := map[string]int64{}
	if len(args) == 3 {
		for i, stream := range []string{"stdout", "stderr"} {
			n, err := strconv.ParseInt(args[1+i], 10, 64)
			if err != nil || n < 0 {
				return fmt.Errorf("attach: %s offset %q must be a non-negative integer", stream, args[1+i])
			}
			from[stream] = n
		}
	}
	runID := args[0]
	rec, err := r.getRun(runID)
	if err != nil {
		return err
	}
	// The log path is known once the monitor has seen the sandbox, or once
	// the run's ending has asked the warden for it (see learnLogPath), which
	// is before its teardown is done.
	truncated, mayBeIncomplete := false, false
	for rec.LogPath == "" {
		more, incomplete := r.outputMayGrow(rec)
		if r.testHookAttachFollow != nil {
			r.testHookAttachFollow(rec)
		}
		if !more {
			mayBeIncomplete = incomplete
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(r.poll):
		}
		if rec, err = r.getRun(runID); err != nil {
			return err
		}
	}

	outputRemoved := !rec.LogsRemoved.IsZero()
	if rec.LogPath != "" && !outputRemoved {
		enc := json.NewEncoder(s.Stdout())
		follow := func() bool {
			cur, err := r.store.Get(runID)
			if err != nil {
				return false
			}
			more, incomplete := r.outputMayGrow(cur)
			mayBeIncomplete = incomplete
			if r.testHookAttachFollow != nil {
				r.testHookAttachFollow(cur)
			}
			return more
		}
		err := crilog.ReadFrames(ctx, rec.LogPath, from, follow, func(f crilog.Frame) error { return enc.Encode(f) })
		switch {
		case errors.Is(err, crilog.ErrTruncatedFinalLine):
			truncated = true
		case ctx.Err() != nil:
			return ctx.Err()
		case errors.Is(err, fs.ErrNotExist):
			r.log.Error("run output missing", "run_id", runID, "err", err)
			return fmt.Errorf("run %s's output is no longer on this runner", runID)
		case err != nil:
			r.log.Error("read run output", "run_id", runID, "err", err)
			return fmt.Errorf("could not read run %s's output (details in the runner's log)", runID)
		}
	}
	if rec, err = r.getRun(runID); err != nil {
		return err
	}
	owner := ownsRun(rec, s)
	if rec, err = r.waitForTeardownResults(ctx, rec, owner); err != nil {
		return err
	}
	var artifactsPending bool
	if owner {
		// The record it answers from may be newer: the whole line is.
		rec, artifactsPending = r.artifactsToCome(rec)
	}
	line := finalLine{
		State: rec.State, ExitCode: rec.ExitCode, Reason: rec.Reason, Detail: rec.FailureDetail,
		OutputTruncated: truncated, OutputMayBeIncomplete: mayBeIncomplete, OutputRemoved: outputRemoved,
		Pads: rec.PadResults, PadsPending: rec.TeardownPending && publishesPads(rec), Usage: rec.Usage,
	}
	if owner {
		line.Artifacts, line.ArtifactsPending = rec.Artifacts, artifactsPending
	}
	return json.NewEncoder(s.Stdout()).Encode(line)
}

// outputMayGrow reports whether a run's log may still grow, so attach keeps
// reading it. The outcome is recorded before the sandbox is stopped, and a
// job stopped by the runner (time limit, cancel, restart) can write until
// its Stop has finished; a job that exited on its own wrote everything
// first. Whether a job started at all is known only from the Stop that
// clears TeardownPending (see Record.JobStarted), so until then any run
// but one that exited on its own may still be writing. If the Stop keeps
// failing, attach reads on for outputWait after the outcome and then gives
// up, saying the output may be incomplete.
func (r *Runner) outputMayGrow(rec Record) (more, mayBeIncomplete bool) {
	native, archiving := r.archiving.Load(rec.RunID)
	switch {
	case active(rec.State):
		return true, false
	case !rec.TeardownPending || ownExit(rec):
		return false, false
	case archiving:
		// A run's artifacts are archived once its sandbox is stopped, so
		// its output is all written; a native guest's, before its Stop,
		// while its job is being stopped, so it reads on until the archive
		// is done (within artifactsTimeout).
		return native.(bool), false
	case time.Since(rec.Finished) < r.outputWait:
		return true, false
	default:
		return false, true
	}
}

// ownExit reports whether the run's job exited on its own.
func ownExit(rec Record) bool {
	return rec.State == Exited && (rec.Reason == "Completed" || rec.Reason == "Error" || rec.Reason == "OOMKilled")
}

// cmdReceivePack runs git receive-pack on the bare repo for REPO, creating it
// on first use. Git sends `git-receive-pack '<repo key>'` for the remote URL
// allmyram:<repo key>.
func (r *Runner) cmdReceivePack(ctx context.Context, s sshsrv.Session) error {
	if len(s.Args()) != 1 || !shaPattern.MatchString(s.Args()[0]) {
		return fmt.Errorf("git-receive-pack: argument must be one repo key (a root commit SHA), got %q", s.Args())
	}
	key := s.Args()[0]
	path, err := r.ensureRepo(ctx, key)
	if err != nil {
		r.log.Error("create repo", "repo", key, "err", err)
		return fmt.Errorf("could not create repo %s", key)
	}
	// Runs started together from one working tree push the same snapshot to
	// the same ref. Git advertises the refs before it takes the ref's lock, so
	// two concurrent receive-packs both try to create it and the loser is
	// rejected with "reference already exists". One push at a time per repo
	// makes the later push see the ref and finish as up to date.
	// A push that gives up while it waits (its client went away) leaves the
	// queue without taking a turn.
	turn, _ := r.receives.LoadOrStore(key, make(chan struct{}, 1))
	select {
	case turn.(chan struct{}) <- struct{}{}:
		defer func() { <-turn.(chan struct{}) }()
	case <-ctx.Done():
		return ctx.Err()
	}
	cmd := exec.CommandContext(ctx, "git", "receive-pack", path)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = s.Stdin(), s.Stdout(), s.Stderr()
	if err := cmd.Run(); err != nil {
		r.log.Warn("receive-pack failed", "client", s.KeyID(), "repo", key, "err", err)
		return errors.New("git receive-pack failed")
	}
	r.log.Info("received snapshot", "client", s.KeyID(), "repo", key)
	return nil
}

// newRepoPrefix starts the name of a repo directory still being made.
const newRepoPrefix = ".new-"

// removeUnfinishedRepos deletes repos a crashed runner left half-made.
// Reconcile calls it before the runner serves any push; repoMu keeps it from
// removing the temp repo of an ensureRepo in flight should that ever change.
func (r *Runner) removeUnfinishedRepos() {
	r.repoMu.Lock()
	defer r.repoMu.Unlock()
	entries, err := os.ReadDir(r.cfg.RepoDir)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			r.log.Error("list repos", "err", err)
		}
		return
	}
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), newRepoPrefix) {
			continue
		}
		if err := os.RemoveAll(filepath.Join(r.cfg.RepoDir, e.Name())); err != nil {
			r.log.Error("remove unfinished repo", "dir", e.Name(), "err", err)
		}
	}
}

// ensureRepo returns the bare repo for key, creating it if it doesn't exist.
// A 64-character key is a SHA-256 repo's root, so its repo uses SHA-256 too.
func (r *Runner) ensureRepo(ctx context.Context, key string) (string, error) {
	path := r.repoPath(key)
	r.repoMu.Lock()
	defer r.repoMu.Unlock()
	if _, err := os.Stat(path); err == nil {
		return path, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	if err := os.MkdirAll(r.cfg.RepoDir, 0o700); err != nil {
		return "", err
	}
	// Made under a temporary name and renamed, so a crash never leaves a
	// half-made repo at the real path.
	// Reconcile removes the ones a crash leaves behind.
	tmp, err := os.MkdirTemp(r.cfg.RepoDir, newRepoPrefix+key+"-")
	if err != nil {
		return "", err
	}
	format := "sha1"
	if len(key) == 64 {
		format = "sha256"
	}
	// No template: the repo gets no hooks, sample or otherwise.
	if _, err := runGit(ctx, "init", "--quiet", "--bare", "--template=", "--object-format="+format, tmp); err != nil {
		os.RemoveAll(tmp)
		return "", err
	}
	// Pushed objects are checked before they are accepted, so a malformed
	// tree (duplicate names: a symlink and a directory both called x) is
	// refused at the door. untar refuses such trees too.
	for _, kv := range [][2]string{
		{"receive.fsckObjects", "true"},
		{"transfer.fsckObjects", "true"},
		{"receive.maxInputSize", strconv.FormatInt(r.cfg.MaxPushBytes, 10)},
	} {
		if _, err := runGit(ctx, "--git-dir="+tmp, "config", kv[0], kv[1]); err != nil {
			os.RemoveAll(tmp)
			return "", err
		}
	}
	if err := os.Rename(tmp, path); err != nil {
		os.RemoveAll(tmp)
		return "", err
	}
	return path, nil
}
