// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package hostinstall

import (
	"bytes"
	"strconv"

	"allmyram.org/deploy"
)

// installShConfigTag is in the first line of the containerd config install.sh
// wrote; nothing this installer writes has it.
const installShConfigTag = "config for an allmyram runner host"

// legacyRunscConfig is gVisor's settings for install.sh's runsc runtime,
// which its containerd config names.
const legacyRunscConfig = "/etc/containerd/allmyram-runsc.toml"

// legacyConfigUnchanged reports whether current is byte for byte the system
// containerd config install.sh wrote on a host whose allmyram-warden group
// has gid wardenGID: deploy/linux/legacy/containerd-cri-1.7.toml with the gid
// put in, as install.sh's sed did.
func legacyConfigUnchanged(current []byte, wardenGID int) bool {
	tmpl, err := deploy.Linux.ReadFile("linux/legacy/containerd-cri-1.7.toml")
	if err != nil {
		return false
	}
	rendered := bytes.ReplaceAll(tmpl, []byte("@ALLMYRAM_WARDEN_GID@"), []byte(strconv.Itoa(wardenGID)))
	return bytes.Equal(current, rendered)
}

// systemConfigAction is what the migration does with the system containerd's
// config.
type systemConfigAction int

const (
	// putBackConfig: the config is install.sh's; put back the one it
	// replaced, kept as config.toml.before-allmyram-install.
	putBackConfig systemConfigAction = iota
	// removeConfig: the config is install.sh's and there was none before it,
	// so containerd goes back to its built-in defaults.
	removeConfig
	// configRestored: neither install.sh's config nor its backup is left,
	// and the config does not name install.sh's runsc settings, as an
	// earlier run (or the owner) left it.
	configRestored
	// leaveConfig: the config was edited since install.sh wrote it, so it
	// stays, with the backup, for the owner to sort out by hand.
	leaveConfig
)

func (a systemConfigAction) String() string {
	return [...]string{"put back", "remove", "already restored", "leave"}[a]
}

// decideSystemConfig decides what to do with the system containerd's config,
// current, from whether it and install.sh's backup of the one before it
// exist. Only a config still exactly as install.sh wrote it is replaced, and
// one that still names install.sh's runsc settings counts as edited, so the
// files it names stay.
func decideSystemConfig(current []byte, configExists, backupExists bool, wardenGID int) systemConfigAction {
	switch {
	case configExists && legacyConfigUnchanged(current, wardenGID):
		if backupExists {
			return putBackConfig
		}
		return removeConfig
	case !backupExists && !bytes.Contains(current, []byte(installShConfigTag)) &&
		!bytes.Contains(current, []byte(legacyRunscConfig)):
		return configRestored
	default:
		return leaveConfig
	}
}
