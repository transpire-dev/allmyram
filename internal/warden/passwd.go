// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package warden

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	runtimeapi "k8s.io/cri-api/pkg/apis/runtime/v1"

	"allmyram.org/internal/crilog"
	"allmyram.org/internal/probe"
)

// The job's container runs as the runner's uid, which its image's /etc/passwd
// and /etc/group do not name, so ssh-keygen, libpq, getpass and the like fail
// to look the user up. Each run gets its own copies of the two files: the
// image's own, plus one line each for the job's uid and gid. They are
// mounted read-only over the image's, as the hosts file is.
const (
	passwdSuffix = ".passwd"
	groupSuffix  = ".group"
	passwdMount  = "/etc/passwd"
	groupMount   = "/etc/group"

	// jobAccountName names the job's user and group; jobAccountHome and
	// jobAccountShell are its home (the HOME a job gets by default) and
	// shell. Every image has /tmp and /bin/sh, or the job has no use for a
	// passwd entry.
	jobAccountName  = "allmyram-job"
	jobAccountHome  = "/tmp"
	jobAccountShell = "/bin/sh"

	// accountsContainer is the name of the short container that reads the
	// image's passwd and group. An underscore keeps it from being any
	// service's name, which is a hostname.
	accountsContainer = "allmyram_accounts"
	accountsLog       = accountsContainer + ".log"
	accountsTimeout   = 10 * time.Second

	// maxAccountsOutput bounds the accounts container's output: two files of
	// probe.MaxAccountFileBytes, as base64 in JSON, with room for framing.
	maxAccountsOutput = 3<<20 + 4096
)

// accountFile is the path of the run's passwd or group file in the workspace
// root, by suffix.
func accountFile(workspaceRoot, runID, suffix string) string {
	return filepath.Join(workspaceRoot, runID+suffix)
}

// imageAccounts is what the probe found of the image's passwd and group. A
// file is nil if the image has none. A file with an error is one the probe
// could not use (over its limit, not a regular file): it is left as the
// image has it.
type imageAccounts struct {
	passwd, group       []byte
	passwdErr, groupErr string
}

// parseAccounts reads the probe's accounts output. The output is the
// sandbox's word, so a file over the probe's limit is refused here too: a
// passwd missing its tail would hide entries.
func parseAccounts(out []byte) (imageAccounts, error) {
	var a probe.Accounts
	if err := json.Unmarshal(out, &a); err != nil {
		return imageAccounts{}, fmt.Errorf("the accounts output is not the probe's: %w", err)
	}
	r := imageAccounts{passwd: a.Passwd, group: a.Group, passwdErr: a.PasswdError, groupErr: a.GroupError}
	if len(r.passwd) > probe.MaxAccountFileBytes {
		r.passwd, r.passwdErr = nil, "over the limit"
	}
	if len(r.group) > probe.MaxAccountFileBytes {
		r.group, r.groupErr = nil, "over the limit"
	}
	return r, nil
}

// accountEntry reads a passwd or group line: its name, and the numeric id in
// field idField. ok is false for a line that is not an entry: a comment, one
// with an empty name or no numeric id.
func accountEntry(line string, idField int) (name string, id int64, ok bool) {
	if strings.HasPrefix(line, "#") {
		return "", 0, false
	}
	fields := strings.Split(line, ":")
	if len(fields) <= idField || fields[0] == "" {
		return "", 0, false
	}
	id, err := strconv.ParseInt(fields[idField], 10, 64)
	if err != nil {
		return "", 0, false
	}
	return fields[0], id, true
}

// addAccount returns file with line appended if no entry has the id, using
// the first of the candidate names no entry has; it is nil when the file
// already names the id or every name is taken. A nil file is an image with
// none: the result is just the new line. line is given the name chosen.
func addAccount(file []byte, idField int, id int64, line func(name string) string) []byte {
	taken := map[string]bool{}
	for _, l := range strings.Split(string(file), "\n") {
		name, have, ok := accountEntry(l, idField)
		if !ok {
			continue
		}
		if have == id {
			return nil
		}
		taken[name] = true
	}
	for _, name := range []string{jobAccountName, jobAccountName + "-" + strconv.FormatInt(id, 10)} {
		if taken[name] {
			continue
		}
		out := bytes.Clone(file)
		if len(out) > 0 && out[len(out)-1] != '\n' {
			out = append(out, '\n')
		}
		return append(out, line(name)+"\n"...)
	}
	return nil
}

// withJobAccount returns the image's passwd and group (nil for one the image
// lacks) with an entry added for the job's uid and gid. A result is nil when
// the image already has an entry for the id (the job runs as that user), so
// the image's own file is left in place.
func withJobAccount(passwd, group []byte, uid, gid int64) (newPasswd, newGroup []byte) {
	newPasswd = addAccount(passwd, 2, uid, func(name string) string {
		return fmt.Sprintf("%s:x:%d:%d:allmyram job:%s:%s", name, uid, gid, jobAccountHome, jobAccountShell)
	})
	newGroup = addAccount(group, 2, gid, func(name string) string {
		return fmt.Sprintf("%s:x:%d:", name, gid)
	})
	return newPasswd, newGroup
}

// readAccountsStdout returns what the accounts container wrote to stdout, from
// its CRI log. It fails on a log larger than the two files can fill.
func readAccountsStdout(logPath string) ([]byte, error) {
	f, err := os.Open(logPath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 128<<10)
	var out []byte
	for sc.Scan() {
		stream, partial, content, err := crilog.ParseCRILine(sc.Bytes())
		if err != nil || stream != "stdout" {
			continue
		}
		out = append(out, content...)
		if !partial {
			out = append(out, '\n')
		}
		if len(out) > maxAccountsOutput {
			return nil, fmt.Errorf("more than %d bytes of output", maxAccountsOutput)
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// writeAccountFile creates the run's passwd or group file, readable by the
// job's user. It refuses to replace anything already there, and removes
// what it created if it cannot finish.
func writeAccountFile(workspaceRoot, runID, suffix string, content []byte) error {
	name := accountFile(workspaceRoot, runID, suffix)
	f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return fmt.Errorf("warden: %s file: %w", suffix, err)
	}
	_, werr := f.Write(content)
	// The umask may have narrowed the mode; the job's user must read it.
	cerr := f.Chmod(0o644)
	if err := errors.Join(werr, cerr, f.Close()); err != nil {
		return errors.Join(fmt.Errorf("warden: %s file: %w", suffix, err), os.Remove(name))
	}
	return nil
}

// removeAccountFiles removes the run's passwd and group files that are there.
func removeAccountFiles(workspaceRoot, runID string) error {
	var errs []error
	for _, suffix := range []string{passwdSuffix, groupSuffix} {
		if err := os.Remove(accountFile(workspaceRoot, runID, suffix)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, fmt.Errorf("warden: remove %s file: %w", suffix, err))
		}
	}
	return errors.Join(errs...)
}

// checkAccountFiles returns a read-only mount for each of the run's passwd
// and group files that exists in workspaceRoot, resolved as checkWorkspace
// resolves the workspace, after checking that it is a regular file and not
// a symlink. A run with none gets no mounts.
func checkAccountFiles(workspaceRoot, runID string) ([]*runtimeapi.Mount, error) {
	root, err := filepath.EvalSymlinks(workspaceRoot)
	if err != nil {
		return nil, fmt.Errorf("podspec: workspace root: %w", err)
	}
	var mounts []*runtimeapi.Mount
	for _, f := range []struct{ suffix, mount string }{{passwdSuffix, passwdMount}, {groupSuffix, groupMount}} {
		host := accountFile(root, runID, f.suffix)
		fi, err := os.Lstat(host)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("podspec: %s file: %w", f.suffix, err)
		}
		if !fi.Mode().IsRegular() {
			return nil, fmt.Errorf("podspec: %s file %q is not a regular file (mode %v)", f.suffix, host, fi.Mode().Type())
		}
		mounts = append(mounts, &runtimeapi.Mount{ContainerPath: f.mount, HostPath: host, Readonly: true})
	}
	return mounts, nil
}
