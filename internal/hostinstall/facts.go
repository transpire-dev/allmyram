// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package hostinstall

import "allmyram.org/internal/preflight"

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
	// HostKeyExists, Joined and SinkJoined say whether the runner's host key,
	// the runner's trust.json and the sink's trust.json exist.
	HostKeyExists, Joined, SinkJoined bool
	// PolkitRulesDir is true when /etc/polkit-1/rules.d exists. polkit owns it,
	// so install does not create it.
	PolkitRulesDir bool
	// HostPayload is true when this binary carries the gVisor payload for Arch.
	HostPayload bool
	// UDPBuffers are the host's UDP socket buffer limits.
	UDPBuffers UDPBufferFacts
	// RunnerTools are the problems with the host tools the runner runs, as
	// its unit will run them.
	RunnerTools []preflight.Problem
}
