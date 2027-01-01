// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

// Command allmyram is the owner's and client's CLI for running jobs on idle machines.
package main

import (
	"flag"
	"fmt"
	"io"
	"os"

	"allmyram.org/internal/tunnel"
	"allmyram.org/internal/version"
)

const usage = `usage: allmyram <command> [flags]

commands:
  run                run a command on a runner against a snapshot of this working tree
  attach             follow a run's output until it ends
  forward            open a port a run serves on this laptop
  status             print a run's state
  cancel             stop a run
  artifacts          fetch a run's artifacts, when run or attach did not
  runs               list the runs this laptop submitted
  archive            save run history or sink telemetry for offline use
  hoard              show the health of every runner, the sink and this laptop's keys
  watch              print the hoard as it changes, one JSON event a line
  serve              answer the hoard's questions over HTTP on loopback, for the Mac app
  client-key         print this client's tailcat node key, creating it the first time

  init               set up this laptop from the owner key (Hoard's, or one in an ssh-agent)
  invite             invite a runner to join, and approve it
  info               print the laptop's keys, certificates, runners and revocations
  setup-state        print, as JSON, whether this laptop is set up (for Hoard)
  renew-day-key      get a new day key now, before leaving agents running
  renew              send a runner or the sink a new host certificate after it expired
  revoke             revoke a client key on every runner
  rotate-client-key  replace this laptop's client key and revoke the old one
  remove             stop trusting and using a runner or a sink
  sync-sink          send the sink the list of runners
  sink-query         run one of the sink's named queries and print its rows

  join               join this runner to the owner's laptop (the installer runs it)
  runner             run the runner service on a host that lends its idle time
  sink               run the sink, which collects the runners' telemetry
  install            install or upgrade this Mac as a runner (macOS only)
  proxy              serve the egress proxy alone, inside the Mac runner's VM
  git-ssh            git's ssh during run (not for direct use)
  fetch              download a file over HTTPS without privileges (the installer runs it)
  link-cli           make ~/.local/bin/allmyram a link to this binary
  link-skill         install the using-allmyram skill for coding agents

Run "allmyram <command> -h" for details, or "allmyram --version" for this
binary's version.
`

func main() {
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

// run dispatches one allmyram invocation and returns its exit status:
// 0 success, 1 operation failed, 2 usage error. run and attach instead exit
// with the job's status, or one of client's Exit statuses (122, 123, 124,
// 125, 126, 130), as forward does once the run has ended; git-ssh exits with
// the remote command's status, or 255, as ssh does.
func run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	switch args[0] {
	case "run":
		return runRun(args[1:], stdout, stderr)
	case "attach":
		return runAttach(args[1:], stdout, stderr)
	case "forward":
		return runForward(args[1:], stdout, stderr)
	case "status":
		return runStatus(args[1:], stdout, stderr)
	case "cancel":
		return runCancel(args[1:], stdout, stderr)
	case "artifacts":
		return runArtifacts(args[1:], stdout, stderr)
	case "runs":
		return runRuns(args[1:], stdout, stderr)
	case "archive":
		return runArchive(args[1:], stdout, stderr)
	case "hoard":
		return runHoard(args[1:], stdout, stderr)
	case "watch":
		return runWatch(args[1:], stdout, stderr)
	case "serve":
		return runServe(args[1:], stdin, stdout, stderr)
	case "client-key":
		return runClientKey(args[1:], stdout, stderr)
	case "git-ssh":
		return runGitSSH(args[1:], stdin, stdout, stderr)
	case "tunnel":
		return tunnel.Main(args[1:], stderr)
	case "init":
		return runInit(args[1:], stdout, stderr)
	case "invite":
		return runInvite(args[1:], stdin, stdout, stderr)
	case "info":
		return runInfo(args[1:], stdout, stderr)
	case "renew-day-key":
		return runRenewDayKey(args[1:], stdout, stderr)
	case "renew":
		return runRenew(args[1:], stdout, stderr)
	case "revoke":
		return runRevoke(args[1:], stdout, stderr)
	case "rotate-client-key":
		return runRotateClientKey(args[1:], stdout, stderr)
	case "remove":
		return runRemove(args[1:], stdout, stderr)
	case "sync-sink":
		return runSyncSink(args[1:], stdout, stderr)
	case "sink-query":
		return runSinkQuery(args[1:], stdin, stdout, stderr)
	case "join":
		return runJoin(args[1:], stdin, stdout, stderr)
	case "fetch":
		return runFetch(args[1:], stdout, stderr)
	case "runner":
		return runRunner(args[1:], stdout, stderr)
	case "sink":
		return runSink(args[1:], stderr)
	case "proxy":
		return runProxy(args[1:], stdout, stderr)
	case "install":
		return runInstall(args[1:], stdin, stdout, stderr)
	case "setup-state":
		return runSetupState(args[1:], stdout, stderr)
	case "link-cli":
		return runLinkCLI(args[1:], stdout, stderr)
	case "link-skill":
		return runLinkSkill(args[1:], stdout, stderr)
	case "--version", "-version":
		if len(args) > 1 {
			fmt.Fprintf(stderr, "allmyram: --version takes no arguments\n%s", usage)
			return 2
		}
		fmt.Fprint(stdout, version.Describe("allmyram"))
		return 0
	default:
		fmt.Fprintf(stderr, "allmyram: unknown command %q\n%s", args[0], usage)
		return 2
	}
}

// newFlagSet makes a flag set whose -h text is "Use <when>" followed by the flags.
func newFlagSet(name, when string, stderr io.Writer) *flag.FlagSet {
	return newFlagSetWithArgs(name, "", when, stderr)
}

// newFlagSetWithArgs is newFlagSet for a command that also takes positional
// arguments, named in operands (such as "RUNNER") on the usage line.
func newFlagSetWithArgs(name, operands, when string, stderr io.Writer) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	if operands != "" {
		operands = " " + operands
	}
	fs.Usage = func() {
		fmt.Fprintf(stderr, "usage: allmyram %s [flags]%s\n\nUse %s\n\nflags:\n", name, operands, when)
		fs.PrintDefaults()
	}
	return fs
}

// parseFlagsWithArgs parses args, which must leave exactly n positional
// arguments, and returns them; ok is false when the caller should return code.
func parseFlagsWithArgs(fs *flag.FlagSet, args []string, n int) (operands []string, code int, ok bool) {
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return nil, 0, false
		}
		return nil, 2, false
	}
	if fs.NArg() != n {
		fmt.Fprintf(fs.Output(), "allmyram %s: want %d argument(s), got %q\n", fs.Name(), n, fs.Args())
		fs.Usage()
		return nil, 2, false
	}
	return fs.Args(), 0, true
}

// parseFlags parses args; ok is false when the caller should return code.
func parseFlags(fs *flag.FlagSet, args []string) (code int, ok bool) {
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0, false
		}
		return 2, false
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(fs.Output(), "allmyram %s: unexpected arguments: %v\n", fs.Name(), fs.Args())
		fs.Usage()
		return 2, false
	}
	return 0, true
}

// requiredFlag is a string flag that must be non-empty.
type requiredFlag struct{ name, value string }

// requireFlags reports a usage error for the first required flag left empty.
func requireFlags(fs *flag.FlagSet, stderr io.Writer, flags ...requiredFlag) bool {
	for _, f := range flags {
		if f.value == "" {
			fmt.Fprintf(stderr, "allmyram %s: --%s is required\n", fs.Name(), f.name)
			return false
		}
	}
	return true
}
