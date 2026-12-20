// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

//go:build linux

package hostinstall

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"allmyram.org/internal/cri"
	"allmyram.org/internal/hostrender"
)

const (
	egressBridge = "allmyram-e0"
	runDir       = "/run/allmyram"
)

// runnerUnitFiles are the files install wrote for the runner's units.
var runnerUnitFiles = []string{
	"allmyram-runner.service", "allmyram-warden.service", "allmyram-containerd.service",
	"allmyram-egress.service", "allmyram.slice", "allmyram-jobs.slice",
}

// runnerDropIns are the unit drop-ins install may have written for the
// runner.
var runnerDropIns = []string{hostrender.ContainerdProxyDropIn, hostrender.WardenDataDirDropIn, hostrender.RunnerDataDirDropIn, hostrender.SliceYieldDropIn}

// runnerRootFiles are the files outside /etc/allmyram and the unit directory
// that install wrote for the runner.
var runnerRootFiles = []string{polkitRule, tmpfilesRule}

// runnerEtcFiles are what a runner purge removes from /etc/allmyram, leaving
// the rest to what a remaining sink uses.
var runnerEtcFiles = []string{
	"runner.json", "warden.json", "trust.json", "registries", "egress.nft",
	"runner-host-key", "runner-host-key.pub",
	"containerd", "cni",
}

// runnerLibDirs are what a runner purge removes from /var/lib/allmyram: its
// own state, keys, repos and pads. fetch is shared and stays.
var runnerLibDirs = []string{"runner", "staging", "warden", "cni", "containerd"}

// ApplyUninstall removes what p says, as the spec's Uninstall orders it. Every
// step looks at the host and does nothing for what is already gone, so a
// rerun finishes a run that stopped part way. install.json changes last, so
// until then the role it names can be uninstalled again.
func ApplyUninstall(p UninstallPlan, stdout io.Writer) error {
	if p.Runner {
		if err := uninstallRunner(stdout, p.DataDir); err != nil {
			return fmt.Errorf("runner: %w", err)
		}
	}
	if p.Sink {
		fmt.Fprintln(stdout, "== sink")
		if err := removeUnits(stdout, []string{sinkUnit}, []string{sinkUnit + ".service"}); err != nil {
			return fmt.Errorf("sink: %w", err)
		}
	}
	if p.PurgeRunner {
		fmt.Fprintln(stdout, "== purge runner")
		if err := purgeRunner(stdout, p.DataDir); err != nil {
			return fmt.Errorf("purge runner: %w", err)
		}
	}
	if p.PurgeSink {
		fmt.Fprintln(stdout, "== purge sink")
		if err := removeTree(sinkDir, stdout); err != nil {
			return fmt.Errorf("purge sink: %w", err)
		}
		if err := removeUsers(stdout, "allmyram-sink"); err != nil {
			return fmt.Errorf("purge sink: %w", err)
		}
		// install adds the owner to the group, so userdel leaves it.
		if err := removeGroup(stdout, "allmyram-sink"); err != nil {
			return fmt.Errorf("purge sink: %w", err)
		}
	}
	// The command that reruns a failed purge goes after every purge step
	// that could fail, and before the last two removals, which end it.
	if p.Shared {
		fmt.Fprintln(stdout, "== shared binaries")
		// The UDP buffer limits the drop-in set stay until a reboot, when the
		// host's own sysctl.d settings apply again.
		for _, f := range []string{installedAllmyram, installedWarden, udpBufferDropIn} {
			if err := removeFile(f, stdout); err != nil {
				return err
			}
		}
	}
	if p.PurgeShared {
		fmt.Fprintln(stdout, "== purge shared")
		if err := removeUsers(stdout, fetchUser); err != nil {
			return fmt.Errorf("purge shared: %w", err)
		}
		for _, d := range []string{libDir, etcDir} {
			if err := removeTree(d, stdout); err != nil {
				return fmt.Errorf("purge shared: %w", err)
			}
		}
		return nil // install.json went with /etc/allmyram
	}
	if exists(etcDir) {
		if err := WriteRecord(RecordPath, p.Keep); err != nil {
			return err
		}
		fmt.Fprintln(stdout, "updated", RecordPath)
	}
	return nil
}

// uninstallRunner tears the runner down, runner first and containerd last. The
// runsc shims outlive a containerd stop (KillMode=process, and they sit in
// allmyram-containerd.service's cgroup), so pods go through containerd's CRI
// while it still runs.
func uninstallRunner(stdout io.Writer, dataDir string) error {
	fmt.Fprintln(stdout, "== runner")
	// The order matters. The runner stops first so it stops its jobs through
	// the warden. Pods go through containerd while it runs, because the runsc
	// shims outlive a containerd stop (KillMode=process, and they sit in
	// allmyram-containerd.service's cgroup), and the sandboxes sit in the job
	// slices, which a warden stop leaves alone; only then do the units stop,
	// and the shims still running from the bin directories are killed before
	// those directories go.
	if err := stopUnits(stdout, "allmyram-runner"); err != nil {
		return err
	}
	removePods(stdout)
	if err := stopUnits(stdout, "allmyram-warden", "allmyram-containerd", "allmyram-egress"); err != nil {
		return err
	}
	// systemd keeps an active slice after its file is gone, with its cgroup.
	if err := stopUnits(stdout, "allmyram-jobs.slice", "allmyram.slice"); err != nil {
		return err
	}
	// The drop-ins go before systemd reloads, so it forgets them with the
	// units.
	for _, f := range runnerDropIns {
		if err := removeFile(f, stdout); err != nil {
			return err
		}
		_ = os.Remove(filepath.Dir(f)) // only if empty: the owner may have drop-ins of their own
	}
	if err := removeUnits(stdout, nil, runnerUnitFiles); err != nil {
		return err
	}
	for _, f := range runnerRootFiles {
		if err := removeFile(f, stdout); err != nil {
			return err
		}
	}
	if err := killFromBinDirs(stdout); err != nil {
		return err
	}
	if err := removeEgress(stdout); err != nil {
		return err
	}
	// The mounts under the containerd root and /run/allmyram are unmounted
	// before they are removed, and the bin directories go once nothing runs
	// from them.
	for _, d := range []string{binRoot, libDir + "/containerd", runDir} {
		if err := removeTree(d, stdout); err != nil {
			return err
		}
	}
	if selinuxEnabled() {
		if err := removeLabels(dataDir); err != nil {
			return err
		}
		fmt.Fprintln(stdout, "removed allmyram's SELinux equivalences")
		// What the equivalences labelled goes back to the policy's own.
		dirs := []string{libDir}
		if dataDir != libDir {
			dirs = append(dirs, dataDir)
		}
		for _, d := range dirs {
			if exists(d) {
				if err := run("restorecon", "-R", d); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// removePods stops and removes every pod in allmyram's containerd and returns
// how many it removed. A failure is a warning only: killFromBinDirs ends what
// is left.
func removePods(stdout io.Writer) (removed int) {
	if !unitActive("allmyram-containerd") {
		return 0
	}
	warn := func(err error) { fmt.Fprintf(stdout, "warning: removing pods: %v\n", err) }
	c, err := cri.New(hostrender.ContainerdSocket)
	if err != nil {
		warn(err)
		return 0
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	pods, err := c.Pods(ctx)
	if err != nil {
		warn(err)
		return 0
	}
	for _, pod := range pods {
		if err := c.RemovePod(ctx, pod.ID); err != nil {
			warn(err)
			continue
		}
		fmt.Fprintln(stdout, "removed pod", pod.ID)
		removed++
	}
	return removed
}

// stopUnits stops each unit and disables it, when it is installed or running.
// A name without a suffix is a service.
func stopUnits(stdout io.Writer, units ...string) error {
	for _, u := range units {
		if !strings.Contains(u, ".") {
			u += ".service"
		}
		switch {
		case exists(unitDir + u):
			if err := run("systemctl", "disable", "--now", u); err != nil {
				return err
			}
		case unitActive(u):
			if err := run("systemctl", "stop", u); err != nil {
				return err
			}
		default:
			continue
		}
		fmt.Fprintln(stdout, "stopped", u)
	}
	return nil
}

// removeUnits stops names (when not already stopped) and removes the unit
// files, then has systemd forget them.
func removeUnits(stdout io.Writer, names, files []string) error {
	if err := stopUnits(stdout, names...); err != nil {
		return err
	}
	for _, f := range files {
		if err := removeFile(unitDir+f, stdout); err != nil {
			return err
		}
	}
	if err := run("systemctl", "daemon-reload"); err != nil {
		return err
	}
	_ = run("systemctl", "reset-failed") // a unit that failed before leaves its state
	return nil
}

// killFromBinDirs kills every process whose executable is under the bin
// root, including one whose file was replaced since it started: the runsc
// shims and sandboxes containerd left behind. Only then can the directories
// go.
func killFromBinDirs(stdout io.Writer) error {
	self := os.Getpid()
	pidsInBin := func() []int {
		var pids []int
		links, _ := filepath.Glob("/proc/[0-9]*/exe")
		for _, l := range links {
			exe, err := os.Readlink(l)
			if err != nil || !binDirsInUse([]string{binRoot}, []string{exe})[binRoot] {
				continue
			}
			pid, err := strconv.Atoi(strings.Split(l, "/")[2])
			if err == nil && pid != self {
				pids = append(pids, pid)
			}
		}
		return pids
	}
	pids := pidsInBin()
	for _, pid := range pids {
		if err := unix.Kill(pid, syscall.SIGKILL); err != nil && !errors.Is(err, unix.ESRCH) {
			return fmt.Errorf("kill %d: %w", pid, err)
		}
	}
	if len(pids) == 0 {
		return nil
	}
	fmt.Fprintf(stdout, "killed %d leftover process(es) running from %s\n", len(pids), binRoot)
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		if len(pidsInBin()) == 0 {
			return nil
		}
	}
	return fmt.Errorf("processes still run from %s after SIGKILL: %v", binRoot, pidsInBin())
}

// removeEgress deletes allmyram's two nft tables and its bridge, and nothing
// else of the host's network. Without nft there are no nft tables, and
// without ip no bridge install made, so a missing command is skipped. A check
// that fails for any reason but the resource being absent is an error, so
// uninstall is rerun, and not reported done with the rules in place.
func removeEgress(stdout io.Writer) error {
	if _, err := exec.LookPath("nft"); err == nil {
		for _, t := range [][2]string{{"inet", "allmyram_egress"}, {"bridge", "allmyram_isolate"}} {
			present, err := resourcePresent("No such file or directory", "nft", "list", "table", t[0], t[1])
			if err != nil {
				return err
			}
			if !present {
				continue
			}
			if err := run("nft", "delete", "table", t[0], t[1]); err != nil {
				return err
			}
			fmt.Fprintln(stdout, "deleted nft table", t[0], t[1])
		}
	}
	if _, err := exec.LookPath("ip"); err != nil {
		return nil
	}
	present, err := resourcePresent("does not exist", "ip", "link", "show", egressBridge)
	if err != nil {
		return err
	}
	if present {
		if err := run("ip", "link", "del", egressBridge); err != nil {
			return err
		}
		fmt.Fprintln(stdout, "deleted bridge", egressBridge)
	}
	return nil
}

// resourcePresent runs a command that lists one resource: it is present when
// the command succeeds, absent when it fails saying absent, and any other
// failure is an error.
func resourcePresent(absent, name string, args ...string) (bool, error) {
	out, err := exec.Command(name, args...).CombinedOutput()
	if err == nil {
		return true, nil
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && strings.Contains(string(out), absent) {
		return false, nil
	}
	return false, fmt.Errorf("%s %v: %w: %s", name, args, err, strings.TrimSpace(string(out)))
}

// removeTree removes path after unmounting everything mounted at or below
// it, deepest first. A mount it cannot unmount stops the removal: RemoveAll
// would reach through it into whatever it shows.
func removeTree(path string, stdout io.Writer) error {
	if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	info, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return err
	}
	for _, m := range mountsUnder(path, mountPoints(string(info))) {
		if err := unix.Unmount(m, 0); err != nil {
			return fmt.Errorf("not removing %s: cannot unmount %s: %w", path, m, err)
		}
		fmt.Fprintln(stdout, "unmounted", m)
	}
	if err := os.RemoveAll(path); err != nil {
		return err
	}
	fmt.Fprintln(stdout, "removed", path)
	return nil
}

func removeFile(path string, stdout io.Writer) error {
	err := os.Remove(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	fmt.Fprintln(stdout, "removed", path)
	return nil
}

// dataDirOwn are the directories install makes in a data directory other than
// /var/lib/allmyram, and the marker it leaves: all a purge may remove there.
var dataDirOwn = []string{"runner", "staging", "warden", dataDirMarker}

// purgeRunner removes the runner's settings, keys, state and data. Of a data
// directory elsewhere it removes only what install made in it, and the
// directory itself only when that leaves it empty: it may be a dataset the
// owner keeps.
func purgeRunner(stdout io.Writer, dataDir string) error {
	for _, f := range runnerEtcFiles {
		if err := removeTree(filepath.Join(etcDir, f), stdout); err != nil {
			return err
		}
	}
	for _, d := range runnerLibDirs {
		if err := removeTree(filepath.Join(libDir, d), stdout); err != nil {
			return err
		}
	}
	// Only a directory install marked is cleaned: a path that now names
	// something else (a replaced volume) keeps its contents.
	if dataDir != libDir && !hasDataDirMarker(dataDir) && exists(dataDir) {
		fmt.Fprintf(stdout, "left %s alone: it has no %s marker, so allmyram did not make it\n", dataDir, dataDirMarker)
	} else if dataDir != libDir {
		for _, f := range dataDirOwn {
			if err := removeTree(filepath.Join(dataDir, f), stdout); err != nil {
				return err
			}
		}
		if err := os.Remove(dataDir); err == nil {
			fmt.Fprintln(stdout, "removed", dataDir)
		}
	}
	if err := removeUsers(stdout, "allmyram-runner", "allmyram-warden"); err != nil {
		return err
	}
	return removeGroup(stdout, "allmyram-stage")
}

// removeGroup deletes group name if it exists.
func removeGroup(stdout io.Writer, name string) error {
	if _, err := user.LookupGroup(name); err != nil {
		return nil
	}
	if err := run("groupdel", name); err != nil {
		return err
	}
	fmt.Fprintln(stdout, "removed group", name)
	return nil
}

// removeUsers deletes the named users that exist. userdel takes a group of
// the same name with it unless someone else is in it.
func removeUsers(stdout io.Writer, names ...string) error {
	for _, n := range names {
		if _, err := user.Lookup(n); err != nil {
			continue
		}
		if err := run("userdel", n); err != nil {
			return err
		}
		fmt.Fprintln(stdout, "removed user", n)
	}
	return nil
}
