// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package hostinstall

import (
	"os"
	"path/filepath"
	"strings"
)

// ioWeightNote is what install says on a host where IOWeight does nothing.
const ioWeightNote = "note: jobs yield the CPU to this machine's own work, but not the disk: " +
	"IOWeight needs a disk on the BFQ scheduler or io.cost turned on, and this host has neither"

// ioWeightWorks reports whether a cgroup's io.weight changes anything on
// this host: some disk uses the BFQ scheduler, or io.cost is on for one.
// sysDir is /sys.
func ioWeightWorks(sysDir string) bool {
	schedulers, _ := filepath.Glob(filepath.Join(sysDir, "block/*/queue/scheduler"))
	for _, p := range schedulers {
		// The scheduler in use is the one in brackets.
		if b, err := os.ReadFile(p); err == nil && strings.Contains(string(b), "[bfq]") {
			return true
		}
	}
	b, _ := os.ReadFile(filepath.Join(sysDir, "fs/cgroup/io.cost.qos"))
	for _, line := range strings.Split(string(b), "\n") {
		if strings.Contains(" "+line+" ", " enable=1 ") {
			return true
		}
	}
	return false
}
