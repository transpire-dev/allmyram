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
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/google/renameio/v2"
	"golang.org/x/crypto/ssh"

	"allmyram.org/internal/artifacts"
	"allmyram.org/internal/warden"
	"allmyram.org/job"
)

// A run's artifacts are what its job wrote to $ALLMYRAM_ARTIFACTS. When the
// run ends the backend archives them, encrypted to the submitting laptop's
// hybrid age recipient, into the staging root as <runID>.artifacts.age; the runner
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
var errArtifactsShutdown = errors.New("the runner is shutting down; what became of the run's artifacts is settled at the next start")

// keepArtifacts asks the backend to archive the run's artifacts and
// stores the result in e, and on the record at once: from the moment the
// archive is in the store, a restart must find it recorded, as a second
// call would find nothing left to archive.
//
// A non-native run's ending is retried when its record could not be read
// for a reason that may pass, and, with errArtifactsShutdown, at the next
// start when the runner is shutting down. What that start finds depends on
// the backend: on a Linux host the run's directory stays in staging and is
// archived then; on a Lima runner the VM stops with the runner, so the
// next start records them lost with the sandbox, and a directory left on
// the VM's disk is for its warden's start-up sweep to remove. A native run's guest goes
// at the Stop that follows, so for one the shutdown records them lost at
// once.
func (r *Runner) keepArtifacts(e *ending) error {
	if e.unstarted {
		// No job ran, so it wrote nothing. A Create the runner abandoned
		// may still have made a VM's directory, which a Discard removes.
		e.artifactsDone = true
		r.noArtifacts.Store(e.runID, struct{}{})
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
	if rec.ArtifactRecipient == "" {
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
		resp, err := r.sandbox(e.native).Artifacts(ctx, warden.ArtifactsRequest{RunID: e.runID, Recipient: rec.ArtifactRecipient})
		unhook()
		cancel()
		// An answer that came, the backend's refusal included, is the
		// answer, even as the runner stops.
		var werr *warden.Error
		if err == nil || errors.As(err, &werr) || !stopping() {
			e.artifactsDone, e.artifacts = true, r.artifactsResult(e, rec, resp, err)
			if e.artifacts == nil {
				r.noArtifacts.Store(e.runID, struct{}{})
			}
			r.recordArtifacts(e.runID, e.artifacts)
			r.dropIfRevoked(e.runID, rec.ClientKeyID)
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
	// An unusually long job may finish after its laptop retired the key.
	// Check after archiving so a job with no files still reports no artifacts.
	if !time.Now().Before(rec.ArtifactKeyExpires) {
		r.removeStagedArchive(e.runID, e.native)
		return &ArtifactsResult{NotKept: "artifact decryption key expired", Skipped: resp.Skipped}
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
	expires := time.Now().UTC().Add(keepFor(rec.Created, finished))
	if rec.ArtifactKeyExpires.Before(expires) {
		expires = rec.ArtifactKeyExpires
	}
	return &ArtifactsResult{
		Files: resp.Files, Bytes: fi.Size(), Skipped: resp.Skipped,
		Expires: expires,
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

// A kept archive goes when its laptop confirms the fetch, when it expires,
// when the data filesystem falls under its floor (nearest expiry first),
// and when its submitter's key is revoked. Each records why on the run
// before the file is deleted.

// defaultArtifactSweepEvery is how often the runner deletes archives past
// their expiry.
const defaultArtifactSweepEvery = time.Minute

// dropArchive records the run's archive gone, for why, when its record
// still says it is available and drop, given what the record holds, agrees
// and says at what time; then it deletes the file. The record is written
// first: a file no record calls available is never served, and one a crash
// leaves behind is removed with the orphans. A file already gone is no
// error, and the record is marked all the same. It reports whether it
// recorded the archive gone.
func (r *Runner) dropArchive(runID, why string, drop func(*ArtifactsResult) (time.Time, bool)) (bool, error) {
	dropped, err := r.update(runID, func(cur *Record) bool {
		if !cur.Artifacts.Available() {
			return false
		}
		at, ok := drop(cur.Artifacts)
		if !ok {
			return false
		}
		a := *cur.Artifacts
		a.Gone, a.GoneAt = why, at.UTC()
		cur.Artifacts = &a
		return true
	})
	if err != nil || !dropped {
		return false, err
	}
	if err := os.Remove(r.artifactPath(runID)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		r.log.Error("delete the run's artifacts archive", "run_id", runID, "err", err)
	}
	return true, nil
}

// dropArchiveNow is dropArchive for a reason that holds whatever the
// record says, recorded at the time of the change.
func (r *Runner) dropArchiveNow(runID, why string) (bool, error) {
	return r.dropArchive(runID, why, func(*ArtifactsResult) (time.Time, bool) { return time.Now(), true })
}

// keptArchives returns the records, read afresh, of the runs whose
// archives are in the store and available. It lists the store rather than
// every record, which are never pruned. A file whose record can't be read
// or doesn't call it available is passed over: the orphan sweep at the
// next start removes it.
func (r *Runner) keptArchives() []Record {
	entries, err := os.ReadDir(r.cfg.ArtifactsRoot)
	if err != nil {
		// A store New could not make was logged then.
		if !errors.Is(err, fs.ErrNotExist) {
			r.log.Error("list the artifacts store", "err", err)
		}
		return nil
	}
	var recs []Record
	for _, ent := range entries {
		id, ok := strings.CutSuffix(ent.Name(), ".age")
		if !ok || !runIDPattern.MatchString(id) {
			continue
		}
		if rec, err := r.store.Get(id); err == nil && rec.Artifacts.Available() {
			recs = append(recs, rec)
		}
	}
	return recs
}

// expireArchive deletes the run's archive if it is past its expiry at now,
// recording it gone at its expiry, and reports whether it did.
func (r *Runner) expireArchive(runID string, now time.Time) (bool, error) {
	expired, err := r.dropArchive(runID, GoneExpired, func(a *ArtifactsResult) (time.Time, bool) {
		return a.Expires, !now.Before(a.Expires)
	})
	if err != nil {
		r.log.Error("record the run's artifacts expired", "run_id", runID, "err", err)
	} else if expired {
		r.log.Info("deleted the run's expired artifacts", "run_id", runID)
	}
	return expired, err
}

// sweepArtifacts deletes every archive past its Expires (Gone: GoneExpired,
// GoneAt: Expires).
func (r *Runner) sweepArtifacts(now time.Time) {
	for _, rec := range r.keptArchives() {
		if !now.Before(rec.Artifacts.Expires) {
			_, _ = r.expireArchive(rec.RunID, now)
		}
	}
}

// startArtifactSweeper calls sweepArtifacts every artifactSweepEvery until
// the runner shuts down.
func (r *Runner) startArtifactSweeper() {
	r.closeMu.Lock()
	defer r.closeMu.Unlock()
	if r.closed {
		return
	}
	r.monitors.Add(1)
	go func() {
		defer r.monitors.Done()
		tick := time.NewTicker(r.artifactSweepEvery)
		defer tick.Stop()
		for {
			select {
			case <-r.ctx.Done():
				return
			case <-tick.C:
				r.sweepArtifacts(time.Now())
			}
		}
	}()
}

// freeArtifactsForFloor deletes unfetched archives, nearest expiry first,
// while the data filesystem is under its floor (Gone: GoneDisk, GoneAt:
// now), and reports how many it deleted.
func (r *Runner) freeArtifactsForFloor() int {
	r.floorMu.Lock()
	defer r.floorMu.Unlock()
	if r.testHookFreeing != nil {
		r.testHookFreeing()
	}
	low, free, floor := r.diskLow()
	if !low || !r.sameFilesystem(r.cfg.ArtifactsRoot, r.cfg.StagingRoot) {
		return 0
	}
	kept := r.keptArchives()
	slices.SortFunc(kept, func(a, b Record) int { return a.Artifacts.Expires.Compare(b.Artifacts.Expires) })
	n := 0
	for _, rec := range kept {
		dropped, err := r.dropArchiveNow(rec.RunID, GoneDisk)
		if err != nil {
			r.log.Error("record the run's artifacts deleted for disk space", "run_id", rec.RunID, "err", err)
			continue
		}
		if !dropped {
			continue
		}
		n++
		r.log.Info("deleted the run's artifacts for disk space", "run_id", rec.RunID)
		if low, _, _ = r.diskLow(); !low {
			break
		}
	}
	if n > 0 {
		r.log.Warn("the data disk is nearly full: deleted unfetched artifacts", "runs", n, "free_bytes", free, "floor_bytes", floor)
	}
	return n
}

// DropArtifactsOf deletes the archives of runs submitted by any of keys
// (Gone: GoneRevoked): the sshsrv server's OnRevoked, and called at start
// with every key the runner holds revoked. It remembers the keys first, so
// a run that stores its archive after is caught by dropIfRevoked: one that
// stored it before is in the store for the listing that follows.
func (r *Runner) DropArtifactsOf(keys []ssh.PublicKey) {
	if len(keys) == 0 {
		return
	}
	for _, k := range keys {
		r.revoked.Store(ssh.FingerprintSHA256(k), true)
	}
	for _, rec := range r.keptArchives() {
		r.dropIfRevoked(rec.RunID, rec.ClientKeyID)
	}
}

// dropIfRevoked deletes the run's archive if its submitter's key is one
// the runner was told is revoked.
func (r *Runner) dropIfRevoked(runID, keyID string) {
	if _, revoked := r.revoked.Load(keyID); !revoked {
		return
	}
	dropped, err := r.dropArchiveNow(runID, GoneRevoked)
	if err != nil {
		r.log.Error("record the run's artifacts deleted for a revoked key", "run_id", runID, "err", err)
	} else if dropped {
		r.log.Info("deleted the artifacts of a run whose submitter's key is revoked", "run_id", runID, "client", keyID)
	}
}

// removeOrphanArchives deletes files in ArtifactsRoot that no record says
// are available, and archives left in staging: a crash between moving an
// archive into the store and recording it, between artifacts-done's record
// and its remove, mid-copy, or mid-collect leaves one. Only files named as
// the runner names them are touched (see storeArchiveName): the store may
// be a directory the owner keeps other things in. It runs at the end of
// Reconcile, before any request; endings it left to retry in the
// background may still be storing an archive, so a run still being ended
// keeps its files. Names go only to the local log.
func (r *Runner) removeOrphanArchives() {
	removed := 0
	remove := func(path string) {
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			r.localLog.Error("remove an orphaned artifacts archive", "err", err)
			r.log.Error("could not remove an orphaned artifacts archive (details in the local log)")
			return
		}
		r.localLog.Info("removed an artifacts archive no record keeps", "file", path)
		removed++
	}
	// orphan reports whether nothing of the run's ending may still need
	// one of its files: it has no record, or its ending is over. A record
	// that can't be read now may be later, so its files stay.
	orphan := func(runID string) (Record, bool) {
		rec, err := r.store.Get(runID)
		switch {
		case errors.Is(err, fs.ErrNotExist), errors.Is(err, errRecordDamaged):
			return Record{}, true
		case err != nil:
			return Record{}, false
		}
		return rec, !active(rec.State) && !rec.TeardownPending
	}
	if entries, err := os.ReadDir(r.cfg.ArtifactsRoot); err == nil {
		for _, ent := range entries {
			id, stored, ok := storeArchiveName(ent)
			if !ok {
				continue // not the runner's: the store may be shared
			}
			rec, gone := orphan(id)
			if !gone || (stored && rec.Artifacts.Available()) {
				continue
			}
			remove(filepath.Join(r.cfg.ArtifactsRoot, ent.Name()))
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		r.log.Error("list the artifacts store", "err", err)
	}
	roots := []string{r.cfg.StagingRoot}
	if info, err := os.Lstat(r.nativeRoot()); err == nil && info.IsDir() {
		roots = append(roots, r.nativeRoot())
	}
	for _, root := range roots {
		entries, err := os.ReadDir(root)
		if err != nil {
			if !errors.Is(err, fs.ErrNotExist) {
				r.log.Error("list staging for orphaned artifacts archives", "err", err)
			}
			continue
		}
		for _, ent := range entries {
			id, ok := strings.CutSuffix(ent.Name(), job.ArtifactsArchiveSuffix)
			if !ok || !runIDPattern.MatchString(id) || !ent.Type().IsRegular() {
				continue
			}
			if _, ok := orphan(id); ok {
				remove(filepath.Join(root, ent.Name()))
			}
		}
	}
	if removed > 0 {
		r.log.Info("removed orphaned artifacts archives", "files", removed)
	}
}

// onSameFilesystem reports whether directories a and b are on one
// filesystem. One it can't read is taken to be: deleting an archive is
// then worth trying.
func onSameFilesystem(a, b string) bool {
	var sa, sb syscall.Stat_t
	if syscall.Stat(a, &sa) != nil || syscall.Stat(b, &sb) != nil {
		return true
	}
	return sa.Dev == sb.Dev
}

// storeArchiveName reports whether ent is a file the runner made in its
// artifacts store, and for which run: <id>.age, an archive (stored), or
// renameio's .<id>.age<digits>, a copy cut off before it was put in place.
func storeArchiveName(ent fs.DirEntry) (runID string, stored, ok bool) {
	if !ent.Type().IsRegular() {
		return "", false, false
	}
	name := ent.Name()
	if id, ok := strings.CutSuffix(name, ".age"); ok && runIDPattern.MatchString(id) {
		return id, true, true
	}
	rest, dotted := strings.CutPrefix(name, ".")
	id, digits, found := strings.Cut(rest, ".age")
	if !dotted || !found || digits == "" || strings.Trim(digits, "0123456789") != "" || !runIDPattern.MatchString(id) {
		return "", false, false
	}
	return id, false, true
}
