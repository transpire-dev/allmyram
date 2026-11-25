package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
	"tailscale.com/types/key"

	"allmyram/internal/runner"
	"allmyram/internal/skew"
)

func TestLoadHostKey(t *testing.T) {
	dir := t.TempDir()
	hostKey := filepath.Join(dir, "host")
	mustRun(t, "install-step", "host-key", "--out", hostKey)
	signer, err := loadHostKey(hostKey)
	if err != nil {
		t.Fatal(err)
	}
	if string(signer.PublicKey().Marshal()) != string(parsePub(t, hostKey+".pub").Marshal()) {
		t.Error("loaded a different key than the one written")
	}
	if _, err := loadHostKey(filepath.Join(dir, "missing")); err == nil {
		t.Error("a missing host key was accepted")
	}
	if _, err := loadHostKey(hostKey + ".pub"); err == nil {
		t.Error("a public key was accepted as the host private key")
	}
}

// A runner whose state directory has no host certificate has not joined, and
// says how to join before it touches the warden or the network.
func TestServeRunnerNotJoined(t *testing.T) {
	dir := t.TempDir()
	hostKey := filepath.Join(dir, "host")
	mustRun(t, "install-step", "host-key", "--out", hostKey)
	_, owner, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ownerSigner, err := ssh.NewSignerFromKey(owner)
	if err != nil {
		t.Fatal(err)
	}
	nodeKey, err := key.NewNode().Public().MarshalText()
	if err != nil {
		t.Fatal(err)
	}
	trustJSON, err := json.Marshal(runner.TrustFile{
		OwnerPublicKey:         string(ssh.MarshalAuthorizedKey(ownerSigner.PublicKey())),
		Allowed:                []string{string(nodeKey)},
		EgressCheckTailnetPeer: "100.80.88.77",
	})
	if err != nil {
		t.Fatal(err)
	}
	trustPath := filepath.Join(dir, "trust.json")
	if err := os.WriteFile(trustPath, trustJSON, 0o640); err != nil {
		t.Fatal(err)
	}
	stateDir := filepath.Join(dir, "state")
	if err := os.Mkdir(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	runnerJSON, err := json.Marshal(map[string]string{
		"name": "smaug", "state_dir": stateDir, "repo_dir": filepath.Join(dir, "repos"),
		"staging_root": filepath.Join(dir, "stage"), "workspace_root": filepath.Join(dir, "ws"),
		"warden_socket": filepath.Join(dir, "warden.sock"), "trust_file": trustPath, "host_key": hostKey,
	})
	if err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(dir, "runner.json")
	if err := os.WriteFile(configPath, runnerJSON, 0o644); err != nil {
		t.Fatal(err)
	}
	err = serveRunner(context.Background(), configPath, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "install.sh --join") {
		t.Errorf("serveRunner = %v, want an error saying to run install.sh --join", err)
	}
}

func TestParseNodeKeys(t *testing.T) {
	k := key.NewNode().Public()
	text, err := k.MarshalText()
	if err != nil {
		t.Fatal(err)
	}
	got, err := parseNodeKeys([]string{string(text)})
	if err != nil || len(got) != 1 || got[0] != k {
		t.Errorf("parseNodeKeys = %v, %v", got, err)
	}
	if _, err := parseNodeKeys([]string{"nodekey:zz"}); err == nil {
		t.Error("garbage accepted")
	}
}

// The runner's clock check asks the server runner.json names, or none when
// it says "off", and reads the kernel where it can.
func TestNewRunnerClock(t *testing.T) {
	for setting, want := range map[string]string{"": skew.DefaultNTPServer, "off": "", "time.example.org": "time.example.org"} {
		c := newRunnerClock(runner.Config{NTPServer: setting})
		if c.Server != want {
			t.Errorf("ntp_server %q: Server = %q, want %q", setting, c.Server, want)
		}
		if c.Query == nil || c.Now == nil || c.Log == nil {
			t.Errorf("ntp_server %q: Query, Now or Log unset", setting)
		}
		if (c.KernelSynced == nil) != (skew.KernelSynced == nil) {
			t.Errorf("ntp_server %q: kernel check not passed on", setting)
		}
	}
}
