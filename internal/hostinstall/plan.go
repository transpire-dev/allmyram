// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package hostinstall

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"regexp"
	"strings"

	"golang.org/x/crypto/ssh"

	"allmyram.org/internal/hosttrust"
	"allmyram.org/internal/join"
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
	TailnetPeer             netip.Addr
	// Registries is the parsed --registries file; RegistriesFromFlag says
	// whether the owner gave one, so an empty list can be told from none.
	Registries         []string
	RegistriesFromFlag bool
	// Migrate is true on a host install.sh set up; AdoptSink on a host with a
	// hand-installed sink unit and no record.
	Migrate, AdoptSink bool
	// Record is what install stores when it succeeds.
	Record   Record
	Warnings []string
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
	// unasked; so refuse and ask rather than pick either. An install.sh
	// runner not yet migrated shows as its runner-name file, which migration
	// removes last; install.sh's other leftovers (a config backup) can
	// outlive the runner and say nothing about one.
	hasSink := f.Record.Sink != nil || f.SinkUnitName != ""
	hasRunner := f.Record.Runner != nil || f.RunnerName != ""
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
		tools = append(tools, "ip", "nft", "setfacl", "useradd", "groupadd", "gpasswd", "systemctl", "journalctl")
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
		return p, missingTools(missing, f.OSFamily)
	}
	if f.LegacyHelper {
		return p, errors.New("an allmyram-helper user or /var/lib/allmyram/helper is left from before the warden's rename, which install.sh did and this installer does not; do it by hand, in order: " +
			"(1) systemctl disable --now allmyram-runner allmyram-helper (usermod refuses a user with running processes); " +
			"(2) usermod -l allmyram-warden -d /var/lib/allmyram/warden allmyram-helper; " +
			"(3) groupmod -n allmyram-warden allmyram-helper; " +
			"(4) mv /var/lib/allmyram/helper /var/lib/allmyram/warden; " +
			"(5) rm -f /etc/systemd/system/allmyram-helper.service /usr/local/bin/allmyram-helper /etc/allmyram/helper.json; " +
			"then rerun install (skip any step whose old name is already gone)")
	}

	// The name: the flag, then what a rerun kept, then what install.sh or a
	// hand-installed unit left, then the host's own name.
	name := in.Name
	existingSink := ""
	if f.Record.Sink != nil {
		existingSink = f.Record.Sink.Name
	}
	if existingSink == "" {
		existingSink = f.SinkUnitName
	}
	if name == "" {
		switch in.Role {
		case RoleRunner:
			if f.Record.Runner != nil {
				name = f.Record.Runner.Name
			}
			if name == "" {
				name = f.RunnerName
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
	if runner && !in.Join && f.Joined {
		existing := f.RunnerName
		if f.Record.Runner != nil {
			existing = f.Record.Runner.Name
		}
		if existing != "" && existing != name {
			return p, fmt.Errorf("this runner is joined as %q, so --name %q would not match its certificate; rejoin it with --join, or drop --name", existing, name)
		}
	}

	if in.TailnetPeer != "" {
		peer, err := netip.ParseAddr(in.TailnetPeer)
		if err != nil {
			return p, fmt.Errorf("--tailnet-peer %q is not an IP address: %w", in.TailnetPeer, err)
		}
		if !in.Join && !f.Joined {
			return p, errors.New("--tailnet-peer goes into trust.json, which this runner does not have yet; add --join, or drop --tailnet-peer")
		}
		p.TailnetPeer = peer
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

	p.Migrate = f.InstallShHost
	if !runner && f.Record.Sink == nil && f.SinkUnitName != "" {
		p.AdoptSink = true
		if f.SinkJoined {
			p.Warnings = append(p.Warnings, "adopting the hand-installed sink "+f.SinkUnitName+": its join stays, but rejoin it with --join to receive expected updates")
		}
	}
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
		rec = rec.MergeRole(RoleRunner, &r, nil)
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

// missingTools names the commands install needs and could not find, and on
// a distribution family it knows, how to find the package of each. Which
// package provides a command differs by distribution and release, so it
// points at the distribution's own lookup rather than naming one.
func missingTools(tools []string, family string) error {
	msg := "missing commands: " + strings.Join(tools, ", ") + "; install them and rerun"
	switch family {
	case "fedora":
		var globs []string
		for _, t := range tools {
			globs = append(globs, "'*/bin/"+t+"'")
		}
		msg += "; find their packages with: dnf provides " + strings.Join(globs, " ")
	case "debian":
		var searches []string
		for _, t := range tools {
			searches = append(searches, "apt-file search bin/"+t)
		}
		msg += "; find their packages with: " + strings.Join(searches, "; ") + " (from the apt-file package)"
	}
	return errors.New(msg)
}

// osFamily reads /etc/os-release's ID and ID_LIKE and says which lookup
// missingTools can suggest: "fedora", "debian", or "" for any other.
func osFamily(osRelease string) string {
	var ids []string
	for _, line := range strings.Split(osRelease, "\n") {
		k, v, ok := strings.Cut(line, "=")
		if ok && (k == "ID" || k == "ID_LIKE") {
			ids = append(ids, strings.Fields(strings.Trim(v, "\"'"))...)
		}
	}
	for _, id := range ids {
		switch id {
		case "fedora", "rhel", "centos":
			return "fedora"
		case "debian", "ubuntu":
			return "debian"
		}
	}
	return ""
}
