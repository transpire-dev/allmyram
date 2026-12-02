// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package warden

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"allmyram.org/job"
)

const (
	// hostsSuffix ends the name of a run's hosts file in the workspace root.
	hostsSuffix = ".hosts"
	hostsMount  = "/etc/hosts"
)

// HostsFile is the per-run hosts file's name in the workspace root: <runID>.hosts.
func HostsFile(workspaceRoot, runID string) string {
	return filepath.Join(workspaceRoot, runID+hostsSuffix)
}

// podNames are the names every container of the run's pod reaches the pod
// by: localhost, the pod's hostname (the run ID), each service's name in
// order, then the services' aliases and the job's own. job.Validate has
// checked that each is a hostname, so they are safe to write into a hosts
// file and NO_PROXY.
func podNames(runID string, j job.Job) []string {
	names := []string{"localhost", runID}
	for _, s := range j.Services {
		names = append(names, s.Name)
	}
	for _, s := range j.Services {
		names = append(names, s.Aliases...)
	}
	return append(names, j.Aliases...)
}

// hostsContent is the run's hosts file: every pod name on both loopback
// addresses, since every container shares the pod's network namespace. Each
// line holds one name: musl reads the file through a 512-byte line buffer,
// so one line naming every alias could be cut short.
func hostsContent(runID string, j job.Job) []byte {
	var b strings.Builder
	for _, name := range podNames(runID, j) {
		b.WriteString("127.0.0.1 " + name + "\n::1 " + name + "\n")
	}
	return []byte(b.String())
}

// writeHostsFile creates the run's hosts file, readable by every container's
// user. It refuses to replace anything already there.
func writeHostsFile(workspaceRoot, runID string, j job.Job) error {
	return writeHostsFileVia(workspaceRoot, runID, j, func(f *os.File) hostsFileHandle { return f })
}

// hostsFileHandle is what writeHostsFileVia does to the open file.
type hostsFileHandle interface {
	Write(p []byte) (int, error)
	Chmod(mode fs.FileMode) error
	Close() error
}

// writeHostsFileVia is writeHostsFile, working on the file through wrap;
// tests wrap it to make a step fail. When a step fails it removes the file
// it created, so a retry of the same run can create it again.
func writeHostsFileVia(workspaceRoot, runID string, j job.Job, wrap func(*os.File) hostsFileHandle) error {
	name := HostsFile(workspaceRoot, runID)
	file, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return fmt.Errorf("warden: hosts file: %w", err)
	}
	f := wrap(file)
	_, werr := f.Write(hostsContent(runID, j))
	// The umask may have narrowed the mode; a job's own user must read it.
	cerr := f.Chmod(0o644)
	if err := errors.Join(werr, cerr, f.Close()); err != nil {
		return errors.Join(fmt.Errorf("warden: hosts file: %w", err), removeHostsFile(workspaceRoot, runID))
	}
	return nil
}

// removeHostsFile removes the run's hosts file if it is there.
func removeHostsFile(workspaceRoot, runID string) error {
	if err := os.Remove(HostsFile(workspaceRoot, runID)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("warden: remove hosts file: %w", err)
	}
	return nil
}

// checkHostsFile returns the run's hosts file in workspaceRoot, resolved as
// checkWorkspace resolves the workspace, after checking that it is a regular
// file and not a symlink.
func checkHostsFile(workspaceRoot, runID string) (string, error) {
	root, err := filepath.EvalSymlinks(workspaceRoot)
	if err != nil {
		return "", fmt.Errorf("podspec: workspace root: %w", err)
	}
	hosts := HostsFile(root, runID)
	fi, err := os.Lstat(hosts)
	if err != nil {
		return "", fmt.Errorf("podspec: hosts file: %w", err)
	}
	if !fi.Mode().IsRegular() {
		return "", fmt.Errorf("podspec: hosts file %q is not a regular file (mode %v)", hosts, fi.Mode().Type())
	}
	return hosts, nil
}
