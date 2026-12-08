// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

//go:build linux

package hostinstall

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"allmyram.org/deploy"
	"allmyram.org/internal/hostrender"
	"allmyram.org/internal/preflight"
)

const (
	etcDir        = "/etc/allmyram"
	sinkTrustPath = "/var/lib/allmyram-sink/state/trust.json"
)

// installTools are every command PlanInstall may ask for.
var installTools = []string{"ip", "nft", "setfacl", "useradd", "groupadd", "gpasswd", "systemctl", "journalctl", "pkcheck", "ssh-keygen", "semanage", "restorecon"}

// GatherFacts reads what PlanInstall decides from: root, systemd (the
// /run/systemd/system directory systemd creates at boot), cgroup v2
// (/sys/fs/cgroup/cgroup.controllers, which only the unified hierarchy has),
// SELinux (/sys/fs/selinux/enforce), the commands on PATH, the UDP buffer
// limits, the runner's tools on the PATH its unit sets, and allmyram's own
// files. A missing file is a fact, not an error.
func GatherFacts() (Facts, error) {
	f := Facts{
		EUID:           os.Geteuid(),
		SudoUser:       os.Getenv("SUDO_USER"),
		Arch:           runtime.GOARCH,
		Tools:          map[string]bool{},
		Systemd:        exists("/run/systemd/system"),
		CgroupV2:       exists("/sys/fs/cgroup/cgroup.controllers"),
		HostKeyExists:  exists(filepath.Join(etcDir, "runner-host-key")),
		Joined:         exists(filepath.Join(etcDir, "trust.json")),
		SinkJoined:     exists(sinkTrustPath),
		PolkitRulesDir: exists(filepath.Dir(polkitRule)),
	}
	// root is not someone to add to a group.
	if f.SudoUser == "root" {
		f.SudoUser = ""
	}
	var err error
	if f.Hostname, err = os.Hostname(); err != nil {
		return Facts{}, err
	}
	if b, err := os.ReadFile("/sys/fs/selinux/enforce"); err == nil {
		f.SELinuxPresent = true
		f.SELinuxEnforcing = strings.TrimSpace(string(b)) == "1"
	}
	for _, t := range installTools {
		_, err := exec.LookPath(t)
		f.Tools[t] = err == nil
	}
	if f.Record, err = ReadRecord(RecordPath); err != nil {
		return Facts{}, err
	}
	_, e := deploy.HostPayload.Open("hostpayload/linux-" + runtime.GOARCH + "/payload.tar.zst")
	f.HostPayload = e == nil
	if f.UDPBuffers, err = readUDPBufferFacts(procSysDir, udpBufferDropIn); err != nil {
		return Facts{}, err
	}
	// Only PATH: the unit gives the runner nothing else that changes which
	// git runs, or what it says its version is.
	f.RunnerTools = preflight.Check(context.Background(), []string{"PATH=" + hostrender.RunnerPATH}, "")
	return f, nil
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
