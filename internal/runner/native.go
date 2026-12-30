// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package runner

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"

	"allmyram.org/internal/warden"
	"allmyram.org/job"
)

// NativeBackend runs a single batch command, without pod services or probes.
type NativeBackend interface {
	Create(context.Context, warden.CreateRequest) (warden.CreateResponse, error)
	Status(context.Context, string) (warden.StatusResponse, error)
	Stop(context.Context, string) (warden.StopResponse, error)
	// Artifacts archives the run's artifacts from its guest, before the
	// Stop that deletes it, into the native staging root.
	Artifacts(context.Context, warden.ArtifactsRequest) (warden.ArtifactsResponse, error)
}

// errNativeServe refuses a native run that would serve: its guest is not a
// pod the runner can dial.
var errNativeServe = errors.New("--serve is for Linux container jobs, not --target macos")

// Pause atomically refuses busy or paused machines and stops idle Lima.
// A successful pause blocks new Linux work until Resume.
type linuxMachine interface {
	Pause(context.Context) error
	Resume()
}

// EnableMacOS adds a native backend to a Mac runner before Reconcile.
// The runner owner must stop orphaned guests before reconciliation even
// when the backend is no longer configured.
func (r *Runner) EnableMacOS(b NativeBackend) error {
	machine, ok := r.backend.(linuxMachine)
	if runtime.GOOS != "darwin" || (r.cfg.Backend != BackendMacOS && (r.cfg.Backend != BackendLima || !ok)) || b == nil {
		return errors.New("native macOS jobs require a Mac runner and native backend")
	}
	dir := r.nativeRoot()
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return errors.New("macos-staging must be a private directory")
	}
	r.linuxVM, r.native = machine, b
	return nil
}

func (r *Runner) nativeRoot() string { return filepath.Join(r.cfg.StateDir, "macos-staging") }

func (r *Runner) sandbox(native bool) NativeBackend {
	if native {
		return r.native
	}
	return r.backend
}

// A native-only runner has no Linux VM whose pause would reserve the Mac.
func (r *Runner) reserveNative(ctx context.Context) error {
	if r.cfg.Backend != BackendMacOS {
		return r.linuxVM.Pause(ctx)
	}
	if !r.nativeBusy.CompareAndSwap(false, true) {
		return errors.New("a macOS guest is already reserved")
	}
	return nil
}

func (r *Runner) releaseNative() {
	if r.cfg.Backend == BackendMacOS {
		r.nativeBusy.Store(false)
		return
	}
	r.linuxVM.Resume()
}

// A native-only runner cannot determine whether a Linux sandbox remains.
// Refuse startup before changing records or scheduling retries.
func (r *Runner) checkNativeState(records []Record, unreadable []string) error {
	stale := errors.New("possible Linux sandbox remains; reconcile with the Lima runner before switching to macOS-only mode")
	if len(unreadable) != 0 {
		return stale
	}
	for _, rec := range records {
		if rec.Job.Target != job.TargetMacOS && (active(rec.State) || rec.TeardownPending) {
			return stale
		}
	}
	probes, err := os.ReadDir(r.probeDir())
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	for _, ent := range probes {
		if runIDPattern.MatchString(ent.Name()) {
			return stale
		}
	}
	return nil
}
