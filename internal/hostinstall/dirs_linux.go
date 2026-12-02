// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

//go:build linux

package hostinstall

import (
	"fmt"
	"os"
	"os/user"
	"strconv"
)

type dirSpec struct {
	path, owner, group string
	mode               os.FileMode // with os.ModeSetgid for a setgid directory
}

// ensureRunnerDirs makes the runner's directories, owners and modes. One
// directory per owner. staging and warden/workspaces must stay on one mount,
// on the host and in the warden's namespace (hence the units' single
// ReadWritePaths=/var/lib/allmyram): the warden moves a run's workspace
// between them with rename(2), which fails with EXDEV across mounts. The
// runner's unit has the same single entry: it renames a published pad from
// staging into runner/pads.
func ensureRunnerDirs() error {
	for _, d := range runnerDirs() {
		uid, err := lookupUID(d.owner)
		if err != nil {
			return err
		}
		gid, err := lookupGID(d.group)
		if err != nil {
			return err
		}
		if err := installDir(d.path, uid, gid, d.mode); err != nil {
			return fmt.Errorf("directory %s: %w", d.path, err)
		}
	}
	// An earlier install gave staging and the run workspaces the group
	// allmyram-warden; a run's directory in either moves to allmyram-stage.
	warden, err := lookupGID("allmyram-warden")
	if err != nil {
		return err
	}
	stage, err := lookupGID("allmyram-stage")
	if err != nil {
		return err
	}
	if err := regroupDirs([]string{libDir + "/staging", libDir + "/warden/workspaces"}, warden, stage); err != nil {
		return err
	}
	// containerd writes the CRI logs as root; the default ACL keeps them
	// readable by the warden and the runner. On the root itself the runner
	// only needs to pass through: it opens a run's log by the path the warden
	// reports and never lists the root, so its entry there is x and the mask,
	// recomputed by setfacl, stays --x, matching the 0711 above.
	return run("setfacl", "-m", "u:allmyram-runner:x",
		"-m", "d:u:allmyram-warden:rX", "-m", "d:u:allmyram-runner:rX", libDir+"/warden/logs")
}

// runnerDirs are install.sh's directories in its order, then the private
// containerd's, the fetch user's and the drain files'.
func runnerDirs() []dirSpec {
	const etc = "/etc/allmyram"
	d := []dirSpec{
		{libDir, "root", "root", 0o755},
		{etc, "root", "root", 0o755},
		{binRoot, "root", "root", 0o755},
	}
	for _, p := range []string{"", "/state", "/repos", "/pads"} {
		d = append(d, dirSpec{libDir + "/runner" + p, "allmyram-runner", "allmyram-runner", 0o700})
	}
	d = append(d,
		dirSpec{libDir + "/staging", "allmyram-runner", "allmyram-stage", 0o770 | os.ModeSetgid},
		dirSpec{libDir + "/warden", "allmyram-warden", "allmyram-warden", 0o755},
		// 0711: the runner and containerd reach a run's directory by name,
		// and nobody but the warden needs to list which runs exist.
		dirSpec{libDir + "/warden/workspaces", "allmyram-warden", "allmyram-warden", 0o711},
		dirSpec{libDir + "/warden/logs", "allmyram-warden", "allmyram-warden", 0o711},
		dirSpec{libDir + "/containerd", "root", "root", 0o711},
		dirSpec{libDir + "/cni", "root", "root", 0o700},
		dirSpec{etc + "/containerd", "root", "root", 0o755},
		dirSpec{etc + "/cni", "root", "root", 0o755},
		dirSpec{libDir + "/fetch", fetchUser, fetchUser, 0o700},
		// Plan 3's drain files live here; root can write into it.
		dirSpec{libDir + "/runner/state/drain", "allmyram-runner", "allmyram-runner", 0o700},
	)
	return d
}

func lookupUID(name string) (int, error) {
	u, err := user.Lookup(name)
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(u.Uid)
}

func lookupGID(name string) (int, error) {
	g, err := user.LookupGroup(name)
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(g.Gid)
}
