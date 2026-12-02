// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

//go:build linux

package hostinstall

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strings"
	"time"

	"allmyram.org/internal/cri"
	"allmyram.org/internal/warden"
)

const (
	// systemContainerdSocket is the system containerd's socket, which
	// install.sh's warden used.
	systemContainerdSocket = "/run/containerd/containerd.sock"
	legacyConfigBackup     = containerdConfig + ".before-allmyram-install"
	legacyRunscConfig      = "/etc/containerd/allmyram-runsc.toml"
	legacyRunnerName       = etcDir + "/runner-name"
	wardenConfig           = etcDir + "/warden.json"
	systemCRITimeout       = 2 * time.Minute
)

// legacyFiles are what install.sh put in place for the system containerd's
// gVisor runtime and network. Its config names them, so they go only with it.
var legacyFiles = []string{
	"/usr/local/bin/runsc",
	"/usr/local/bin/containerd-shim-runsc-v1",
	"/usr/local/bin/gvisor-bin",
	legacyRunscConfig,
	"/etc/cni/net.d/05-allmyram-egress.conflist",
}

// migrateFromInstallSh moves a host install.sh set up off the system
// containerd: it stops the runner and the warden, removes allmyram's pods
// from the system containerd, puts back its config when install.sh's is
// unchanged, and moves the runner's name into install.json. Every step
// decides from the host, so a rerun finishes what an interrupted run left.
func migrateFromInstallSh(stdout io.Writer) error {
	fmt.Fprintln(stdout, "== moving off install.sh's setup")
	// Until install writes the new warden.json, the warden and its jobs are
	// still on the system containerd.
	onSystem, err := wardenOnSystemContainerd()
	if err != nil {
		return err
	}
	if onSystem {
		// The runner first: it stops its jobs through the warden.
		for _, u := range []string{"allmyram-runner", "allmyram-warden"} {
			if !unitActive(u) {
				continue
			}
			if err := run("systemctl", "stop", u); err != nil {
				return err
			}
			fmt.Fprintln(stdout, "stopped", u)
		}
		if err := removeSystemPods(stdout); err != nil {
			return err
		}
	}

	var byHand []string
	restored, err := restoreSystemContainerd(stdout)
	if err != nil {
		return err
	}
	if restored {
		for _, p := range legacyFiles {
			if !exists(p) {
				continue
			}
			if err := os.RemoveAll(p); err != nil {
				return err
			}
			fmt.Fprintln(stdout, "removed", p)
		}
	} else {
		var left []string
		for _, p := range append([]string{legacyConfigBackup}, legacyFiles...) {
			if exists(p) {
				left = append(left, p)
			}
		}
		byHand = append(byHand, fmt.Sprintf(
			"%s was changed since install.sh wrote it, so it stays as it is. Take allmyram's settings out of it "+
				"(the [grpc] gid, the runsc runtime, the CNI conf_dir if only allmyram used it) or put back the copy "+
				"from before install.sh, then restart containerd and remove what it no longer names: %s",
			containerdConfig, strings.Join(left, " ")))
	}

	fmt.Fprint(stdout, `
allmyram's jobs pulled images into the system containerd. They stay, since
install can't tell which of them something else needs. To list them:
  sudo ctr -n k8s.io images ls -q
and to remove one:
  sudo ctr -n k8s.io images rm IMAGE
install.sh installed the apt packages containerd, containernetworking-plugins
and zstd, which allmyram no longer needs (it still uses git, nftables, acl and
iproute2). Remove them with apt if nothing else on this host uses them.
`)
	for _, s := range byHand {
		fmt.Fprintln(stdout, "\nTo do by hand:", s)
	}

	return moveRunnerName(stdout)
}

// wardenOnSystemContainerd reports whether the warden's config still points
// it at the system containerd, as install.sh wrote it.
func wardenOnSystemContainerd() (bool, error) {
	b, err := os.ReadFile(wardenConfig)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var cfg struct {
		CRISocket string `json:"cri_socket"`
	}
	if err := json.Unmarshal(b, &cfg); err != nil {
		return false, fmt.Errorf("%s: %w", wardenConfig, err)
	}
	return cfg.CRISocket == systemContainerdSocket, nil
}

// removeSystemPods removes the pods the warden made in the system containerd:
// those carrying its run-id label. Every other pod, and every image, stays.
func removeSystemPods(stdout io.Writer) error {
	if !unitActive("containerd") || !exists(systemContainerdSocket) {
		return nil
	}
	c, err := cri.New(systemContainerdSocket)
	if err != nil {
		return err
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), systemCRITimeout)
	defer cancel()
	pods, err := c.Pods(ctx)
	if err != nil {
		return fmt.Errorf("listing the system containerd's pods to remove allmyram's: %w", err)
	}
	for _, p := range pods {
		runID, ok := p.Labels[warden.LabelRunID]
		if !ok {
			continue
		}
		if err := c.RemovePod(ctx, p.ID); err != nil {
			return fmt.Errorf("removing allmyram's pod %s (run %s) from the system containerd: %w", p.ID, runID, err)
		}
		fmt.Fprintf(stdout, "removed pod %s of run %s from the system containerd\n", p.ID, runID)
	}
	return nil
}

// restoreSystemContainerd puts the system containerd's config back as it was
// before install.sh, when install.sh's is unchanged, and restarts containerd
// if it is running on allmyram's config. It reports whether the config is
// restored, false when an edited one was left in place.
func restoreSystemContainerd(stdout io.Writer) (restored bool, err error) {
	current, err := os.ReadFile(containerdConfig)
	configExists := err == nil
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false, err
	}
	gid, err := lookupGID("allmyram-warden")
	if err != nil {
		gid = -1 // no gid install.sh could have written
	}
	action := decideSystemConfig(current, configExists, exists(legacyConfigBackup), gid)
	changed := false
	switch action {
	case putBackConfig:
		if err := os.Rename(legacyConfigBackup, containerdConfig); err != nil {
			return false, err
		}
		fmt.Fprintf(stdout, "put back %s from %s\n", containerdConfig, legacyConfigBackup)
		changed = true
	case removeConfig:
		if err := os.Remove(containerdConfig); err != nil {
			return false, err
		}
		fmt.Fprintf(stdout, "removed install.sh's %s: there was none before it\n", containerdConfig)
		changed = true
	case leaveConfig:
		fmt.Fprintf(stdout, "left %s: it changed since install.sh wrote it\n", containerdConfig)
		return false, nil
	}

	// Restarted only if it is running, and only while it runs on allmyram's
	// config: one put back by an interrupted run counts too.
	if !unitActive("containerd") {
		return true, nil
	}
	if !changed {
		onLegacy, err := systemContainerdOnLegacyConfig()
		if err != nil {
			fmt.Fprintf(stdout, "warning: could not ask the system containerd which config it runs (%v); restart it if it still has the runsc runtime: sudo systemctl restart containerd\n", err)
			return true, nil
		}
		if !onLegacy {
			return true, nil
		}
	}
	if err := run("systemctl", "restart", "containerd"); err != nil {
		journalTail("containerd", 10, stdout)
		return true, fmt.Errorf("restarting the system containerd on its restored config: %w", err)
	}
	fmt.Fprintln(stdout, "restarted containerd")
	return true, nil
}

// systemContainerdOnLegacyConfig reports whether the running system
// containerd still has install.sh's runsc runtime, set up by
// allmyram-runsc.toml.
func systemContainerdOnLegacyConfig() (bool, error) {
	if !exists(systemContainerdSocket) {
		return false, nil
	}
	c, err := cri.New(systemContainerdSocket)
	if err != nil {
		return false, err
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), systemCRITimeout)
	defer cancel()
	hs, err := c.RuntimeHandlers(ctx)
	if err != nil {
		return false, err
	}
	for _, h := range hs {
		if h.ConfigPath == legacyRunscConfig {
			return true, nil
		}
	}
	return false, nil
}

// moveRunnerName moves the name install.sh kept in /etc/allmyram/runner-name
// into install.json, unless the record already names the runner.
func moveRunnerName(stdout io.Writer) error {
	b, err := os.ReadFile(legacyRunnerName)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	rec, err := ReadRecord(RecordPath)
	if err != nil {
		return err
	}
	if name := strings.TrimSpace(string(b)); rec.Runner == nil && name != "" {
		rec.Runner = &RunnerRecord{Name: name}
		if err := WriteRecord(RecordPath, rec); err != nil {
			return err
		}
	}
	if err := os.Remove(legacyRunnerName); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "moved %s into %s\n", legacyRunnerName, RecordPath)
	return nil
}
