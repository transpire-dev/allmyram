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
	"strconv"
	"strings"
	"syscall"
	"time"

	"allmyram.org/job"
)

// In a Mac runner's VM the staging root is on the share, where every entry
// reads 0:0 and gVisor, which checks mode bits itself, refuses a job that
// isn't root its own workspace. So there the warden copies a run's staged
// workspace onto the VM's own disk, owned by the job's uid, and removes it
// at Stop. It runs with CAP_CHOWN, CAP_FOWNER and CAP_DAC_OVERRIDE for that
// (deploy/vmimage/feature/allmyram's warden.service.d/vm.conf); on a Linux host it renames instead and
// holds no capabilities.

// copyInWorkspace copies the staged workspace <stagingRoot>/<runID> to
// <workspaceRoot>/<runID>, then removes the staged copy. Every entry, the
// top directory included, is given uid:gid and keeps its permission bits
// (setuid, setgid and sticky are dropped). Symlinks are copied as links and
// never followed, and anything but a directory, a regular file or a symlink
// fails the copy. Reads stay within stagingRoot and writes within
// workspaceRoot. A failed copy leaves no workspace; the staged copy stays
// until the copy has succeeded. A workspace already at the destination is
// refused and left alone.
func copyInWorkspace(ctx context.Context, stagingRoot, workspaceRoot, runID string, uid, gid int) error {
	src, err := os.OpenRoot(stagingRoot)
	if err != nil {
		return err
	}
	defer src.Close()
	dst, err := os.OpenRoot(workspaceRoot)
	if err != nil {
		return err
	}
	defer dst.Close()

	top, err := src.Lstat(runID)
	if err != nil {
		return err
	}
	if !top.IsDir() {
		return fmt.Errorf("warden: staged workspace %s is not a directory (mode %v)", runID, top.Mode().Type())
	}
	if err := dst.Mkdir(runID, 0o700); err != nil {
		return err
	}
	c := treeCopier{ctx: ctx, src: src, dst: dst, uid: uid, gid: gid}
	err = c.dir(runID, top)
	if err == nil {
		if err = src.RemoveAll(runID); err != nil {
			err = fmt.Errorf("warden: remove the staged copy: %w", err)
		}
	}
	if err != nil {
		if rerr := dst.RemoveAll(runID); rerr != nil {
			err = fmt.Errorf("%w (and removing the partial copy: %v)", err, rerr)
		}
		return err
	}
	return nil
}

// treeCopier copies a tree from src to the same path in dst.
type treeCopier struct {
	ctx      context.Context
	src, dst *os.Root
	uid, gid int
}

// dir fills the directory name, already made in dst with mode 0700, from the
// source directory whose Lstat is want, then sets its mode and owner. The
// mode comes last so a directory without write permission can still be
// filled.
func (c *treeCopier) dir(name string, want fs.FileInfo) error {
	if err := c.ctx.Err(); err != nil {
		return err
	}
	d, err := c.openSame(name, syscall.O_DIRECTORY, want)
	if err != nil {
		return err
	}
	defer d.Close()
	entries, err := d.ReadDir(-1)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if err := c.ctx.Err(); err != nil {
			return err
		}
		p := filepath.Join(name, e.Name())
		fi, err := c.src.Lstat(p)
		if err != nil {
			return err
		}
		switch mode := fi.Mode(); {
		case mode.IsDir():
			if err := c.dst.Mkdir(p, 0o700); err != nil {
				return err
			}
			err = c.dir(p, fi)
		case mode.IsRegular():
			err = c.file(p, fi)
		case mode&fs.ModeSymlink != 0:
			err = c.symlink(p)
		default:
			err = fmt.Errorf("warden: staged %s is a %v, not a directory, file or symlink", p, mode.Type())
		}
		if err != nil {
			return err
		}
	}
	if err := c.dst.Chmod(name, want.Mode().Perm()); err != nil {
		return err
	}
	return c.dst.Lchown(name, c.uid, c.gid)
}

// file copies the regular file name, whose Lstat is want.
func (c *treeCopier) file(name string, want fs.FileInfo) error {
	in, err := c.openSame(name, 0, want)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := c.dst.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if err == nil {
		err = out.Chmod(want.Mode().Perm())
	}
	if err == nil {
		err = out.Chown(c.uid, c.gid)
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	return err
}

// symlink recreates the symlink name with the same target.
func (c *treeCopier) symlink(name string) error {
	target, err := c.src.Readlink(name)
	if err != nil {
		return err
	}
	if err := c.dst.Symlink(target, name); err != nil {
		return err
	}
	return c.dst.Lchown(name, c.uid, c.gid)
}

// openSame opens name in src for reading and checks it is the entry whose
// Lstat is want. os.Root follows a symlink that stays within the root, so
// an entry swapped for one after the Lstat would otherwise be read through
// it. O_NONBLOCK keeps a fifo swapped in from blocking the open.
func (c *treeCopier) openSame(name string, flag int, want fs.FileInfo) (*os.File, error) {
	f, err := c.src.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK|flag, 0)
	if err != nil {
		return nil, err
	}
	got, err := f.Stat()
	if err == nil && !os.SameFile(got, want) {
		err = fmt.Errorf("warden: staged %s changed while it was being copied", name)
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// removeWorkspace removes <workspaceRoot>/<runID> and everything in it,
// never following a symlink out of workspaceRoot. A missing workspace is not
// an error.
func removeWorkspace(workspaceRoot, runID string) error {
	root, err := os.OpenRoot(workspaceRoot)
	if err != nil {
		return err
	}
	defer root.Close()
	return root.RemoveAll(runID)
}

// removePodsFromBeforeBoot removes every allmyram pod sandbox created before
// the host's current boot. It runs at start in the runner's VM, before
// sweepWorkspaces. A VM stopped under a run (a crash, a forced stop) keeps
// containerd's records of its pods, but none of them can be alive, and its
// logs are on the share; the runner's Stop for such a run came while the VM
// was down and did nothing. A pod created since boot is kept, ready or not:
// one that is not may hold an exit status the runner hasn't collected yet.
// A failure is logged and removes nothing more.
func (s *server) removePodsFromBeforeBoot(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, cleanupTimeout)
	defer cancel()
	boot, err := s.bootTime()
	if err != nil {
		s.log.Warn("pods from before this boot kept: no boot time", "err", err)
		return
	}
	pods, err := s.cri.Pods(ctx)
	if err != nil {
		s.log.Warn("pods from before this boot kept: cannot list pods", "err", err)
		return
	}
	for _, p := range pods {
		runID, ok := p.Labels[LabelRunID]
		if !ok || !p.Created.Before(boot) {
			continue
		}
		if err := s.cri.RemovePod(ctx, p.ID); err != nil {
			s.log.Warn("could not remove a pod from before this boot", "run_id", runID, "pod_id", p.ID, "err", err)
			continue
		}
		s.log.Info("removed a pod from before this boot", "run_id", runID, "pod_id", p.ID, "created", p.Created, "ready", p.Ready)
	}
}

// readBootTime reads the host's boot time from /proc/stat.
func readBootTime() (time.Time, error) {
	b, err := os.ReadFile("/proc/stat")
	if err != nil {
		return time.Time{}, err
	}
	return parseBootTime(b)
}

// parseBootTime finds the "btime <seconds since the epoch>" line of
// /proc/stat.
func parseBootTime(stat []byte) (time.Time, error) {
	for _, line := range strings.Split(string(stat), "\n") {
		if v, ok := strings.CutPrefix(line, "btime "); ok {
			secs, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
			if err != nil {
				return time.Time{}, fmt.Errorf("warden: /proc/stat btime %q: %w", v, err)
			}
			return time.Unix(secs, 0), nil
		}
	}
	return time.Time{}, errors.New("warden: /proc/stat has no btime line")
}

// sweepWorkspaces removes every entry in the workspace root that no pod
// labelled with its run ID exists for: a run's workspace is named by its run
// ID, and its hosts, passwd and group files and artifacts directory by the
// run ID and hostsSuffix, passwdSuffix, groupSuffix or
// job.ArtifactsStagingSuffix. It runs at start in
// the runner's VM: a VM stopped under a run leaves its workspace there, and
// nothing but this warden can remove it. If the pods can't be listed, it
// removes no run's workspace.
func (s *server) sweepWorkspaces(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, cleanupTimeout)
	defer cancel()
	entries, err := os.ReadDir(s.cfg.WorkspaceRoot)
	if err != nil {
		s.log.Warn("workspace sweep skipped: cannot list workspaces", "err", err)
		return
	}
	for _, e := range entries {
		name := e.Name()
		runID := name
		for _, suffix := range []string{hostsSuffix, passwdSuffix, groupSuffix, job.ArtifactsStagingSuffix} {
			runID = strings.TrimSuffix(runID, suffix)
		}
		// Only a run ID can label a pod; anything else is removed.
		if runIDPattern.MatchString(runID) {
			ids, err := s.cri.PodsLabelled(ctx, map[string]string{LabelRunID: runID})
			if err != nil {
				s.log.Warn("workspace sweep skipped: cannot list pods", "err", err)
				return
			}
			if len(ids) > 0 {
				continue
			}
		}
		if err := removeWorkspace(s.cfg.WorkspaceRoot, name); err != nil {
			s.log.Warn("could not remove a workspace with no pod", "run_id", name, "err", err)
			continue
		}
		s.log.Info("removed a workspace with no pod", "run_id", name)
	}
}
