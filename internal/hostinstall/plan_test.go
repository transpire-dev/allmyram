// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package hostinstall

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/tailscale/tailcat"
	"tailscale.com/types/key"

	"allmyram.org/internal/hosttrust"
	"allmyram.org/internal/join"
)

// goodFacts is a healthy runner host with nothing installed.
func goodFacts() Facts {
	tools := map[string]bool{}
	for _, t := range []string{"ip", "nft", "setfacl", "useradd", "groupadd", "gpasswd", "systemctl", "journalctl", "ssh-keygen", "semanage", "restorecon"} {
		tools[t] = true
	}
	return Facts{EUID: 0, Hostname: "smaug.example.net", Arch: "amd64", Systemd: true, CgroupV2: true,
		Tools: tools, HostPayload: true}
}

func runnerInputs() Inputs { return Inputs{Role: RoleRunner, GPU: "auto"} }

func testInviteLine(t *testing.T) string {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ci := &tailcat.ConnInfo{
		ServerPublic:      tailcat.NodePublic{NodePublic: key.NewNode().Public()},
		ServerDiscoPublic: tailcat.DiscoPublic{DiscoPublic: key.NewDisco().Public()},
		PresharedKey:      tailcat.NewPresharedKey(),
		RegionID:          1,
	}
	return join.Invite{Addr: ci.Addr(), SignKey: pub}.String() + "\n"
}

func writeKeyPair(t *testing.T, dir, name string) string {
	t.Helper()
	pub, priv, err := hosttrust.NewHostKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, priv, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+".pub", pub, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func writeFile(t *testing.T, dir, name, body string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestPlanRefusals(t *testing.T) {
	dir := t.TempDir()
	keyA := writeKeyPair(t, dir, "a")
	keyB := writeKeyPair(t, dir, "b")
	mismatch := filepath.Join(dir, "mismatch")
	if err := os.WriteFile(mismatch, mustRead(t, keyA), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(mismatch+".pub", mustRead(t, keyB+".pub"), 0o644); err != nil {
		t.Fatal(err)
	}
	badRegs := writeFile(t, dir, "badregs", "# fine\nregistry.example.com:5000\nnot a registry\n")

	tests := []struct {
		name   string
		mutate func(*Inputs, *Facts)
		invite string
		want   string
	}{
		{"not root", func(_ *Inputs, f *Facts) { f.EUID = 1000 }, "", "sudo allmyram-warden install"},
		{"no systemd", func(_ *Inputs, f *Facts) { f.Systemd = false }, "", "systemd"},
		{"no cgroup v2", func(_ *Inputs, f *Facts) { f.CgroupV2 = false }, "", "unified_cgroup_hierarchy"},
		{"arch", func(_ *Inputs, f *Facts) { f.Arch = "riscv64" }, "", "amd64 and arm64"},
		{"no payload", func(_ *Inputs, f *Facts) { f.HostPayload = false }, "", "just build-linux"},
		{"missing tool", func(_ *Inputs, f *Facts) { f.Tools["nft"] = false; f.Tools["setfacl"] = false }, "",
			"nft (Debian: nftables, Fedora: nftables), setfacl (Debian: acl, Fedora: acl)"},
		{"missing systemctl", func(_ *Inputs, f *Facts) { f.Tools["systemctl"] = false }, "", "systemctl (Debian: systemd, Fedora: systemd)"},
		{"missing journalctl", func(_ *Inputs, f *Facts) { f.Tools["journalctl"] = false }, "", "journalctl (Debian: systemd, Fedora: systemd)"},
		{"ssh-keygen with host key", func(in *Inputs, f *Facts) { in.HostKey = keyA; f.Tools["ssh-keygen"] = false }, "", "ssh-keygen"},
		{"selinux tools", func(_ *Inputs, f *Facts) {
			f.SELinuxPresent, f.SELinuxEnforcing = true, true
			f.Tools["semanage"] = false
		}, "", "semanage"},
		{"selinux tools when permissive", func(_ *Inputs, f *Facts) { f.SELinuxPresent = true; f.Tools["restorecon"] = false }, "", "restorecon"},
		{"no gpasswd", func(_ *Inputs, f *Facts) { f.Tools["gpasswd"] = false }, "", "gpasswd"},
		{"name not a label", func(in *Inputs, _ *Facts) { in.Name = "Bad_Name" }, "", "--name"},
		{"hostname not a label", func(_ *Inputs, f *Facts) { f.Hostname = "Smaug_1" }, "", "--name"},
		{"peer not an IP", func(in *Inputs, f *Facts) { in.TailnetPeer = "laptop"; f.Joined = true }, "", "not an IP"},
		{"peer without join", func(in *Inputs, _ *Facts) { in.TailnetPeer = "100.64.0.9" }, "", "add --join"},
		{"host key mismatch", func(in *Inputs, _ *Facts) { in.HostKey = mismatch }, "", "not its public half"},
		{"host key unreadable", func(in *Inputs, _ *Facts) { in.HostKey = filepath.Join(dir, "none") }, "", "--host-key"},
		{"registries line", func(in *Inputs, _ *Facts) { in.Registries = badRegs }, "", "line 3 is not host[:port]"},
		{"invite malformed", func(in *Inputs, _ *Facts) { in.Join = true }, "garbage\n", "allmyram invite"},
		{"no invite", func(in *Inputs, _ *Facts) { in.Join = true }, "", "allmyram invite"},
		{"joined runner under another name", func(in *Inputs, f *Facts) {
			in.Name = "other"
			f.Joined, f.Record.Runner = true, &RunnerRecord{Name: "smaug", GPU: "auto"}
		}, "", "--join"},
		{"joined install.sh runner under another name", func(in *Inputs, f *Facts) {
			in.Name = "other"
			f.Joined, f.RunnerName = true, "smaug"
		}, "", "--join"},
		{"sink under another name", func(in *Inputs, f *Facts) {
			in.Role, in.RoleGiven, in.Name = RoleSink, true, "other"
			f.SinkJoined, f.SinkUnitName = true, "nas"
		}, "", "--join"},
		{"legacy helper", func(_ *Inputs, f *Facts) { f.LegacyHelper = true }, "", "usermod -l allmyram-warden -d /var/lib/allmyram/warden allmyram-helper"},
		{"legacy helper stops services first", func(_ *Inputs, f *Facts) { f.LegacyHelper = true }, "", "systemctl disable --now allmyram-runner allmyram-helper"},
		{"legacy helper removes old unit and binary", func(_ *Inputs, f *Facts) { f.LegacyHelper = true }, "", "rm -f /etc/systemd/system/allmyram-helper.service /usr/local/bin/allmyram-helper"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			in, f := runnerInputs(), goodFacts()
			tt.mutate(&in, &f)
			_, err := PlanInstall(in, f, strings.NewReader(tt.invite))
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("PlanInstall error = %v, want one containing %q", err, tt.want)
			}
		})
	}
}

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestPlanAcceptsGoodInputs(t *testing.T) {
	dir := t.TempDir()
	key := writeKeyPair(t, dir, "k")
	regs := writeFile(t, dir, "regs", "# owner's\nregistry.example.com:5000\n\nghcr.io # images\n")
	in := runnerInputs()
	in.Join, in.HostKey, in.Registries, in.TailnetPeer, in.Name = true, key, regs, "100.64.0.9", "smaug"
	in.AutoUpdate = "on"
	p, err := PlanInstall(in, goodFacts(), strings.NewReader(testInviteLine(t)))
	if err != nil {
		t.Fatal(err)
	}
	if p.Name != "smaug" || !p.Join || p.Invite == nil || p.TailnetPeer.String() != "100.64.0.9" {
		t.Errorf("plan = %+v", p)
	}
	if !reflect.DeepEqual(p.Registries, []string{"registry.example.com:5000", "ghcr.io"}) || !p.RegistriesFromFlag {
		t.Errorf("registries = %v (from flag %v)", p.Registries, p.RegistriesFromFlag)
	}
	if len(p.HostKeyIn) == 0 || len(p.HostKeyPubIn) == 0 {
		t.Error("host key contents not carried in the plan")
	}
	if p.Record.Runner == nil || p.Record.Runner.Name != "smaug" || !p.Record.AutoUpdate {
		t.Errorf("record = %+v", p.Record)
	}
}

func TestPlanDefaultsNameToShortHostname(t *testing.T) {
	p, err := PlanInstall(runnerInputs(), goodFacts(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if p.Name != "smaug" {
		t.Errorf("Name = %q, want smaug", p.Name)
	}
}

func TestPlanSELinuxToolsPresent(t *testing.T) {
	f := goodFacts()
	f.SELinuxPresent, f.SELinuxEnforcing = true, true
	if _, err := PlanInstall(runnerInputs(), f, nil); err != nil {
		t.Fatal(err)
	}
}

func TestPlanRerunKeepsStoredSettings(t *testing.T) {
	f := goodFacts()
	f.Record = Record{Runner: &RunnerRecord{Name: "smaug", GPU: "off"}, Sink: &SinkRecord{Name: "nas", OwnerKey: "ssh-ed25519 AAAA"}, AutoUpdate: true}
	in := Inputs{Role: RoleRunner}
	p, err := PlanInstall(in, f, nil)
	if err != nil {
		t.Fatal(err)
	}
	if p.Name != "smaug" || p.Join {
		t.Errorf("Name = %q, Join = %v; want smaug, false", p.Name, p.Join)
	}
	if !reflect.DeepEqual(p.Record, f.Record) {
		t.Errorf("record changed on a flagless rerun: %+v", p.Record)
	}
}

// A rerun with no --gpu keeps the recorded value; with none recorded it is
// auto; a given --gpu wins over the record.
func TestPlanGPUFromFlagThenRecordThenAuto(t *testing.T) {
	plan := func(args []string, rec *RunnerRecord) string {
		t.Helper()
		var stderr bytes.Buffer
		in, _, ok := ParseInstallFlags(args, &stderr)
		if !ok {
			t.Fatalf("ParseInstallFlags(%v): %s", args, stderr.String())
		}
		f := goodFacts()
		f.Record.Runner = rec
		p, err := PlanInstall(in, f, nil)
		if err != nil {
			t.Fatal(err)
		}
		return p.Record.Runner.GPU
	}
	off := &RunnerRecord{Name: "smaug", GPU: "off"}
	if got := plan(nil, off); got != "off" {
		t.Errorf("rerun with gpu off recorded: GPU = %q, want off", got)
	}
	if got := plan(nil, nil); got != "auto" {
		t.Errorf("first install: GPU = %q, want auto", got)
	}
	if got := plan([]string{"--gpu", "auto"}, off); got != "auto" {
		t.Errorf("--gpu auto over a recorded off: GPU = %q, want auto", got)
	}
}

func TestPlanIsDeterministic(t *testing.T) {
	dir := t.TempDir()
	key := writeKeyPair(t, dir, "k")
	line := testInviteLine(t)
	in := runnerInputs()
	in.Join, in.HostKey = true, key
	a, err := PlanInstall(in, goodFacts(), strings.NewReader(line))
	if err != nil {
		t.Fatal(err)
	}
	b, err := PlanInstall(in, goodFacts(), strings.NewReader(line))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(a, b) {
		t.Errorf("plans differ:\n%+v\n%+v", a, b)
	}
}

func TestPlanDetectsInstallSh(t *testing.T) {
	f := goodFacts()
	f.InstallShHost, f.RunnerName = true, "oldname"
	p, err := PlanInstall(runnerInputs(), f, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !p.Migrate || p.Name != "oldname" {
		t.Errorf("Migrate = %v, Name = %q; want true, oldname", p.Migrate, p.Name)
	}
}

func TestPlanAdoptsHandInstalledSink(t *testing.T) {
	f := goodFacts()
	f.SudoUser, f.SinkUnitName, f.SinkJoined = "gavin", "nas", true
	p, err := PlanInstall(Inputs{Role: RoleSink, RoleGiven: true}, f, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !p.AdoptSink || p.Name != "nas" {
		t.Errorf("AdoptSink = %v, Name = %q; want true, nas", p.AdoptSink, p.Name)
	}
	if len(p.Warnings) != 1 || !strings.Contains(p.Warnings[0], "rejoin") || !strings.Contains(p.Warnings[0], "expected updates") {
		t.Errorf("warnings = %q, want one about a rejoin for expected updates", p.Warnings)
	}
	if p.Record.Sink == nil || p.Record.Sink.Name != "nas" {
		t.Errorf("record = %+v", p.Record)
	}
}

func TestPlanWithoutSudoUser(t *testing.T) {
	p, err := PlanInstall(runnerInputs(), goodFacts(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Warnings) != 0 {
		t.Errorf("runner warnings = %q, want none", p.Warnings)
	}
	p, err = PlanInstall(Inputs{Role: RoleSink, RoleGiven: true}, goodFacts(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Warnings) != 1 || !strings.Contains(p.Warnings[0], "usermod -aG allmyram-sink") {
		t.Errorf("sink warnings = %q, want the usermod hint", p.Warnings)
	}
}

// The file is read as root, so a bad line's contents stay out of the error.
func TestPlanRegistriesErrorOmitsTheLine(t *testing.T) {
	regs := writeFile(t, t.TempDir(), "regs", "registry.example.com\nsecret stuff\n")
	in := runnerInputs()
	in.Registries = regs
	_, err := PlanInstall(in, goodFacts(), nil)
	if err == nil || !strings.Contains(err.Error(), "line 2") || strings.Contains(err.Error(), "secret") {
		t.Fatalf("PlanInstall error = %v, want line 2 without its contents", err)
	}
}

// A joined runner's rerun may change its name with --join, and keeps it
// without --name.
func TestPlanJoinedRunnerRename(t *testing.T) {
	f := goodFacts()
	f.Joined, f.Record.Runner = true, &RunnerRecord{Name: "smaug", GPU: "auto"}
	in := runnerInputs()
	if p, err := PlanInstall(in, f, nil); err != nil || p.Name != "smaug" {
		t.Fatalf("rerun without --name: name %q, %v", p.Name, err)
	}
	in.Name = "smaug"
	if _, err := PlanInstall(in, f, nil); err != nil {
		t.Fatalf("rerun with the same --name: %v", err)
	}
	in.Name, in.Join = "other", true
	if p, err := PlanInstall(in, f, strings.NewReader(testInviteLine(t))); err != nil || p.Name != "other" {
		t.Fatalf("rejoin under another name: name %q, %v", p.Name, err)
	}
	f.Joined = false
	in.Join = false
	if _, err := PlanInstall(in, f, nil); err != nil {
		t.Fatalf("unjoined runner renamed: %v", err)
	}
}

// A sink with SELinux needs restorecon only; semanage is the runner's.
func TestPlanSinkSELinuxTools(t *testing.T) {
	f := goodFacts()
	f.SELinuxPresent, f.SudoUser = true, "gavin"
	f.Tools["semanage"] = false
	if _, err := PlanInstall(Inputs{Role: RoleSink, RoleGiven: true}, f, nil); err != nil {
		t.Fatalf("sink without semanage: %v", err)
	}
	f.Tools["restorecon"] = false
	if _, err := PlanInstall(Inputs{Role: RoleSink, RoleGiven: true}, f, nil); err == nil || !strings.Contains(err.Error(), "restorecon") {
		t.Fatalf("sink without restorecon: %v, want an error naming it", err)
	}
}

// Every command install may ask for names its packages.
func TestEveryInstallToolHasPackages(t *testing.T) {
	for _, tool := range []string{"ip", "nft", "setfacl", "useradd", "groupadd", "gpasswd", "usermod", "systemctl", "journalctl", "ssh-keygen", "semanage", "restorecon"} {
		p, ok := toolPackages[tool]
		if !ok || p.debian == "" || p.fedora == "" {
			t.Errorf("%s: packages %+v", tool, p)
		}
	}
}

func TestPlanSinkSkipsRunnerChecks(t *testing.T) {
	f := goodFacts()
	f.CgroupV2, f.HostPayload, f.Tools = false, false, map[string]bool{}
	f.SudoUser = "gavin"
	if _, err := PlanInstall(Inputs{Role: RoleSink, RoleGiven: true}, f, nil); err != nil {
		t.Fatal(err)
	}
}

// A sink-only host asked to install with no --role is refused rather than
// given a runner: the default never changes, it only stops on this case.
func TestPlanSinkOnlyHostNeedsRole(t *testing.T) {
	plan := func(args []string, mutate func(*Facts)) error {
		t.Helper()
		var stderr bytes.Buffer
		in, _, ok := ParseInstallFlags(args, &stderr)
		if !ok {
			t.Fatalf("ParseInstallFlags(%v): %s", args, stderr.String())
		}
		f := goodFacts()
		f.SudoUser = "gavin"
		mutate(&f)
		_, err := PlanInstall(in, f, nil)
		return err
	}
	recordedSink := func(f *Facts) { f.Record.Sink = &SinkRecord{Name: "nas"}; f.SinkJoined = true }
	handSink := func(f *Facts) { f.SinkUnitName = "nas"; f.SinkJoined = true }
	both := func(f *Facts) { recordedSink(f); f.Record.Runner = &RunnerRecord{Name: "nas"} }
	fresh := func(*Facts) {}
	legacyRunner := func(f *Facts) { handSink(f); f.InstallShHost, f.RunnerName = true, "nas" }
	backupOnly := func(f *Facts) { recordedSink(f); f.InstallShHost = true }

	for _, tc := range []struct {
		name   string
		args   []string
		mutate func(*Facts)
		refuse bool
	}{
		{"recorded sink, no --role", nil, recordedSink, true},
		{"hand-installed sink, no --role", nil, handSink, true},
		{"recorded sink, --role runner", []string{"--role", "runner"}, recordedSink, false},
		{"recorded sink, --role sink", []string{"--role", "sink"}, recordedSink, false},
		{"both roles, no --role", nil, both, false},
		{"fresh host, no --role", nil, fresh, false},
		{"install.sh runner beside a hand-installed sink, no --role", nil, legacyRunner, false},
		{"sink with only an install.sh backup left, no --role", nil, backupOnly, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := plan(tc.args, tc.mutate)
			refused := err != nil && strings.Contains(err.Error(), "pass --role sink to update the sink, or --role runner to add a runner")
			if refused != tc.refuse {
				t.Errorf("err = %v, want refusal %v", err, tc.refuse)
			}
			if !tc.refuse && err != nil {
				t.Errorf("unexpected error: %v", err)
			}
		})
	}
}
