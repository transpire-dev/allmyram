// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

//go:build linux

package warden

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"time"

	runtimeapi "k8s.io/cri-api/pkg/apis/runtime/v1"
)

// probeAccounts starts a short container of the job's image in the run's
// pod that prints the image's passwd and group (accountsCommand) and
// returns what it printed. Everything about the image's files, including
// symlinks in their paths, is resolved by the sandbox, not by the warden. An
// image with no head, which is also one with no cat or shell, fails to
// start the container: the caller then leaves the job without entries.
func (s *server) probeAccounts(ctx context.Context, runID, podID string, spec PodSpec) (passwd, group []byte, err error) {
	ctx, cancel := context.WithTimeout(ctx, accountsTimeout)
	defer cancel()
	// Main's security context is the probe's: the runner's uid, no
	// capabilities, no new privileges. It gets no mounts and no environment.
	cfg := &runtimeapi.ContainerConfig{
		Metadata:   &runtimeapi.ContainerMetadata{Name: accountsContainer},
		Image:      spec.Main.Image,
		Command:    accountsCommand,
		WorkingDir: "/",
		LogPath:    accountsLog,
		Labels:     spec.Main.Labels,
		Linux:      spec.Main.Linux,
	}
	if _, err := s.cri.StartContainer(ctx, podID, cfg, spec.Sandbox); err != nil {
		return nil, nil, err
	}
	for {
		st, err := s.cri.ContainerStatus(ctx, podID, accountsContainer)
		if err != nil {
			return nil, nil, err
		}
		if st == nil {
			return nil, nil, errors.New("the probe container is gone")
		}
		if st.State == runtimeapi.ContainerState_CONTAINER_EXITED {
			break
		}
		select {
		case <-ctx.Done():
			return nil, nil, fmt.Errorf("the probe container did not exit: %w", ctx.Err())
		case <-time.After(25 * time.Millisecond):
		}
	}
	out, err := readProbeStdout(filepath.Join(s.cfg.LogRoot, runID, accountsLog))
	if err != nil {
		return nil, nil, err
	}
	passwd, group = splitAccounts(out)
	return passwd, group, nil
}

// writeAccountFiles gives the run's main container a passwd and group that
// name its uid and gid, by reading the image's through the pod. Whatever it
// cannot read or write leaves that file out, and the job runs, as it did
// before, with the image's own: a warning says so. Only a cancelled ctx is
// an error.
func (s *server) writeAccountFiles(ctx context.Context, runID, podID string, spec PodSpec) error {
	passwd, group, err := s.probeAccounts(ctx, runID, podID, spec)
	if err != nil {
		if ctx.Err() != nil {
			return err
		}
		s.log.Warn("could not read the image's passwd and group; the job's uid has no entry",
			"run_id", runID, "image", spec.Main.GetImage().GetImage(), "err", err)
		return nil
	}
	passwd, group = withJobAccount(passwd, group, s.cfg.RunnerUID, s.cfg.RunnerGID)
	for _, f := range []struct {
		suffix  string
		content []byte
	}{{passwdSuffix, passwd}, {groupSuffix, group}} {
		if f.content == nil {
			continue
		}
		if err := writeAccountFile(s.cfg.WorkspaceRoot, runID, f.suffix, f.content); err != nil {
			s.log.Warn("could not write the job's passwd or group; the job's uid has no entry", "run_id", runID, "err", err)
			return removeAccountFiles(s.cfg.WorkspaceRoot, runID)
		}
	}
	return nil
}
