// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

//go:build linux

package warden

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	runtimeapi "k8s.io/cri-api/pkg/apis/runtime/v1"
)

// readImageAccounts starts a short container of the job's image in the run's
// pod that runs the probe's accounts command, and returns the image's passwd
// and group it printed. The probe is the warden's own static program, so the
// image needs nothing in it. Everything about the image's files, including
// symlinks in their paths, is resolved by the sandbox, not by the warden.
// The container's command replaces the image's entrypoint and command; what
// can still keep it from starting is a runtime that cannot run a static
// binary of the host's architecture, which every image gets alike.
func (s *server) readImageAccounts(ctx context.Context, runID, podID, probeFile string, spec PodSpec) (imageAccounts, error) {
	ctx, cancel := context.WithTimeout(ctx, accountsTimeout)
	defer cancel()
	// Main's security context is this container's: the runner's uid, no
	// capabilities, no new privileges. It gets the probe and nothing else:
	// no workspace, no environment.
	cfg := &runtimeapi.ContainerConfig{
		Metadata:   &runtimeapi.ContainerMetadata{Name: accountsContainer},
		Image:      spec.Main.Image,
		Command:    []string{ProbeMount, "accounts"},
		WorkingDir: "/",
		Mounts:     []*runtimeapi.Mount{{ContainerPath: ProbeMount, HostPath: probeFile, Readonly: true}},
		LogPath:    accountsLog,
		Labels:     spec.Main.Labels,
		Linux:      spec.Main.Linux,
	}
	if _, err := s.cri.StartContainer(ctx, podID, cfg, spec.Sandbox); err != nil {
		return imageAccounts{}, err
	}
	for {
		st, err := s.cri.ContainerStatus(ctx, podID, accountsContainer)
		if err != nil {
			return imageAccounts{}, err
		}
		if st == nil {
			return imageAccounts{}, errors.New("the accounts container is gone")
		}
		if st.State == runtimeapi.ContainerState_CONTAINER_EXITED {
			if st.ExitCode != 0 {
				return imageAccounts{}, fmt.Errorf("the accounts container exited %d", st.ExitCode)
			}
			break
		}
		select {
		case <-ctx.Done():
			return imageAccounts{}, fmt.Errorf("the accounts container did not exit: %w", ctx.Err())
		case <-time.After(25 * time.Millisecond):
		}
	}
	out, err := readAccountsStdout(filepath.Join(s.cfg.LogRoot, runID, accountsLog))
	if err != nil {
		return imageAccounts{}, err
	}
	return parseAccounts(out)
}

// writeAccountFiles gives the run's main container a passwd and group that
// name its uid and gid, by reading the image's through the pod with the
// probe. Whatever it cannot read or write leaves that file out, and the job
// runs, as it did before, with the image's own: a warning says so. Only a
// cancelled ctx is an error.
func (s *server) writeAccountFiles(ctx context.Context, runID, podID string, spec PodSpec) error {
	probeFile, err := checkProbeFile(s.cfg.WorkspaceRoot)
	if err != nil {
		return err
	}
	if probeFile == "" {
		s.log.Warn("this warden has no probe to read the image's passwd and group with; the job's uid has no entry", "run_id", runID)
		return nil
	}
	found, err := s.readImageAccounts(ctx, runID, podID, probeFile, spec)
	if err != nil {
		if ctx.Err() != nil {
			return err
		}
		s.log.Warn("could not read the image's passwd and group; the job's uid has no entry",
			"run_id", runID, "image", spec.Main.GetImage().GetImage(), "err", err)
		return nil
	}
	passwd, group := withJobAccount(found.passwd, found.group, s.cfg.RunnerUID, s.cfg.RunnerGID)
	for _, f := range []struct {
		suffix  string
		content []byte
		err     string
	}{{passwdSuffix, passwd, found.passwdErr}, {groupSuffix, group, found.groupErr}} {
		if f.err != "" {
			// Left as the image has it; the other file is still done.
			s.log.Warn("could not use the image's file; the warden left it as the image has it",
				"run_id", runID, "file", strings.TrimPrefix(f.suffix, "."), "err", f.err)
			continue
		}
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
