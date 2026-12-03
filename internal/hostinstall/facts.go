// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package hostinstall

// Facts is what GatherFacts found out about the host. PlanInstall decides from
// Facts and Inputs alone, so tests build Facts by hand.
type Facts struct {
	EUID                     int
	SudoUser, Hostname, Arch string
	Systemd, CgroupV2        bool
	// SELinuxPresent is true when SELinux is on, enforcing or permissive: install
	// labels allmyram's paths either way. SELinuxEnforcing is the enforcing case.
	SELinuxPresent, SELinuxEnforcing bool
	// Tools says which of the commands install needs are on PATH.
	Tools  map[string]bool
	Record Record
	// RunnerName is the legacy /etc/allmyram/runner-name install.sh wrote.
	RunnerName string
	// InstallShHost is true when install.sh set this host up.
	InstallShHost bool
	// HostKeyExists, Joined and SinkJoined say whether the runner's host key,
	// the runner's trust.json and the sink's trust.json exist.
	HostKeyExists, Joined, SinkJoined bool
	// SinkUnitName is the --name of a hand-installed allmyram-sink unit, "" if
	// there is none.
	SinkUnitName string
	// OSFamily is "fedora", "debian" or "", from /etc/os-release; it picks the
	// package lookup a missing-command error suggests.
	OSFamily string
	// HostPayload is true when this binary carries the gVisor payload for Arch.
	HostPayload bool
	// LegacyHelper is true when an allmyram-helper user or
	// /var/lib/allmyram/helper survives from before the warden's rename.
	LegacyHelper bool
}
