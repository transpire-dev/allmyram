// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package hosttrust

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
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
	tf := runner.TrustFile{OwnerPublicKey: line(owner)}
	nk, err := key.NewNode().Public().MarshalText()
	if err != nil {
		t.Fatal(err)
	}
	tf.Allowed = []string{string(nk)}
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
	if err := WriteTrust(etc, "smaug", hk, inv, bundle, os.Getgid()); err != nil {
		t.Fatal(err)
	}
	assertGroupMode(t, filepath.Join(etc, TrustFileName), 0o640, os.Getgid())
	b, err := os.ReadFile(filepath.Join(etc, TrustFileName))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), line(owner)) {
		t.Errorf("trust.json %s lacks the owner", b)
	}
}

func TestWriteTrustRefusesWrongHostKey(t *testing.T) {
	dir, etc := t.TempDir(), t.TempDir()
	hk := hostKey(t, dir)
	other := hostKey(t, t.TempDir())
	inv, priv := testInvite(t)
	bundle := bundleFor(t, priv, trust.RoleRunner, "smaug", hk, trusttest.Ed25519Signer(t).PublicKey())
	if err := WriteTrust(etc, "smaug", other, inv, bundle, -1); err == nil {
		t.Fatal("WriteTrust accepted a bundle for another host key")
	}
	if _, err := os.Stat(filepath.Join(etc, TrustFileName)); !os.IsNotExist(err) {
		t.Errorf("trust.json exists after a refusal (stat: %v)", err)
	}
}

// A trust.json written by an earlier install has egress_check_tailnet_peer.
// ParseMemberTrust still reads it, and drops the field.
func TestParseMemberTrustIgnoresOldTailnetPeer(t *testing.T) {
	owner := trusttest.Ed25519Signer(t).PublicKey()
	nk, err := key.NewNode().Public().MarshalText()
	if err != nil {
		t.Fatal(err)
	}
	old, err := json.Marshal(map[string]any{
		"owner_public_key":          line(owner),
		"allowed":                   []string{string(nk)},
		"egress_check_tailnet_peer": "100.64.1.2",
	})
	if err != nil {
		t.Fatal(err)
	}
	tf, got, err := ParseMemberTrust(old)
	if err != nil {
		t.Fatalf("ParseMemberTrust of an old trust.json: %v", err)
	}
	if !bytes.Equal(got.Marshal(), owner.Marshal()) || len(tf.Allowed) != 1 || tf.Allowed[0] != string(nk) {
		t.Errorf("read %+v with owner %v, want the file's owner and node key", tf, got)
	}
	etc := t.TempDir()
	if _, err := WriteTrustFile(etc, tf, LinuxTrustMode, -1); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(etc, TrustFileName))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "tailnet") {
		t.Errorf("rewritten trust.json %s, want no tailnet peer", b)
	}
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
	if _, err := CheckInvite(strings.NewReader(strings.Repeat(" ", 64<<10) + inv.String())); err == nil {
		t.Error("read invite beyond the stdin limit")
	}
	if got, err := CheckInvite(strings.NewReader(inv.String() + "\n")); err != nil || got.String() != inv.String() {
		t.Errorf("good invite: got %q, %v; want %q", got.String(), err, inv.String())
	}
	if _, err := CheckInvite(strings.NewReader("")); err == nil {
		t.Error("empty stdin accepted")
	}
	if _, err := CheckInvite(strings.NewReader(inv.String()[:20] + "\n")); err == nil {
		t.Error("truncated invite accepted")
	}
}

func TestStoredHostKeyNeedsMatchingPublicHalf(t *testing.T) {
	path := filepath.Join(t.TempDir(), "host")
	if err := CheckStoredHostKey(path); err != nil {
		t.Fatal(err)
	}
	if err := GenerateHostKey(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path + ".pub"); err != nil {
		t.Fatal(err)
	}
	if err := CheckStoredHostKey(path); err == nil || !strings.Contains(err.Error(), path+".pub") {
		t.Fatalf("missing public key: %v", err)
	}
	other, _, err := NewHostKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+".pub", other, 0644); err != nil {
		t.Fatal(err)
	}
	if err := CheckStoredHostKey(path); err == nil || !strings.Contains(err.Error(), "not its public half") {
		t.Fatalf("mismatched pair: %v", err)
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
