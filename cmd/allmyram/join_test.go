// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tailscale/tailcat"
	"golang.org/x/crypto/ssh"
	"tailscale.com/types/key"

	"allmyram.org/internal/join"
	"allmyram.org/internal/runner"
	"allmyram.org/internal/transport"
	"allmyram.org/internal/trust"
	"allmyram.org/internal/trust/trusttest"
)

// testAddr is a well-formed tailcat address nobody listens on.
func testAddr(t *testing.T) tailcat.Addr {
	t.Helper()
	ci := &tailcat.ConnInfo{
		ServerPublic:      tailcat.NodePublic{NodePublic: key.NewNode().Public()},
		ServerDiscoPublic: tailcat.DiscoPublic{DiscoPublic: key.NewDisco().Public()},
		PresharedKey:      tailcat.NewPresharedKey(),
		RegionID:          1,
	}
	return ci.Addr()
}

// newInvite is an invite with its signing key.
func newInvite(t *testing.T) (join.Invite, ed25519.PrivateKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return join.Invite{Addr: testAddr(t), SignKey: pub}, priv
}

// nodeKeyText is a fresh tailcat node key as trust.json holds it.
func nodeKeyText(t *testing.T) string {
	t.Helper()
	b, err := key.NewNode().Public().MarshalText()
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func authorizedLine(k ssh.PublicKey) string {
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(k)))
}

// newHostKey makes a runner host key with install-step host-key and returns
// the private key's path.
func newHostKey(t *testing.T, dir string) string {
	t.Helper()
	path := filepath.Join(dir, "host")
	mustRun(t, "install-step", "host-key", "--out", path)
	return path
}

// signedBundle writes a trust bundle for name and the host key at hostPubPath,
// signed with priv, and returns its path and the trust settings in it.
func signedBundle(t *testing.T, dir string, priv ed25519.PrivateKey, name, hostPubPath string) (string, runner.TrustFile) {
	t.Helper()
	tf := runner.TrustFile{
		OwnerPublicKey:         authorizedLine(trusttest.Ed25519Signer(t).PublicKey()),
		Allowed:                []string{nodeKeyText(t)},
		EgressCheckTailnetPeer: "100.64.1.2",
	}
	b, err := join.SignBundle(priv, join.TrustBundle{Role: trust.RoleRunner, Name: name, HostKey: authorizedLine(parsePub(t, hostPubPath)), Trust: tf})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "bundle")
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return path, tf
}

// loadTrustJSON reads trust.json in etc the way the runner does, through
// runner.LoadConfig.
func loadTrustJSON(t *testing.T, etc string) runner.Config {
	t.Helper()
	dir := t.TempDir()
	runnerJSON, err := json.Marshal(map[string]string{
		"name": "smaug", "state_dir": filepath.Join(dir, "state"), "repo_dir": filepath.Join(dir, "repos"),
		"staging_root": filepath.Join(dir, "stage"), "workspace_root": filepath.Join(dir, "ws"),
		"warden_socket": filepath.Join(dir, "warden.sock"), "trust_file": filepath.Join(etc, "trust.json"),
		"host_key": filepath.Join(dir, "host"),
	})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "runner.json")
	if err := os.WriteFile(path, runnerJSON, 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := runner.LoadConfig(path)
	if err != nil {
		t.Fatalf("runner.LoadConfig: %v", err)
	}
	return cfg
}

func assertMode(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != want {
		t.Errorf("%s has mode %04o, want %04o", path, info.Mode().Perm(), want)
	}
}

func assertMissing(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("%s exists (stat: %v), want none", path, err)
	}
}

func TestInstallStepCheckInvite(t *testing.T) {
	t.Chdir(t.TempDir())
	inv, _ := newInvite(t)
	code, out, errs := runCmdIn(t, inv.String()+"\n", "install-step", "check-invite")
	if code != 0 || out != "" || errs != "" {
		t.Errorf("good invite: code=%d stdout=%q stderr=%q, want 0 and silence", code, out, errs)
	}
	s := inv.String()
	truncated := s[:len(s)-10]
	code, out, errs = runCmdIn(t, truncated+"\n", "install-step", "check-invite")
	if code != 1 || out != "" || !strings.Contains(errs, "invite") {
		t.Errorf("truncated invite: code=%d stdout=%q stderr=%q, want 1 with a message", code, out, errs)
	}
	if strings.Contains(errs, truncated) {
		t.Errorf("the error repeats the invite: %q", errs)
	}
	code, _, errs = runCmdIn(t, "", "install-step", "check-invite")
	if code != 1 || !strings.Contains(errs, "invite") {
		t.Errorf("no invite: code=%d stderr=%q, want 1 with a message", code, errs)
	}
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Errorf("check-invite wrote %v", entries)
	}
}

func TestInstallStepHostKey(t *testing.T) {
	dir := t.TempDir()
	path := newHostKey(t, dir)
	assertMode(t, path, 0o600)
	assertMode(t, path+".pub", 0o644)
	signer, err := loadHostKey(path)
	if err != nil {
		t.Fatal(err)
	}
	if signer.PublicKey().Type() != ssh.KeyAlgoED25519 {
		t.Errorf("host key type %s, want ed25519", signer.PublicKey().Type())
	}
	if string(signer.PublicKey().Marshal()) != string(parsePub(t, path+".pub").Marshal()) {
		t.Error("host.pub is not the public half of host")
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	code, _, errs := runCmd(t, "install-step", "host-key", "--out", path)
	if code != 1 || !strings.Contains(errs, "already exists") {
		t.Errorf("second host-key: code=%d stderr=%q, want 1 refusing to overwrite", code, errs)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Error("the host key was overwritten")
	}
}

func TestInstallStepHostKeyLeavesNothingWhenSecondWriteFails(t *testing.T) {
	out := filepath.Join(t.TempDir(), "host")
	if err := os.Mkdir(out, 0o755); err != nil {
		t.Fatal(err)
	}
	if code, _, _ := runCmd(t, "install-step", "host-key", "--out", out); code != 1 {
		t.Fatalf("code = %d, want 1", code)
	}
	assertMissing(t, out+".pub")
	if err := os.Remove(out); err != nil {
		t.Fatal(err)
	}
	mustRun(t, "install-step", "host-key", "--out", out)
}

func TestInstallStepWriteTrust(t *testing.T) {
	dir, etc := t.TempDir(), t.TempDir()
	host := newHostKey(t, dir)
	inv, priv := newInvite(t)
	bundle, tf := signedBundle(t, dir, priv, "smaug", host+".pub")
	code, out, errs := runCmdIn(t, inv.String()+"\n", "install-step", "write-trust",
		"--etc", etc, "--name", "smaug", "--host-key", host+".pub", "--bundle", bundle)
	if code != 0 {
		t.Fatalf("write-trust: code=%d stdout=%q stderr=%q", code, out, errs)
	}
	assertMode(t, filepath.Join(etc, "trust.json"), 0o640)
	cfg := loadTrustJSON(t, etc)
	if authorizedLine(cfg.Owner) != tf.OwnerPublicKey {
		t.Errorf("owner = %s, want %s", authorizedLine(cfg.Owner), tf.OwnerPublicKey)
	}
	if len(cfg.Allowed) != 1 || cfg.Allowed[0] != tf.Allowed[0] || cfg.EgressCheckTailnetPeer != tf.EgressCheckTailnetPeer {
		t.Errorf("allowed %v, peer %q; want %v, %q", cfg.Allowed, cfg.EgressCheckTailnetPeer, tf.Allowed, tf.EgressCheckTailnetPeer)
	}
}

func TestInstallStepWriteTrustForged(t *testing.T) {
	dir, etc := t.TempDir(), t.TempDir()
	host := newHostKey(t, dir)
	inv, _ := newInvite(t)
	_, otherPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	bundle, _ := signedBundle(t, dir, otherPriv, "smaug", host+".pub")
	code, _, errs := runCmdIn(t, inv.String()+"\n", "install-step", "write-trust",
		"--etc", etc, "--name", "smaug", "--host-key", host+".pub", "--bundle", bundle)
	if code != 1 || errs == "" {
		t.Errorf("forged bundle: code=%d stderr=%q, want 1 with a message", code, errs)
	}
	assertMissing(t, filepath.Join(etc, "trust.json"))

	// A genuine bundle for another runner is refused too.
	inv, priv := newInvite(t)
	bundle, _ = signedBundle(t, dir, priv, "smaug", host+".pub")
	code, _, errs = runCmdIn(t, inv.String()+"\n", "install-step", "write-trust",
		"--etc", etc, "--name", "balrog", "--host-key", host+".pub", "--bundle", bundle)
	if code != 1 || errs == "" {
		t.Errorf("bundle for another name: code=%d stderr=%q, want 1 with a message", code, errs)
	}
	assertMissing(t, filepath.Join(etc, "trust.json"))
}

func TestInstallStepTailnetPeerOverride(t *testing.T) {
	dir, etc := t.TempDir(), t.TempDir()
	host := newHostKey(t, dir)
	inv, priv := newInvite(t)
	bundle, tf := signedBundle(t, dir, priv, "smaug", host+".pub")
	code, _, errs := runCmdIn(t, inv.String()+"\n", "install-step", "write-trust",
		"--etc", etc, "--name", "smaug", "--host-key", host+".pub", "--bundle", bundle, "--tailnet-peer", "100.70.0.9")
	if code != 0 {
		t.Fatalf("write-trust --tailnet-peer: code=%d stderr=%q", code, errs)
	}
	if got := loadTrustJSON(t, etc).EgressCheckTailnetPeer; got != "100.70.0.9" {
		t.Errorf("peer after write-trust --tailnet-peer = %q, want 100.70.0.9", got)
	}

	mustRun(t, "install-step", "set-tailnet-peer", "--etc", etc, "100.70.0.10")
	assertMode(t, filepath.Join(etc, "trust.json"), 0o640)
	cfg := loadTrustJSON(t, etc)
	if cfg.EgressCheckTailnetPeer != "100.70.0.10" {
		t.Errorf("peer after set-tailnet-peer = %q, want 100.70.0.10", cfg.EgressCheckTailnetPeer)
	}
	if authorizedLine(cfg.Owner) != tf.OwnerPublicKey || len(cfg.Allowed) != 1 || cfg.Allowed[0] != tf.Allowed[0] {
		t.Errorf("set-tailnet-peer changed the owner or allowed keys: %s %v", authorizedLine(cfg.Owner), cfg.Allowed)
	}

	for _, args := range [][]string{
		{"install-step", "set-tailnet-peer", "--etc", etc, "not-an-ip"},
		{"install-step", "set-tailnet-peer", "--etc", etc},
		{"install-step", "write-trust", "--etc", etc, "--name", "smaug", "--host-key", host + ".pub", "--bundle", bundle, "--tailnet-peer", "nope"},
	} {
		if code, _, errs := runCmdIn(t, inv.String()+"\n", args...); code != 2 {
			t.Errorf("%v: code=%d stderr=%q, want a usage error", args, code, errs)
		}
	}
	if got := loadTrustJSON(t, etc).EgressCheckTailnetPeer; got != "100.70.0.10" {
		t.Errorf("a refused peer changed trust.json: %q", got)
	}
	if code, _, errs := runCmd(t, "install-step", "set-tailnet-peer", "--etc", t.TempDir(), "100.70.0.11"); code != 1 || !strings.Contains(errs, "trust.json") {
		t.Errorf("set-tailnet-peer without trust.json: code=%d stderr=%q, want 1 naming trust.json", code, errs)
	}
}

func TestInstallStepUsage(t *testing.T) {
	for _, args := range [][]string{{"install-step"}, {"install-step", "bogus"}} {
		code, _, errs := runCmd(t, args...)
		if code != 2 || !strings.Contains(errs, "install.sh") {
			t.Errorf("%v: code=%d stderr=%q, want 2 saying it is for install.sh", args, code, errs)
		}
	}
	for _, sub := range []string{"check-invite", "host-key", "write-trust", "set-tailnet-peer"} {
		code, _, errs := runCmd(t, "install-step", sub, "-h")
		if code != 0 || !strings.Contains(errs, "install.sh") {
			t.Errorf("install-step %s -h: code=%d stderr=%q", sub, code, errs)
		}
	}
}

// laptopSide runs the laptop's side of a join over conn, approving it, with
// the owner key owner and laptop revocations revs.
type laptopSide struct {
	// role is the invite's role; empty is a runner's.
	role       trust.Role
	inv        join.Invite
	priv       ed25519.PrivateKey
	owner      ssh.Signer
	revs       *trust.Revocations
	runnerRevs []trust.Revocation
	// onCommit, when set, runs as the laptop records the runner.
	onCommit func()
	pending  join.Pending
	err      error
}

func (l *laptopSide) run(t *testing.T, ctx context.Context, conn net.Conn, runnerNode key.NodePublic) {
	day, _, err := trust.NewDayKey(l.owner, time.Now())
	if err != nil {
		l.err = err
		return
	}
	hello := join.LaptopHello{
		Role:        l.role,
		Owner:       l.owner.PublicKey(),
		ClientKey:   trusttest.Ed25519Signer(t).PublicKey(),
		Revocations: l.revs,
		NodeKey:     key.NewNode().Public(),
		TailnetPeer: netip.MustParseAddr("100.64.1.2"),
	}
	l.pending, l.err = join.RunLaptop(ctx, conn, transport.NodeAddr(runnerNode), l.inv, l.priv, hello, join.LaptopHooks{
		IsReplacement: func(string, ssh.PublicKey, tailcat.Addr) bool { return false },
		Approve:       func(context.Context, join.Pending) (bool, error) { return true, nil },
		Finish: func(_ context.Context, p join.Pending, runnerRevs []trust.Revocation) (*ssh.Certificate, *trust.Revocations, error) {
			l.runnerRevs = runnerRevs
			cert, err := day.SignHost(p.HostKey, p.Name, p.Role, time.Now())
			if err != nil {
				return nil, nil, err
			}
			revs := trust.NewRevocations(l.owner.PublicKey())
			if _, err := revs.Merge(append(l.revs.List(), runnerRevs...)); err != nil {
				return nil, nil, err
			}
			return cert, revs, nil
		},
		Commit: func(join.Pending) error {
			if l.onCommit != nil {
				l.onCommit()
			}
			return nil
		},
	})
}

// The runner's side of `allmyram join` saves the owner-signed items in the
// state directory, shows the fingerprint, and returns a bundle that the
// root-side install-step accepts with the invite.
func TestJoinSavesStateAndBundle(t *testing.T) {
	dir := t.TempDir()
	stateDir := filepath.Join(dir, "state")
	if err := os.Mkdir(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	host := newHostKey(t, dir)
	hostKey, err := loadHostKey(host)
	if err != nil {
		t.Fatal(err)
	}
	inv, priv := newInvite(t)
	owner := trusttest.Ed25519Signer(t)
	laptopRevs := trust.NewRevocations(owner.PublicKey())
	rev, err := trust.SignRevocation(owner, trusttest.Ed25519Signer(t).PublicKey())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := laptopRevs.Merge([]trust.Revocation{rev}); err != nil {
		t.Fatal(err)
	}
	laptop := &laptopSide{inv: inv, priv: priv, owner: owner, revs: laptopRevs}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	laptopConn, runnerConn := net.Pipe()
	runnerNode := key.NewNode().Public()
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer laptopConn.Close()
		laptop.run(t, ctx, laptopConn, runnerNode)
	}()
	var stderr strings.Builder
	bundle, err := joinOver(ctx, runnerConn, inv, join.RunnerParams{
		Name: "smaug", HostKey: hostKey, Address: testAddr(t), NodeKey: runnerNode,
	}, stateDir, &stderr)
	runnerConn.Close()
	<-done
	if err != nil || laptop.err != nil {
		t.Fatalf("join: runner %v, laptop %v", err, laptop.err)
	}
	if !strings.Contains(stderr.String(), laptop.pending.Fingerprint) {
		t.Errorf("stderr %q does not show the fingerprint %s", stderr.String(), laptop.pending.Fingerprint)
	}

	cfg := runner.Config{StateDir: stateDir, Owner: owner.PublicKey()}
	for _, f := range []string{cfg.HostCertFile(), cfg.RevocationsFile()} {
		assertMode(t, f, 0o600)
	}
	cert, revs, err := runner.LoadTrustState(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := trust.CheckHostCert(owner.PublicKey(), cert, time.Now(), trust.HostCheck{Name: "smaug", HostKey: hostKey.PublicKey(), Role: trust.RoleRunner}); err != nil {
		t.Errorf("saved host certificate: %v", err)
	}
	if revs.Len() != 1 {
		t.Errorf("saved %d revocations, want the laptop's 1", revs.Len())
	}

	bundlePath := filepath.Join(dir, "bundle")
	if err := os.WriteFile(bundlePath, bundle, 0o600); err != nil {
		t.Fatal(err)
	}
	etc := t.TempDir()
	code, _, errs := runCmdIn(t, inv.String()+"\n", "install-step", "write-trust",
		"--etc", etc, "--name", "smaug", "--host-key", host+".pub", "--bundle", bundlePath)
	if code != 0 {
		t.Fatalf("write-trust of the join's bundle: code=%d stderr=%q", code, errs)
	}
	if got := loadTrustJSON(t, etc).Owner; !keysEqual(got, owner.PublicKey()) {
		t.Errorf("trust.json owner = %s, want the laptop's", authorizedLine(got))
	}
}

func keysEqual(a, b ssh.PublicKey) bool {
	return a != nil && b != nil && string(a.Marshal()) == string(b.Marshal())
}

// A rejoin reads the owner the runner trusts from trust.json and its
// revocations from the state directory; a first join has neither.
func TestPreviousTrust(t *testing.T) {
	dir := t.TempDir()
	trustPath, stateDir := filepath.Join(dir, "trust.json"), filepath.Join(dir, "state")
	if err := os.Mkdir(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	owner, revs, err := previousTrust(trustPath, stateDir, trust.RoleRunner, io.Discard)
	if owner != nil || revs != nil || err != nil {
		t.Fatalf("first join: previousTrust = %v, %v, %v; want nothing", owner, revs, err)
	}

	ownerKey := trusttest.Ed25519Signer(t)
	tf, err := json.Marshal(runner.TrustFile{
		OwnerPublicKey: authorizedLine(ownerKey.PublicKey()), Allowed: []string{nodeKeyText(t)}, EgressCheckTailnetPeer: "100.64.1.2",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(trustPath, tf, 0o640); err != nil {
		t.Fatal(err)
	}
	owner, revs, err = previousTrust(trustPath, stateDir, trust.RoleRunner, io.Discard)
	if err != nil || !keysEqual(owner, ownerKey.PublicKey()) || revs == nil || revs.Len() != 0 {
		t.Fatalf("trust.json without revocations: previousTrust = %v, %v, %v; want the owner and an empty set", owner, revs, err)
	}

	held := trust.NewRevocations(ownerKey.PublicKey())
	rev, err := trust.SignRevocation(ownerKey, trusttest.Ed25519Signer(t).PublicKey())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := held.Merge([]trust.Revocation{rev}); err != nil {
		t.Fatal(err)
	}
	cfg := runner.Config{StateDir: stateDir}
	if err := (runner.FileStore{Config: cfg}).SaveRevocations(held); err != nil {
		t.Fatal(err)
	}
	owner, revs, err = previousTrust(trustPath, stateDir, trust.RoleRunner, io.Discard)
	if err != nil || !keysEqual(owner, ownerKey.PublicKey()) || revs.Len() != 1 {
		t.Fatalf("rejoin: previousTrust = %v, %v, %v; want the owner and 1 revocation", owner, revs, err)
	}

	if err := os.WriteFile(cfg.RevocationsFile(), []byte("garbage"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, _, err = previousTrust(trustPath, stateDir, trust.RoleRunner, io.Discard)
	if err == nil || !strings.Contains(err.Error(), cfg.RevocationsFile()) || !strings.Contains(err.Error(), "move it aside and rerun `sudo bash install.sh --join`") {
		t.Errorf("corrupt revocations: previousTrust error = %v, want one naming %s and the way forward", err, cfg.RevocationsFile())
	}

	// trust.json is read as strictly as set-tailnet-peer reads it.
	var fields map[string]any
	if err := json.Unmarshal(tf, &fields); err != nil {
		t.Fatal(err)
	}
	fields["ca_public_key"] = "left over"
	extra, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(trustPath, extra, 0o640); err != nil {
		t.Fatal(err)
	}
	_, _, err = previousTrust(trustPath, stateDir, trust.RoleRunner, io.Discard)
	if err == nil || !strings.Contains(err.Error(), trustPath) || !strings.Contains(err.Error(), "move it aside and rerun `sudo bash install.sh --join`") {
		t.Errorf("trust.json with an unknown field: previousTrust error = %v, want one naming %s and the way forward", err, trustPath)
	}
}

// When the laptop's acknowledgement never comes, join keeps what it saved
// but fails, saying the laptop did not confirm and how to finish, and
// writes no bundle; the laptop reports the lost acknowledgement.
func TestJoinUnconfirmed(t *testing.T) {
	dir := t.TempDir()
	host := newHostKey(t, dir)
	hostKey, err := loadHostKey(host)
	if err != nil {
		t.Fatal(err)
	}
	inv, priv := newInvite(t)
	owner := trusttest.Ed25519Signer(t)
	laptop := &laptopSide{inv: inv, priv: priv, owner: owner, revs: trust.NewRevocations(owner.PublicKey())}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	laptopConn, runnerConn := net.Pipe()
	laptop.onCommit = func() { laptopConn.Close() }
	runnerNode := key.NewNode().Public()
	done := make(chan struct{})
	go func() {
		defer close(done)
		laptop.run(t, ctx, laptopConn, runnerNode)
	}()
	bundle, err := joinOver(ctx, runnerConn, inv, join.RunnerParams{
		Name: "smaug", HostKey: hostKey, Address: testAddr(t), NodeKey: runnerNode,
	}, dir, &strings.Builder{})
	runnerConn.Close()
	<-done
	if !errors.Is(laptop.err, join.ErrAckLost) || laptop.pending.Name != "smaug" {
		t.Errorf("laptop: %q, %v; want smaug with join.ErrAckLost", laptop.pending.Name, laptop.err)
	}
	if err == nil || bundle != nil {
		t.Fatalf("joinOver = %d bytes, %v; want no bundle and an error", len(bundle), err)
	}
	for _, want := range []string{"saved the host certificate", "laptop did not confirm", "run `allmyram invite` and `install.sh --join` again"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("joinOver error %q lacks %q", err, want)
		}
	}
	cfg := runner.Config{StateDir: dir, Owner: owner.PublicKey()}
	if _, _, err := runner.LoadTrustState(cfg); err != nil {
		t.Errorf("the saved state does not load: %v", err)
	}
}

// The join passes what the runner trusts already to the laptop, which gets
// the runner's revocations under the same owner.
func TestJoinSendsPreviousRevocations(t *testing.T) {
	dir := t.TempDir()
	host := newHostKey(t, dir)
	hostKey, err := loadHostKey(host)
	if err != nil {
		t.Fatal(err)
	}
	inv, priv := newInvite(t)
	owner := trusttest.Ed25519Signer(t)
	held := trust.NewRevocations(owner.PublicKey())
	rev, err := trust.SignRevocation(owner, trusttest.Ed25519Signer(t).PublicKey())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := held.Merge([]trust.Revocation{rev}); err != nil {
		t.Fatal(err)
	}
	laptop := &laptopSide{inv: inv, priv: priv, owner: owner, revs: trust.NewRevocations(owner.PublicKey())}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	laptopConn, runnerConn := net.Pipe()
	runnerNode := key.NewNode().Public()
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer laptopConn.Close()
		laptop.run(t, ctx, laptopConn, runnerNode)
	}()
	_, err = joinOver(ctx, runnerConn, inv, join.RunnerParams{
		Name: "smaug", HostKey: hostKey, Address: testAddr(t), NodeKey: runnerNode,
		Owner: owner.PublicKey(), Revocations: held,
	}, dir, &strings.Builder{})
	runnerConn.Close()
	<-done
	if err != nil || laptop.err != nil {
		t.Fatalf("join: runner %v, laptop %v", err, laptop.err)
	}
	if len(laptop.runnerRevs) != 1 {
		t.Errorf("the laptop got %d of the runner's revocations, want 1", len(laptop.runnerRevs))
	}
}

func TestJoinUsage(t *testing.T) {
	code, _, errs := runCmd(t, "join", "-h")
	for _, want := range []string{"usage: allmyram join", "Use ", "-name", "-host-key", "-state-dir", "stdin"} {
		if code != 0 || !strings.Contains(errs, want) {
			t.Errorf("join -h: code=%d, stderr lacks %q: %q", code, want, errs)
		}
	}
	code, _, errs = runCmd(t, "join", "--name", "smaug")
	if code != 2 || !strings.Contains(errs, "--host-key is required") {
		t.Errorf("join without --host-key: code=%d stderr=%q", code, errs)
	}
	dir := t.TempDir()
	host := newHostKey(t, dir)
	code, _, errs = runCmdIn(t, "not an invite\n", "join", "--name", "smaug", "--host-key", host, "--state-dir", dir)
	if code != 1 || !strings.Contains(errs, "invite") {
		t.Errorf("join with a bad invite: code=%d stderr=%q, want 1 about the invite", code, errs)
	}
	assertMissing(t, filepath.Join(dir, "tailcat-key.json"))
}

// writeOwnerState leaves dir as a join under owner A followed by a failed
// rejoin under owner B: trust.json names A, state/revocations holds B's
// revocation of one key. It returns the trust file and state directory.
func writeOwnerState(t *testing.T, dir string, a, b ssh.Signer) (string, string) {
	t.Helper()
	trustPath, stateDir := filepath.Join(dir, "trust.json"), filepath.Join(dir, "state")
	if err := os.Mkdir(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	tf, err := json.Marshal(runner.TrustFile{
		OwnerPublicKey: authorizedLine(a.PublicKey()), Allowed: []string{nodeKeyText(t)}, EgressCheckTailnetPeer: "100.64.1.2",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(trustPath, tf, 0o640); err != nil {
		t.Fatal(err)
	}
	revs := trust.NewRevocations(b.PublicKey())
	rev, err := trust.SignRevocation(b, trusttest.Ed25519Signer(t).PublicKey())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := revs.Merge([]trust.Revocation{rev}); err != nil {
		t.Fatal(err)
	}
	if err := (runner.FileStore{Config: runner.Config{StateDir: stateDir}}).SaveRevocations(revs); err != nil {
		t.Fatal(err)
	}
	return trustPath, stateDir
}

// Revocations signed by another owner than trust.json names are set aside
// with a note, not an error.
func TestPreviousTrustSetsAsideAnotherOwnersRevocations(t *testing.T) {
	a, b := trusttest.Ed25519Signer(t), trusttest.Ed25519Signer(t)
	trustPath, stateDir := writeOwnerState(t, t.TempDir(), a, b)
	var stderr strings.Builder
	owner, revs, err := previousTrust(trustPath, stateDir, trust.RoleRunner, &stderr)
	if err != nil || !keysEqual(owner, a.PublicKey()) || revs == nil || revs.Len() != 0 || !keysEqual(revs.Owner(), a.PublicKey()) {
		t.Fatalf("previousTrust = %v, %v, %v; want owner A and an empty set under A", owner, revs, err)
	}
	revsFile := runner.Config{StateDir: stateDir}.RevocationsFile()
	if want := "set aside the revocations in " + revsFile + ": they belong to another owner key"; !strings.Contains(stderr.String(), want) {
		t.Errorf("stderr %q lacks %q", stderr.String(), want)
	}
	if n := strings.Count(stderr.String(), "\n"); n != 1 {
		t.Errorf("stderr has %d lines, want 1: %q", n, stderr.String())
	}
}

// After a rejoin under owner B failed past saving, the next rejoin under B
// succeeds and leaves B's revocations in the state directory.
func TestRejoinAfterFailedJoinUnderNewOwner(t *testing.T) {
	dir := t.TempDir()
	a, b := trusttest.Ed25519Signer(t), trusttest.Ed25519Signer(t)
	trustPath, stateDir := writeOwnerState(t, dir, a, b)
	host := newHostKey(t, dir)
	hostKey, err := loadHostKey(host)
	if err != nil {
		t.Fatal(err)
	}
	prevOwner, prevRevs, err := previousTrust(trustPath, stateDir, trust.RoleRunner, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	laptopRevs, err := trust.ParseRevocations(b.PublicKey(), mustReadFile(t, runner.Config{StateDir: stateDir}.RevocationsFile()))
	if err != nil {
		t.Fatal(err)
	}
	inv, priv := newInvite(t)
	laptop := &laptopSide{inv: inv, priv: priv, owner: b, revs: laptopRevs}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	laptopConn, runnerConn := net.Pipe()
	runnerNode := key.NewNode().Public()
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer laptopConn.Close()
		laptop.run(t, ctx, laptopConn, runnerNode)
	}()
	bundle, err := joinOver(ctx, runnerConn, inv, join.RunnerParams{
		Name: "smaug", HostKey: hostKey, Address: testAddr(t), NodeKey: runnerNode,
		Owner: prevOwner, Revocations: prevRevs,
	}, stateDir, &strings.Builder{})
	runnerConn.Close()
	<-done
	if err != nil || laptop.err != nil || len(bundle) == 0 {
		t.Fatalf("rejoin: runner %v, laptop %v, bundle %d bytes", err, laptop.err, len(bundle))
	}
	_, revs, err := runner.LoadTrustState(runner.Config{StateDir: stateDir, Owner: b.PublicKey()})
	if err != nil || revs.Len() != 1 {
		t.Errorf("state after the rejoin: %v revocations under B, err %v; want 1", revs, err)
	}
}

func mustReadFile(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// rejoinWithSinkState joins a runner whose state directory holds a sink
// record signed by prev and a telemetry backlog, under the laptop owner
// next, and returns the state directory.
func rejoinWithSinkState(t *testing.T, prev, next ssh.Signer) string {
	t.Helper()
	dir := t.TempDir()
	stateDir := filepath.Join(dir, "state")
	if err := os.Mkdir(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := runner.Config{StateDir: stateDir}
	rec, err := trust.SignSinkRecord(prev, time.Now(), key.NewNode().Public())
	if err != nil {
		t.Fatal(err)
	}
	if err := (runner.FileStore{Config: cfg}).SaveSinkRecord(rec); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(stateDir, "telemetry"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stateDir, "telemetry", "spill.0"), []byte("backlog"), 0o600); err != nil {
		t.Fatal(err)
	}
	host := newHostKey(t, dir)
	hostKey, err := loadHostKey(host)
	if err != nil {
		t.Fatal(err)
	}
	inv, priv := newInvite(t)
	laptop := &laptopSide{inv: inv, priv: priv, owner: next, revs: trust.NewRevocations(next.PublicKey())}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	laptopConn, runnerConn := net.Pipe()
	runnerNode := key.NewNode().Public()
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer laptopConn.Close()
		laptop.run(t, ctx, laptopConn, runnerNode)
	}()
	_, err = joinOver(ctx, runnerConn, inv, join.RunnerParams{
		Name: "smaug", HostKey: hostKey, Address: testAddr(t), NodeKey: runnerNode,
		Owner: prev.PublicKey(), Revocations: trust.NewRevocations(prev.PublicKey()),
	}, stateDir, &strings.Builder{})
	runnerConn.Close()
	<-done
	if err != nil || laptop.err != nil {
		t.Fatalf("rejoin: runner %v, laptop %v", err, laptop.err)
	}
	return stateDir
}

// A runner rejoined under a new owner drops the old owner's sink record,
// which would not verify under the new one, and the telemetry kept for the
// old owner's sink, which must never reach the new owner's.
func TestRejoinUnderNewOwnerDropsSinkRecordAndTelemetry(t *testing.T) {
	stateDir := rejoinWithSinkState(t, trusttest.Ed25519Signer(t), trusttest.Ed25519Signer(t))
	assertMissing(t, runner.Config{StateDir: stateDir}.SinkRecordFile())
	assertMissing(t, filepath.Join(stateDir, "telemetry"))
}

// A rejoin under the same owner keeps the sink record and the telemetry.
func TestRejoinUnderSameOwnerKeepsSinkRecordAndTelemetry(t *testing.T) {
	owner := trusttest.Ed25519Signer(t)
	stateDir := rejoinWithSinkState(t, owner, owner)
	for _, f := range []string{runner.Config{StateDir: stateDir}.SinkRecordFile(), filepath.Join(stateDir, "telemetry", "spill.0")} {
		if _, err := os.Stat(f); err != nil {
			t.Errorf("after a rejoin under the same owner: %v", err)
		}
	}
}
