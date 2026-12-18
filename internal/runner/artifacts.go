// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package runner

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/google/renameio/v2"

	"allmyram.org/internal/artifacts"
	"allmyram.org/internal/warden"
	"allmyram.org/job"
)

// A run's artifacts are what its job wrote to $ALLMYRAM_ARTIFACTS. When the
// run ends the backend archives them, encrypted to the submitting laptop's
// client key, into the staging root as <runID>.artifacts.age; the runner
// moves that file into its artifacts store, <ArtifactsRoot>/<runID>.age, and
// records the result on the run. Only an archive the backend reported
// finished is moved: one left by a call that was cut off stays in staging,
// where removeStaged removes it.

// ArtifactsResult is what became of a run's artifacts; nil when it had none.
type ArtifactsResult struct {
	Files   int       `json:"files"`
	Bytes   int64     `json:"bytes"`             // the encrypted archive's size
	Skipped int       `json:"skipped,omitempty"` // entries left out
	Expires time.Time `json:"expires,omitzero"`
	NotKept string    `json:"not_kept,omitempty"` // why none were kept
	Gone    string    `json:"gone,omitempty"`     // GoneFetched, GoneExpired, GoneDisk, GoneRevoked, GoneMissing
	GoneAt  time.Time `json:"gone_at,omitzero"`
}

// Why an archive the runner kept is no longer there.
const (
	GoneFetched = "fetched"
	GoneExpired = "expired"
	GoneDisk    = "disk"
	GoneRevoked = "revoked"
	GoneMissing = "missing"
)

// Available reports whether the archive is on the runner to fetch.
func (a *ArtifactsResult) Available() bool {
	return a != nil && a.Files > 0 && a.NotKept == "" && a.Gone == ""
}

// The fixed reasons a run records when none of its artifacts were kept.
// The backend's own words can name the job's files, so they go only to the
// runner's log.
const (
	notKeptLostWithSandbox = "any artifacts were lost with the run's sandbox"
	notKeptArchiveFailed   = "could not archive the artifacts (details in the runner's log)"
	notKeptStoreFailed     = "could not store the artifacts (details in the runner's log)"
	notKeptRestarted       = "any artifacts were lost: the runner restarted before archiving them"
)

// notKeptOnlySkipped is the reason a run whose artifacts directory held
// only entries the archive leaves out records.
func notKeptOnlySkipped(n int) string {
	return fmt.Sprintf("%d entries were links, special files or unreadable; nothing was kept", n)
}

// defaultArtifactsTimeout bounds one Artifacts call, so a wedged warden or
// a hostile guest can't hold a run's ending open.
const defaultArtifactsTimeout = 10 * time.Minute

// defaultArtifactsWait is how long attach waits, once a run's output is
// read, for what became of its artifacts: one Artifacts call, which begins
// once the run's job is stopped, and the publishing of pads that follows.
// A client that gives up sooner would report artifacts still to come for
// an archive on its way.
const defaultArtifactsWait = defaultArtifactsTimeout + defaultPadResultWait

// keepFor is how long a run's archive is kept: 24 × its duration,
// clamped to [1 h, 168 h].
func keepFor(created, finished time.Time) time.Duration {
	const least, most = time.Hour, 168 * time.Hour
	// Clamped before multiplying, so that a record's wild times can't wrap
	// 24 × run around.
	switch run := finished.Sub(created); {
	case run <= 0:
		return least
	case run >= most/24:
		return most
	default:
		return max(24*run, least)
	}
}

// artifactPath is where the runner keeps a run's archive.
func (r *Runner) artifactPath(runID string) string {
	return filepath.Join(r.cfg.ArtifactsRoot, runID+".age")
}

// artifactsDir is where the runner stages a non-native run's artifacts
// directory, beside its workspace, for the warden to move into place.
func (r *Runner) artifactsDir(runID string) string {
	return filepath.Join(r.cfg.StagingRoot, runID+job.ArtifactsStagingSuffix)
}

// stagedArchive is where the run's backend leaves its archive.
func (r *Runner) stagedArchive(runID string, native bool) string {
	root := r.cfg.StagingRoot
	if native {
		root = r.nativeRoot()
	}
	return filepath.Join(root, runID+job.ArtifactsArchiveSuffix)
}

// stageArtifactsDir makes the run's artifacts directory in staging with
// the staging root's group and workspaceDirMode, as stagePads does a pad.
func (r *Runner) stageArtifactsDir(runID string) error {
	staging, err := os.Stat(r.cfg.StagingRoot)
	if err != nil {
		return err
	}
	dir := r.artifactsDir(runID)
	if err := os.Mkdir(dir, 0o700); err != nil {
		return err
	}
	_, err = restoreDirAccess(dir, staging.Sys().(*syscall.Stat_t).Gid)
	return err
}

// errArtifactsShutdown asks for the ending to be retried at the next
// start: the runner stopped while a run's artifacts were being archived.
var errArtifactsShutdown = errors.New("the runner is shutting down; the run's artifacts are archived at the next start")

// keepArtifacts asks the backend to archive the run's artifacts and
// stores the result in e, and on the record at once: from the moment the
// archive is in the store, a restart must find it recorded, as a second
// call would find nothing left to archive. It returns an error only when
// the runner is shutting down, so the ending is retried at the next start:
// a non-native run's directory stays in staging until then. A native run's
// guest goes at the Stop that follows, so for one the shutdown records
// them lost.
func (r *Runner) keepArtifacts(e *ending) error {
	if e.unstarted {
		// No job ran, so it wrote nothing. A Create the runner abandoned
		// may still have made a VM's directory, which a Discard removes.
		e.artifactsDone = true
		if !e.native {
			r.discardArtifacts(e.runID, false)
		}
		return nil
	}
	rec, err := r.store.Get(e.runID)
	if err != nil {
		// A record that is missing or malformed holds no key to archive to:
		// the run's artifacts go as a damaged run's do. One that can't be
		// read for another reason may be later, so a non-native ending is
		// tried again with its files left in staging; a native run's guest
		// goes at the Stop that follows either way.
		gone := errors.Is(err, fs.ErrNotExist) || errors.Is(err, errRecordDamaged)
		if !gone && !e.native {
			return fmt.Errorf("read run record: %w", err)
		}
		r.log.Error("read run record to archive its artifacts; discarding them", "run_id", e.runID, "err", err)
		e.artifactsDone = true
		r.discardArtifacts(e.runID, e.native)
		return nil
	}
	if rec.Artifacts != nil {
		e.artifactsDone = true // settled by an attempt before a restart
		return nil
	}
	if rec.ClientKey == "" {
		e.artifactsDone = true
		r.discardArtifacts(e.runID, e.native)
		return nil
	}
	if r.cfg.Backend == BackendWarden && !e.native {
		r.restoreArtifactsAccess(e.runID)
	}
	// The call ends with the runner, and with whoever drives the ending
	// (Reconcile, at start-up), whichever goes first.
	stopping := func() bool { return r.ctx.Err() != nil || (e.ctx != nil && e.ctx.Err() != nil) }
	if !stopping() {
		// While the call runs, the run's job is stopped (or, on a native
		// guest, being stopped) and only its ending's bookkeeping is left:
		// Cancel and attach tell that apart from a Stop that keeps failing.
		r.archiving.Store(e.runID, e.native)
		defer r.archiving.Delete(e.runID)
		ctx, cancel := context.WithTimeout(r.ctx, r.artifactsTimeout)
		unhook := func() bool { return false }
		if e.ctx != nil {
			unhook = context.AfterFunc(e.ctx, cancel)
		}
		resp, err := r.sandbox(e.native).Artifacts(ctx, warden.ArtifactsRequest{RunID: e.runID, Recipient: rec.ClientKey})
		unhook()
		cancel()
		// An answer that came, the backend's refusal included, is the
		// answer, even as the runner stops.
		var werr *warden.Error
		if err == nil || errors.As(err, &werr) || !stopping() {
			e.artifactsDone, e.artifacts = true, r.artifactsResult(e, rec, resp, err)
			r.recordArtifacts(e.runID, e.artifacts)
			return nil
		}
	}
	if e.native {
		e.artifactsDone, e.artifacts = true, &ArtifactsResult{NotKept: notKeptRestarted}
		return nil
	}
	return errArtifactsShutdown
}

// artifactsResult turns the backend's answer into what the run records,
// storing a finished archive. No call is retried: after a lost answer, a
// second call to a VM's warden finds the first one's archive and refuses.
//
// The backend's own words can name the job's files, so they go only to
// the local log; the log the sink also gets has the run and the fixed
// reason.
func (r *Runner) artifactsResult(e *ending, rec Record, resp warden.ArtifactsResponse, err error) *ArtifactsResult {
	var werr *warden.Error
	switch {
	case errors.As(err, &werr) && werr.Detail == warden.SandboxGoneDetail:
		r.localLog.Warn("artifacts: the backend's answer", "run_id", e.runID, "err", err)
		r.log.Warn("the run's artifacts were lost with its sandbox", "run_id", e.runID)
		return &ArtifactsResult{NotKept: notKeptLostWithSandbox}
	case err != nil:
		r.localLog.Error("artifacts: the backend's answer", "run_id", e.runID, "err", err)
		r.log.Error("could not archive the run's artifacts (the backend's answer is in the local log)", "run_id", e.runID)
		return &ArtifactsResult{NotKept: notKeptArchiveFailed}
	case resp.NotKept == artifacts.NotKeptTooLarge, resp.NotKept == artifacts.NotKeptJobNotStopped:
		return &ArtifactsResult{NotKept: resp.NotKept, Skipped: resp.Skipped}
	case resp.NotKept != "":
		r.localLog.Error("artifacts: the backend's answer", "run_id", e.runID, "not_kept", resp.NotKept)
		r.log.Error("the backend kept none of the run's artifacts, for a reason the runner does not know (in the local log)", "run_id", e.runID)
		return &ArtifactsResult{NotKept: notKeptArchiveFailed, Skipped: resp.Skipped}
	case resp.Files == 0 && resp.Skipped > 0:
		return &ArtifactsResult{NotKept: notKeptOnlySkipped(resp.Skipped), Skipped: resp.Skipped}
	case resp.Files == 0:
		return nil
	}
	dst := r.artifactPath(e.runID)
	err = moveArchive(os.Rename, r.stagedArchive(e.runID, e.native), dst)
	var fi os.FileInfo
	if err == nil {
		fi, err = os.Stat(dst)
	}
	if err != nil {
		r.log.Error("could not store the run's artifacts", "run_id", e.runID, "err", err)
		return &ArtifactsResult{NotKept: notKeptStoreFailed, Skipped: resp.Skipped}
	}
	r.log.Info("kept the run's artifacts", "run_id", e.runID, "files", resp.Files, "bytes", fi.Size())
	if resp.Skipped > 0 {
		r.localLog.Info("artifacts: entries left out of the archive", "run_id", e.runID, "skipped", resp.Skipped)
	}
	// A run whose end could not be written yet ends now, as far as the
	// record will say: its final write sets Finished to about this time.
	finished := rec.Finished
	if finished.IsZero() {
		finished = time.Now().UTC()
	}
	return &ArtifactsResult{
		Files: resp.Files, Bytes: fi.Size(), Skipped: resp.Skipped,
		Expires: time.Now().UTC().Add(keepFor(rec.Created, finished)),
	}
}

// recordArtifacts writes what became of the run's artifacts to its record,
// unless it holds that already. A failed write is logged; the run's final
// write tries again.
func (r *Runner) recordArtifacts(runID string, a *ArtifactsResult) {
	if a == nil {
		return
	}
	_, err := r.update(runID, func(cur *Record) bool {
		if cur.Artifacts != nil {
			return false
		}
		cur.Artifacts = a
		return true
	})
	if err != nil {
		r.log.Error("record the run's artifacts", "run_id", runID, "err", err)
	}
}

// discardArtifacts asks the backend to drop the run's artifacts unread,
// and ignores the answer: a VM's warden would otherwise keep the directory
// on its disk until it next starts. It is not cut short by shutting down,
// as a Stop is not.
func (r *Runner) discardArtifacts(runID string, native bool) {
	ctx, cancel := r.stopCtx()
	defer cancel()
	if _, err := r.sandbox(native).Artifacts(ctx, warden.ArtifactsRequest{RunID: runID, Discard: true}); err != nil {
		// The warden's words may name the job's files.
		r.localLog.Warn("could not discard the run's artifacts", "run_id", runID, "err", err)
	}
}

// restoreArtifactsAccess gives the warden back the access to a Linux run's
// staged artifacts directory its job may have taken away, so that it can
// read it (see restoreWorkspaceAccess). A failure is logged; the warden's
// own answer then says what it could not do.
func (r *Runner) restoreArtifactsAccess(runID string) {
	staging, err := os.Stat(r.cfg.StagingRoot)
	if err == nil {
		_, err = restoreDirAccess(r.artifactsDir(runID), staging.Sys().(*syscall.Stat_t).Gid)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		r.log.Error("restore the artifacts directory's permissions", "run_id", runID, "err", err)
	}
}

// removeStagedArchive removes an archive the backend left in staging.
func (r *Runner) removeStagedArchive(runID string, native bool) {
	if err := os.Remove(r.stagedArchive(runID, native)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		r.log.Error("remove a staged artifacts archive", "run_id", runID, "err", err)
	}
}

// moveArchive moves the archive at src to dst with rename, or, when they
// are on different filesystems, copies it into place whole and removes src.
// Once the copy is in place it has succeeded: a source it could not remove
// is left for removeStaged.
func moveArchive(rename func(oldpath, newpath string) error, src, dst string) error {
	err := rename(src, dst)
	if !errors.Is(err, syscall.EXDEV) {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := renameio.NewPendingFile(dst, renameio.WithTempDir(filepath.Dir(dst)), renameio.WithPermissions(0o600))
	if err != nil {
		return err
	}
	defer out.Cleanup() // a no-op once it is in place
	if _, err := io.Copy(out, in); err != nil {
		return err
	}
	if err := out.CloseAtomicallyReplace(); err != nil {
		return err
	}
	_ = os.Remove(src)
	return nil
}
