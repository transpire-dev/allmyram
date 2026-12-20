// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

// Package jobslice gives each job its own systemd slice carrying the job's
// limits. gVisor only honours resource limits that sit on the sandbox's
// cgroup, and the warden may not write cgroups itself, so it asks systemd
// (over D-Bus, authorised by a polkit rule) to make and remove one transient
// slice per job. Putting job cgroups in slices of their own also keeps them
// out of the warden's unit.
package jobslice

import (
	"fmt"
	"path"
	"regexp"
	"strings"

	"github.com/coreos/go-systemd/v22/dbus"
	godbus "github.com/godbus/dbus/v5"

	"allmyram.org/job"
)

// cgroupRoot is where the unified cgroup hierarchy is mounted.
const cgroupRoot = "/sys/fs/cgroup"

var (
	runIDPattern  = regexp.MustCompile(`^r-[0-9a-f]{16}$`)
	parentPattern = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*\.slice$`)
)

func checkRunID(runID string) error {
	if !runIDPattern.MatchString(runID) {
		return fmt.Errorf("jobslice: run ID %q is not of the form r-<16 hex digits>", runID)
	}
	return nil
}

// ValidParent reports whether parent is a slice name Name can extend: lower
// case words joined by single dashes, then ".slice". The polkit rule matches
// the same shape, and systemd reads a dash as nesting.
func ValidParent(parent string) error {
	if !parentPattern.MatchString(parent) {
		return fmt.Errorf("jobslice: parent %q is not a slice name like allmyram-jobs.slice", parent)
	}
	return nil
}

// Name is the job's slice, a child of parent. The run ID's dash becomes an
// underscore because systemd would otherwise nest the slice one level deeper
// at the dash.
func Name(parent, runID string) string {
	return strings.TrimSuffix(parent, ".slice") + "-" + strings.ReplaceAll(runID, "-", "_") + ".slice"
}

// Dir is the job slice's cgroup directory. systemd nests slices by the dashes
// in their names, so allmyram-jobs-r_x.slice lives in allmyram.slice's
// allmyram-jobs.slice.
func Dir(parent, runID string) string {
	name := Name(parent, runID)
	words := strings.Split(strings.TrimSuffix(name, ".slice"), "-")
	elems := []string{cgroupRoot}
	for i := range words {
		elems = append(elems, strings.Join(words[:i+1], "-")+".slice")
	}
	return path.Join(elems...)
}

// microsPerMilli converts CPU millicores to the microseconds of CPU time per
// second that CPUQuotaPerSecUSec counts.
const microsPerMilli = 1000

// Properties are the slice's unit properties: the job's limits, plus a
// description. CPUWeight 0 is systemd's "idle" weight, which writes
// cpu.idle = 1. The kernel treats an idle cgroup as low priority relative to
// its peers only, and a job slice's peers are the other job slices. Jobs
// yield to the host's own processes through allmyram.slice, which a runner
// host's install makes idle too (deploy/linux/allmyram-slice-yield.conf).
// Limits outside
// job's bounds are refused, so no conversion below can overflow.
func Properties(runID string, l job.Limits) ([]dbus.Property, error) {
	if err := l.Validate(); err != nil {
		return nil, fmt.Errorf("jobslice: %w", err)
	}
	return []dbus.Property{
		dbus.PropDescription("allmyram job " + runID),
		{Name: "MemoryMax", Value: godbus.MakeVariant(uint64(l.MemoryBytes))},
		{Name: "MemorySwapMax", Value: godbus.MakeVariant(uint64(0))},
		{Name: "CPUQuotaPerSecUSec", Value: godbus.MakeVariant(uint64(l.CPUMillis * microsPerMilli))},
		{Name: "CPUWeight", Value: godbus.MakeVariant(uint64(0))},
		{Name: "TasksMax", Value: godbus.MakeVariant(uint64(l.Pids))},
	}, nil
}
