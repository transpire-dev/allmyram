// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

//go:build linux

package hostinstall

import (
	"fmt"
	"os"
	"os/user"
	"strconv"

	"golang.org/x/sys/unix"
)

type dirSpec struct {
	path, owner, group string
	mode               os.FileMode // with os.ModeSetgid for a setgid directory
}

// ensureRunnerDirs makes the runner's directories, owners and modes, and the
// data directory's root when it is missing. One directory per owner. staging
// and warden/workspaces must stay on one mount, on the host and in the
// warden's namespace (the units' ReadWritePaths= names the data directory
// whole): the warden moves a run's workspace between them with rename(2),
// which fails with EXDEV across mounts. The runner's unit has the same single
// entry: it renames a published pad from staging into runner/pads, and a
// run's artifacts archive from staging into runner/artifacts.
func ensureRunnerDirs(dataDir string) error {
	if dataDir != libDir {
		if err := ensureDataRoot(dataDir); err != nil {
			return err
		}
	}
	if err := ensureDirs(runnerDirs(dataDir)); err != nil {
		return err
	}
	// containerd writes the CRI logs as root; the default ACL keeps them
	// readable by the warden and the runner. On the root itself the runner
	// only needs to pass through: it opens a run's log by the path the warden
	// reports and never lists the root, so its entry there is x and the mask,
	// recomputed by setfacl, stays --x, matching the 0711 above.
	return run("setfacl", "-m", "u:allmyram-runner:x",
		"-m", "d:u:allmyram-warden:rX", "-m", "d:u:allmyram-runner:rX", dataDir+"/warden/logs")
}

// ensureDataRoot makes a data directory that is missing, root-owned 0755, and
// marks it install's own. One that exists keeps its owner and mode: it may be
// a dataset or mount point the owner set up, and only the directories inside
// it are install's to change. CheckDataDir has already refused one that holds
// someone else's files.
func ensureDataRoot(dir string) error {
	fd, err := openDir(dir, true)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	m, err := unix.Openat(fd, dataDirMarker, unix.O_WRONLY|unix.O_CREAT|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o644)
	if err != nil {
		return fmt.Errorf("data directory %s: %w", dir, err)
	}
	return unix.Close(m)
}

// ensureDirs makes each directory of dirs, in order, with its owner and mode.
func ensureDirs(dirs []dirSpec) error {
	for _, d := range dirs {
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
	return nil
}

// sinkDirs are the sink's directories in order. /etc/allmyram, where
// install.json goes, is there for a host that has never been a runner.
func sinkDirs() []dirSpec {
	return []dirSpec{
		{etcDir, "root", "root", 0o755},
		{sinkDir, "allmyram-sink", "allmyram-sink", 0o750},
	}
}

// runnerDirs are the runner's directories in order: allmyram's roots, the
// runner's, the data directory's, the warden's, the private containerd's, the
// fetch user's and the drain files'. The data directory holds what the
// free-space floor protects (staging, workspaces, logs, pads and the files
// behind jobs' root filesystems); the runner's records and repos stay in
// /var/lib/allmyram, so a full data disk cannot stop records being saved.
// Where dataDir is not /var/lib/allmyram its own root is not here: install
// makes it only if missing and never changes one that exists.
func runnerDirs(dataDir string) []dirSpec {
	const etc = etcDir
	d := []dirSpec{
		{libDir, "root", "root", 0o755},
		{etc, "root", "root", 0o755},
		{binRoot, "root", "root", 0o755},
	}
	for _, p := range []string{"", "/state", "/repos"} {
		d = append(d, dirSpec{libDir + "/runner" + p, "allmyram-runner", "allmyram-runner", 0o700})
	}
	if dataDir != libDir {
		d = append(d, dirSpec{dataDir + "/runner", "allmyram-runner", "allmyram-runner", 0o700})
	}
	d = append(d,
		dirSpec{dataDir + "/runner/pads", "allmyram-runner", "allmyram-runner", 0o700},
		dirSpec{dataDir + "/runner/artifacts", "allmyram-runner", "allmyram-runner", 0o700},
		dirSpec{dataDir + "/staging", "allmyram-runner", "allmyram-stage", 0o770 | os.ModeSetgid},
		dirSpec{dataDir + "/warden", "allmyram-warden", "allmyram-warden", 0o755},
		// 0711: the runner and containerd reach a run's directory by name,
		// and nobody but the warden needs to list which runs exist.
		dirSpec{dataDir + "/warden/workspaces", "allmyram-warden", "allmyram-warden", 0o711},
		dirSpec{dataDir + "/warden/logs", "allmyram-warden", "allmyram-warden", 0o711},
		// gVisor makes each container's root overlay file here, as root.
		dirSpec{dataDir + "/warden/overlay", "root", "root", 0o700},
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
