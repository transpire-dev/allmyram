// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

//go:build linux

package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"allmyram.org/internal/hostinstall"
)

// uninstall runs `allmyram-warden uninstall`: it removes what install added,
// for the role named or for every recorded role.
func uninstall(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("allmyram-warden uninstall", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprint(stderr, `usage: sudo allmyram-warden uninstall [--role runner|sink] [--purge]

Removes what install added: the role named, or every recorded role. What the
roles share (the binaries) goes once no role is left. It keeps /etc/allmyram,
the rest of /var/lib/allmyram and the users, so a reinstall needs no new
join, unless --purge.

flags:
`)
		fs.PrintDefaults()
	}
	role := fs.String("role", "", "remove only this role: runner or sink (default: every recorded role)")
	purge := fs.Bool("purge", false, "also remove settings, keys, data and users, except what a remaining role needs")
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "allmyram-warden uninstall: unexpected arguments: %v\n", fs.Args())
		return 2
	}
	switch hostinstall.Role(*role) {
	case "", hostinstall.RoleRunner, hostinstall.RoleSink:
	default:
		fmt.Fprintf(stderr, "allmyram-warden uninstall: --role must be runner or sink, got %q\n", *role)
		return 2
	}
	fail := func(err error) int {
		fmt.Fprintf(stderr, "allmyram-warden uninstall: %v\n", err)
		return 1
	}
	if os.Geteuid() != 0 {
		return fail(fmt.Errorf("run it as root: sudo allmyram-warden uninstall"))
	}
	rec, err := hostinstall.ReadRecord(hostinstall.RecordPath)
	if err != nil {
		return fail(err)
	}
	plan, err := hostinstall.PlanUninstall(rec, hostinstall.Role(*role), *purge)
	if errors.Is(err, hostinstall.ErrNothingInstalled) {
		fmt.Fprintln(stdout, "nothing installed")
		return 0
	}
	if err != nil {
		return fail(err)
	}
	if err := hostinstall.ApplyUninstall(plan, stdout); err != nil {
		return fail(err)
	}
	fmt.Fprintln(stdout, "done")
	return 0
}
