// Command allmyram is the owner's and client's CLI for running jobs on idle machines.
package main

import (
	"flag"
	"fmt"
	"io"
	"os"
)

const usage = `usage: allmyram <command> [flags]

commands:
  run         run a command on a runner against a snapshot of this working tree
  attach      follow a run's output until it ends
  status      print a run's state
  cancel      stop a run
  client-key  print this client's tailcat node key, creating it the first time
  ca          create the root CA and sign client and runner host certificates
  keygen      generate an ed25519 SSH key pair
  runner      run the runner service on a host that lends its idle time
  install     install or upgrade this Mac as a runner (macOS only)
  proxy       serve the egress proxy alone, inside the Mac runner's VM
  git-ssh     git's ssh during run (not for direct use)

Run "allmyram <command> -h" for details.
`

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// run dispatches one allmyram invocation and returns its exit status:
// 0 success, 1 operation failed, 2 usage error. run and attach instead exit
// with the job's status, or one of client's Exit statuses (124, 125, 126,
// 130); git-ssh exits with the remote command's status, or
// 255, as ssh does.
func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	switch args[0] {
	case "run":
		return runRun(args[1:], stdout, stderr)
	case "attach":
		return runAttach(args[1:], stdout, stderr)
	case "status":
		return runStatus(args[1:], stdout, stderr)
	case "cancel":
		return runCancel(args[1:], stdout, stderr)
	case "client-key":
		return runClientKey(args[1:], stdout, stderr)
	case "git-ssh":
		return runGitSSH(args[1:], os.Stdin, stdout, stderr)
	case "ca":
		return runCA(args[1:], stdout, stderr)
	case "keygen":
		return runKeygen(args[1:], stdout, stderr)
	case "runner":
		return runRunner(args[1:], stdout, stderr)
	case "proxy":
		return runProxy(args[1:], stdout, stderr)
	case "install":
		return runInstall(args[1:], stdout, stderr)
	default:
		fmt.Fprintf(stderr, "allmyram: unknown command %q\n%s", args[0], usage)
		return 2
	}
}

// newFlagSet makes a flag set whose -h text is "Use <when>" followed by the flags.
func newFlagSet(name, when string, stderr io.Writer) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprintf(stderr, "usage: allmyram %s [flags]\n\nUse %s\n\nflags:\n", name, when)
		fs.PrintDefaults()
	}
	return fs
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
