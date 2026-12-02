// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

//go:build linux

package hostinstall

import (
	"bytes"
	"fmt"
	"os/exec"
	"os/user"
	"slices"
)

// run runs a command as root and returns its output in the error.
func run(name string, args ...string) error {
	out, err := exec.Command(name, args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s %v: %w: %s", name, args, err, bytes.TrimSpace(out))
	}
	return nil
}

// ensureGroup creates system group name unless it exists.
func ensureGroup(name string) error {
	if _, err := user.LookupGroup(name); err == nil {
		return nil
	}
	return run("groupadd", "--system", name)
}

// ensureUser creates system user name, in its own group, unless it exists.
func ensureUser(name, home string, createHome bool) error {
	if _, err := user.Lookup(name); err == nil {
		return nil
	}
	if err := ensureGroup(name); err != nil {
		return err
	}
	args := []string{"--system", "-g", name, "--home-dir", home, "--shell", "/usr/sbin/nologin"}
	if !createHome {
		args = append(args, "--no-create-home")
	}
	return run("useradd", append(args, name)...)
}

// ensureUsers creates the users the role needs. The runner and the warden
// share staging through allmyram-stage; each unit adds it with
// SupplementaryGroups=. allmyram-warden is containerd's socket group,
// root-equivalent, so the runner must never be in it: an earlier install's
// unit put it there, and this takes it out of the group file too.
func ensureUsers(role Role) error {
	switch role {
	case RoleRunner:
		if err := ensureUser("allmyram-warden", libDir+"/warden", false); err != nil {
			return err
		}
		if err := ensureUser("allmyram-runner", libDir+"/runner", false); err != nil {
			return err
		}
		if err := ensureGroup("allmyram-stage"); err != nil {
			return err
		}
		if err := removeFromGroup("allmyram-runner", "allmyram-warden"); err != nil {
			return err
		}
	case RoleSink:
		if err := ensureUser("allmyram-sink", "/var/lib/allmyram-sink", false); err != nil {
			return err
		}
	default:
		return fmt.Errorf("unknown role %q", role)
	}
	// The user fetch runs as: no shell, no home, no files of its own beyond
	// /var/lib/allmyram/fetch.
	return ensureUser(fetchUser, "/nonexistent", false)
}

// removeFromGroup takes username out of the supplementary group group, if it
// is in it. Its primary group is not touched.
func removeFromGroup(username, group string) error {
	u, err := user.Lookup(username)
	if err != nil {
		return err
	}
	gids, err := u.GroupIds()
	if err != nil {
		return err
	}
	g, err := user.LookupGroup(group)
	if err != nil {
		return err
	}
	if !slices.Contains(gids, g.Gid) || u.Gid == g.Gid {
		return nil
	}
	return run("gpasswd", "-d", username, group)
}
