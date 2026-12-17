// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

//go:build linux

package warden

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

	"golang.org/x/sys/unix"

	"allmyram.org/internal/artifacts"
	"allmyram.org/job"
)

// After Stop, the Artifacts operation archives a run's artifacts directory
// to the submitting laptop's client key and leaves only the ciphertext,
// <StagingRoot>/<runID>.artifacts.age, for the runner. On a Linux host the
// directory is back in staging, <StagingRoot>/<runID>.artifacts, where the
// runner removes it afterwards, as it removes a workspace: the warden is
// neither its owner nor privileged. In the runner's VM it is
// <WorkspaceRoot>/<runID>.artifacts on the VM's own disk, which nothing else
// removes before the warden next starts, so the operation removes it
// however it ends.

// badRecipientDetail is the refusal of a client key the archive cannot be
// encrypted to.
const badRecipientDetail = "the client key is not ssh-ed25519"

// podStillThereDetail is the refusal of a run whose job may still be
// writing its artifacts.
const podStillThereDetail = "the run's sandbox is still there; stop it first"

func (s *server) artifacts(ctx context.Context, r ArtifactsRequest) ArtifactsResponse {
	resp, err := s.doArtifacts(ctx, r)
	if err != nil {
		s.log.Warn("artifacts failed", "run_id", r.RunID, "discard", r.Discard, "err", err)
		resp = ArtifactsResponse{Error: err.Error()}
		var ref *refusal
		if errors.As(err, &ref) {
			resp.Detail = ref.detail
		}
		return resp
	}
	s.log.Info("artifacts done", "run_id", r.RunID, "discard", r.Discard,
		"files", resp.Files, "plaintext_bytes", resp.PlaintextBytes, "skipped", resp.Skipped, "not_kept", resp.NotKept)
	return resp
}

// doArtifacts archives or discards a stopped run's artifacts directory. It
// takes the run's lock but, unlike Start and Healthcheck, is not cancelled by
// a Stop: only the request's context bounds it.
func (s *server) doArtifacts(ctx context.Context, r ArtifactsRequest) (ArtifactsResponse, error) {
	if !runIDPattern.MatchString(r.RunID) {
		return ArtifactsResponse{}, fmt.Errorf("warden: run id %q is not of the form r-<16 hex digits>", r.RunID)
	}
	defer s.lockRun(r.RunID)()
	podID, err := s.runPod(ctx, r.RunID)
	if err != nil {
		return ArtifactsResponse{}, err
	}
	if podID != "" {
		return ArtifactsResponse{}, refuse(podStillThereDetail, fmt.Errorf("warden: run %s still has pod sandbox %s", r.RunID, podID))
	}
	name := r.RunID + job.ArtifactsStagingSuffix
	if s.cfg.InRunnerVM {
		defer func() {
			// Failing to remove it costs only the VM's disk until the
			// warden's next start sweeps it, so the result stands.
			if err := removeWorkspace(s.cfg.WorkspaceRoot, name); err != nil {
				s.log.Warn("could not remove the artifacts directory; the next start sweeps it", "run_id", r.RunID, "err", err)
			}
		}()
	}
	out, err := os.OpenRoot(s.cfg.StagingRoot)
	if err != nil {
		return ArtifactsResponse{}, fmt.Errorf("warden: open staging root: %w", err)
	}
	defer out.Close()
	archive := r.RunID + job.ArtifactsArchiveSuffix
	removeStale := func() error {
		if err := out.Remove(archive); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("warden: remove an earlier archive: %w", err)
		}
		return nil
	}
	if r.Discard {
		return ArtifactsResponse{}, removeStale()
	}
	if _, err := artifacts.NewWriter(io.Discard, r.Recipient); err != nil {
		return ArtifactsResponse{}, refuse(badRecipientDetail, err)
	}

	root := s.cfg.StagingRoot
	if s.cfg.InRunnerVM {
		root = s.cfg.WorkspaceRoot
	}
	// On a Linux host the runner owns staging and could have put a link
	// there: O_NOFOLLOW refuses it.
	dirFD, err := unix.Open(filepath.Join(root, name), unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if errors.Is(err, unix.ENOENT) {
		// In the VM an archive with no directory beside it is one an
		// earlier call finished: that call removed the directory only
		// after it closed the archive. A runner that lost the answer must
		// not read the second answer as no artifacts.
		if s.cfg.InRunnerVM {
			if _, serr := out.Lstat(archive); serr == nil {
				return ArtifactsResponse{}, fmt.Errorf("warden: run %s: artifacts already archived", r.RunID)
			}
		}
		return ArtifactsResponse{}, removeStale()
	}
	if err != nil {
		return ArtifactsResponse{}, fmt.Errorf("warden: open the artifacts directory: %w", err)
	}
	defer unix.Close(dirFD)
	// One left by an attempt that was cut off is never a whole archive.
	if err := removeStale(); err != nil {
		return ArtifactsResponse{}, err
	}

	f, err := out.OpenFile(archive, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o640)
	if err != nil {
		return ArtifactsResponse{}, fmt.Errorf("warden: create the archive: %w", err)
	}
	sum, err := writeArchive(ctx, dirFD, f, r.Recipient)
	kept := err == nil && sum.Files > 0
	if kept {
		err = errors.Join(f.Sync(), f.Close())
	} else {
		_ = f.Close() // removed below
	}
	if kept && err == nil {
		return ArtifactsResponse{Files: sum.Files, PlaintextBytes: sum.PlaintextBytes, Skipped: sum.Skipped}, nil
	}
	if rerr := out.Remove(archive); rerr != nil {
		err = errors.Join(err, fmt.Errorf("warden: remove the unfinished archive: %w", rerr))
		return ArtifactsResponse{}, err
	}
	switch {
	case errors.Is(err, artifacts.ErrTooLarge):
		return ArtifactsResponse{NotKept: artifacts.NotKeptTooLarge}, nil
	case err != nil:
		return ArtifactsResponse{}, fmt.Errorf("warden: archive artifacts: %w", err)
	}
	return ArtifactsResponse{Skipped: sum.Skipped}, nil // no files: no archive
}

// writeArchive archives the directory open at dirFD into dst, encrypted to
// recipient. On an error what dst holds must be thrown away.
func writeArchive(ctx context.Context, dirFD int, dst io.Writer, recipient string) (artifacts.Summary, error) {
	w, err := artifacts.NewWriter(dst, recipient)
	if err != nil {
		return artifacts.Summary{}, err
	}
	if err := archiveDir(ctx, dirFD, "", w); err != nil {
		_, _ = w.Close() // releases the compressor; the output is discarded
		return artifacts.Summary{}, err
	}
	return w.Close()
}

// archiveDir walks the directory open at dirFD into w, never following a
// link: every open is openat(parent, name, O_RDONLY|O_NOFOLLOW|O_NONBLOCK|O_CLOEXEC)
// relative to an already-open directory, then fstat decides: a directory
// recurses, a regular file is copied, anything else (and ELOOP, ENOENT,
// EACCES, a type that differs from the parent's listing) is w.Skip()ped.
// Entries are taken in name order.
//
// O_NONBLOCK keeps a FIFO swapped in after the listing from blocking the
// open. A socket cannot be opened at all (ENXIO), so it is skipped too.
func archiveDir(ctx context.Context, dirFD int, prefix string, w *artifacts.Writer) error {
	names, err := listDir(dirFD)
	if err != nil {
		return fmt.Errorf("list %s: %w", dirLabel(prefix), err)
	}
	for _, name := range names {
		if err := ctx.Err(); err != nil {
			return err
		}
		// The listing's type, taken without following a link.
		var listed unix.Stat_t
		// EACCES: the directory can be listed but not searched.
		err := unix.Fstatat(dirFD, name, &listed, unix.AT_SYMLINK_NOFOLLOW)
		if errors.Is(err, unix.ENOENT) || errors.Is(err, unix.EACCES) {
			w.Skip()
			continue
		}
		if err != nil {
			return fmt.Errorf("stat %s: %w", prefix+name, err)
		}
		if t := listed.Mode & unix.S_IFMT; t != unix.S_IFDIR && t != unix.S_IFREG {
			w.Skip()
			continue
		}
		fd, err := unix.Openat(dirFD, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
		switch {
		case errors.Is(err, unix.ELOOP), errors.Is(err, unix.ENOENT), errors.Is(err, unix.EACCES), errors.Is(err, unix.ENXIO):
			w.Skip()
			continue
		case err != nil:
			return fmt.Errorf("open %s: %w", prefix+name, err)
		}
		if err := archiveEntry(ctx, fd, prefix+name, listed.Mode&unix.S_IFMT, w); err != nil {
			return err
		}
	}
	return nil
}

// archiveEntry adds the entry open at fd, which it closes, to w as name.
// listed is the entry's file type (S_IFMT bits) in its parent's listing.
func archiveEntry(ctx context.Context, fd int, name string, listed uint32, w *artifacts.Writer) error {
	f := os.NewFile(uintptr(fd), name)
	defer f.Close()
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return fmt.Errorf("stat %s: %w", name, err)
	}
	if st.Mode&unix.S_IFMT != listed {
		w.Skip() // swapped for something else after the listing
		return nil
	}
	if listed == unix.S_IFDIR {
		if err := w.Dir(name); err != nil {
			return err
		}
		return archiveDir(ctx, fd, name+"/", w)
	}
	return w.File(name, fs.FileMode(st.Mode&0o777), st.Size, ctxReader{ctx, f})
}

// listDir lists the names in the directory open at dirFD in order, leaving
// dirFD open.
func listDir(dirFD int) ([]string, error) {
	dup, err := unix.Dup(dirFD)
	if err != nil {
		return nil, err
	}
	// The duplicate shares dirFD's offset; dirFD is fresh from open and
	// listed only here, so it starts at the beginning.
	d := os.NewFile(uintptr(dup), "artifacts directory")
	defer d.Close()
	names, err := d.Readdirnames(-1)
	if err != nil {
		return nil, err
	}
	slices.Sort(names)
	return names, nil
}

// dirLabel names a directory of the walk in an error.
func dirLabel(prefix string) string {
	if prefix == "" {
		return "the artifacts directory"
	}
	return strings.TrimSuffix(prefix, "/")
}

// ctxReader stops reading once ctx ends, so a large file does not hold up a
// cancelled archive.
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}
