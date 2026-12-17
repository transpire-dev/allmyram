// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"cmp"
	"context"
	_ "embed"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"text/template"
	"time"

	"allmyram.org/internal/hosttrust"
	"allmyram.org/internal/join"
	"allmyram.org/internal/runner"
	"allmyram.org/internal/transport"
	"allmyram.org/internal/trust"
	"allmyram.org/internal/version"
)

// sinkAgentLabel is the sink's LaunchAgent: its launchd label and the name
// of its plist in ~/Library/LaunchAgents.
const sinkAgentLabel = "name.allmyram.sink"

// sinkStartLimit bounds the wait for the sink to log that it collects: it
// reads its state and brings up its tailcat listener first.
const sinkStartLimit = 2 * time.Minute

// sinkAgentPATH is the sink's PATH, written into its plist. The sink runs
// the DuckDB CLI it finds there to answer queries: Homebrew keeps it in
// /opt/homebrew/bin on Apple silicon and /usr/local/bin on Intel, and the
// rest is launchd's own default. Tests point it at stand-in tools.
var sinkAgentPATH = "/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin"

// sinkLayout is where the sink's install puts things, all under the owner's
// home and apart from the runner's, so either can be removed alone.
type sinkLayout struct {
	root, logDir, agentsDir string
}

func newSinkLayout(home string) sinkLayout {
	return sinkLayout{
		root:      filepath.Join(home, "Library", "Application Support", "allmyram-sink"),
		logDir:    filepath.Join(home, "Library", "Logs", "allmyram-sink"),
		agentsDir: filepath.Join(home, "Library", "LaunchAgents"),
	}
}

func (l sinkLayout) binary() string   { return filepath.Join(l.root, "bin", "allmyram") }
func (l sinkLayout) state() string    { return filepath.Join(l.root, "state") }
func (l sinkLayout) data() string     { return filepath.Join(l.root, "data") }
func (l sinkLayout) nameFile() string { return filepath.Join(l.root, "sink-name") }
func (l sinkLayout) trust() string    { return filepath.Join(l.state(), hosttrust.TrustFileName) }
func (l sinkLayout) hostCert() string { return runner.Config{StateDir: l.state()}.HostCertFile() }
func (l sinkLayout) log() string      { return filepath.Join(l.logDir, "sink.log") }
func (l sinkLayout) plist() string    { return filepath.Join(l.agentsDir, sinkAgentLabel+".plist") }

// joined reports whether the sink has what a join gives it, as loadSinkState
// asks for it.
func (l sinkLayout) joined() bool { return exists(l.trust()) && exists(l.hostCert()) }

// runSinkInstall is `allmyram install --role sink`: it installs or upgrades
// the sink as a LaunchAgent, as allmyram-warden install --role sink does on
// Linux. flags holds the parsed flags of runInstall.
func runSinkInstall(flags *flag.FlagSet, in installInputs, noLaunchd bool, stdin io.Reader, stdout, stderr io.Writer) int {
	fail := func(err error) int {
		fmt.Fprintf(stderr, "allmyram install: %v\n", err)
		return 1
	}
	var runnerFlag string
	flags.Visit(func(f *flag.Flag) {
		if f.Name == "macos-only" || f.Name == "tart" || f.Name == "limactl" || f.Name == "registries" || f.Name == "host-key" {
			if runnerFlag == "" {
				runnerFlag = f.Name
			}
		}
	})
	if runnerFlag != "" {
		return fail(fmt.Errorf("--%s is a runner's flag; a sink takes only --name and --join", runnerFlag))
	}
	if os.Geteuid() == 0 {
		return fail(errors.New("run as the Mac's owner, not root or with sudo: the sink is a LaunchAgent of one user"))
	}
	inv, err := readInstallInvite(in.join, stdin, stderr, "allmyram invite --sink")
	if err != nil {
		return fail(err)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return fail(err)
	}
	l := newSinkLayout(home)
	name, err := sinkInstallName(l, in.name, in.join)
	if err != nil {
		return fail(err)
	}
	if !onPATH(sinkAgentPATH, "duckdb") {
		fmt.Fprintf(stdout, "warning: no DuckDB CLI on the sink's PATH (%s), so the laptop's queries will fail until there is one: brew install duckdb. The sink collects without it\n", sinkAgentPATH)
	}

	agent := launchAgentService{domain: fmt.Sprintf("gui/%d", os.Getuid()), label: sinkAgentLabel, stopNote: "it closes its connections first"}
	if !noLaunchd {
		// Nothing below may rewrite the sink's binary or trust while it runs.
		if err := agent.stop(stdout); err != nil {
			return fail(err)
		}
	}
	if err := applySinkInstall(l); err != nil {
		return fail(err)
	}
	storeName := func() error { return hosttrust.WriteFileAtomic(l.nameFile(), []byte(name+"\n"), 0o600) }
	// A joined sink's rename is stored once the rejoin succeeds: a join the
	// laptop refused leaves the name its certificate holds.
	if inv == nil || !l.joined() {
		if err := storeName(); err != nil {
			return fail(err)
		}
	}
	if inv != nil {
		// As for the runner: a sink joined before, whose certificate a failed
		// join left alone, starts again with its previous trust. The join
		// checks the bundle against the invite before it writes trust.json.
		wasJoined := l.joined()
		certBefore, err := readIfExists(l.hostCert())
		if err != nil {
			return fail(err)
		}
		if err := joinSinkInstall(l, name, *inv, stdout, stderr); err != nil {
			msg := "the sink is not running"
			if wasJoined {
				certNow, rerr := readIfExists(l.hostCert())
				if rerr == nil && bytes.Equal(certNow, certBefore) {
					msg = "nothing changed, so the sink was started again with its previous trust"
					if !noLaunchd {
						if serr := agent.start(l.plist()); serr != nil {
							msg = fmt.Sprintf("nothing changed, but starting the sink again failed (%v)", serr)
						}
					}
				} else {
					msg = "the join already replaced the host certificate, so the sink stays stopped"
					// The new certificate holds the new name.
					if err := storeName(); err != nil {
						return fail(err)
					}
				}
			}
			return fail(fmt.Errorf("the join failed: %w; %s. Run allmyram invite --sink on the laptop for a new invite and rerun with --join", err, msg))
		}
		if err := storeName(); err != nil {
			return fail(err)
		}
	}
	if !l.joined() {
		// A sink without a join must not run: it has no trust to serve with.
		if err := os.Remove(l.plist()); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fail(err)
		}
		fmt.Fprint(stdout, `
The sink has not joined the owner's hoard yet. On the laptop run:
  allmyram invite --sink
then here, pasting the invite when asked:
  allmyram install --role sink --join
`)
		return 2
	}
	if err := writeSinkAgent(l, name); err != nil {
		return fail(err)
	}
	if noLaunchd {
		fmt.Fprintln(stdout, "--no-launchd: files written, agent not started")
		return 0
	}

	var logStart int64
	if fi, err := os.Stat(l.log()); err == nil {
		logStart = fi.Size()
	}
	if err := agent.start(l.plist()); err != nil {
		return fail(err)
	}
	fmt.Fprintf(stdout, "waiting up to %d minutes for the sink to start collecting\n", int(sinkStartLimit.Minutes()))
	started, line := waitForSinkStart(l.log(), logStart, agent.loaded, sinkStartLimit, time.Second)
	fmt.Fprintf(stdout, "sink: %v\n", started)
	if line != "" {
		fmt.Fprintln(stdout, line)
	}
	fmt.Fprintf(stdout, "\nIts log: %s\n", l.log())
	fmt.Fprintln(stdout, version.Line("allmyram"))
	if started != sinkStarted {
		return 1
	}
	return 0
}

// sinkInstallName is the name given, else the one an earlier install
// stored, else the short host name, lowercased: the Linux sink's default.
// A joined sink keeps its name unless it rejoins: another would not match
// its host certificate.
func sinkInstallName(l sinkLayout, given string, rejoin bool) (string, error) {
	stored, err := readStored(l.nameFile())
	if err != nil {
		return "", err
	}
	name := cmp.Or(given, stored)
	if !rejoin && l.joined() && stored != "" && name != stored {
		return "", fmt.Errorf("this sink is joined as %q, so --name %q would not match its certificate; rejoin it with --join, or drop --name", stored, name)
	}
	if name == "" {
		host, err := os.Hostname()
		if err != nil {
			return "", fmt.Errorf("the host name, the default sink name: %w; pass --name", err)
		}
		name = strings.ToLower(strings.SplitN(host, ".", 2)[0])
	}
	if !join.ValidRunnerName(name) {
		return "", fmt.Errorf("sink name %q must be a DNS label (lowercase letters, digits, hyphens); pass --name", name)
	}
	return name, nil
}

// onPATH reports whether a file named name that can be run is in one of
// path's directories.
func onPATH(path, name string) bool {
	for _, dir := range filepath.SplitList(path) {
		if fi, err := os.Stat(filepath.Join(dir, name)); err == nil && fi.Mode().IsRegular() && fi.Mode().Perm()&0o111 != 0 {
			return true
		}
	}
	return false
}

// applySinkInstall makes the sink's directories and copies this binary
// into place, short of the join, the name and the agent.
func applySinkInstall(l sinkLayout) error {
	for _, dir := range []string{l.root, filepath.Dir(l.binary()), l.state(), l.data()} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
		if err := os.Chmod(dir, 0o700); err != nil {
			return err
		}
	}
	for _, dir := range []string{l.logDir, l.agentsDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	return copySelf(l.binary())
}

// joinSinkInstall joins the sink by invite, as `allmyram join --sink` does
// for the Linux installer, in this process: the owner runs it, so there is no
// other user to hand the join to. The join makes the sink's keys in its state
// directory if missing, and writes trust.json there once the bundle checks
// out against the invite.
func joinSinkInstall(l sinkLayout, name string, inv join.Invite, stdout, stderr io.Writer) error {
	if err := prepareSinkStateDir(l.state()); err != nil {
		return err
	}
	hostKey, err := sinkHostKey(l.state())
	if err != nil {
		return err
	}
	clientKey, err := transport.ClientPublicKey(filepath.Join(l.state(), sinkClientKeyFile))
	if err != nil {
		return fmt.Errorf("this sink's tailcat client key: %w", err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	fmt.Fprintln(stdout, "== join")
	if _, err := installJoin(ctx, inv, join.RunnerParams{
		Role: trust.RoleSink, Name: name, HostKey: hostKey, ClientNodeKey: clientKey,
	}, l.state(), l.trust(), nil, stderr); err != nil {
		return err
	}
	fmt.Fprintln(stdout, "joined as", name)
	return nil
}

//go:embed sinkagent.plist.tmpl
var sinkAgentText string

var sinkAgentTmpl = template.Must(template.New("sinkagent.plist.tmpl").
	Funcs(template.FuncMap{"xml": xmlText}).Parse(sinkAgentText))

// sinkAgent is what the sink's plist names.
type sinkAgent struct {
	Label, Binary, Name, StateDir, DataDir, Root, Log, Path string
}

// writeSinkAgent writes the sink's plist.
func writeSinkAgent(l sinkLayout, name string) error {
	var b bytes.Buffer
	err := sinkAgentTmpl.Execute(&b, sinkAgent{
		Label: sinkAgentLabel, Binary: l.binary(), Name: name, StateDir: l.state(), DataDir: l.data(),
		Root: l.root, Log: l.log(), Path: sinkAgentPATH,
	})
	if err != nil {
		return err
	}
	return writePlist(l.plist(), b.Bytes())
}

// sinkStart is how the sink's start went, as its log tells it.
type sinkStart int

const (
	sinkStartTimedOut sinkStart = iota
	sinkStarted
	sinkStartFailed
	sinkAgentGone
)

func (s sinkStart) String() string {
	switch s {
	case sinkStarted:
		return "collecting"
	case sinkStartFailed:
		return "failed to start"
	case sinkAgentGone:
		return "not started: the agent is not loaded"
	default:
		return "no word from the sink in time"
	}
}

var (
	// sinkCollectingLine is the line serveSink logs once it serves.
	sinkCollectingLine = regexp.MustCompile(`(?m)^\d{4}/\d{2}/\d{2} \d{2}:\d{2}:\d{2} INFO ` + regexp.QuoteMeta(sinkCollectingMsg) + `( |$)`)
	// sinkFailedLine is the line runSink writes when the sink stops on an
	// error; launchd then starts it again, and it fails again.
	sinkFailedLine = regexp.MustCompile(`(?m)^allmyram sink: .*$`)
)

// waitForSinkStart waits up to limit for the sink to say, in the log at
// path after offset start, that it collects or that it failed, and returns
// which with the failure's line. The wait ends early when loaded reports the
// agent gone.
func waitForSinkStart(path string, start int64, loaded func() bool, limit, poll time.Duration) (sinkStart, string) {
	deadline := time.Now().Add(limit)
	for {
		text := readLogFrom(path, start)
		switch {
		case sinkCollectingLine.Match(text):
			return sinkStarted, ""
		case sinkFailedLine.Match(text):
			return sinkStartFailed, string(sinkFailedLine.Find(text))
		case !loaded():
			return sinkAgentGone, ""
		}
		if time.Now().After(deadline) {
			return sinkStartTimedOut, ""
		}
		time.Sleep(poll)
	}
}
