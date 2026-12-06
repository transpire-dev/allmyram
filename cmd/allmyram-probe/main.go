// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

// Command allmyram-probe runs inside a job's container and reports what is
// on the job's discarded filesystem: statfs totals, and with walk the largest
// directories, for each root. See allmyram-probe help.
//
//	allmyram-probe statfs [ROOT...]
//	allmyram-probe walk [flags] [ROOT...]
package main

import (
	"os"

	"allmyram.org/internal/probe"
)

func main() {
	os.Exit(probe.Main(os.Args[1:], os.Stdout, os.Stderr))
}
