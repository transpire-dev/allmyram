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
  ca       create the root CA and sign client and runner host certificates
  keygen   generate an ed25519 SSH key pair
  runner   run the runner service on a host that lends its idle time

Run "allmyram <command> -h" for details.
`

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// run dispatches one allmyram invocation and returns its exit status:
// 0 success, 1 operation failed, 2 usage error.
func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	switch args[0] {
	case "ca":
		return runCA(args[1:], stdout, stderr)
	case "keygen":
		return runKeygen(args[1:], stdout, stderr)
	case "runner":
		return runRunner(args[1:], stdout, stderr)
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
