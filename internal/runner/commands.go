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
//	git-receive-pack REPO                  receives a snapshot into the repo keyed REPO
func (r *Runner) Commands() map[string]sshsrv.Handler {
	return map[string]sshsrv.Handler{
		"submit":           r.cmdSubmit,
		"attach":           r.cmdAttach,
		"status":           r.cmdStatus,
		"cancel":           r.cmdCancel,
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
	Detail   string `json:"detail,omitempty"` // why a StartFailed run did not start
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
	return json.NewEncoder(s.Stdout()).Encode(statusLine{
		RunID: rec.RunID, State: rec.State, ExitCode: rec.ExitCode, Reason: rec.Reason,
		Detail: rec.FailureDetail, WaitingFor: rec.WaitingFor, Created: rec.Created, Finished: rec.Finished,
		TeardownPending: rec.TeardownPending, Pads: rec.PadResults, Usage: usage,
	})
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

// finalLine ends attach's output.
type finalLine struct {
	State    State  `json:"state"`
	ExitCode int    `json:"exit_code"`
	Reason   string `json:"reason"`
	Detail   string `json:"detail,omitempty"` // why a StartFailed run did not start
	// OutputTruncated reports that the output ended mid-line, as when the job
	// was stopped mid-write; the unterminated piece was not delivered.
	OutputTruncated bool `json:"output_truncated"`
	// OutputMayBeIncomplete reports that the run's sandbox could not be torn
	// down within outputWait, so it may have written more than was sent.
	OutputMayBeIncomplete bool `json:"output_may_be_incomplete,omitempty"`
	// Pads says what became of the run's pads. PadsPending reports that
	// they were not published within padResultWait, so Pads is missing.
	Pads        []PadResult `json:"pads,omitempty"`
	PadsPending bool        `json:"pads_pending,omitempty"`
	// Usage is what the run used, as in statusLine.
	Usage *RunUsage `json:"usage,omitempty"`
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

// waitForPadResults returns the run's record once its pads are published, or
// as it stands after padResultWait.
func (r *Runner) waitForPadResults(ctx context.Context, rec Record) (Record, error) {
	if active(rec.State) || !rec.TeardownPending || !publishesPads(rec) {
		return rec, nil
	}
	deadline := time.NewTimer(r.padResultWait)
	defer deadline.Stop()
	tick := time.NewTicker(r.poll)
	defer tick.Stop()
	for rec.TeardownPending {
		select {
		case <-ctx.Done():
			return rec, ctx.Err()
		case <-deadline.C:
			return rec, nil
		case <-tick.C:
		}
		var err error
		if rec, err = r.getRun(rec.RunID); err != nil {
			return rec, err
		}
	}
	return rec, nil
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

	if rec.LogPath != "" {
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
	if rec, err = r.waitForPadResults(ctx, rec); err != nil {
		return err
	}
	return json.NewEncoder(s.Stdout()).Encode(finalLine{
		State: rec.State, ExitCode: rec.ExitCode, Reason: rec.Reason, Detail: rec.FailureDetail,
		OutputTruncated: truncated, OutputMayBeIncomplete: mayBeIncomplete,
		Pads: rec.PadResults, PadsPending: rec.TeardownPending && publishesPads(rec), Usage: rec.Usage,
	})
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
	switch {
	case active(rec.State):
		return true, false
	case !rec.TeardownPending || ownExit(rec):
		return false, false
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
