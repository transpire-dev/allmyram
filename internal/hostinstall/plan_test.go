// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package hostinstall

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/tailscale/tailcat"
	"golang.org/x/crypto/ssh"
	"tailscale.com/types/key"

	"allmyram.org/internal/hosttrust"
	"allmyram.org/internal/join"
	"allmyram.org/internal/preflight"
)

// goodFacts is a healthy runner host with nothing installed.
func goodFacts() Facts {
	tools := map[string]bool{}
	for _, t := range []string{"ip", "nft", "setfacl", "useradd", "groupadd", "gpasswd", "systemctl", "journalctl", "pkcheck", "ssh-keygen", "semanage", "restorecon"} {
		tools[t] = true
	}
	return Facts{EUID: 0, Hostname: "smaug.example.net", Arch: "amd64", Systemd: true, CgroupV2: true,
		Tools: tools, HostPayload: true, PolkitRulesDir: true}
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

func TestRejectEd25519HostKey(t *testing.T) {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(priv, "host")
	if err != nil {
		t.Fatal(err)
	}
	pub, err := ssh.NewPublicKey(priv.Public())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := hosttrust.CheckHostKeyPair(pem.EncodeToMemory(block), ssh.MarshalAuthorizedKey(pub)); err == nil || !strings.Contains(err.Error(), ssh.KeyAlgoMLDSA87P384) {
		t.Fatalf("host key refusal: %v", err)
	}
	dir := t.TempDir()
	f := goodFacts()
	f.StoredHostKey = filepath.Join(dir, "stored")
	if err := os.WriteFile(f.StoredHostKey, pem.EncodeToMemory(block), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.StoredHostKey+".pub", ssh.MarshalAuthorizedKey(pub), 0644); err != nil {
		t.Fatal(err)
	}
	in := runnerInputs()
	if _, err := PlanInstall(in, f, nil); err == nil || !strings.Contains(err.Error(), ssh.KeyAlgoMLDSA87P384) || !strings.Contains(err.Error(), "--join") {
		t.Fatalf("stored host key refusal: %v", err)
	}
	sink := Inputs{Role: RoleSink, RoleGiven: true}
	// Uninstall without purge leaves keys and trust behind.
	f.Joined = true
	if _, err := PlanInstall(sink, f, nil); err != nil {
		t.Fatalf("sink without an installed runner: %v", err)
	}
	f.Record.Runner = &RunnerRecord{Name: "smaug"}
	if _, err := PlanInstall(sink, f, nil); err == nil || !strings.Contains(err.Error(), "runner first") || !strings.Contains(err.Error(), ssh.KeyAlgoMLDSA87P384) {
		t.Errorf("sink on a host with an incompatible runner: %v", err)
	}
	in.HostKey = writeKeyPair(t, dir, "replacement")
	if _, err := PlanInstall(in, f, nil); err != nil {
		t.Fatal(err)
	}
	f.StoredHostKey = in.HostKey
	if _, err := PlanInstall(sink, f, nil); err != nil {
		t.Fatalf("sink with a hybrid runner: %v", err)
	}
	if _, err := PlanInstall(runnerInputs(), f, nil); err != nil {
		t.Fatal(err)
	}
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
			"missing commands: nft, setfacl; install them and rerun"},
		{"missing systemctl", func(_ *Inputs, f *Facts) { f.Tools["systemctl"] = false }, "", "missing commands: systemctl;"},
		{"missing journalctl", func(_ *Inputs, f *Facts) { f.Tools["journalctl"] = false }, "", "missing commands: journalctl;"},
		{"ssh-keygen with host key", func(in *Inputs, f *Facts) { in.HostKey = keyA; f.Tools["ssh-keygen"] = false }, "", "ssh-keygen"},
		{"selinux tools", func(_ *Inputs, f *Facts) {
			f.SELinuxPresent, f.SELinuxEnforcing = true, true
			f.Tools["semanage"] = false
		}, "", "semanage"},
		{"selinux tools when permissive", func(_ *Inputs, f *Facts) { f.SELinuxPresent = true; f.Tools["restorecon"] = false }, "", "restorecon"},
		{"missing pkcheck", func(_ *Inputs, f *Facts) { f.Tools["pkcheck"] = false }, "", "missing commands: pkcheck;"},
		{"no polkit rules directory", func(_ *Inputs, f *Facts) { f.PolkitRulesDir = false }, "", "/etc/polkit-1/rules.d is missing"},
		{"no gpasswd", func(_ *Inputs, f *Facts) { f.Tools["gpasswd"] = false }, "", "gpasswd"},
		{"old git on the runner's PATH", func(_ *Inputs, f *Facts) {
			f.RunnerTools = []preflight.Problem{{Message: "git 2.39.5 at /usr/bin/git is too old", Refuse: true}}
		}, "", "git 2.39.5 at /usr/bin/git is too old"},
		{"name not a label", func(in *Inputs, _ *Facts) { in.Name = "Bad_Name" }, "", "--name"},
		{"hostname not a label", func(_ *Inputs, f *Facts) { f.Hostname = "Smaug_1" }, "", "--name"},
		{"host key mismatch", func(in *Inputs, _ *Facts) { in.HostKey = mismatch }, "", "not its public half"},
		{"host key unreadable", func(in *Inputs, _ *Facts) { in.HostKey = filepath.Join(dir, "none") }, "", "--host-key"},
		{"registries line", func(in *Inputs, _ *Facts) { in.Registries = badRegs }, "", "line 3 is not host[:port]"},
		{"invite malformed", func(in *Inputs, _ *Facts) { in.Join = true }, "garbage\n", "allmyram invite"},
		{"no invite", func(in *Inputs, _ *Facts) { in.Join = true }, "", "allmyram invite"},
		{"joined runner under another name", func(in *Inputs, f *Facts) {
			in.Name = "other"
			f.Joined, f.Record.Runner = true, &RunnerRecord{Name: "smaug", GPU: "auto"}
		}, "", "--join"},
		{"sink under another name", func(in *Inputs, f *Facts) {
			in.Role, in.RoleGiven, in.Name = RoleSink, true, "other"
			f.SinkJoined, f.Record.Sink = true, &SinkRecord{Name: "nas"}
		}, "", "--join"},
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
	in.Join, in.HostKey, in.Registries, in.Name = true, key, regs, "smaug"
	in.AutoUpdate = "on"
	p, err := PlanInstall(in, goodFacts(), strings.NewReader(testInviteLine(t)))
	if err != nil {
		t.Fatal(err)
	}
	if p.Name != "smaug" || !p.Join || p.Invite == nil {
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

// A host tool the check can't vouch for, but which may work, is a warning.
func TestPlanWarnsOfRunnerToolWarnings(t *testing.T) {
	f := goodFacts()
	f.RunnerTools = []preflight.Problem{{Message: "git at /usr/bin/git: could not read its version"}}
	p, err := PlanInstall(runnerInputs(), f, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(p.Warnings, "git at /usr/bin/git: could not read its version") {
		t.Errorf("warnings = %q, want the tool's", p.Warnings)
	}
}

func TestPlanSinkSkipsRunnerChecks(t *testing.T) {
	f := goodFacts()
	f.CgroupV2, f.HostPayload, f.Tools = false, false, map[string]bool{}
	f.RunnerTools = []preflight.Problem{{Message: "git: not found on the runner's PATH", Refuse: true}}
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
	both := func(f *Facts) { recordedSink(f); f.Record.Runner = &RunnerRecord{Name: "nas"} }
	fresh := func(*Facts) {}

	for _, tc := range []struct {
		name   string
		args   []string
		mutate func(*Facts)
		refuse bool
	}{
		{"recorded sink, no --role", nil, recordedSink, true},
		{"recorded sink, --role runner", []string{"--role", "runner"}, recordedSink, false},
		{"recorded sink, --role sink", []string{"--role", "sink"}, recordedSink, false},
		{"both roles, no --role", nil, both, false},
		{"fresh host, no --role", nil, fresh, false},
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

// The sink never starts a job slice, so it does not need polkit.
func TestSinkDoesNotNeedPkcheck(t *testing.T) {
	f := goodFacts()
	f.Tools["pkcheck"] = false
	f.PolkitRulesDir = false
	if _, err := PlanInstall(Inputs{Role: RoleSink, RoleGiven: true}, f, nil); err != nil {
		t.Fatalf("a sink plan without polkit: %v", err)
	}
}

func TestValidateDataDir(t *testing.T) {
	for _, ok := range []string{"/var/lib/allmyram", "/tank/allmyram", "/mnt/jobs/data", "/srv/allmyram"} {
		if err := ValidateDataDir(ok); err != nil {
			t.Errorf("ValidateDataDir(%q) = %v, want nil", ok, err)
		}
	}
	for path, want := range map[string]string{
		"":                             "absolute",
		"relative/dir":                 "absolute",
		"/tank/../etc":                 "clean",
		"/tank/allmyram/":              "clean",
		"/tank//allmyram":              "clean",
		"/":                            "root",
		"/var":                         "holds /var/lib/allmyram",
		"/var/lib":                     "holds /var/lib/allmyram",
		"/var/lib/allmyram/data":       "inside /var/lib/allmyram",
		"/var/lib/allmyram/containerd": "inside /var/lib/allmyram",
		"/home/gavin/jobs":             "/home",
		"/root/jobs":                   "/root",
		"/run/jobs":                    "/run",
		"/tmp/jobs":                    "/tmp",
		"/var/tmp/jobs":                "/var/tmp",
		"/etc/allmyram":                "/etc",
		"/usr/local/jobs":              "/usr",
		"/var/lib/allmyram-sink/jobs":  "allmyram-sink",
		"/mnt/has space":               "space",
		"/mnt/new\nline":               "control",
		"/mnt/say\"hi\"":               "quotes",
		"/mnt/back\\slash":             "quotes",
		"/mnt/100%":                    "quotes",
	} {
		err := ValidateDataDir(path)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("ValidateDataDir(%q) = %v, want an error naming %q", path, err, want)
		}
	}
}

func TestPlanRecordsTheDataDir(t *testing.T) {
	in, f := runnerInputs(), goodFacts()
	in.DataDir = "/tank/allmyram"
	p, err := PlanInstall(in, f, strings.NewReader(""))
	if err != nil {
		t.Fatal(err)
	}
	if p.DataDir != "/tank/allmyram" || p.Record.DataDir != "/tank/allmyram" {
		t.Errorf("plan data dir %q, record %q", p.DataDir, p.Record.DataDir)
	}
}

// Naming the default is the same as naming nothing: the record stays free of it.
func TestPlanDefaultDataDirIsNotRecorded(t *testing.T) {
	for _, given := range []string{"", libDir} {
		in, f := runnerInputs(), goodFacts()
		in.DataDir = given
		p, err := PlanInstall(in, f, strings.NewReader(""))
		if err != nil {
			t.Fatal(err)
		}
		if p.DataDir != libDir || p.Record.DataDir != "" {
			t.Errorf("--data-dir %q: plan %q, record %q, want %q and no record", given, p.DataDir, p.Record.DataDir, libDir)
		}
	}
}

func TestPlanRerunKeepsTheDataDir(t *testing.T) {
	in, f := runnerInputs(), goodFacts()
	f.Record = Record{Runner: &RunnerRecord{Name: "smaug", GPU: "auto"}, DataDir: "/tank/allmyram"}
	p, err := PlanInstall(in, f, strings.NewReader(""))
	if err != nil {
		t.Fatal(err)
	}
	if p.DataDir != "/tank/allmyram" || p.Record.DataDir != "/tank/allmyram" {
		t.Errorf("a rerun without --data-dir planned %q (record %q), want /tank/allmyram", p.DataDir, p.Record.DataDir)
	}
	// Naming the same one again is a rerun too.
	in.DataDir = "/tank/allmyram"
	if _, err := PlanInstall(in, f, strings.NewReader("")); err != nil {
		t.Errorf("the same --data-dir: %v", err)
	}
}

// Moving an installed runner's data would take stopping its jobs, a copy
// across filesystems and a rule for what is in flight; install does none of
// it and says what to do instead.
func TestPlanRefusesToMoveAnInstalledRunnersData(t *testing.T) {
	for name, recorded := range map[string]string{"default": "", "elsewhere": "/tank/allmyram"} {
		in, f := runnerInputs(), goodFacts()
		f.Record = Record{Runner: &RunnerRecord{Name: "smaug", GPU: "auto"}, DataDir: recorded}
		in.DataDir = "/srv/allmyram"
		_, err := PlanInstall(in, f, strings.NewReader(""))
		if err == nil {
			t.Fatalf("%s: accepted", name)
		}
		for _, want := range []string{"--data-dir", "allmyram-warden uninstall", "Nothing is moved or deleted"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("%s: error %q lacks %q", name, err, want)
			}
		}
	}
}

// After an uninstall the runner is gone from the record and the data it kept
// can be given a new home.
func TestPlanAcceptsANewDataDirOnceUninstalled(t *testing.T) {
	in, f := runnerInputs(), goodFacts()
	f.Record = Record{DataDir: "/tank/allmyram"}
	in.DataDir = "/srv/allmyram"
	p, err := PlanInstall(in, f, strings.NewReader(""))
	if err != nil {
		t.Fatal(err)
	}
	if p.Record.DataDir != "/srv/allmyram" {
		t.Errorf("record data dir %q", p.Record.DataDir)
	}
}

// A sink never touches job data, so installing one keeps the runner's setting.
func TestPlanSinkKeepsTheRunnersDataDir(t *testing.T) {
	in, f := Inputs{Role: RoleSink, RoleGiven: true}, goodFacts()
	f.Record = Record{Runner: &RunnerRecord{Name: "smaug", GPU: "auto"}, DataDir: "/tank/allmyram"}
	p, err := PlanInstall(in, f, strings.NewReader(""))
	if err != nil {
		t.Fatal(err)
	}
	if p.Record.DataDir != "/tank/allmyram" {
		t.Errorf("record data dir %q after installing a sink", p.Record.DataDir)
	}
}

func planFloor(t *testing.T, args []string, rec *RunnerRecord) Plan {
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
	return p
}

// The floor follows the flag, then the record; 0 given puts back the default
// and leaves the record free of it.
func TestPlanDataFreeFloorFromFlagThenRecord(t *testing.T) {
	set := &RunnerRecord{Name: "smaug", GPU: "auto", DataFreeFloorBytes: 5 << 30}
	cases := []struct {
		name string
		args []string
		rec  *RunnerRecord
		want int64
	}{
		{"first install", nil, nil, 0},
		{"given", []string{"--data-free-floor-bytes", "1000"}, nil, 1000},
		{"flagless rerun keeps it", nil, set, 5 << 30},
		{"given over the record", []string{"--data-free-floor-bytes", "1000"}, set, 1000},
		{"0 resets to the default", []string{"--data-free-floor-bytes", "0"}, set, 0},
		{"other flags keep it", []string{"--gpu", "off"}, set, 5 << 30},
	}
	for _, c := range cases {
		p := planFloor(t, c.args, c.rec)
		if p.DataFreeFloorBytes != c.want || p.Record.Runner.DataFreeFloorBytes != c.want {
			t.Errorf("%s: plan %d, record %d, want %d", c.name, p.DataFreeFloorBytes, p.Record.Runner.DataFreeFloorBytes, c.want)
		}
	}
}

// A sink's rerun leaves the runner's recorded floor alone.
func TestPlanSinkKeepsTheRunnersFloor(t *testing.T) {
	in, f := runnerInputs(), goodFacts()
	in.Role, in.RoleGiven = RoleSink, true
	f.Record = Record{Runner: &RunnerRecord{Name: "smaug", GPU: "auto", DataFreeFloorBytes: 7}}
	p, err := PlanInstall(in, f, strings.NewReader(""))
	if err != nil {
		t.Fatal(err)
	}
	if p.Record.Runner == nil || p.Record.Runner.DataFreeFloorBytes != 7 {
		t.Errorf("record = %+v, want the runner's floor 7 kept", p.Record.Runner)
	}
}

func TestFloorSummaryBeforeJoin(t *testing.T) {
	def := FloorSummaryBeforeJoin(0)
	if !strings.Contains(def, "default") || !strings.Contains(def, "once the runner has joined") {
		t.Errorf("FloorSummaryBeforeJoin(0) = %q", def)
	}
	// The default is an absent key: nothing is saved and nothing is written.
	if strings.Contains(def, "saved") || strings.Contains(def, "runner.json") {
		t.Errorf("FloorSummaryBeforeJoin(0) = %q, claims the default is stored", def)
	}
	set := FloorSummaryBeforeJoin(5368709120)
	for _, want := range []string{"5368709120 bytes", "saved in install.json", "runner.json", "once the runner has joined"} {
		if !strings.Contains(set, want) {
			t.Errorf("FloorSummaryBeforeJoin(5368709120) = %q, missing %q", set, want)
		}
	}
}

func TestFloorSummary(t *testing.T) {
	if got := FloorSummary(0); !strings.Contains(got, "default") {
		t.Errorf("FloorSummary(0) = %q", got)
	}
	if got := FloorSummary(5368709120); !strings.Contains(got, "5368709120 bytes") {
		t.Errorf("FloorSummary(5368709120) = %q", got)
	}
}
