// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

//go:build linux

package hostinstall

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
)

// selinuxEnabled reports whether SELinux is on, enforcing or permissive.
// Permissive still gets labels, so the host is ready when it is enforced.
func selinuxEnabled() bool {
	_, err := os.Stat("/sys/fs/selinux/enforce")
	return err == nil
}

// localEquivalences reads the equivalences the host has now, path to target.
func localEquivalences() (map[string]string, error) {
	var stderr bytes.Buffer
	cmd := exec.Command("semanage", "fcontext", "-l", "-C")
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("semanage fcontext -l -C: %w: %s", err, bytes.TrimSpace(stderr.Bytes()))
	}
	return parseEquivalences(string(out)), nil
}

func addEquivalence(r equivalence) error {
	return run("semanage", "fcontext", "-a", "-e", r.Target, r.Path)
}

func deleteEquivalence(r equivalence) error {
	return run("semanage", "fcontext", "-d", "-e", r.Target, r.Path)
}

// applyLabels makes binDir, containerd's and CNI's private directories look
// like containerd's own to SELinux's container-selinux policy
// (docs/experiments/31-private-containerd-on-bazzite.md), then relabels
// allmyram's trees. A rule already in place is kept, so it can run again; add
// the rule before the version in binDir runs, and pruneBinDirs removes it
// with the directory. It does nothing when SELinux is off.
func applyLabels(binDir, dataDir string) error {
	if !selinuxEnabled() {
		return nil
	}
	have, err := localEquivalences()
	if err != nil {
		return err
	}
	add, replace := diffEquivalences(labelRules(binDir, dataDir), have)
	for _, r := range replace {
		if err := deleteEquivalence(equivalence{have[r.Path], r.Path}); err != nil {
			return err
		}
	}
	for _, r := range append(replace, add...) {
		if err := addEquivalence(r); err != nil {
			return err
		}
	}
	paths := []string{libDir}
	if dataDir != libDir {
		paths = append(paths, dataDir)
	}
	if _, err := os.Stat("/run/allmyram"); err == nil {
		paths = append(paths, "/run/allmyram")
	}
	return run("restorecon", append([]string{"-R"}, paths...)...)
}

// removeLabels removes every equivalence for allmyram's paths, and only those:
// those under allmyram's directories and under dataDir, the install record's
// data directory ("" for none).
func removeLabels(dataDir string) error {
	if !selinuxEnabled() {
		return nil
	}
	have, err := localEquivalences()
	if err != nil {
		return err
	}
	var paths []string
	for p := range have {
		if isAllmyramPath(p, dataDir) {
			paths = append(paths, p)
		}
	}
	sort.Strings(paths)
	for _, p := range paths {
		if err := deleteEquivalence(equivalence{have[p], p}); err != nil {
			return err
		}
	}
	return nil
}

// pruneBinDirs removes every directory under /var/lib/allmyram/bin except
// BinDir(), each with its SELinux rule, and returns those it kept because a
// running process executes from them: the shims of jobs that outlived a
// containerd restart find runsc through their old directory, and need it to
// stop. A later install removes those. Install calls it once the units run
// the current version. The rule goes first, so a failed removal leaves the
// directory for the next run to try again.
func pruneBinDirs() (kept []string, err error) {
	stale, err := staleBinDirs(binRoot, BinDir())
	if err != nil {
		return nil, err
	}
	busy := binDirsInUse(stale, runningExecutables())
	var have map[string]string
	if selinuxEnabled() {
		if have, err = localEquivalences(); err != nil {
			return nil, err
		}
	}
	for _, dir := range stale {
		if busy[dir] {
			kept = append(kept, dir)
			continue
		}
		if target, ok := have[dir]; ok {
			if err := deleteEquivalence(equivalence{target, dir}); err != nil {
				return kept, err
			}
		}
		if err := os.RemoveAll(dir); err != nil {
			return kept, err
		}
	}
	return kept, nil
}

// runningExecutables is the target of every process's /proc/PID/exe that can
// be read: as root, all of them.
func runningExecutables() []string {
	links, _ := filepath.Glob("/proc/[0-9]*/exe")
	var exes []string
	for _, l := range links {
		if t, err := os.Readlink(l); err == nil {
			exes = append(exes, t)
		}
	}
	return exes
}
