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
)

// NativeBackend runs a single batch command, without pod services or probes.
type NativeBackend interface {
	Create(context.Context, warden.CreateRequest) (warden.CreateResponse, error)
	Status(context.Context, string) (warden.StatusResponse, error)
	Stop(context.Context, string) (warden.StopResponse, error)
}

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
	if runtime.GOOS != "darwin" || r.cfg.Backend != BackendLima || !ok || b == nil {
		return errors.New("native macOS jobs require a Mac runner with pausable Lima and a native backend")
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
