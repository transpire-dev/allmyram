// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/xml"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"text/template"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/sys/unix"

	"allmyram.org/internal/hosttrust"
	"allmyram.org/internal/join"
	"allmyram.org/internal/limavm"
	"allmyram.org/internal/preflight"
	"allmyram.org/internal/registries"
	"allmyram.org/internal/runner"
	"allmyram.org/internal/selfcheck"
	"allmyram.org/internal/tartvm"
	"allmyram.org/internal/trust"
	"allmyram.org/internal/version"
)

// launchAgentLabel is the runner's LaunchAgent: its launchd label and the
// name of its plist in ~/Library/LaunchAgents.
const launchAgentLabel = "name.allmyram.runner"

const (
	// agentStopLimit bounds the wait for launchd to drop a stopped agent. The
	// runner stops its runs and then the VM, bounded at vmStopTimeout, and
	// launchd kills it after the plist's ExitTimeOut (150 seconds).
	agentStopLimit = 170 * time.Second
	// verdictLimit bounds the wait for the runner's start-up verdict once
	// the VM image is in place; the first build of the VM takes a minute or
	// more.
	verdictLimit = 5 * time.Minute
	// imageLimit bounds the wait for the VM image on a first start: its
	// download (bounded at downloadTimeout) and unpacking.
	imageLimit = downloadTimeout + 10*time.Minute
)

const installWhen = `on an Apple-silicon Mac, as its owner (never root or sudo), to install or upgrade it as an allmyram runner. It first checks the tools the runner runs, as the agent will run them, and changes nothing if one would fail every job: git 2.40 or later on the agent's PATH (/usr/bin:/bin:/usr/sbin:/sbin, so /usr/bin/git, whatever this shell finds) and, unless --macos-only, limactl at --limactl, Lima 2.3 or later. It copies this binary into ~/Library/Application Support/allmyram, which also keeps --macos-only, --limactl, --tart, --name, --host-key and --registries so a rerun can omit them, writes the runner's config and the LaunchAgent name.allmyram.runner, restarts the agent and waits up to 5 minutes for native readiness (--macos-only) or the Linux egress self-check. On the first Linux start the runner first downloads the VM image (about 270 MB); the wait for the self-check begins when the image is ready, and the download itself is waited for for up to 40 minutes.

With --join it joins the owner's hoard by invite, as allmyram-warden install --join does on Linux: run allmyram invite on the laptop, paste the invite here when asked (or give it as one line of stdin), compare the fingerprint shown here with the laptop's, and approve on the laptop. The join keeps the host certificate, the revocations and trust.json (owner key, allowed client node keys) in that directory. Without a join (now or on an earlier run) it installs everything but the agent, says what to do next, and exits 2.

Exit status: 0 when the self-check passed; 1 when anything failed, including the join, the self-check (after the runner rebuilt the VM and checked again), the agent stopping, or no verdict in 5 minutes (after the VM image is ready); 2 when the runner awaits a join. See docs/how-to/add-a-mac-runner.md, which also says how to undo it.

With --role sink it installs or upgrades the sink instead, which collects the runners' telemetry, apart from any runner on this Mac: it copies this binary into ~/Library/Application Support/allmyram-sink, which keeps the sink's name, its state (state/) and the telemetry (data/), writes the LaunchAgent name.allmyram.sink, logging to ~/Library/Logs/allmyram-sink/sink.log, restarts it and waits up to 2 minutes for it to collect. The sink runs the DuckDB CLI it finds on its PATH (Homebrew's directories, then the system's) to answer the laptop's queries; without one it collects anyway, and install warns. Its --join takes an invite from allmyram invite --sink. Exit status: 0 when the sink collects; 1 on a failure; 2 when it awaits a join. See docs/how-to/collect-telemetry-with-a-sink.md.`

// installInputs are the flags given to `allmyram install`.
type installInputs struct {
	macosOnly, modeGiven               bool
	tart                               *string // nil keeps the stored setting, empty disables native jobs
	limactl, name, hostKey, registries string
	join                               bool
}

// installLayout is where the install puts things, all under the owner's home.
type installLayout struct {
	state, logDir, agentsDir string
}

func newInstallLayout(home string) installLayout {
	return installLayout{
		state:     filepath.Join(home, "Library", "Application Support", "allmyram"),
		logDir:    filepath.Join(home, "Library", "Logs", "allmyram"),
		agentsDir: filepath.Join(home, "Library", "LaunchAgents"),
	}
}

func (l installLayout) file(name string) string { return filepath.Join(l.state, name) }
func (l installLayout) binary() string          { return filepath.Join(l.state, "bin", "allmyram") }
func (l installLayout) config() string          { return l.file("runner.json") }
func (l installLayout) hostKey() string         { return l.file("runner-host-key") }
func (l installLayout) trust() string           { return l.file(hosttrust.TrustFileName) }
func (l installLayout) log() string             { return filepath.Join(l.logDir, "runner.log") }
func (l installLayout) plist() string {
	return filepath.Join(l.agentsDir, launchAgentLabel+".plist")
}

// hostCert is the host certificate a join saves, where the runner reads it.
func (l installLayout) hostCert() string {
	return runner.Config{StateDir: l.state}.HostCertFile()
}

// joined reports whether the runner has what a join gives it.
func (l installLayout) joined() bool { return exists(l.trust()) && exists(l.hostCert()) }

// exists reports whether path names a file that can be stat'd.
func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// installPlan is everything the install will write, read and checked before
// anything is changed. Each input file is read once, so what is checked is
// what gets installed.
type installPlan struct {
	backend             string
	tart                string
	limactl, name       string
	hostKey, hostKeyPub []byte // nil: keep the stored key, or generate one
	registries          []byte // nil: keep what is stored
	// dropCert: the host key changes, so the stored host certificate names a
	// key the runner won't hold.
	dropCert bool
	warnings []string
}

// installJoin joins the runner by invite. Tests replace it, to join over a
// pipe instead of tailcat.
var installJoin = joinByInvite

func runInstall(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := newFlagSet("install", installWhen, stderr)
	var in installInputs
	fs.StringVar(&in.limactl, "limactl", "", "absolute `path` of limactl (Lima 2.3 or later); the runner never searches PATH or reads ~/.lima")
	fs.BoolVar(&in.macosOnly, "macos-only", false, "run only native macOS jobs with --tart, without Lima. Omit to keep the setting or use --macos-only=false to enable Linux jobs")
	fs.Func("tart", "absolute Tart executable `path` for offline macOS jobs, requiring a stopped base VM under the private runner tart/vms/base directory. Omit to keep the setting or pass --tart= to disable", func(path string) error { in.tart = &path; return nil })
	fs.StringVar(&in.name, "name", "", "runner `name`, the host certificate's principal (default: the short host name, lowercased)")
	fs.BoolVar(&in.join, "join", false, "join the owner's hoard by invite from allmyram invite on the laptop, read from the terminal or one line of stdin; not stored: pass it on every join and rejoin")
	fs.StringVar(&in.hostKey, "host-key", "", "use this host private key `file` (and its public half, FILE.pub) instead of the one install generates; a new key drops the stored host certificate, so the runner must join again")
	fs.StringVar(&in.registries, "registries", "", "the owner's registry allowlist `file`, one host[:port] per line (# comments allowed), given to the VM's warden; without one the warden's defaults apply")
	var role string
	fs.StringVar(&role, "role", "runner", "what this Mac does for the owner: runner, or sink to collect the runners' telemetry (which takes only --name and --join). Not stored: a sink's every install, upgrades included, passes --role sink")
	// For tests: write every file but never call launchctl or wait.
	noLaunchd := fs.Bool("no-launchd", false, "")
	hideFlags(fs, installWhen, stderr, "no-launchd")
	if code, ok := parseFlags(fs, args); !ok {
		if code == 2 {
			// 2 means the runner awaits a join; a bad flag is a failure.
			return 1
		}
		return code
	}
	fail := func(err error) int {
		fmt.Fprintf(stderr, "allmyram install: %v\n", err)
		return 1
	}
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "macos-only" {
			in.modeGiven = true
		}
	})
	switch role {
	case "runner":
	case "sink":
		return runSinkInstall(fs, in, *noLaunchd, stdin, stdout, stderr)
	default:
		return fail(fmt.Errorf("--role must be runner or sink, got %q", role))
	}

	inv, err := readInstallInvite(in.join, stdin, stderr, "allmyram invite")
	if err != nil {
		return fail(err)
	}

	home, err := os.UserHomeDir()
	if err != nil {
		return fail(err)
	}
	l := newInstallLayout(home)
	plan, err := planInstall(l, in)
	if err != nil {
		return fail(err)
	}
	for _, w := range plan.warnings {
		fmt.Fprintf(stdout, "warning: %s\n", w)
	}
	agent := runnerAgent()
	if !*noLaunchd && plan.tart != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		err := tartvm.CheckBase(ctx, plan.tart, l.state)
		cancel()
		if err != nil {
			return fail(fmt.Errorf("check --tart: %w", err))
		}
	}
	if !*noLaunchd {
		// Nothing below may rewrite the runner's binary, config or trust
		// while it runs.
		if err := agent.stop(stdout); err != nil {
			return fail(err)
		}
	}
	if err := applyInstall(l, plan, stdout); err != nil {
		return fail(err)
	}
	if inv != nil {
		// The host certificate is the first thing a join saves. A runner
		// joined before, whose certificate a failed join left alone, starts
		// again with its previous trust.
		wasJoined := l.joined()
		certBefore, err := readIfExists(l.hostCert())
		if err != nil {
			return fail(err)
		}
		if err := joinInstall(l, plan, *inv, stdout, stderr); err != nil {
			msg := "the runner was not configured and is not running"
			if wasJoined {
				certNow, rerr := readIfExists(l.hostCert())
				if rerr == nil && bytes.Equal(certNow, certBefore) {
					msg = "nothing changed, so the runner was started again with its previous trust"
					if !*noLaunchd {
						if serr := agent.start(l.plist()); serr != nil {
							msg = fmt.Sprintf("nothing changed, but starting the runner again failed (%v)", serr)
						}
					}
				} else {
					msg = "the join already replaced the host certificate, so the runner stays stopped"
				}
			}
			return fail(fmt.Errorf("the join failed: %w; %s. Run allmyram invite on the laptop for a new invite and rerun with --join", err, msg))
		}
	}
	configured, err := finishInstall(l, plan)
	if err != nil {
		return fail(err)
	}
	if !configured {
		printNextSteps(stdout)
		return 2
	}
	if *noLaunchd {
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
	native := plan.backend == runner.BackendMacOS
	if native {
		fmt.Fprintln(stdout, "waiting up to 5 minutes for the native macOS runner to be ready")
	} else {
		fmt.Fprintln(stdout, "waiting up to 5 minutes for the runner's start-up egress self-check (the first VM build takes a minute or more; a first start downloads the VM image first, which is waited for separately)")
	}
	v := waitForVerdict(l.log(), logStart, agent.loaded, verdictLimit, imageLimit, time.Second, stdout, native)
	if native {
		fmt.Fprintf(stdout, "\nnative macOS readiness: %v\n\nIts log: %s\n", v, l.log())
	} else {
		time.Sleep(2 * time.Second) // the per-check lines follow the report line
		printLogSummary(l.log(), logStart, stdout)
		fmt.Fprintf(stdout, "\negress self-check: %v\n\nIts log: %s\n", v, l.log())
	}
	fmt.Fprintln(stdout, version.Line("allmyram"))
	if v != verdictPassed {
		return 1
	}
	return 0
}

// readInstallInvite reads the invite when wanted, nil otherwise. It
// comes before anything else, so a bad paste fails before anything changes.
// It is read, never taken as an argument, so ps and shell history cannot
// show it. invite is the laptop's command that makes one.
func readInstallInvite(wanted bool, stdin io.Reader, stderr io.Writer, invite string) (*join.Invite, error) {
	if !wanted {
		return nil, nil
	}
	if stdinIsTerminal() {
		fmt.Fprint(stderr, "Invite: ")
	}
	v, err := hosttrust.CheckInvite(stdin)
	if err != nil {
		return nil, fmt.Errorf("%v; run %s on the laptop and paste the invite it prints", err, invite)
	}
	return &v, nil
}

// hideFlags makes fs's -h text leave out the flags named.
func hideFlags(fs *flag.FlagSet, when string, stderr io.Writer, names ...string) {
	fs.Usage = func() {
		shown := flag.NewFlagSet(fs.Name(), flag.ContinueOnError)
		shown.SetOutput(stderr)
		fs.VisitAll(func(f *flag.Flag) {
			if !slices.Contains(names, f.Name) {
				shown.Var(f.Value, f.Name, f.Usage)
				shown.Lookup(f.Name).DefValue = f.DefValue
			}
		})
		fmt.Fprintf(stderr, "usage: allmyram %s [flags]\n\nUse %s\n\nflags:\n", fs.Name(), when)
		shown.PrintDefaults()
	}
}

// planInstall checks every input, and what is stored from earlier runs,
// without changing anything.
func planInstall(l installLayout, in installInputs) (installPlan, error) {
	var p installPlan
	if os.Geteuid() == 0 {
		return p, errors.New("run as the Mac's owner, not root or with sudo: the runner and its VM belong to one user")
	}
	if runtime.GOARCH != "arm64" {
		return p, errors.New("this installs on an Apple-silicon Mac; for Linux use allmyram-warden install")
	}
	var err error
	p.backend = runner.BackendLima
	if !in.modeGiven {
		stored, err := readStored(l.file("runner-backend"))
		if err != nil {
			return p, err
		}
		if stored != "" && stored != runner.BackendLima && stored != runner.BackendMacOS {
			return p, fmt.Errorf("unknown stored runner backend %q", stored)
		}
		in.macosOnly = stored == runner.BackendMacOS
	}
	if in.macosOnly {
		p.backend = runner.BackendMacOS
		if in.limactl != "" || in.registries != "" {
			return p, errors.New("--macos-only cannot be combined with --limactl or --registries")
		}
	} else {
		// The VM's sockets are under the runner's Lima home in the state
		// directory, and must fit a unix socket path.
		if err := limavm.CheckHome(runner.Config{StateDir: l.state}.LimaHome()); err != nil {
			return p, fmt.Errorf("the state directory %s is too long: %w", l.state, err)
		}

		if p.limactl, err = inputOrStored(in.limactl, l.file("limactl")); err != nil {
			return p, err
		}
		if p.limactl == "" {
			return p, errors.New("--limactl PATH is required (the absolute path of limactl, e.g. /opt/homebrew/bin/limactl)")
		}
		if !filepath.IsAbs(p.limactl) {
			return p, fmt.Errorf("--limactl %s must be an absolute path", p.limactl)
		}
		if fi, err := os.Stat(p.limactl); err != nil || !fi.Mode().IsRegular() || fi.Mode().Perm()&0o111 == 0 {
			return p, fmt.Errorf("--limactl %s is not an executable file", p.limactl)
		}
	}
	if in.tart != nil {
		p.tart = *in.tart
	} else if p.tart, err = readStored(l.file("tart-path")); err != nil {
		return p, err
	}
	if in.macosOnly && p.tart == "" {
		return p, errors.New("--macos-only requires --tart PATH")
	}
	if p.tart != "" {
		if err := checkTartInstall(l.file("tart"), p.tart); err != nil {
			return p, err
		}
	}
	// The runner's tools as the agent will run them: git from the agent's
	// PATH, in the agent's environment, and limactl at the path given.
	problems := preflight.Check(context.Background(), launchAgentEnv(os.Getenv), p.limactl)
	if err := preflight.Refusal(problems); err != nil {
		return p, err
	}
	for _, pr := range problems {
		p.warnings = append(p.warnings, pr.Message)
	}

	if p.name, err = inputOrStored(in.name, l.file("runner-name")); err != nil {
		return p, err
	}
	if p.name == "" {
		host, err := os.Hostname()
		if err != nil {
			return p, fmt.Errorf("the host name, the default runner name: %w; pass --name", err)
		}
		p.name = strings.ToLower(strings.SplitN(host, ".", 2)[0])
	}
	if !join.ValidRunnerName(p.name) {
		return p, fmt.Errorf("runner name %q must be a DNS label (lowercase letters, digits, hyphens); pass --name", p.name)
	}

	if !in.macosOnly {
		if in.registries != "" {
			if p.registries, err = os.ReadFile(in.registries); err != nil {
				return p, fmt.Errorf("--registries: %w", err)
			}
			if err := checkRegistries(in.registries, p.registries); err != nil {
				return p, err
			}
		} else if stored, err := os.ReadFile(l.file("registries")); err == nil {
			if err := checkRegistries(l.file("registries"), stored); err != nil {
				return p, err
			}
		} else if !errors.Is(err, fs.ErrNotExist) {
			return p, err
		}

	}
	if err := p.readHostKey(l, in.hostKey); err != nil {
		return p, err
	}
	return p, nil
}

// readHostKey reads the host key given in hostKey, if any, and whether it
// replaces the stored one.
func (p *installPlan) readHostKey(l installLayout, hostKey string) error {
	if hostKey == "" {
		// Generation writes the public half first and refuses to overwrite
		// it. Catch an interrupted install before stopping the agent.
		if _, err := os.Stat(l.hostKey()); err == nil {
			return hosttrust.CheckStoredHostKey(l.hostKey())
		} else if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		// A dangling symlink also blocks exclusive creation.
		for _, path := range []string{l.hostKey(), l.hostKey() + ".pub"} {
			if _, err := os.Lstat(path); err == nil {
				return fmt.Errorf("%s exists without a usable private key. Restore the pair or supply a new pair with --host-key FILE and --join using a fresh invite", path)
			} else if !errors.Is(err, fs.ErrNotExist) {
				return err
			}
		}
		return nil
	}
	var err error
	if p.hostKey, err = os.ReadFile(hostKey); err != nil {
		return fmt.Errorf("--host-key: %w", err)
	}
	if p.hostKeyPub, err = os.ReadFile(hostKey + ".pub"); err != nil {
		return fmt.Errorf("--host-key %s needs its public half beside it: %w", hostKey, err)
	}
	pub, err := hosttrust.CheckHostKeyPair(p.hostKey, p.hostKeyPub)
	if err != nil {
		return fmt.Errorf("--host-key %s: %w", hostKey, err)
	}
	// A certificate names one key. The same key with a new comment keeps it;
	// a stored key that can't be read matches no certificate.
	p.dropCert = true
	if stored, err := readIfExists(l.hostKey()); err != nil {
		return err
	} else if stored != nil {
		if old, err := ssh.ParsePrivateKey(stored); err == nil {
			p.dropCert = !bytes.Equal(old.PublicKey().Marshal(), pub.Marshal())
		}
	}
	return nil
}

// applyInstall makes the changes p plans, short of the join and the runner's
// config.
func applyInstall(l installLayout, p installPlan, stdout io.Writer) error {
	for _, dir := range []string{l.state, filepath.Dir(l.binary()), l.file("repos")} {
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
	if err := copySelf(l.binary()); err != nil {
		return err
	}

	write := func(name string, data []byte, mode os.FileMode) error {
		return hosttrust.WriteFileAtomic(l.file(name), data, mode)
	}
	if p.backend == runner.BackendMacOS || exists(l.file("runner-backend")) {
		if err := write("runner-backend", []byte(p.backend+"\n"), 0600); err != nil {
			return err
		}
	}
	if p.backend == runner.BackendLima {
		if err := write("limactl", []byte(p.limactl+"\n"), 0o600); err != nil {
			return err
		}
	}
	if p.tart != "" || exists(l.file("tart-path")) {
		if err := write("tart-path", []byte(p.tart+"\n"), 0o600); err != nil {
			return err
		}
	}
	if err := write("runner-name", []byte(p.name+"\n"), 0o600); err != nil {
		return err
	}
	if p.registries != nil {
		if err := write("registries", p.registries, 0o644); err != nil {
			return err
		}
	}

	switch {
	case p.hostKey != nil:
		if p.dropCert {
			if err := os.Remove(l.hostCert()); err == nil {
				fmt.Fprintln(stdout, "the host key changed: removed the old host certificate; the runner must join again (--join)")
			} else if !errors.Is(err, fs.ErrNotExist) {
				return err
			}
		}
		if err := hosttrust.WriteFileAtomic(l.hostKey()+".pub", p.hostKeyPub, 0o644); err != nil {
			return err
		}
		if err := hosttrust.WriteFileAtomic(l.hostKey(), p.hostKey, 0o600); err != nil {
			return err
		}
	default:
		if _, err := os.Stat(l.hostKey()); errors.Is(err, fs.ErrNotExist) {
			if err := hosttrust.GenerateHostKey(l.hostKey()); err != nil {
				return err
			}
		} else if err != nil {
			return err
		}
	}
	return nil
}

// joinInstall joins the runner by invite, as `allmyram join` and
// allmyram-warden install do on Linux: it saves the host
// certificate and revocations in the state directory, then checks the trust
// bundle against the invite and writes trust.json.
func joinInstall(l installLayout, p installPlan, inv join.Invite, stdout, stderr io.Writer) error {
	hostKey, err := loadHostKey(l.hostKey())
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	fmt.Fprintln(stdout, "== join")
	bundle, err := installJoin(ctx, inv, join.RunnerParams{
		Role: trust.RoleRunner, Name: p.name, HostKey: hostKey,
	}, l.state, l.trust(), nil, stderr)
	if err != nil {
		return err
	}
	tf, err := join.VerifyBundle(inv, bundle, p.name, hostKey.PublicKey(), trust.RoleRunner)
	if err != nil {
		return fmt.Errorf("the trust bundle was refused (trust.json is unchanged): %w", err)
	}
	if _, err := hosttrust.WriteTrustFile(l.state, tf, hosttrust.MacTrustMode, -1); err != nil {
		return err
	}
	fmt.Fprintln(stdout, "joined")
	return nil
}

// finishInstall writes the runner's config and the agent's plist once the
// runner has joined, and reports whether it has. A runner that has not, such
// as one whose host key changed, loses its plist: it must not start again
// with an old config.
func finishInstall(l installLayout, p installPlan) (bool, error) {
	if !l.joined() {
		if err := os.Remove(l.plist()); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return false, err
		}
		return false, nil
	}
	err := runner.WriteConfig(l.config(), runner.Config{
		Backend: p.backend, Name: p.name, StateDir: l.state, RepoDir: l.file("repos"),
		Limactl: p.limactl, Tart: p.tart, TrustFile: l.trust(), HostKey: l.hostKey(),
	})
	if err != nil {
		return false, fmt.Errorf("write the runner's config: %w", err)
	}
	return true, writeLaunchAgent(l)
}

// copySelf installs the running binary at dest, atomically, so a runner
// started by launchd's KeepAlive never finds half a file.
func copySelf(dest string) error {
	self, err := os.Executable()
	if err != nil {
		return fmt.Errorf("find this binary to install it: %w", err)
	}
	if self, err = filepath.EvalSymlinks(self); err != nil {
		return fmt.Errorf("find this binary to install it: %w", err)
	}
	data, err := os.ReadFile(self)
	if err != nil {
		return fmt.Errorf("read this binary to install it: %w", err)
	}
	return hosttrust.WriteFileAtomic(dest, data, 0o755)
}

// writeLaunchAgent writes the agent's plist, checked by plutil first when it
// is there, so a plist launchd can't read never replaces a working one.
func writeLaunchAgent(l installLayout) error {
	b, err := renderLaunchAgent(launchAgent{Binary: l.binary(), Config: l.config(), StateDir: l.state, Log: l.log(), Path: launchAgentPATH})
	if err != nil {
		return err
	}
	return writePlist(l.plist(), b)
}

// writePlist writes the plist b to path, checked by plutil first when it is
// there, so a plist launchd can't read never replaces a working one.
func writePlist(path string, b []byte) error {
	tmp := path + ".new"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	if plutil, err := exec.LookPath("plutil"); err == nil {
		if out, err := exec.Command(plutil, "-lint", tmp).CombinedOutput(); err != nil {
			os.Remove(tmp)
			return fmt.Errorf("the rendered plist does not parse (%s unchanged): %v: %s", path, err, bytes.TrimSpace(out))
		}
	}
	return os.Rename(tmp, path)
}

// printNextSteps tells the owner how to join the runner.
func printNextSteps(stdout io.Writer) {
	fmt.Fprint(stdout, `
The runner has not joined the owner's hoard yet. On the laptop run:
  allmyram invite
then here, pasting the invite when asked:
  allmyram install --join
`)
}

// inputOrStored is the flag's value if given, else the value stored at path
// by an earlier run, else "".
func inputOrStored(input, path string) (string, error) {
	if input != "" {
		return input, nil
	}
	return readStored(path)
}

// readStored reads a value an earlier run stored, trimmed; "" if none.
func readStored(path string) (string, error) {
	b, err := readIfExists(path)
	return strings.TrimSpace(string(b)), err
}

// readIfExists reads path; a missing file is nil and no error.
func readIfExists(path string) ([]byte, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return b, err
}

// checkRegistries refuses a registry allowlist, read from path, that the
// runner could not read (registries.Parse).
func checkRegistries(path string, text []byte) error {
	if _, err := registries.Parse(text); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

//go:embed launchagent.plist.tmpl
var launchAgentText string

var launchAgentTmpl = template.Must(template.New("launchagent.plist.tmpl").
	Funcs(template.FuncMap{"xml": xmlText}).Parse(launchAgentText))

// launchAgent is what the agent's plist names. Path is its PATH.
type launchAgent struct {
	Binary, Config, StateDir, Log, Path string
}

// launchAgentPATH is the runner's PATH, written into its plist: the one
// launchd gives an agent that sets none, _PATH_STDPATH in the macOS SDK's
// <paths.h>. Setting it in the plist means the install checks the git the
// agent will run (/usr/bin/git, whatever the installing shell's PATH finds),
// and keeps it so should launchd's default change. Tests point it at stand-in
// tools.
var launchAgentPATH = "/usr/bin:/bin:/usr/sbin:/sbin"

// launchAgentEnv is the environment launchd starts the agent in, as far as
// the runner's tools can tell: launchAgentPATH, and the owner's own HOME,
// USER, LOGNAME, SHELL and TMPDIR, which launchd sets too. Nothing else of
// the installing shell's comes through; DEVELOPER_DIR, for one, would make
// /usr/bin/git run another git than the agent's.
func launchAgentEnv(getenv func(string) string) []string {
	env := []string{"PATH=" + launchAgentPATH}
	for _, k := range []string{"HOME", "USER", "LOGNAME", "SHELL", "TMPDIR"} {
		if v := getenv(k); v != "" {
			env = append(env, k+"="+v)
		}
	}
	return env
}

func (launchAgent) Label() string { return launchAgentLabel }

// renderLaunchAgent fills in the agent's plist.
func renderLaunchAgent(a launchAgent) ([]byte, error) {
	var b bytes.Buffer
	if err := launchAgentTmpl.Execute(&b, a); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// xmlText escapes s for XML character data.
func xmlText(s string) (string, error) {
	var b strings.Builder
	err := xml.EscapeText(&b, []byte(s))
	return b.String(), err
}

// launchAgentService runs launchctl on the agent label in domain, the
// owner's gui/<uid>. stopNote says what the agent does on its way down.
type launchAgentService struct{ domain, label, stopNote string }

// runnerAgent is the runner's agent in the owner's domain.
func runnerAgent() launchAgentService {
	return launchAgentService{
		domain:   fmt.Sprintf("gui/%d", os.Getuid()),
		label:    launchAgentLabel,
		stopNote: "it stops the VM first, up to 2 minutes",
	}
}

const launchctl = "/bin/launchctl"

func (s launchAgentService) target() string { return s.domain + "/" + s.label }

// loaded reports whether launchd knows the agent.
func (s launchAgentService) loaded() bool {
	return exec.Command(launchctl, "print", s.target()).Run() == nil
}

// stop takes the agent down and waits until launchd has dropped it: on the
// way down the runner stops its runs and the VM, and a bootstrap before an
// agent has finished fails.
func (s launchAgentService) stop(stdout io.Writer) error {
	if !s.loaded() {
		return nil
	}
	fmt.Fprintf(stdout, "stopping the running agent %s (%s)\n", s.label, s.stopNote)
	// The wait below is the check: bootout can fail for an agent already
	// on its way out.
	exec.Command(launchctl, "bootout", s.target()).Run()
	deadline := time.Now().Add(agentStopLimit)
	for s.loaded() {
		if time.Now().After(deadline) {
			return fmt.Errorf("%s is still loaded %v after bootout", s.label, agentStopLimit)
		}
		time.Sleep(time.Second)
	}
	return nil
}

// start loads the agent from plist; RunAtLoad starts it.
func (s launchAgentService) start(plist string) error {
	if out, err := exec.Command(launchctl, "bootstrap", s.domain, plist).CombinedOutput(); err != nil {
		return fmt.Errorf("launchctl bootstrap %s %s: %v: %s; the agent needs a logged-in graphical session (not plain ssh)", s.domain, plist, err, bytes.TrimSpace(out))
	}
	return nil
}

// verdict is the runner startup outcome, as its log
// tells it.
type verdict int

const (
	verdictTimedOut verdict = iota
	verdictPassed
	verdictFailed
	verdictAgentGone
	verdictToolsRefused
)

func (v verdict) String() string {
	switch v {
	case verdictPassed:
		return "passed"
	case verdictFailed:
		return "failed"
	case verdictAgentGone:
		return "not reached: the agent is not loaded"
	case verdictToolsRefused:
		return "not reached: the runner refused to start over its host tools"
	default:
		return "no verdict in time"
	}
}

// The runner's lines about the VM image, as `allmyram install` reads them:
// a download is under way from the first line until the second after it.
var (
	imageDownloadingLine = regexp.MustCompile(`(?m)^\d{4}/\d{2}/\d{2} \d{2}:\d{2}:\d{2} INFO ` + regexp.QuoteMeta(vmImageDownloadingMsg) + `( |$)`)
	imageReadyLine       = regexp.MustCompile(`(?m)^\d{4}/\d{2}/\d{2} \d{2}:\d{2}:\d{2} INFO ` + regexp.QuoteMeta(vmImageReadyMsg) + `$`)
	nativeReadyLine      = regexp.MustCompile(`(?m)^\d{4}/\d{2}/\d{2} \d{2}:\d{2}:\d{2} INFO ` + regexp.QuoteMeta(nativeReadyMsg) + `$`)
)

// imageDownloading reports whether the last of the runner's VM image lines
// in text is the start of a download.
func imageDownloading(text []byte) bool {
	last := func(re *regexp.Regexp) int {
		m := re.FindAllIndex(text, -1)
		if len(m) == 0 {
			return -1
		}
		return m[len(m)-1][0]
	}
	return last(imageDownloadingLine) > last(imageReadyLine)
}

// waitForVerdict waits up to limit for the runner's start-up verdict in the
// log at path, reading only what was written after offset start (earlier
// runs logged their own checks). A failing check makes the backend rebuild
// the VM and check again, so a passed=false report is not final: the verdict
// is a report with passed=true, or warmInBackground's failure line, or a host
// tool refusal, after which that start runs no check. The wait ends early
// when loaded reports the agent gone.
//
// On a first start the runner downloads the VM image before it can check
// anything. While it does, the limit does not run, but the wait ends
// downloadLimit after it began; limit then runs from the moment
// the runner logs the image ready. Waits for the image are said on say.
func waitForVerdict(path string, start int64, loaded func() bool, limit, downloadLimit time.Duration, poll time.Duration, say io.Writer, native bool) verdict {
	began := time.Now()
	deadline := began.Add(limit)
	wasDownloading := false
	for {
		text := readLogFrom(path, start)
		switch {
		case native && nativeReadyLine.Match(text):
			return verdictPassed
		case !native && selfcheck.PassedLine.Match(text):
			return verdictPassed
		case !native && selfcheck.FailedLine.Match(text):
			return verdictFailed
		case selfcheck.HostToolsRefusedLine.Match(text):
			return verdictToolsRefused
		case !loaded():
			return verdictAgentGone
		}
		if downloading := !native && imageDownloading(text); downloading {
			if !wasDownloading {
				fmt.Fprintf(say, "the runner is downloading the VM image (about 270 MB); waiting for it, up to %d minutes\n", int(downloadLimit.Minutes()))
			}
			deadline = began.Add(downloadLimit)
			wasDownloading = true
		} else if wasDownloading {
			fmt.Fprintf(say, "the VM image is ready; waiting up to %d minutes for the self-check\n", int(limit.Minutes()))
			deadline = time.Now().Add(limit)
			wasDownloading = false
		}
		if time.Now().After(deadline) {
			return verdictTimedOut
		}
		time.Sleep(poll)
	}
}

// readLogFrom reads the log at path from offset start; nothing if it can't.
func readLogFrom(path string, start int64) []byte {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	if _, err := f.Seek(start, io.SeekStart); err != nil {
		return nil
	}
	b, _ := io.ReadAll(f)
	return b
}

// printLogSummary prints a mark for each check of the runner's last
// self-check since start, with the detail of any that failed, and the error
// lines of the runner's start.
func printLogSummary(path string, start int64, stdout io.Writer) {
	selfcheck.WriteSummary(stdout, readLogFrom(path, start))
}

// Check the private store without starting Tart or reconciling any live VMs.
func checkTartInstall(home, path string) error {
	if !filepath.IsAbs(path) || strings.TrimSpace(path) != path {
		return fmt.Errorf("--tart %q must be an absolute path without surrounding whitespace", path)
	}
	if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() || unix.Access(path, unix.X_OK) != nil {
		return fmt.Errorf("--tart %s is not an executable file", path)
	}
	for _, dir := range []string{home, filepath.Join(home, "vms"), filepath.Join(home, "vms", "base")} {
		info, err := os.Lstat(dir)
		if err != nil {
			return fmt.Errorf("--tart requires a prepared base VM: %w", err)
		}
		if !info.IsDir() {
			return fmt.Errorf("--tart requires a directory at %s, without symlinks", dir)
		}
		if dir == home && info.Mode().Perm() != 0700 {
			return fmt.Errorf("--tart requires a private directory at %s (mode 0700)", home)
		}
	}
	return nil
}
