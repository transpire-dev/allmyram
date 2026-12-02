// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

//go:build linux

package hostinstall

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"

	"allmyram.org/deploy"
)

const (
	etcDir           = "/etc/allmyram"
	sinkUnitPath     = "/etc/systemd/system/allmyram-sink.service"
	sinkTrustPath    = "/var/lib/allmyram-sink/state/trust.json"
	containerdConfig = "/etc/containerd/config.toml"
)

// installTools are every command PlanInstall may ask for.
var installTools = []string{"ip", "nft", "setfacl", "useradd", "groupadd", "gpasswd", "systemctl", "journalctl", "ssh-keygen", "semanage", "restorecon"}

// GatherFacts reads what PlanInstall decides from: root, systemd (the
// /run/systemd/system directory systemd creates at boot), cgroup v2
// (/sys/fs/cgroup/cgroup.controllers, which only the unified hierarchy has),
// SELinux (/sys/fs/selinux/enforce), the commands on PATH, and allmyram's own
// files. A missing file is a fact, not an error.
func GatherFacts() (Facts, error) {
	f := Facts{
		EUID:          os.Geteuid(),
		SudoUser:      os.Getenv("SUDO_USER"),
		Arch:          runtime.GOARCH,
		Tools:         map[string]bool{},
		Systemd:       exists("/run/systemd/system"),
		CgroupV2:      exists("/sys/fs/cgroup/cgroup.controllers"),
		HostKeyExists: exists(filepath.Join(etcDir, "runner-host-key")),
		Joined:        exists(filepath.Join(etcDir, "trust.json")),
		SinkJoined:    exists(sinkTrustPath),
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
	if b, err := os.ReadFile(filepath.Join(etcDir, "runner-name")); err == nil {
		f.RunnerName = strings.TrimSpace(string(b))
	} else if !errors.Is(err, fs.ErrNotExist) {
		return Facts{}, err
	}

	// install.sh left at least one of these; this installer leaves none. The
	// migration moves runner-name last, so a host it has not finished stays
	// recognised.
	cfg, _ := os.ReadFile(containerdConfig)
	f.InstallShHost = exists(containerdConfig+".before-allmyram-install") ||
		bytes.Contains(cfg, []byte(installShConfigTag)) ||
		(exists("/usr/local/bin/runsc") && exists("/etc/containerd/allmyram-runsc.toml")) ||
		exists(legacyRunnerName)

	f.SinkUnitName = sinkUnitName(sinkUnitPath)
	_, e := deploy.HostPayload.Open("hostpayload/linux-" + runtime.GOARCH + "/payload.tar.zst")
	f.HostPayload = e == nil

	_, uerr := user.Lookup("allmyram-helper")
	f.LegacyHelper = uerr == nil || exists("/var/lib/allmyram/helper")
	return f, nil
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// sinkUnitName returns the --name of the unit file at path, "" when there is
// no unit or its name is a systemd specifier such as %H.
func sinkUnitName(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "ExecStart=") {
			continue
		}
		fields := strings.Fields(line)
		for i, w := range fields {
			var v string
			switch {
			case w == "--name" && i+1 < len(fields):
				v = fields[i+1]
			case strings.HasPrefix(w, "--name="):
				v = strings.TrimPrefix(w, "--name=")
			default:
				continue
			}
			if strings.Contains(v, "%") {
				return ""
			}
			return v
		}
	}
	return ""
}
