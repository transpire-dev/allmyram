package main

import (
	"bufio"
	"bytes"
	_ "embed"
	"encoding/xml"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"text/template"
	"time"

	"golang.org/x/crypto/ssh"

	"allmyram/internal/runner"
)

// launchAgentLabel is the runner's LaunchAgent: its launchd label and the
// name of its plist in ~/Library/LaunchAgents.
const launchAgentLabel = "name.allmyram.runner"

const (
	// agentStopLimit bounds the wait for launchd to drop a stopped agent. The
	// runner stops its runs and then the VM, bounded at vmStopTimeout, and
	// launchd kills it after the plist's ExitTimeOut (150 seconds).
	agentStopLimit = 170 * time.Second
	// verdictLimit bounds the wait for the runner's start-up verdict; the
	// first build of the VM takes a minute or more.
	verdictLimit = 5 * time.Minute
	// maxStateDirLen keeps the VM's sockets under the state directory, such
	// as <state>/lima/warden.sock, within a unix socket path's 104 bytes.
	maxStateDirLen = 80
)

const installWhen = `on an Apple-silicon Mac, as its owner (never root or sudo), to install or upgrade it as an allmyram runner. It copies this binary into ~/Library/Application Support/allmyram, which also keeps every value given here so a rerun can omit it, writes the runner's config and the LaunchAgent name.allmyram.runner, restarts the agent and waits up to 5 minutes for the runner's start-up egress self-check.

Without --ca-pub, --host-cert, --allowed and --tailnet-peer (now or on an earlier run) it installs everything but the agent, prints the runner's SSH host public key to sign and the next command, and exits 2.

Exit status: 0 when the self-check passed; 1 when anything failed, including the self-check (after the runner rebuilt the VM and checked again), the agent stopping, or no verdict in 5 minutes; 2 when the runner awaits its identity inputs. See deploy/macos/README.md, which also says how to undo it.`

// installInputs are the flags given to `allmyram install`.
type installInputs struct {
	limactl, name, caPub, hostCert, hostKey, peer, registries string
	allowed                                                   []string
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
func (l installLayout) hostCert() string        { return l.file("runner-host-key-cert.pub") }
func (l installLayout) log() string             { return filepath.Join(l.logDir, "runner.log") }
func (l installLayout) plist() string {
	return filepath.Join(l.agentsDir, launchAgentLabel+".plist")
}

// installPlan is everything the install will write, read and checked before
// anything is changed. Each input file is read once, so what is checked is
// what gets installed.
type installPlan struct {
	limactl, name, peer string
	allowed             []string
	caPub, hostCert     []byte // nil: keep what is stored
	hostKey, hostKeyPub []byte // nil: keep the stored key, or generate one
	registries          []byte // nil: keep what is stored
	// dropCert: the host key changes and no certificate for the new one was
	// given, so the stored certificate names a key the runner won't hold.
	dropCert bool
	// configured: every identity input is present, so the agent can run.
	configured bool
}

func runInstall(args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("install", installWhen, stderr)
	var in installInputs
	fs.StringVar(&in.limactl, "limactl", "", "absolute `path` of limactl (Lima 2.0 or later); the runner never searches PATH or reads ~/.lima")
	fs.StringVar(&in.name, "name", "", "runner `name`, the host certificate's principal (default: the short host name, lowercased)")
	fs.StringVar(&in.caPub, "ca-pub", "", "the owner's CA public key `file` (ca.pub)")
	fs.StringVar(&in.hostCert, "host-cert", "", "this runner's host certificate `file` from `allmyram ca sign-host`; rerun with a new one to renew")
	fs.StringVar(&in.hostKey, "host-key", "", "use this host private key `file` (and its public half, FILE.pub) instead of the one install generates; a new key drops the stored certificate unless --host-cert comes with it")
	fs.Func("allowed", "a client's tailcat `nodekey` (nodekey:...); repeat for each client; replaces the stored list", func(s string) error {
		in.allowed = append(in.allowed, s)
		return nil
	})
	fs.StringVar(&in.peer, "tailnet-peer", "", "`address` of another tailnet machine that is up (the laptop); the egress self-check proves jobs cannot reach it")
	fs.StringVar(&in.registries, "registries", "", "the owner's registry allowlist `file`, one host[:port] per line (# comments allowed), given to the VM's warden; without one the warden's defaults apply")
	// For tests: write every file but never call launchctl or wait.
	noLaunchd := fs.Bool("no-launchd", false, "")
	hideFlag(fs, "no-launchd", installWhen, stderr)
	if code, ok := parseFlags(fs, args); !ok {
		if code == 2 {
			// 2 means the runner awaits its identity; a bad flag is a failure.
			return 1
		}
		return code
	}
	fail := func(err error) int {
		fmt.Fprintf(stderr, "allmyram install: %v\n", err)
		return 1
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
	agent := launchAgentService{domain: fmt.Sprintf("gui/%d", os.Getuid())}
	if !*noLaunchd {
		// Nothing below may rewrite the runner's binary or config while it runs.
		if err := agent.stop(stdout); err != nil {
			return fail(err)
		}
	}
	if err := applyInstall(l, plan, stdout); err != nil {
		return fail(err)
	}
	if !plan.configured {
		if err := printNextSteps(l, stdout); err != nil {
			return fail(err)
		}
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
	fmt.Fprintln(stdout, "waiting up to 5 minutes for the runner's start-up egress self-check (the first VM build takes a minute or more)")
	v := waitForVerdict(l.log(), logStart, agent.loaded, verdictLimit, time.Second)
	time.Sleep(2 * time.Second) // the per-check lines follow the summary line
	printLogHighlights(l.log(), logStart, stdout)
	fmt.Fprintf(stdout, "\negress self-check: %v\n\n", v)
	fmt.Fprintf(stdout, "The runner's tailcat address (a secret; give it to the client once):\n  cat %q\nIts log: %s\n", l.file("tailcat-key.json.addr"), l.log())
	if v != verdictPassed {
		return 1
	}
	return 0
}

// hideFlag makes fs's -h text leave out the flag name.
func hideFlag(fs *flag.FlagSet, name, when string, stderr io.Writer) {
	fs.Usage = func() {
		shown := flag.NewFlagSet(fs.Name(), flag.ContinueOnError)
		shown.SetOutput(stderr)
		fs.VisitAll(func(f *flag.Flag) {
			if f.Name != name {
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
		return p, errors.New("this installs on an Apple-silicon Mac; for Linux use deploy/linux/install.sh")
	}
	if len(l.state) > maxStateDirLen {
		return p, fmt.Errorf("%s is too long: the VM's sockets under it would exceed a unix socket path (104 bytes)", l.state)
	}

	var err error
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
	if !runnerNameRE.MatchString(p.name) {
		return p, fmt.Errorf("runner name %q must be a DNS label (lowercase letters, digits, hyphens); pass --name", p.name)
	}

	p.allowed = in.allowed
	if len(p.allowed) == 0 {
		stored, err := readStored(l.file("allowed-clients"))
		if err != nil {
			return p, err
		}
		p.allowed = strings.Fields(stored)
	}
	if _, err := parseNodeKeys(p.allowed); err != nil {
		return p, err
	}

	if p.peer, err = inputOrStored(in.peer, l.file("tailnet-peer")); err != nil {
		return p, err
	}
	if p.peer != "" {
		// The runner parses it when it starts; this catches a typo now.
		if _, err := netip.ParseAddr(p.peer); err != nil {
			return p, fmt.Errorf("--tailnet-peer %s is not an IP address", p.peer)
		}
	}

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

	caKey, err := p.readCA(l, in.caPub)
	if err != nil {
		return p, err
	}
	hostPub, err := p.readHostKey(l, in.hostKey)
	if err != nil {
		return p, err
	}
	cert, err := p.readHostCert(l, in.hostCert)
	if err != nil {
		return p, err
	}
	if cert != nil {
		if hostPub == nil {
			return p, errors.New("--host-cert: there is no host key yet for it to certify; run install without it to make one, and sign that")
		}
		if !bytes.Equal(cert.Key.Marshal(), hostPub.Marshal()) {
			return p, errors.New("the host certificate does not certify this runner's host key; sign the key install printed")
		}
		if caKey != nil && !bytes.Equal(cert.SignatureKey.Marshal(), caKey.Marshal()) {
			return p, errors.New("the host certificate was not signed by the CA in --ca-pub")
		}
	}
	p.configured = caKey != nil && cert != nil && p.peer != "" && len(p.allowed) > 0
	return p, nil
}

// readCA reads the CA's public key from caPub, or from the stored copy; it
// returns nil when there is neither.
func (p *installPlan) readCA(l installLayout, caPub string) (ssh.PublicKey, error) {
	path, text := caPub, []byte(nil)
	var err error
	if caPub != "" {
		if text, err = os.ReadFile(caPub); err != nil {
			return nil, fmt.Errorf("--ca-pub: %w", err)
		}
		p.caPub = text
	} else {
		path = l.file("ca.pub")
		if text, err = readIfExists(path); err != nil || text == nil {
			return nil, err
		}
	}
	key, _, _, _, err := ssh.ParseAuthorizedKey(text)
	if err != nil {
		return nil, fmt.Errorf("--ca-pub %s is not an SSH public key: %w", path, err)
	}
	return key, nil
}

// readHostKey reads the host key the runner will hold and returns its public
// half: the one in hostKey, or the stored one, or nil when one is yet to be
// generated.
func (p *installPlan) readHostKey(l installLayout, hostKey string) (ssh.PublicKey, error) {
	stored, err := readIfExists(l.hostKey())
	if err != nil {
		return nil, err
	}
	var storedPub ssh.PublicKey
	if stored != nil {
		// An unreadable stored key is replaced (with --host-key) or
		// reported by the runner; either way no certificate matches it.
		if signer, err := ssh.ParsePrivateKey(stored); err == nil {
			storedPub = signer.PublicKey()
		}
	}
	if hostKey == "" {
		return storedPub, nil
	}
	if p.hostKey, err = os.ReadFile(hostKey); err != nil {
		return nil, fmt.Errorf("--host-key: %w", err)
	}
	if p.hostKeyPub, err = os.ReadFile(hostKey + ".pub"); err != nil {
		return nil, fmt.Errorf("--host-key %s needs its public half beside it: %w", hostKey, err)
	}
	signer, err := ssh.ParsePrivateKey(p.hostKey)
	if err != nil {
		return nil, fmt.Errorf("--host-key %s: it must be an unencrypted OpenSSH private key: %w", hostKey, err)
	}
	pub, _, _, _, err := ssh.ParseAuthorizedKey(p.hostKeyPub)
	if err != nil || !bytes.Equal(pub.Marshal(), signer.PublicKey().Marshal()) {
		return nil, fmt.Errorf("--host-key %s: %s.pub is not its public half (the certificate must be signed for the key the runner holds)", hostKey, hostKey)
	}
	// A certificate names one key. The same key with a new comment keeps it.
	p.dropCert = storedPub == nil || !bytes.Equal(storedPub.Marshal(), pub.Marshal())
	return pub, nil
}

// readHostCert reads the host certificate the runner will hold: the one in
// hostCert, or the stored one unless the host key changes. It returns nil
// when there is none.
func (p *installPlan) readHostCert(l installLayout, hostCert string) (*ssh.Certificate, error) {
	path, text := hostCert, []byte(nil)
	var err error
	if hostCert != "" {
		if text, err = os.ReadFile(hostCert); err != nil {
			return nil, fmt.Errorf("--host-cert: %w", err)
		}
		p.hostCert = text
		p.dropCert = false
	} else {
		if p.dropCert {
			return nil, nil
		}
		path = l.hostCert()
		if text, err = readIfExists(path); err != nil || text == nil {
			return nil, err
		}
	}
	return parseHostCert(text, path, p.name)
}

// applyInstall makes the changes p plans.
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
		return writeFileAtomic(l.file(name), data, mode)
	}
	if err := write("limactl", []byte(p.limactl+"\n"), 0o600); err != nil {
		return err
	}
	if err := write("runner-name", []byte(p.name+"\n"), 0o600); err != nil {
		return err
	}
	if len(p.allowed) > 0 {
		if err := write("allowed-clients", []byte(strings.Join(p.allowed, "\n")+"\n"), 0o600); err != nil {
			return err
		}
	}
	if p.peer != "" {
		if err := write("tailnet-peer", []byte(p.peer+"\n"), 0o600); err != nil {
			return err
		}
	}
	if p.registries != nil {
		if err := write("registries", p.registries, 0o644); err != nil {
			return err
		}
	}
	if p.caPub != nil {
		if err := write("ca.pub", p.caPub, 0o644); err != nil {
			return err
		}
	}

	switch {
	case p.hostKey != nil:
		if p.dropCert {
			if err := os.Remove(l.hostCert()); err == nil {
				fmt.Fprintln(stdout, "the host key changed: removed the old host certificate; sign the new key")
			} else if !errors.Is(err, fs.ErrNotExist) {
				return err
			}
		}
		if err := writeFileAtomic(l.hostKey()+".pub", p.hostKeyPub, 0o644); err != nil {
			return err
		}
		if err := writeFileAtomic(l.hostKey(), p.hostKey, 0o600); err != nil {
			return err
		}
	default:
		if _, err := os.Stat(l.hostKey()); errors.Is(err, fs.ErrNotExist) {
			if err := generateKeyPair(l.hostKey()); err != nil {
				return err
			}
		} else if err != nil {
			return err
		}
	}
	if p.hostCert != nil {
		if err := writeFileAtomic(l.hostCert(), p.hostCert, 0o644); err != nil {
			return err
		}
	}

	if !p.configured {
		// A runner configured on an earlier run and now missing an input (its
		// certificate was dropped) must not start again with the old config.
		if err := os.Remove(l.plist()); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
	err := runner.WriteConfig(l.config(), runner.Config{
		Backend: runner.BackendLima, Name: p.name, StateDir: l.state, RepoDir: l.file("repos"),
		Limactl: p.limactl, EgressCheckTailnetPeer: p.peer, Allowed: p.allowed,
		CAPublicKey: l.file("ca.pub"), HostKey: l.hostKey(), HostCert: l.hostCert(),
	})
	if err != nil {
		return fmt.Errorf("write the runner's config: %w", err)
	}
	return writeLaunchAgent(l)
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
	return writeFileAtomic(dest, data, 0o755)
}

// writeLaunchAgent writes the agent's plist, checked by plutil first when it
// is there, so a plist launchd can't read never replaces a working one.
func writeLaunchAgent(l installLayout) error {
	b, err := renderLaunchAgent(launchAgent{Binary: l.binary(), Config: l.config(), StateDir: l.state, Log: l.log()})
	if err != nil {
		return err
	}
	tmp := l.plist() + ".new"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	if plutil, err := exec.LookPath("plutil"); err == nil {
		if out, err := exec.Command(plutil, "-lint", tmp).CombinedOutput(); err != nil {
			os.Remove(tmp)
			return fmt.Errorf("the rendered plist does not parse (%s unchanged): %v: %s", l.plist(), err, bytes.TrimSpace(out))
		}
	}
	return os.Rename(tmp, l.plist())
}

// printNextSteps tells the owner how to give the runner its identity.
func printNextSteps(l installLayout, stdout io.Writer) error {
	pub, err := os.ReadFile(l.hostKey() + ".pub")
	if err != nil {
		return err
	}
	name := runnerNameFrom(l)
	fmt.Fprintf(stdout, `
The runner is not configured yet. Its host public key, to sign on the owner's laptop:

%s
Save that line as %[2]s-host.pub on the laptop, then there:
  allmyram ca sign-host --ca <CA dir> --key %[2]s-host.pub --name %[2]s
Copy %[2]s-host-cert.pub and the CA's ca.pub here and rerun:
  allmyram install --ca-pub ca.pub --host-cert %[2]s-host-cert.pub --allowed <allmyram client-key output> --tailnet-peer <laptop tailnet IP>
`, pub, name)
	return nil
}

// runnerNameFrom is the runner name install stored.
func runnerNameFrom(l installLayout) string {
	name, _ := readStored(l.file("runner-name"))
	return name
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

var registryRE = regexp.MustCompile(`^[A-Za-z0-9.-]+(:[0-9]+)?$`)

// checkRegistries refuses a registry allowlist, read from path, with a line
// that is not a registry host[:port] after its # comment and spaces are gone.
func checkRegistries(path string, text []byte) error {
	sc := bufio.NewScanner(bytes.NewReader(text))
	for sc.Scan() {
		line, _, _ := strings.Cut(sc.Text(), "#")
		line = strings.Join(strings.Fields(line), "")
		if line != "" && !registryRE.MatchString(line) {
			return fmt.Errorf("%s: %s is not a registry host[:port]", path, line)
		}
	}
	return sc.Err()
}

//go:embed launchagent.plist.tmpl
var launchAgentText string

var launchAgentTmpl = template.Must(template.New("launchagent.plist.tmpl").
	Funcs(template.FuncMap{"xml": xmlText}).Parse(launchAgentText))

// launchAgent is what the agent's plist names.
type launchAgent struct {
	Binary, Config, StateDir, Log string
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

// launchAgentService runs launchctl on the runner's agent in domain, the
// owner's gui/<uid>.
type launchAgentService struct{ domain string }

const launchctl = "/bin/launchctl"

func (s launchAgentService) target() string { return s.domain + "/" + launchAgentLabel }

// loaded reports whether launchd knows the agent.
func (s launchAgentService) loaded() bool {
	return exec.Command(launchctl, "print", s.target()).Run() == nil
}

// stop takes the agent down and waits until launchd has dropped it: on the
// way down the runner stops its runs and the VM, and a bootstrap before it
// has finished fails.
func (s launchAgentService) stop(stdout io.Writer) error {
	if !s.loaded() {
		return nil
	}
	fmt.Fprintln(stdout, "stopping the running agent (it stops the VM first, up to 2 minutes)")
	// The wait below is the check: bootout can fail for an agent already
	// on its way out.
	exec.Command(launchctl, "bootout", s.target()).Run()
	deadline := time.Now().Add(agentStopLimit)
	for s.loaded() {
		if time.Now().After(deadline) {
			return fmt.Errorf("%s is still loaded %v after bootout", launchAgentLabel, agentStopLimit)
		}
		time.Sleep(time.Second)
	}
	return nil
}

// start loads the agent from plist; RunAtLoad starts the runner.
func (s launchAgentService) start(plist string) error {
	if out, err := exec.Command(launchctl, "bootstrap", s.domain, plist).CombinedOutput(); err != nil {
		return fmt.Errorf("launchctl bootstrap %s %s: %v: %s; the agent needs a logged-in graphical session (not plain ssh)", s.domain, plist, err, bytes.TrimSpace(out))
	}
	return nil
}

// verdict is the runner's start-up egress self-check outcome, as its log
// tells it.
type verdict int

const (
	verdictTimedOut verdict = iota
	verdictPassed
	verdictFailed
	verdictAgentGone
)

func (v verdict) String() string {
	switch v {
	case verdictPassed:
		return "passed"
	case verdictFailed:
		return "failed"
	case verdictAgentGone:
		return "not reached: the agent is not loaded"
	default:
		return "no verdict in time"
	}
}

// The runner logs through Go's default slog handler: "YYYY/MM/DD hh:mm:ss
// LEVEL message key=value...", quoting any value with a space or newline. So
// the verdict is matched as a line's message, and a client's string, which
// only ever appears as a value, can't pass for it.
const slogLineStart = `(?m)^\d{4}/\d{2}/\d{2} \d{2}:\d{2}:\d{2} (INFO|WARN|ERROR) `

var (
	passedLine = regexp.MustCompile(slogLineStart + regexp.QuoteMeta(egressReportMsg+" "+egressPassedKey+"=true") + `( |$)`)
	failedLine = regexp.MustCompile(slogLineStart + regexp.QuoteMeta(startupCheckFailedMsg) + `( |$)`)
)

// waitForVerdict waits up to limit for the runner's start-up verdict in the
// log at path, reading only what was written after offset start (earlier
// runs logged their own checks). A failing check makes the backend rebuild
// the VM and check again, so a passed=false report is not final: the verdict
// is a report with passed=true, or warmInBackground's failure line. The wait
// ends early when loaded reports the agent gone.
func waitForVerdict(path string, start int64, loaded func() bool, limit, poll time.Duration) verdict {
	deadline := time.Now().Add(limit)
	for {
		text := readLogFrom(path, start)
		switch {
		case passedLine.Match(text):
			return verdictPassed
		case failedLine.Match(text):
			return verdictFailed
		case !loaded():
			return verdictAgentGone
		case time.Now().After(deadline):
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

var highlightLine = regexp.MustCompile(`egress self-check|limavm|tailcat listening|error|ERROR`)

// printLogHighlights prints the log lines since start that tell how the
// runner's start went.
func printLogHighlights(path string, start int64, stdout io.Writer) {
	sc := bufio.NewScanner(bytes.NewReader(readLogFrom(path, start)))
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		if highlightLine.Match(sc.Bytes()) {
			fmt.Fprintln(stdout, sc.Text())
		}
	}
}
