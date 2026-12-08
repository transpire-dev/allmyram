// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package hostinstall

import (
	"flag"
	"fmt"
	"io"
)

// Inputs is what the owner passed to allmyram-warden install. GPU and
// AutoUpdate are stored for later plans to act on; an empty GPU or AutoUpdate
// means keep what install.json has. RoleGiven says --role was on the command
// line rather than defaulted.
type Inputs struct {
	Role                           Role
	RoleGiven                      bool
	Join                           bool
	Name, HostKey, Registries, GPU string
	AutoUpdate                     string
	// DataDir is --data-dir: where the runner keeps job data. Empty means
	// keep what the record has, else the default.
	DataDir string
}

// runnerOnlyFlags mean nothing to a sink.
var runnerOnlyFlags = []string{"host-key", "registries", "gpu", "data-dir"}

// ParseInstallFlags parses the install subcommand's flags; ok is false when
// the caller should return code.
func ParseInstallFlags(args []string, stderr io.Writer) (in Inputs, code int, ok bool) {
	fs := flag.NewFlagSet("install", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprint(stderr, "usage: allmyram-warden install [flags]\n\n"+
			"Install allmyram on this host (run as root). It takes allmyram and the\n"+
			"gVisor payload from beside its own executable. --name, --host-key,\n"+
			"--registries, --gpu, --data-dir and --auto-update are stored, so a rerun without\n"+
			"them keeps what the last install stored; --join is not repeated by a\n"+
			"rerun.\n\nflags:\n")
		fs.PrintDefaults()
	}
	role := fs.String("role", string(RoleRunner), "what this host does for the owner: runner or sink. A host whose only role is a sink needs --role every time")
	join := fs.Bool("join", false, "join the owner's hoard by invite. On the laptop run `allmyram invite`; install asks for the invite (on the terminal, or one line of stdin), then runs `allmyram join` as allmyram-runner: compare the fingerprint it shows with the laptop's, and approve on the laptop. Not stored: pass it on every join and every rejoin (a new owner key, say). The invite is never an argument, so ps and shell history cannot show it")
	name := fs.String("name", "", "host name, the host certificate's principal (default: the short hostname)")
	hostKey := fs.String("host-key", "", "use this host private key (and its public half, FILE.pub) instead of generating one; a new host key needs a new join, so the stored host certificate is dropped (runner only)")
	registries := fs.String("registries", "", "the owner's registry allowlist, one host[:port] per line (# comments allowed), kept as /etc/allmyram/registries; without one the warden's defaults apply (delete that file and rerun to return to them) (runner only)")
	gpu := fs.String("gpu", "", "GPU use for jobs: auto or off (default: what install.json records, else auto); stored (runner only)")
	dataDir := fs.String("data-dir", "", "where the runner keeps job data: staging, workspaces, scratch pads, logs and the files behind jobs' root filesystems (default: what install.json records, else /var/lib/allmyram). The runner keeps its free-space floor on this filesystem. Needs an empty directory, or one a previous install made; changing it on an installed runner needs an uninstall first (runner only)")
	autoUpdate := fs.String("auto-update", "", "update allmyram automatically: on or off; stored (default: keep what install.json has)")

	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return Inputs{}, 0, false
		}
		return Inputs{}, 2, false
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "allmyram-warden install: unexpected arguments: %v\n", fs.Args())
		fs.Usage()
		return Inputs{}, 2, false
	}

	// Validated only when given: an absent --gpu or --auto-update keeps what
	// install.json has, and an empty one is refused.
	given := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { given[f.Name] = true })

	if given["data-dir"] && *dataDir == "" {
		fmt.Fprintln(stderr, "allmyram-warden install: --data-dir must name a directory")
		return Inputs{}, 2, false
	}
	switch Role(*role) {
	case RoleRunner, RoleSink:
	default:
		fmt.Fprintf(stderr, "allmyram-warden install: --role must be runner or sink, got %q\n", *role)
		return Inputs{}, 2, false
	}
	if given["gpu"] && *gpu != "auto" && *gpu != "off" {
		fmt.Fprintf(stderr, "allmyram-warden install: --gpu must be auto or off, got %q\n", *gpu)
		return Inputs{}, 2, false
	}
	if given["auto-update"] && *autoUpdate != "on" && *autoUpdate != "off" {
		fmt.Fprintf(stderr, "allmyram-warden install: --auto-update must be on or off, got %q\n", *autoUpdate)
		return Inputs{}, 2, false
	}
	if Role(*role) == RoleSink {
		for _, f := range runnerOnlyFlags {
			if given[f] {
				fmt.Fprintf(stderr, "allmyram-warden install: --%s is for a runner and does nothing with --role sink\n", f)
				return Inputs{}, 2, false
			}
		}
	}

	return Inputs{
		Role: Role(*role), RoleGiven: given["role"], Join: *join, Name: *name, HostKey: *hostKey,
		Registries: *registries, GPU: *gpu, AutoUpdate: *autoUpdate, DataDir: *dataDir,
	}, 0, true
}
