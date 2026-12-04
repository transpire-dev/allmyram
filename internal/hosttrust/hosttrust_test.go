// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package hosttrust

import (
	"crypto/ed25519"
	"crypto/rand"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/tailscale/tailcat"
	"golang.org/x/crypto/ssh"
	"tailscale.com/types/key"

	"allmyram.org/internal/join"
	"allmyram.org/internal/runner"
	"allmyram.org/internal/trust"
	"allmyram.org/internal/trust/trusttest"
)

func testInvite(t *testing.T) (join.Invite, ed25519.PrivateKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ci := &tailcat.ConnInfo{
		ServerPublic:      tailcat.NodePublic{NodePublic: key.NewNode().Public()},
		ServerDiscoPublic: tailcat.DiscoPublic{DiscoPublic: key.NewDisco().Public()},
		PresharedKey:      tailcat.NewPresharedKey(),
		RegionID:          1,
	}
	return join.Invite{Addr: ci.Addr(), SignKey: pub}, priv
}

func line(k ssh.PublicKey) string {
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(k)))
}

// hostKey makes a host key in dir and returns its public half.
func hostKey(t *testing.T, dir string) ssh.PublicKey {
	t.Helper()
	path := filepath.Join(dir, "host")
	if err := GenerateHostKey(path); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path + ".pub")
	if err != nil {
		t.Fatal(err)
	}
	k, _, _, _, err := ssh.ParseAuthorizedKey(b)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// bundleFor signs a trust bundle in role for name and hk.
func bundleFor(t *testing.T, priv ed25519.PrivateKey, role trust.Role, name string, hk ssh.PublicKey, owner ssh.PublicKey) []byte {
	t.Helper()
	tf := runner.TrustFile{OwnerPublicKey: line(owner), EgressCheckTailnetPeer: "100.64.1.2"}
	nk, err := key.NewNode().Public().MarshalText()
	if err != nil {
		t.Fatal(err)
	}
	tf.Allowed = []string{string(nk)}
	if role == trust.RoleSink {
		tf.EgressCheckTailnetPeer = ""
	}
	b, err := join.SignBundle(priv, join.TrustBundle{Role: role, Name: name, HostKey: line(hk), Trust: tf})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func assertGroupMode(t *testing.T, path string, mode os.FileMode, gid int) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != mode {
		t.Errorf("%s has mode %04o, want %04o", path, info.Mode().Perm(), mode)
	}
	if got := int(info.Sys().(*syscall.Stat_t).Gid); got != gid {
		t.Errorf("%s has gid %d, want %d", path, got, gid)
	}
}

func TestWriteTrustModeAndContents(t *testing.T) {
	dir, etc := t.TempDir(), t.TempDir()
	hk := hostKey(t, dir)
	inv, priv := testInvite(t)
	owner := trusttest.Ed25519Signer(t).PublicKey()
	bundle := bundleFor(t, priv, trust.RoleRunner, "smaug", hk, owner)
	if err := WriteTrust(etc, "smaug", hk, inv, bundle, netip.MustParseAddr("100.70.0.9"), os.Getgid()); err != nil {
		t.Fatal(err)
	}
	assertGroupMode(t, filepath.Join(etc, TrustFileName), 0o640, os.Getgid())
	b, err := os.ReadFile(filepath.Join(etc, TrustFileName))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"100.70.0.9"`) || !strings.Contains(string(b), line(owner)) {
		t.Errorf("trust.json %s lacks the peer override or the owner", b)
	}
}

func TestWriteTrustRefusesWrongHostKey(t *testing.T) {
	dir, etc := t.TempDir(), t.TempDir()
	hk := hostKey(t, dir)
	other := hostKey(t, t.TempDir())
	inv, priv := testInvite(t)
	bundle := bundleFor(t, priv, trust.RoleRunner, "smaug", hk, trusttest.Ed25519Signer(t).PublicKey())
	if err := WriteTrust(etc, "smaug", other, inv, bundle, netip.Addr{}, -1); err == nil {
		t.Fatal("WriteTrust accepted a bundle for another host key")
	}
	if _, err := os.Stat(filepath.Join(etc, TrustFileName)); !os.IsNotExist(err) {
		t.Errorf("trust.json exists after a refusal (stat: %v)", err)
	}
}

func TestSetTailnetPeerKeepsTrust(t *testing.T) {
	dir, etc := t.TempDir(), t.TempDir()
	hk := hostKey(t, dir)
	inv, priv := testInvite(t)
	owner := trusttest.Ed25519Signer(t).PublicKey()
	bundle := bundleFor(t, priv, trust.RoleRunner, "smaug", hk, owner)
	if err := WriteTrust(etc, "smaug", hk, inv, bundle, netip.Addr{}, os.Getgid()); err != nil {
		t.Fatal(err)
	}
	before := readTrust(t, etc)
	if err := SetTailnetPeer(etc, netip.MustParseAddr("100.70.0.10"), os.Getgid()); err != nil {
		t.Fatal(err)
	}
	after := readTrust(t, etc)
	if after.EgressCheckTailnetPeer != "100.70.0.10" {
		t.Errorf("peer = %q, want 100.70.0.10", after.EgressCheckTailnetPeer)
	}
	if after.OwnerPublicKey != before.OwnerPublicKey || strings.Join(after.Allowed, ",") != strings.Join(before.Allowed, ",") {
		t.Errorf("trust changed: before %+v, after %+v", before, after)
	}
	assertGroupMode(t, filepath.Join(etc, TrustFileName), 0o640, os.Getgid())
}

func readTrust(t *testing.T, etc string) runner.TrustFile {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(etc, TrustFileName))
	if err != nil {
		t.Fatal(err)
	}
	tf, _, err := ParseMemberTrust(b, trust.RoleRunner)
	if err != nil {
		t.Fatal(err)
	}
	return tf
}

func TestSinkOwnerKey(t *testing.T) {
	hk := hostKey(t, t.TempDir())
	inv, priv := testInvite(t)
	owner := trusttest.Ed25519Signer(t).PublicKey()
	bundle := bundleFor(t, priv, trust.RoleSink, "collector", hk, owner)
	got, err := SinkOwnerKey(inv, bundle, "collector", hk)
	if err != nil {
		t.Fatal(err)
	}
	if line(got) != line(owner) {
		t.Errorf("owner key %s, want %s", line(got), line(owner))
	}
}

func TestSinkOwnerKeyRefusesRunnerBundle(t *testing.T) {
	hk := hostKey(t, t.TempDir())
	inv, priv := testInvite(t)
	bundle := bundleFor(t, priv, trust.RoleRunner, "collector", hk, trusttest.Ed25519Signer(t).PublicKey())
	if _, err := SinkOwnerKey(inv, bundle, "collector", hk); err == nil {
		t.Fatal("SinkOwnerKey accepted a runner's bundle")
	}
}

func TestCheckInvite(t *testing.T) {
	inv, _ := testInvite(t)
	if _, err := CheckInvite(strings.NewReader(inv.String() + "\n")); err != nil {
		t.Errorf("good invite: %v", err)
	}
	if _, err := CheckInvite(strings.NewReader("")); err == nil {
		t.Error("empty stdin accepted")
	}
	if _, err := CheckInvite(strings.NewReader(inv.String()[:20] + "\n")); err == nil {
		t.Error("truncated invite accepted")
	}
}

func TestGenerateHostKeyRefusesOverwrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "host")
	if err := GenerateHostKey(path); err != nil {
		t.Fatal(err)
	}
	assertGroupMode(t, path, 0o600, os.Getgid())
	if err := GenerateHostKey(path); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Errorf("second GenerateHostKey = %v, want refusal", err)
	}
}
