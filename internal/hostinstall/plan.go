// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package hostinstall

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"golang.org/x/crypto/ssh"

	"allmyram.org/internal/hosttrust"
	"allmyram.org/internal/join"
	"allmyram.org/internal/preflight"
)

// Plan is what install will do, decided before anything changes.
type Plan struct {
	Role Role
	Name string
	// Join is true when install should run the join, with Invite.
	Join   bool
	Invite *join.Invite
	// HostKeyIn and HostKeyPubIn are the contents of --host-key and FILE.pub.
	HostKeyIn, HostKeyPubIn []byte
	// Registries is the parsed --registries file; RegistriesFromFlag says
	// whether the owner gave one, so an empty list can be told from none.
	Registries         []string
	RegistriesFromFlag bool
	// DataDir is where the runner keeps job data: --data-dir, else the
	// recorded one, else /var/lib/allmyram. Empty for a sink.
	DataDir string
	// DataFreeFloorBytes is the free-space floor written to the runner's
	// config: --data-free-floor-bytes, else the recorded one; 0 is the
	// runner's default. Zero for a sink.
	DataFreeFloorBytes int64
	// Record is what install stores when it succeeds.
	Record Record
	// UDPBuffers are the UDP buffer limits install raises for tailcat.
	UDPBuffers UDPBufferPlan
	Warnings   []string
}

var (
	dnsLabel     = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	registryHost = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?(:[0-9]{1,5})?$`)
)

// PlanInstall checks every input and host fact and returns what install will
// do, or an error naming what the owner must change. It reads the files the
// flags name (--host-key and its .pub, --registries) and, with in.Join, one
// line of invite; it changes nothing.
func PlanInstall(in Inputs, f Facts, invite io.Reader) (Plan, error) {
	runner := in.Role == RoleRunner
	p := Plan{Role: in.Role, Join: in.Join}

	if f.EUID != 0 {
		return p, errors.New("run with sudo: sudo allmyram-warden install [flags]")
	}
	// --role defaults to runner everywhere. On a host whose only role is a
	// sink, a flagless rerun is most likely meant to update the sink, and
	// guessing runner would install containerd, gVisor and the egress rules
	// unasked; so refuse and ask rather than pick either.
	hasSink := f.Record.Sink != nil
	hasRunner := f.Record.Runner != nil
	if !in.RoleGiven && hasSink && !hasRunner {
		return p, errors.New("this host has a sink and no runner: pass --role sink to update the sink, or --role runner to add a runner")
	}
	if !f.Systemd {
		return p, errors.New("this host is not running systemd; allmyram's units need it")
	}
	if runner && !f.CgroupV2 {
		return p, errors.New("this host does not use cgroup v2; boot with systemd.unified_cgroup_hierarchy=1 (the default on current distributions)")
	}
	if f.Arch != "amd64" && f.Arch != "arm64" {
		return p, fmt.Errorf("unsupported architecture %q; allmyram runs on amd64 and arm64", f.Arch)
	}
	if runner && !f.HostPayload {
		return p, fmt.Errorf("this allmyram-warden carries no gVisor payload for %s; use the allmyram-warden build for this host from `just build-linux`", f.Arch)
	}
	var tools []string
	if runner {
		tools = append(tools, "ip", "nft", "setfacl", "useradd", "groupadd", "gpasswd", "systemctl", "journalctl", "pkcheck")
		if in.HostKey != "" {
			tools = append(tools, "ssh-keygen")
		}
	}
	if f.SELinuxPresent {
		// The runner adds file-context rules; the sink only relabels.
		if runner {
			tools = append(tools, "semanage")
		}
		tools = append(tools, "restorecon")
	}
	var missing []string
	for _, t := range tools {
		if !f.Tools[t] {
			missing = append(missing, t)
		}
	}
	if len(missing) > 0 {
		return p, missingTools(missing)
	}
	if runner && !f.PolkitRulesDir {
		return p, errors.New("polkit's rules directory /etc/polkit-1/rules.d is missing; install polkit and rerun")
	}
	if runner {
		if err := preflight.Refusal(f.RunnerTools); err != nil {
			return p, err
		}
		for _, pr := range f.RunnerTools {
			p.Warnings = append(p.Warnings, pr.Message)
		}
	}

	// The name: the flag, then what a rerun kept, then the host's own name.
	name := in.Name
	existingSink := ""
	if f.Record.Sink != nil {
		existingSink = f.Record.Sink.Name
	}
	if name == "" {
		switch in.Role {
		case RoleRunner:
			if f.Record.Runner != nil {
				name = f.Record.Runner.Name
			}
		case RoleSink:
			name = existingSink
		}
	}
	if name == "" {
		name, _, _ = strings.Cut(f.Hostname, ".")
		name = strings.ToLower(name)
	}
	if !dnsLabel.MatchString(name) {
		return p, fmt.Errorf("the name %q is not a DNS label (lowercase letters, digits and hyphens, at most 63, not starting or ending with a hyphen); pass --name", name)
	}
	p.Name = name

	if !runner && !in.Join && f.SinkJoined && existingSink != "" && existingSink != name {
		return p, fmt.Errorf("this sink is joined as %q, so --name %q would not match its certificate; rejoin it with --join, or drop --name", existingSink, name)
	}
	if runner && !in.Join && f.Joined && f.Record.Runner != nil &&
		f.Record.Runner.Name != "" && f.Record.Runner.Name != name {
		return p, fmt.Errorf("this runner is joined as %q, so --name %q would not match its certificate; rejoin it with --join, or drop --name", f.Record.Runner.Name, name)
	}

	if in.HostKey != "" {
		priv, err := os.ReadFile(in.HostKey)
		if err != nil {
			return p, fmt.Errorf("--host-key: %w", err)
		}
		pub, err := os.ReadFile(in.HostKey + ".pub")
		if err != nil {
			return p, fmt.Errorf("--host-key %s needs its public half beside it: %w", in.HostKey, err)
		}
		if err := checkKeyPair(priv, pub); err != nil {
			return p, fmt.Errorf("--host-key %s: %w", in.HostKey, err)
		}
		p.HostKeyIn, p.HostKeyPubIn = priv, pub
	}

	if in.Registries != "" {
		regs, err := readRegistries(in.Registries)
		if err != nil {
			return p, err
		}
		p.Registries, p.RegistriesFromFlag = regs, true
	}

	if in.Join {
		inv, err := hosttrust.CheckInvite(invite)
		if err != nil {
			return p, fmt.Errorf("the invite is not usable: %w; make a new one on the laptop with `allmyram invite`", err)
		}
		p.Invite = &inv
	}

	if runner {
		dataDir, err := planDataDir(in.DataDir, f.Record)
		if err != nil {
			return p, err
		}
		p.DataDir = dataDir
	}

	p.UDPBuffers = planUDPBuffers(f.UDPBuffers)
	if !runner && f.SudoUser == "" {
		p.Warnings = append(p.Warnings, "add yourself to allmyram-sink to read telemetry: usermod -aG allmyram-sink USER")
	}

	// What a rerun keeps: the other role's entry, and any setting not given.
	rec := f.Record
	switch in.Role {
	case RoleRunner:
		// GPU: the flag, then the record, then auto.
		r := RunnerRecord{Name: name, GPU: in.GPU}
		if rec.Runner != nil && r.GPU == "" {
			r.GPU = rec.Runner.GPU
		}
		if r.GPU == "" {
			r.GPU = "auto"
		}
		// The floor: the flag (0 resets it), then the record, then the default.
		r.DataFreeFloorBytes = in.DataFreeFloorBytes
		if !in.DataFreeFloorGiven && rec.Runner != nil {
			r.DataFreeFloorBytes = rec.Runner.DataFreeFloorBytes
		}
		p.DataFreeFloorBytes = r.DataFreeFloorBytes
		rec = rec.MergeRole(RoleRunner, &r, nil)
		rec.DataDir = ""
		if p.DataDir != libDir {
			rec.DataDir = p.DataDir
		}
	case RoleSink:
		s := SinkRecord{Name: name}
		if rec.Sink != nil {
			s.OwnerKey = rec.Sink.OwnerKey
		}
		rec = rec.MergeRole(RoleSink, nil, &s)
	}
	switch in.AutoUpdate {
	case "on":
		rec.AutoUpdate = true
	case "off":
		rec.AutoUpdate = false
	}
	p.Record = rec
	return p, nil
}

// FloorSummary is the line install prints about the free-space floor it
// writes to the runner's config.
func FloorSummary(floor int64) string {
	if floor == 0 {
		return "free-space floor: the default (the smaller of 10% of the data filesystem and 40 GiB)"
	}
	return fmt.Sprintf("free-space floor: %d bytes (--data-free-floor-bytes)", floor)
}

// FloorSummaryBeforeJoin is the line install prints about the floor on a
// runner that has not joined: runner.json is not written until it has. The
// default is an absent key, so only a set floor is saved anywhere.
func FloorSummaryBeforeJoin(floor int64) string {
	if floor == 0 {
		return FloorSummary(floor) + "; it applies once the runner has joined"
	}
	return FloorSummary(floor) + "; saved in install.json, and written to runner.json once the runner has joined"
}

// planDataDir decides where the runner keeps job data: the one given, else
// the recorded one, else the default. An installed runner's data directory
// is not changed by a rerun: moving it would take stopping the jobs, copying
// across filesystems and a rule for what is in flight, and install does none
// of that. Uninstall keeps the data and drops the runner from the record,
// after which a new directory is accepted.
func planDataDir(given string, rec Record) (string, error) {
	current := cmp.Or(rec.DataDir, libDir)
	if given == "" {
		return current, nil
	}
	if err := ValidateDataDir(given); err != nil {
		return "", fmt.Errorf("--data-dir: %w", err)
	}
	if given != current && rec.Runner != nil {
		return "", fmt.Errorf("this runner keeps its job data in %s, and --data-dir %s would leave it behind. "+
			"To move to the new directory, run `sudo allmyram-warden uninstall` (it keeps keys, trust and data), then install again with --data-dir %s. "+
			"Nothing is moved or deleted for you: what stays in %s is yours to move or delete",
			current, given, given, current)
	}
	return given, nil
}

// unusableDataRoots are the places the units never let the runner or warden
// write or even see (ProtectHome, PrivateTmp, ProtectSystem), or that belong
// to the system.
var unusableDataRoots = []string{
	"/home", "/root", "/run", "/tmp", "/var/tmp", "/proc", "/sys", "/dev", "/boot",
	"/etc", "/usr", "/bin", "/sbin", "/lib", "/lib64",
}

// ValidateDataDir checks the syntax of a data directory and that it is a
// place install may use; it looks at no file.
func ValidateDataDir(p string) error {
	switch {
	case !filepath.IsAbs(p):
		return fmt.Errorf("%q must be an absolute path", p)
	case strings.ContainsFunc(p, func(r rune) bool { return strings.ContainsRune(`"'\\%$`+"`", r) }):
		return fmt.Errorf("%q must not contain quotes, backslashes, %% or $: they are written into quoted config values", p)
	case strings.ContainsFunc(p, func(r rune) bool { return r <= ' ' || r == 0x7f }):
		return fmt.Errorf("%q must not contain spaces or control characters: unit files cannot carry them", p)
	case filepath.Clean(p) != p:
		return fmt.Errorf("%q must be a clean path (no .., doubled or trailing slashes)", p)
	case p == "/":
		return errors.New("the root directory cannot be the data directory")
	case p == libDir:
		return nil
	case strings.HasPrefix(p, libDir+"/"):
		return fmt.Errorf("%s is inside %s, where allmyram keeps its own files", p, libDir)
	case strings.HasPrefix(libDir, p+"/"):
		return fmt.Errorf("%s holds %s, where allmyram keeps its own files", p, libDir)
	case p == "/var/lib/allmyram-sink" || strings.HasPrefix(p, "/var/lib/allmyram-sink/"):
		return fmt.Errorf("%s is inside the sink's directory", p)
	}
	for _, root := range unusableDataRoots {
		if p == root || strings.HasPrefix(p, root+"/") {
			return fmt.Errorf("%s is under %s, which the runner's services cannot use", p, root)
		}
	}
	return nil
}

// checkKeyPair says whether pub is the public half of the private key priv.
func checkKeyPair(priv, pub []byte) error {
	signer, err := ssh.ParsePrivateKey(priv)
	if err != nil {
		return fmt.Errorf("not an unencrypted OpenSSH private key: %w", err)
	}
	want, _, _, _, err := ssh.ParseAuthorizedKey(pub)
	if err != nil {
		return fmt.Errorf("its .pub file is not a public key: %w", err)
	}
	if !bytes.Equal(signer.PublicKey().Marshal(), want.Marshal()) {
		return errors.New("the .pub file is not its public half (the certificate must be signed for the key the runner holds)")
	}
	return nil
}

// readRegistries returns the host[:port] lines of path, dropping blank lines
// and # comments.
func readRegistries(path string) ([]string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("--registries: %w", err)
	}
	var regs []string
	for i, line := range strings.Split(string(b), "\n") {
		line, _, _ = strings.Cut(line, "#")
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if !registryHost.MatchString(line) {
			// The file is read as root; its contents stay out of the error.
			return nil, fmt.Errorf("--registries %s: line %d is not host[:port]; fix or remove it", path, i+1)
		}
		regs = append(regs, line)
	}
	return regs, nil
}

// missingTools names the commands install needs and could not find. Which
// package provides each differs by distribution, so it leaves that to the
// owner.
func missingTools(tools []string) error {
	return fmt.Errorf("missing commands: %s; install them and rerun", strings.Join(tools, ", "))
}
