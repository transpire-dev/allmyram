// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package hostinstall

import (
	"cmp"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// UninstallPlan is what uninstall removes. The roles say which role's
// pieces go; Shared is what the roles use in common (the binaries), which
// goes only when no role is left. The Purge fields also remove that part's
// settings, keys and data. Keep is the install record that stays.
type UninstallPlan struct {
	Runner, Sink, Shared                bool
	PurgeRunner, PurgeSink, PurgeShared bool
	Keep                                Record
	// DataDir is the runner's data directory as the record had it before
	// this uninstall: where a purge looks for what to remove.
	DataDir string
}

// ErrNothingInstalled is planUninstall's error for a host whose record names
// no role, when there is nothing to purge either.
var ErrNothingInstalled = errors.New("nothing installed: " + RecordPath + " records no role; uninstall --purge removes anything an interrupted install left")

// planUninstall decides what removing role (every recorded role when role is
// empty) takes off a host whose record is r.
func planUninstall(r Record, role Role, purge bool) (UninstallPlan, error) {
	var p UninstallPlan
	p.DataDir = cmp.Or(r.DataDir, libDir)
	switch role {
	case "":
		p.Runner, p.Sink = r.Runner != nil, r.Sink != nil
		if !p.Runner && !p.Sink {
			if !purge {
				return p, ErrNothingInstalled
			}
			// After a complete uninstall, --purge still removes what it
			// kept. Each purge step looks at the host first.
			p.Runner, p.Sink = true, true
		}
	case RoleRunner:
		if r.Runner == nil {
			return p, fmt.Errorf("no runner installed: %s has no runner", RecordPath)
		}
		p.Runner = true
	case RoleSink:
		if r.Sink == nil {
			return p, fmt.Errorf("no sink installed: %s has no sink", RecordPath)
		}
		p.Sink = true
	default:
		return p, fmt.Errorf("unknown role %q: use runner or sink", role)
	}
	p.Keep = r
	if p.Runner {
		p.Keep.Runner = nil
	}
	if p.Sink {
		p.Keep.Sink = nil
	}
	p.Shared = p.Keep.Runner == nil && p.Keep.Sink == nil
	p.PurgeRunner = purge && p.Runner
	// A runner uninstalled earlier with a sink still here has left its data
	// directory in the record: purging every role takes it.
	if purge && role == "" && !p.Runner && r.DataDir != "" {
		p.PurgeRunner = true
	}
	if p.PurgeRunner {
		p.Keep.DataDir = ""
	}
	p.PurgeSink = purge && p.Sink
	p.PurgeShared = purge && p.Shared
	return p, nil
}

// mountPoints reads the mount points from the text of /proc/self/mountinfo,
// whose fifth field is the mount point with spaces, tabs, newlines and
// backslashes written as octal escapes.
func mountPoints(mountinfo string) []string {
	var points []string
	for _, line := range strings.Split(mountinfo, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 5 {
			continue
		}
		points = append(points, unescapeMountPath(fields[4]))
	}
	return points
}

func unescapeMountPath(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) {
			if n, err := strconv.ParseUint(s[i+1:i+4], 8, 8); err == nil {
				b.WriteByte(byte(n))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// mountsUnder is the mount points at or below root, deepest first, so
// unmounting them in order never meets a busy parent. Nothing outside root
// is listed, and a sibling that merely shares root's prefix
// (/run/allmyram-warden for /run/allmyram) is not below it.
func mountsUnder(root string, points []string) []string {
	root = strings.TrimRight(root, "/")
	var under []string
	for _, p := range points {
		if p == root || strings.HasPrefix(p, root+"/") {
			under = append(under, p)
		}
	}
	sort.SliceStable(under, func(i, j int) bool {
		di, dj := strings.Count(under[i], "/"), strings.Count(under[j], "/")
		if di != dj {
			return di > dj
		}
		return len(under[i]) > len(under[j])
	})
	return under
}

// PlanUninstall is planUninstall for the command.
func PlanUninstall(r Record, role Role, purge bool) (UninstallPlan, error) {
	return planUninstall(r, role, purge)
}
