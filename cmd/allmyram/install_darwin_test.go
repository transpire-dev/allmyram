// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"io/fs"
	"log"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"tailscale.com/types/key"

	"allmyram.org/internal/hosttrust"
	"allmyram.org/internal/join"
	"allmyram.org/internal/runner"
	"allmyram.org/internal/selfcheck"
	"allmyram.org/internal/trust"
	"allmyram.org/internal/trust/trusttest"
)

// installEnv is a scratch HOME for `allmyram install --no-launchd`, with a
// stand-in limactl and, in tools, the directory that is the agent's PATH,
// holding a stand-in git.
type installEnv struct {
	home, state, limactl, tools string
}

// newInstallEnv points HOME at a new scratch directory. It is under /tmp, not
// t.TempDir(): macOS's per-user temp directory is so long that the state
// directory under it would fail install's unix socket path check.
func newInstallEnv(t *testing.T) installEnv {
	t.Helper()
	home, err := os.MkdirTemp("/tmp", "amr-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	t.Setenv("HOME", home)
	limactl := fakeHostTool(t, home, "limactl", "limactl version 2.3.0")
	tools := filepath.Join(home, "agent-path")
	if err := os.Mkdir(tools, 0o755); err != nil {
		t.Fatal(err)
	}
	fakeHostTool(t, tools, "git", "git version 2.54.0 (Apple Git-157)")
	prev := launchAgentPATH
	launchAgentPATH = tools
	t.Cleanup(func() { launchAgentPATH = prev })
	return installEnv{home: home, state: filepath.Join(home, "Library", "Application Support", "allmyram"), limactl: limactl, tools: tools}
}

func (e installEnv) path(parts ...string) string {
	return filepath.Join(append([]string{e.state}, parts...)...)
}

func (e installEnv) plist() string {
	return filepath.Join(e.home, "Library", "LaunchAgents", "name.allmyram.runner.plist")
}

// install runs `allmyram install --no-launchd args...` with nothing on stdin.
func (e installEnv) install(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	return runCmd(t, append([]string{"install", "--no-launchd"}, args...)...)
}

// join runs `allmyram install --no-launchd --join args...` with the invite
// on stdin.
func (e installEnv) join(t *testing.T, inv join.Invite, args ...string) (int, string, string) {
	t.Helper()
	return runCmdIn(t, inv.String()+"\n", append([]string{"install", "--no-launchd", "--join"}, args...)...)
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// joinOwner is the owner's side of a join: the laptop's invite, signing key and
// owner key.
type joinOwner struct {
	inv   join.Invite
	priv  ed25519.PrivateKey
	owner ssh.Signer
	// runnerRevs is what the runner sent of its revocations in the last
	// join over a pipe.
	runnerRevs *[]trust.Revocation
}

func newJoinOwner(t *testing.T) joinOwner {
	t.Helper()
	inv, priv := newInvite(t)
	return joinOwner{inv: inv, priv: priv, owner: trusttest.Ed25519Signer(t), runnerRevs: new([]trust.Revocation)}
}

// joinOverPipe makes install join through a pipe to h's laptop, which
// approves, in place of tailcat, for the rest of the test. The laptop
// invited the role the install joins as. Everything else
// is the join the Linux installer's `allmyram join` runs.
func joinOverPipe(t *testing.T, h joinOwner) {
	t.Helper()
	setInstallJoin(t, func(ctx context.Context, inv join.Invite, p join.RunnerParams, stateDir, trustFile string, _, stderr io.Writer) ([]byte, error) {
		var err error
		if p.Owner, p.Revocations, err = previousTrust(trustFile, stateDir, p.Role, stderr); err != nil {
			return nil, err
		}
		laptop := &laptopSide{role: p.Role, inv: h.inv, priv: h.priv, owner: h.owner, revs: trust.NewRevocations(h.owner.PublicKey())}
		laptopConn, runnerConn := net.Pipe()
		runnerNode := key.NewNode().Public()
		done := make(chan struct{})
		go func() {
			defer close(done)
			defer laptopConn.Close()
			laptop.run(t, ctx, laptopConn, runnerNode)
		}()
		p.Address, p.NodeKey = testAddr(t), runnerNode
		bundle, err := joinOver(ctx, runnerConn, inv, p, stateDir, stderr)
		runnerConn.Close()
		<-done
		*h.runnerRevs = laptop.runnerRevs
		if err == nil && laptop.err != nil {
			err = laptop.err
		}
		return bundle, err
	})
}

// setInstallJoin replaces the install's join with f for the rest of the test.
func setInstallJoin(t *testing.T, f func(context.Context, join.Invite, join.RunnerParams, string, string, io.Writer, io.Writer) ([]byte, error)) {
	t.Helper()
	prev := installJoin
	installJoin = f
	t.Cleanup(func() { installJoin = prev })
}

// installJoined installs a runner named mac and joins it to h.
func installJoined(t *testing.T, e installEnv, h joinOwner, extra ...string) {
	t.Helper()
	joinOverPipe(t, h)
	args := append([]string{"--limactl", e.limactl, "--name", "mac"}, extra...)
	if code, out, errs := e.join(t, h.inv, args...); code != 0 {
		t.Fatalf("install --join = %d, want 0\nstdout: %s\nstderr: %s", code, out, errs)
	}
}

// loadWrittenConfig loads the runner.json install wrote, as the runner does.
func loadWrittenConfig(t *testing.T, path string) runner.Config {
	t.Helper()
	cfg, err := runner.LoadConfig(path)
	if err != nil {
		t.Fatalf("runner.LoadConfig refuses the config install wrote: %v", err)
	}
	return cfg
}

// Without a join, install sets up everything but the agent, says how to
// join, and exits 2.
func TestInstallFirstRunAwaitsJoin(t *testing.T) {
	e := newInstallEnv(t)
	code, out, errs := e.install(t, "--limactl", e.limactl, "--name", "mac")
	if code != 2 {
		t.Fatalf("exit %d, want 2; stderr: %s", code, errs)
	}
	for _, want := range []string{"allmyram invite", "allmyram install --join"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if exists(e.plist()) || exists(e.path("runner.json")) || exists(e.path("trust.json")) {
		t.Error("the agent's plist, the runner's config or trust.json was written before the runner joined")
	}
	for path, mode := range map[string]os.FileMode{
		e.path(): 0o700, e.path("bin", "allmyram"): 0o755, e.path("runner-host-key"): 0o600, e.path("runner-host-key.pub"): 0o644,
		e.path("repos"): 0o700,
	} {
		fi, err := os.Stat(path)
		if err != nil {
			t.Errorf("%s: %v", path, err)
		} else if fi.Mode().Perm() != mode {
			t.Errorf("%s: mode %v, want %v", path, fi.Mode().Perm(), mode)
		}
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if readFile(t, e.path("bin", "allmyram")) != readFile(t, self) {
		t.Error("bin/allmyram is not a copy of the running binary")
	}
	if got := strings.TrimSpace(readFile(t, e.path("limactl"))); got != e.limactl {
		t.Errorf("stored limactl %q, want %q", got, e.limactl)
	}
}

// A join writes a config the runner loads, whose identity and trust the
// runner accepts, and the agent's plist.
func TestInstallJoinWritesConfigThatLoads(t *testing.T) {
	e := newInstallEnv(t)
	h := newJoinOwner(t)
	regs := filepath.Join(t.TempDir(), "registries")
	if err := os.WriteFile(regs, []byte("# ours\nghcr.io\nregistry.example.com:5000  # with a port\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, _, errs := e.install(t, "--limactl", e.limactl, "--name", "mac"); code != 2 {
		t.Fatalf("first install = %d, want 2; stderr: %s", code, errs)
	}
	installJoined(t, e, h, "--registries", regs)

	b := []byte(readFile(t, e.path("runner.json")))
	var fields map[string]any
	if err := json.Unmarshal(b, &fields); err != nil {
		t.Fatal(err)
	}
	if _, ok := fields["vm_bin_dir"]; ok {
		t.Errorf("runner.json has vm_bin_dir; the runner binary carries the VM's files:\n%s", b)
	}
	if fi, err := os.Stat(e.path("runner.json")); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("runner.json mode: %v %v", fi, err)
	}
	cfg := loadWrittenConfig(t, e.path("runner.json"))
	if cfg.Backend != runner.BackendLima || cfg.Name != "mac" || cfg.StateDir != e.state || cfg.RepoDir != e.path("repos") ||
		cfg.Limactl != e.limactl || cfg.TrustFile != e.path("trust.json") || cfg.HostKey != e.path("runner-host-key") ||
		len(cfg.Allowed) != 1 || !keysEqual(cfg.Owner, h.owner.PublicKey()) {
		t.Errorf("config %+v", cfg)
	}
	if _, err := loadRunnerIdentity(cfg); err != nil {
		t.Errorf("the runner would refuse its identity: %v", err)
	}
	// The runner owns it on a Mac; a group bit would let others read it.
	assertMode(t, e.path("trust.json"), 0o600)
	if got := readFile(t, e.path("registries")); got != readFile(t, regs) {
		t.Errorf("stored registries %q", got)
	}
	plist := readFile(t, e.plist())
	// The PATH the install checked git on.
	for _, want := range []string{e.path("bin", "allmyram"), e.path("runner.json"), "<key>KeepAlive</key>", "<key>PATH</key>\n\t\t<string>" + e.tools + "</string>"} {
		if !strings.Contains(plist, want) {
			t.Errorf("plist lacks %q:\n%s", want, plist)
		}
	}
}

func TestInstallRefusesPublicOnlyHostKeyBeforeCopy(t *testing.T) {
	e := newInstallEnv(t)
	if code, _, errs := e.install(t, "--limactl", e.limactl, "--name", "mac"); code != 2 {
		t.Fatalf("first install exit %d: %s", code, errs)
	}
	key := e.path("runner-host-key")
	pub := readFile(t, key+".pub")
	if err := os.Remove(key); err != nil {
		t.Fatal(err)
	}
	bin := e.path("bin", "allmyram")
	if err := os.WriteFile(bin, []byte("old binary"), 0755); err != nil {
		t.Fatal(err)
	}
	if code, _, errs := e.install(t); code != 1 || !strings.Contains(errs, key+".pub") || !strings.Contains(errs, "--host-key") {
		t.Errorf("incomplete key exit %d: %s", code, errs)
	}
	if readFile(t, bin) != "old binary" || readFile(t, key+".pub") != pub || exists(key) {
		t.Fatal("install changed the binary or incomplete key pair")
	}
	if err := os.Symlink("missing", key); err != nil {
		t.Fatal(err)
	}
	if code, _, errs := e.install(t); code != 1 || !strings.Contains(errs, "--host-key") || readFile(t, bin) != "old binary" {
		t.Fatalf("dangling private key exit %d: %s", code, errs)
	}
	if err := os.Remove(key); err != nil {
		t.Fatal(err)
	}
	if code, _, errs := e.install(t, "--host-key", newHostKey(t, t.TempDir())); code != 2 {
		t.Fatalf("replacement exit %d, want awaiting join: %s", code, errs)
	}
}

func TestInstallRefusesStoredEd25519BeforeCopy(t *testing.T) {
	e := newInstallEnv(t)
	installJoined(t, e, newJoinOwner(t))
	_, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(priv, "old host")
	if err != nil {
		t.Fatal(err)
	}
	pub, err := ssh.NewPublicKey(priv.Public())
	if err != nil {
		t.Fatal(err)
	}
	key := e.path("runner-host-key")
	bin := e.path("bin", "allmyram")
	for path, data := range map[string][]byte{key: pem.EncodeToMemory(block), key + ".pub": ssh.MarshalAuthorizedKey(pub), bin: []byte("old binary")} {
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if code, _, errs := e.install(t); code != 1 || !strings.Contains(errs, ssh.KeyAlgoMLDSA87P384) || !strings.Contains(errs, "--host-key") {
		t.Fatalf("upgrade exit %d: %s", code, errs)
	}
	if readFile(t, bin) != "old binary" || readFile(t, key) != string(pem.EncodeToMemory(block)) {
		t.Fatal("upgrade changed the binary or host key")
	}
	if code, _, errs := e.install(t, "--host-key", newHostKey(t, t.TempDir())); code != 2 {
		t.Fatalf("replacement exit %d, want awaiting join: %s", code, errs)
	}
}

// A rerun without flags keeps what earlier runs were given and the join. A
// new host key drops the host certificate, and with it the agent, until the
// runner joins again.
func TestInstallRerunKeepsValues(t *testing.T) {
	e := newInstallEnv(t)
	installJoined(t, e, newJoinOwner(t))
	config, hostKey, trustJSON := readFile(t, e.path("runner.json")), readFile(t, e.path("runner-host-key")), readFile(t, e.path("trust.json"))

	if code, out, errs := e.install(t); code != 0 {
		t.Fatalf("rerun = %d, want 0\nstdout: %s\nstderr: %s", code, out, errs)
	}
	if got := readFile(t, e.path("runner.json")); got != config {
		t.Errorf("rerun changed the config:\n%s\nwas\n%s", got, config)
	}
	if readFile(t, e.path("runner-host-key")) != hostKey || readFile(t, e.path("trust.json")) != trustJSON {
		t.Error("rerun replaced the host key or trust.json")
	}

	newKey := filepath.Join(t.TempDir(), "new-host-key")
	if err := hosttrust.GenerateHostKey(newKey); err != nil {
		t.Fatal(err)
	}
	code, out, errs := e.install(t, "--host-key", newKey)
	if code != 2 {
		t.Fatalf("install with a new host key = %d, want 2\nstdout: %s\nstderr: %s", code, out, errs)
	}
	if readFile(t, e.path("runner-host-key")) != readFile(t, newKey) {
		t.Error("the given host key was not installed")
	}
	if exists(e.path("host-cert.pub")) {
		t.Error("the old key's certificate was kept")
	}
	if exists(e.plist()) {
		t.Error("the agent's plist was kept for a runner without a certificate")
	}
	if !strings.Contains(out, "join again") {
		t.Errorf("the output does not say the runner must join again:\n%s", out)
	}

	// The same key again, with another comment, keeps a new join's
	// certificate.
	h := newJoinOwner(t)
	installJoined(t, e, h)
	sameKey := filepath.Join(t.TempDir(), "same-host-key")
	if err := os.WriteFile(sameKey, []byte(readFile(t, newKey)), 0o600); err != nil {
		t.Fatal(err)
	}
	pub := strings.Fields(readFile(t, newKey+".pub"))
	if err := os.WriteFile(sameKey+".pub", []byte(pub[0]+" "+pub[1]+" another comment\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, out, errs := e.install(t, "--host-key", sameKey); code != 0 {
		t.Fatalf("install with the same key = %d, want 0\nstdout: %s\nstderr: %s", code, out, errs)
	}
	if !exists(e.path("host-cert.pub")) || !exists(e.plist()) {
		t.Error("the same host key dropped the host certificate or the agent")
	}
}

// A rejoin by a new owner replaces the owner key the runner trusts.
func TestInstallRejoinReplacesTheOwner(t *testing.T) {
	e := newInstallEnv(t)
	installJoined(t, e, newJoinOwner(t))
	h := newJoinOwner(t)
	installJoined(t, e, h)
	if got := loadWrittenConfig(t, e.path("runner.json")).Owner; !keysEqual(got, h.owner.PublicKey()) {
		t.Errorf("owner after the rejoin is %s, want the new owner's", authorizedLine(got))
	}
}

// A rejoin under the same owner sends the laptop the revocations the runner
// already holds, and the runner still holds them after the join, though the
// laptop (here, a fresh laptop side with none) lacked them.
func TestInstallRejoinSendsTheRunnersRevocations(t *testing.T) {
	e := newInstallEnv(t)
	h := newJoinOwner(t)
	installJoined(t, e, h)

	// A revocation the runner took from the laptop after its first join.
	revoked := trusttest.Ed25519Signer(t).PublicKey()
	rev, err := trust.SignRevocation(h.owner, revoked)
	if err != nil {
		t.Fatal(err)
	}
	held := trust.NewRevocations(h.owner.PublicKey())
	if _, err := held.Merge([]trust.Revocation{rev}); err != nil {
		t.Fatal(err)
	}
	cfg := runner.Config{StateDir: e.state}
	if err := (runner.FileStore{Config: cfg}).SaveRevocations(held); err != nil {
		t.Fatal(err)
	}

	installJoined(t, e, h)
	if len(*h.runnerRevs) != 1 || !keysEqual((*h.runnerRevs)[0].Key, revoked) {
		t.Errorf("the runner sent the laptop %d revocations, want the one it held", len(*h.runnerRevs))
	}
	saved, err := trust.ParseRevocations(h.owner.PublicKey(), []byte(readFile(t, cfg.RevocationsFile())))
	if err != nil {
		t.Fatal(err)
	}
	if !saved.Has(revoked) {
		t.Errorf("after the rejoin the runner holds %d revocations, without the one it held before", saved.Len())
	}
}

// A join that fails keeps a joined runner's trust and says it starts again
// with it; a bundle the invite did not sign is refused.
func TestInstallJoinFailures(t *testing.T) {
	e := newInstallEnv(t)
	h := newJoinOwner(t)

	setInstallJoin(t, func(context.Context, join.Invite, join.RunnerParams, string, string, io.Writer, io.Writer) ([]byte, error) {
		return nil, join.ErrRefused
	})
	code, _, errs := e.join(t, h.inv, "--limactl", e.limactl, "--name", "mac")
	if code != 1 || !strings.Contains(errs, "refused") || !strings.Contains(errs, "not configured") {
		t.Errorf("a refused first join: exit %d, stderr %q; want 1, the refusal, and that the runner is not configured", code, errs)
	}
	if exists(e.path("trust.json")) || exists(e.plist()) {
		t.Error("a refused join left trust.json or the agent's plist")
	}

	installJoined(t, e, h)
	trustJSON, config := readFile(t, e.path("trust.json")), readFile(t, e.path("runner.json"))
	setInstallJoin(t, func(context.Context, join.Invite, join.RunnerParams, string, string, io.Writer, io.Writer) ([]byte, error) {
		return nil, join.ErrRefused
	})
	code, _, errs = e.join(t, h.inv)
	if code != 1 || !strings.Contains(errs, "nothing changed") {
		t.Errorf("a refused rejoin: exit %d, stderr %q; want 1 saying nothing changed", code, errs)
	}
	if readFile(t, e.path("trust.json")) != trustJSON || readFile(t, e.path("runner.json")) != config || !exists(e.plist()) {
		t.Error("a refused rejoin changed the runner's trust, config or agent")
	}

	other := newJoinOwner(t)
	setInstallJoin(t, func(_ context.Context, _ join.Invite, p join.RunnerParams, _, _ string, _, _ io.Writer) ([]byte, error) {
		return join.SignBundle(other.priv, join.TrustBundle{Role: trust.RoleRunner, Name: p.Name, HostKey: authorizedLine(p.HostKey.PublicKey()), Trust: runner.TrustFile{
			OwnerPublicKey: authorizedLine(other.owner.PublicKey()),
			Allowed:        []string{nodeKeyText(t)},
		}})
	})
	code, _, errs = e.join(t, h.inv)
	if code != 1 || !strings.Contains(errs, "trust bundle was refused") {
		t.Errorf("a bundle another invite signed: exit %d, stderr %q; want 1 saying the bundle was refused", code, errs)
	}
	if readFile(t, e.path("trust.json")) != trustJSON {
		t.Error("a refused bundle changed trust.json")
	}
}

// Every input, the invite included, is checked before anything is changed:
// a refusal leaves no state directory behind.
func TestInstallRefusesBadInputs(t *testing.T) {
	for name, tc := range map[string]struct {
		args  func(e installEnv) []string
		stdin string
		want  string
	}{
		"no limactl":       {args: func(e installEnv) []string { return nil }, want: "--limactl"},
		"relative limactl": {args: func(e installEnv) []string { return []string{"--limactl", "bin/limactl"} }, want: "absolute"},
		"missing limactl":  {args: func(e installEnv) []string { return []string{"--limactl", "/nonexistent/limactl"} }, want: "/nonexistent/limactl"},
		"tailnet peer": {args: func(e installEnv) []string {
			return []string{"--limactl", e.limactl, "--tailnet-peer", "100.64.0.9"}
		}, want: "-tailnet-peer"},
		"bad name":         {args: func(e installEnv) []string { return []string{"--limactl", e.limactl, "--name", "Mac_Book"} }, want: "Mac_Book"},
		"missing host key": {args: func(e installEnv) []string { return []string{"--limactl", e.limactl, "--host-key", "/nonexistent/k"} }, want: "/nonexistent/k"},
		"missing registries": {args: func(e installEnv) []string {
			return []string{"--limactl", e.limactl, "--registries", "/nonexistent/r"}
		}, want: "/nonexistent/r"},
		"bad registry": {args: func(e installEnv) []string {
			p := filepath.Join(e.home, "regs")
			if err := os.WriteFile(p, []byte("ghcr.io/owner\n"), 0o644); err != nil {
				panic(err)
			}
			return []string{"--limactl", e.limactl, "--registries", p}
		}, want: "regs: line 1 is not host[:port]"},
		"--join without an invite": {args: func(e installEnv) []string { return []string{"--limactl", e.limactl, "--join"} }, want: "no invite"},
		"--join with a bad invite": {args: func(e installEnv) []string { return []string{"--limactl", e.limactl, "--join"} }, stdin: "not an invite\n", want: "allmyram invite"},
		"an unknown flag": {args: func(e installEnv) []string {
			return []string{"--limactl", e.limactl, "--dist", "dist"}
		}, want: "dist"},
		"old git on the agent's PATH": {args: func(e installEnv) []string {
			fakeHostTool(t, e.tools, "git", "git version 2.39.5 (Apple Git-154)")
			return []string{"--limactl", e.limactl}
		}, want: "sudo xcode-select -s /Applications/Xcode.app/Contents/Developer"},
		"no git on the agent's PATH": {args: func(e installEnv) []string {
			if err := os.Remove(filepath.Join(e.tools, "git")); err != nil {
				panic(err)
			}
			return []string{"--limactl", e.limactl}
		}, want: "git: not found"},
		"old Lima": {args: func(e installEnv) []string {
			fakeHostTool(t, e.home, "limactl", "limactl version 2.2.1")
			return []string{"--limactl", e.limactl}
		}, want: "limactl 2.2.1"},
	} {
		t.Run(name, func(t *testing.T) {
			e := newInstallEnv(t)
			code, _, errs := runCmdIn(t, tc.stdin, append([]string{"install", "--no-launchd"}, tc.args(e)...)...)
			if code != 1 || !strings.Contains(errs, tc.want) {
				t.Errorf("exit %d, stderr %q; want 1 and a message naming %q", code, errs, tc.want)
			}
			if _, err := os.Stat(e.path()); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("the state directory was made: %v", err)
			}
		})
	}
}

// The install refuses a state directory the runner's VM could not use: Lima's
// sockets under <state>/lima must fit a unix socket path, so the state
// directory may be 63 bytes and not 64.
func TestInstallStateDirLength(t *testing.T) {
	for n, ok := range map[int]bool{63: true, 64: false} {
		e := newInstallEnv(t)
		// Pad HOME so that its state directory is n bytes long.
		pad := n - len(e.state) - 1
		if pad < 1 {
			t.Fatalf("scratch HOME %s is too long to pad to a %d-byte state directory", e.home, n)
		}
		home := filepath.Join(e.home, strings.Repeat("h", pad))
		if err := os.Mkdir(home, 0o700); err != nil {
			t.Fatal(err)
		}
		t.Setenv("HOME", home)
		state := filepath.Join(home, "Library", "Application Support", "allmyram")
		if len(state) != n {
			t.Fatalf("state directory %s is %d bytes, want %d", state, len(state), n)
		}
		// A state directory that fits gets the whole first install, which
		// exits 2 awaiting the join; one that does not is refused at once.
		code, _, errs := e.install(t, "--limactl", e.limactl, "--name", "mac")
		if ok && code != 2 {
			t.Errorf("%d-byte state directory: exit %d, stderr %q; want 2, installed and awaiting the join", n, code, errs)
		}
		if !ok && (code != 1 || !strings.Contains(errs, "too long")) {
			t.Errorf("%d-byte state directory: exit %d, stderr %q; want 1 saying it is too long", n, code, errs)
		}
	}
}

// --no-launchd is for tests; -h does not offer it.
func TestInstallHelpHidesTestFlag(t *testing.T) {
	code, _, errs := runCmd(t, "install", "-h")
	if code != 0 || !strings.Contains(errs, "-limactl") || !strings.Contains(errs, "-join") {
		t.Errorf("exit %d, help:\n%s", code, errs)
	}
	if strings.Contains(errs, "no-launchd") {
		t.Errorf("help offers no-launchd:\n%s", errs)
	}
}

// The agent's PATH is the one launchd gives an agent that sets none:
// _PATH_STDPATH in the SDK's <paths.h>. Writing it into the plist makes the
// install's check and the runner see the same PATH.
func TestLaunchAgentPATHIsLaunchdsDefault(t *testing.T) {
	if launchAgentPATH != "/usr/bin:/bin:/usr/sbin:/sbin" {
		t.Errorf("launchAgentPATH = %q", launchAgentPATH)
	}
}

// The install checks git on the agent's PATH, in the agent's environment:
// the installing shell's PATH and DEVELOPER_DIR, which pick another git, play
// no part.
func TestInstallChecksTheAgentsGitNotTheShells(t *testing.T) {
	e := newInstallEnv(t)
	shell := t.TempDir()
	fakeHostTool(t, shell, "git", "git version 2.54.0 (Apple Git-157)")
	t.Setenv("PATH", shell+":"+os.Getenv("PATH"))
	t.Setenv("DEVELOPER_DIR", "/Applications/Xcode.app/Contents/Developer")
	if err := os.WriteFile(filepath.Join(e.tools, "git"), []byte("#!/bin/sh\nif [ -n \"$DEVELOPER_DIR\" ]; then echo 'git version 2.54.0'; else echo 'git version 2.39.5 (Apple Git-154)'; fi\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	code, _, errs := e.install(t, "--limactl", e.limactl, "--name", "mac")
	if code != 1 || !strings.Contains(errs, "git 2.39.5 at "+filepath.Join(e.tools, "git")) {
		t.Errorf("exit %d, stderr %q; want 1 and the agent's git 2.39.5", code, errs)
	}
}

// A git whose version can't be read is a warning: the install goes on.
func TestInstallWarnsOnAnUnreadableGitVersion(t *testing.T) {
	e := newInstallEnv(t)
	fakeHostTool(t, e.tools, "git", "git, a build of our own")
	code, out, errs := e.install(t, "--limactl", e.limactl, "--name", "mac")
	if code != 2 {
		t.Fatalf("exit %d, want 2 (awaiting a join); stderr: %s", code, errs)
	}
	if !strings.Contains(out, "warning: git at ") || !strings.Contains(out, "a build of our own") {
		t.Errorf("output lacks the warning:\n%s", out)
	}
}

// The agent's plist is valid even for paths with XML's special characters,
// and keeps the runner alive and long enough to stop its VM.
func TestPlistRendersValid(t *testing.T) {
	plutil, err := exec.LookPath("plutil")
	if err != nil {
		t.Skip("plutil not found")
	}
	odd := `/Users/a&b <c> "d" 'e'/Library/Application Support/allmyram`
	b, err := renderLaunchAgent(launchAgent{
		Binary: odd + "/bin/allmyram", Config: odd + "/runner.json", StateDir: odd, Log: "/Users/a&b/Library/Logs/allmyram/runner.log",
		Path: "/usr/bin:/bin:/usr/sbin:/sbin",
	})
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "agent.plist")
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(plutil, "-lint", p).CombinedOutput(); err != nil {
		t.Fatalf("plutil -lint: %v: %s\n%s", err, out, b)
	}
	for keyPath, want := range map[string]string{
		"Label":                     "name.allmyram.runner",
		"ProgramArguments.0":        odd + "/bin/allmyram",
		"ProgramArguments.1":        "runner",
		"ProgramArguments.2":        "--config",
		"ProgramArguments.3":        odd + "/runner.json",
		"WorkingDirectory":          odd,
		"KeepAlive":                 "true",
		"RunAtLoad":                 "true",
		"ExitTimeOut":               "150",
		"StandardOutPath":           "/Users/a&b/Library/Logs/allmyram/runner.log",
		"StandardErrorPath":         "/Users/a&b/Library/Logs/allmyram/runner.log",
		"EnvironmentVariables.PATH": "/usr/bin:/bin:/usr/sbin:/sbin",
	} {
		out, err := exec.Command(plutil, "-extract", keyPath, "raw", "-o", "-", p).Output()
		if got := strings.TrimSpace(string(out)); err != nil || got != want {
			t.Errorf("%s = %q (%v), want %q", keyPath, got, err, want)
		}
	}
}

// runnerLog sends slog's default logger, which the runner logs through, to a
// file for the rest of the test.
func runnerLog(t *testing.T) (path string, f *os.File) {
	t.Helper()
	path = filepath.Join(t.TempDir(), "runner.log")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	prevOut, prevFlags := log.Writer(), log.Flags()
	log.SetOutput(f)
	log.SetFlags(log.LstdFlags)
	t.Cleanup(func() { log.SetOutput(prevOut); log.SetFlags(prevFlags); f.Close() })
	return path, f
}

func logSize(t *testing.T, path string) int64 {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return fi.Size()
}

// The install's wait reads the lines the runner itself writes (through
// logEgressReport and warmInBackground), so the two can't disagree.
func TestWaitForVerdict(t *testing.T) {
	loaded := func() bool { return true }
	const short, poll = 100 * time.Millisecond, 10 * time.Millisecond
	const noDownload = 0

	path, _ := runnerLog(t)
	// An earlier run's verdict, before this start.
	logEgressReport(slog.Default(), selfcheck.Report{Passed: true, RunID: "r-0000000000000001"})
	start := logSize(t, path)
	// A first failing check is not final: the backend rebuilds the VM and
	// checks again. A client's string, logged as a value, is no verdict.
	logEgressReport(slog.Default(), selfcheck.Report{Passed: false, RunID: "r-0000000000000002"})
	slog.Info("run submitted", "cmd", "x\negress self-check passed=true")
	slog.Info("run submitted", "cmd", "egress self-check passed=true")
	if v := waitForVerdict(path, start, loaded, short, noDownload, poll, io.Discard, false); v != verdictTimedOut {
		t.Fatalf("before the second check: %v, want %v\n%s", v, verdictTimedOut, readFile(t, path))
	}
	logEgressReport(slog.Default(), selfcheck.Report{Passed: true, RunID: "r-0000000000000003"})
	if v := waitForVerdict(path, start, loaded, short, noDownload, poll, io.Discard, false); v != verdictPassed {
		t.Errorf("after the second check passed: %v, want %v\n%s", v, verdictPassed, readFile(t, path))
	}

	// The failure line: Warm returned an error after the rebuild.
	start = logSize(t, path)
	warmInBackground(context.Background(), warmFunc(func(context.Context) error {
		return errors.New("egress self-check failed: proxy to localhost: expected 403, got 200")
	}), slog.Default())()
	if v := waitForVerdict(path, start, loaded, short, noDownload, poll, io.Discard, false); v != verdictFailed {
		t.Errorf("after the start-up failure: %v, want %v\n%s", v, verdictFailed, readFile(t, path))
	}

	// A runner that refuses to start over its host tools runs no check; its
	// refusal ends the wait.
	start = logSize(t, path)
	hostToolsDir(t, "git version 2.39.5 (Apple Git-154)")
	if err := checkHostTools(context.Background(), runner.Config{}, slog.Default(), 0); err == nil {
		t.Fatal("checkHostTools passed git 2.39.5")
	}
	if v := waitForVerdict(path, start, loaded, time.Minute, noDownload, poll, io.Discard, false); v != verdictToolsRefused {
		t.Errorf("after the refusal: %v, want %v\n%s", v, verdictToolsRefused, readFile(t, path))
	}

	// The agent going away ends the wait.
	start = logSize(t, path)
	began := time.Now()
	if v := waitForVerdict(path, start, func() bool { return false }, time.Minute, noDownload, poll, io.Discard, false); v != verdictAgentGone {
		t.Errorf("with the agent gone: %v, want %v", v, verdictAgentGone)
	}
	if time.Since(began) > 5*time.Second {
		t.Error("the wait outlasted the agent")
	}

	// No log yet is no verdict yet.
	if v := waitForVerdict(filepath.Join(t.TempDir(), "none.log"), 0, loaded, short, noDownload, poll, io.Discard, false); v != verdictTimedOut {
		t.Errorf("without a log: %v, want %v", v, verdictTimedOut)
	}
}

// The runner's first start downloads the VM image before its self-check, so
// the wait for the verdict does not run out while that is going on, and its
// own limit starts again once the image is ready.
func TestWaitForVerdictAllowsForImageDownload(t *testing.T) {
	loaded := func() bool { return true }
	const short, long, poll = 300 * time.Millisecond, 3 * time.Second, 10 * time.Millisecond

	path, _ := runnerLog(t)
	start := logSize(t, path)
	slog.Info(vmImageDownloadingMsg, "url", "https://example.invalid/image")
	go func() {
		time.Sleep(2 * short) // past the limit, with the download still going
		slog.Info(vmImageReadyMsg)
		time.Sleep(short / 3)
		logEgressReport(slog.Default(), selfcheck.Report{Passed: true, RunID: "r-0000000000000001"})
	}()
	var out syncBuffer
	if v := waitForVerdict(path, start, loaded, short, long, poll, &out, false); v != verdictPassed {
		t.Fatalf("with a slow download: %v, want %v\n%s", v, verdictPassed, readFile(t, path))
	}
	if !strings.Contains(out.String(), "downloading the VM image") {
		t.Errorf("the wait did not say it was waiting for the download: %q", out.String())
	}

	// The limit counts again from the image being ready.
	start = logSize(t, path)
	slog.Info(vmImageDownloadingMsg, "url", "x")
	slog.Info(vmImageReadyMsg)
	began := time.Now()
	if v := waitForVerdict(path, start, loaded, short, long, poll, io.Discard, false); v != verdictTimedOut {
		t.Errorf("image ready, no check: %v, want %v", v, verdictTimedOut)
	}
	if time.Since(began) < short {
		t.Error("the wait ended before its limit")
	}

	// A download that never finishes ends the wait at the download limit.
	start = logSize(t, path)
	slog.Info(vmImageDownloadingMsg, "url", "x")
	began = time.Now()
	if v := waitForVerdict(path, start, loaded, short, 3*short, poll, io.Discard, false); v != verdictTimedOut {
		t.Errorf("download never done: %v, want %v", v, verdictTimedOut)
	}
	if took := time.Since(began); took < 3*short || took > 4*short {
		t.Errorf("the wait took %v, want the download limit %v", took, 3*short)
	}
}

// The install prints marks from the lines the runner itself writes
// (logEgressReport): a bare mark per passing check, detail only for a
// failing one.
func TestPrintLogSummary(t *testing.T) {
	path, _ := runnerLog(t)
	start := logSize(t, path)
	logEgressReport(slog.Default(), selfcheck.Report{Passed: false, RunID: "r-0000000000000001", Checks: []selfcheck.Check{
		{Name: "direct TCP to host address canary", Expected: "blocked", Outcome: "blocked", Detail: "fe80::1 refused", OK: true},
		{Name: "direct TCP to LAN gateway", Expected: "blocked", Outcome: "connected", Detail: "192.168.1.1:80 connected"},
	}})
	var out strings.Builder
	printLogSummary(path, start, &out)
	want := "✓ direct TCP to host address canary\n✗ direct TCP to LAN gateway: expected blocked, got connected (192.168.1.1:80 connected)\n"
	if out.String() != want {
		t.Errorf("got\n%s\nwant\n%s", out.String(), want)
	}
}

func TestInstallTart(t *testing.T) {
	e := newInstallEnv(t)
	base := e.path("tart", "vms", "base")
	if err := os.MkdirAll(base, 0700); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	installJoined(t, e, newJoinOwner(t), "--tart", exe)
	check := func(want string) {
		t.Helper()
		if got := loadWrittenConfig(t, e.path("runner.json")).Tart; got != want {
			t.Fatalf("Tart = %q, want %q", got, want)
		}
	}
	check(exe)
	if code, _, errs := e.install(t); code != 0 || errs != "" {
		t.Fatalf("rerun: %d %s", code, errs)
	}
	check(exe)
	if err := os.Rename(base, base+".away"); err != nil {
		t.Fatal(err)
	}
	if code, _, errs := e.install(t); code != 1 || !strings.Contains(errs, base) {
		t.Fatalf("missing base: %d %s", code, errs)
	}
	check(exe)
	if code, _, errs := e.install(t, "--tart="); code != 0 || errs != "" {
		t.Fatalf("disable: %d %s", code, errs)
	}
	if code, _, errs := e.install(t); code != 0 || errs != "" {
		t.Fatalf("disabled rerun: %d %s", code, errs)
	}
	check("")
	if !exists(base + ".away") {
		t.Fatal("disable changed VM store")
	}
}

func TestInstallRejectsBadTartBeforeChanges(t *testing.T) {
	e := newInstallEnv(t)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	reject := func(value, want string) {
		t.Helper()
		code, _, errs := e.install(t, "--limactl", e.limactl, "--tart", value)
		if code != 1 || !strings.Contains(errs, want) {
			t.Fatalf("install --tart %q: %d %s", value, code, errs)
		}
		if exists(e.path("limactl")) || exists(e.path("tart-path")) || exists(e.plist()) {
			t.Fatal("bad Tart input changed runner")
		}
	}
	reject("tart", "absolute")
	reject(e.home, "executable")
	plain := filepath.Join(e.home, "not-executable")
	if err := os.WriteFile(plain, nil, 0600); err != nil {
		t.Fatal(err)
	}
	reject(plain, "executable")
	reject(e.path("missing"), "executable")
	home := e.path("tart")
	reject(exe, home)
	if err := os.MkdirAll(home, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(home, 0755); err != nil {
		t.Fatal(err)
	}
	reject(exe, "private")
	if err := os.Chmod(home, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(e.home, filepath.Join(home, "vms")); err != nil {
		t.Fatal(err)
	}
	reject(exe, filepath.Join(home, "vms"))
	if code, _, errs := e.install(t, "--role", "sink", "--tart", exe); code != 1 || !strings.Contains(errs, "runner's flag") {
		t.Fatalf("sink: %d %s", code, errs)
	}
}

func TestInstallMacOSOnly(t *testing.T) {
	e := newInstallEnv(t)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(e.path("tart", "vms", "base"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, flag := range []string{"--limactl=" + e.limactl, "--registries=x", "--role=sink"} {
		if code, _, errs := e.install(t, "--macos-only", "--tart", exe, flag); code != 1 || !strings.Contains(errs, "--macos-only") {
			t.Fatalf("%s: %d %s", flag, code, errs)
		}
	}
	if code, _, errs := e.install(t, "--macos-only"); code != 1 || !strings.Contains(errs, "--tart") {
		t.Fatalf("missing Tart: %d %s", code, errs)
	}
	if code, _, errs := e.install(t, "--name", "mac", "--macos-only", "--tart", exe); code != 2 || errs != "" {
		t.Fatalf("initial: %d %s", code, errs)
	}
	if exists(e.path("limactl")) {
		t.Fatal("native install wrote a Lima path")
	}
	h := newJoinOwner(t)
	joinOverPipe(t, h)
	if code, _, errs := e.join(t, h.inv); code != 0 || !strings.HasPrefix(errs, "fingerprint: ") || !strings.HasSuffix(errs, "check that the laptop shows the same fingerprint, and approve there\n") {
		t.Fatalf("join: %d %s", code, errs)
	}
	if code, _, errs := e.install(t); code != 0 || errs != "" {
		t.Fatalf("rerun: %d %s", code, errs)
	}
	cfg := loadWrittenConfig(t, e.path("runner.json"))
	if cfg.Backend != runner.BackendMacOS || cfg.Limactl != "" || cfg.Tart != exe {
		t.Fatalf("native config: %+v", cfg)
	}
	if code, _, errs := e.install(t, "--tart="); code != 1 || !strings.Contains(errs, "--tart") {
		t.Fatalf("disable only backend: %d %s", code, errs)
	}
	if code, _, errs := e.install(t, "--macos-only=false", "--limactl", e.limactl); code != 0 || errs != "" {
		t.Fatalf("switch to Lima: %d %s", code, errs)
	}
	if code, _, errs := e.install(t); code != 0 || errs != "" {
		t.Fatalf("Lima rerun: %d %s", code, errs)
	}
	cfg = loadWrittenConfig(t, e.path("runner.json"))
	if cfg.Backend != runner.BackendLima || cfg.Limactl != e.limactl || cfg.Tart != exe {
		t.Fatalf("dual config: %+v", cfg)
	}
}

func TestMacOSOnlyReadiness(t *testing.T) {
	path, _ := runnerLog(t)
	slog.Info(nativeReadyMsg)
	start := logSize(t, path)
	slog.Info(vmImageDownloadingMsg)
	logEgressReport(slog.Default(), selfcheck.Report{Passed: true})
	slog.Info("message", "arg", nativeReadyMsg)
	var out strings.Builder
	wait := func() verdict {
		return waitForVerdict(path, start, func() bool { return true }, 0, time.Second, time.Millisecond, &out, true)
	}
	if got := wait(); got != verdictTimedOut || out.Len() != 0 {
		t.Fatalf("before native ready: %v, %q", got, out.String())
	}
	slog.Info(nativeReadyMsg)
	if got := wait(); got != verdictPassed || out.Len() != 0 {
		t.Fatalf("ready: %v, %q", got, out.String())
	}
}
