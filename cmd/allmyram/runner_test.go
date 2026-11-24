package main

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tailscale.com/types/key"

	"allmyram/internal/runner"
)

func TestLoadSSHKeys(t *testing.T) {
	dir := t.TempDir()
	caDir := filepath.Join(dir, "ca-dir")
	mustRun(t, "ca", "init", "--dir", caDir)
	hostKey := filepath.Join(dir, "host")
	mustRun(t, "keygen", "--out", hostKey)
	mustRun(t, "ca", "sign-host", "--ca", caDir, "--key", hostKey+".pub", "--name", "smaug")
	clientKey := filepath.Join(dir, "client")
	mustRun(t, "keygen", "--out", clientKey)
	mustRun(t, "ca", "sign-client", "--ca", caDir, "--key", clientKey+".pub", "--id", "me")

	cfg := runner.Config{
		Name:        "smaug",
		CAPublicKey: filepath.Join(caDir, "ca.pub"),
		HostKey:     hostKey,
		HostCert:    hostKey + "-cert.pub",
	}
	caKey, signer, err := loadSSHKeys(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := caKey.Marshal(), parsePub(t, cfg.CAPublicKey).Marshal(); string(got) != string(want) {
		t.Error("CA key differs from ca.pub")
	}
	if signer.PublicKey().Type() != "ssh-ed25519-cert-v01@openssh.com" {
		t.Errorf("host signer presents %s, want the certificate", signer.PublicKey().Type())
	}

	wrongName := cfg
	wrongName.Name = "other"
	if _, _, err := loadSSHKeys(wrongName); err == nil || !strings.Contains(err.Error(), "other") {
		t.Errorf("certificate for another runner: err %v", err)
	}
	clientCert := cfg
	clientCert.HostCert = clientKey + "-cert.pub"
	if _, _, err := loadSSHKeys(clientCert); err == nil || !strings.Contains(err.Error(), "not an SSH host certificate") {
		t.Errorf("client certificate as host certificate: err %v", err)
	}
	otherKey := cfg
	otherKey.HostKey = clientKey
	if _, _, err := loadSSHKeys(otherKey); err == nil {
		t.Error("host certificate accepted for a different key")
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

// A state_dir too long for Lima's sockets is refused before anything is
// made or started, naming the config file.
func TestServeLimaRunnerRefusesALongStateDir(t *testing.T) {
	stateDir := filepath.Join(t.TempDir(), strings.Repeat("d", 100))
	cfg := runner.Config{
		Backend: runner.BackendLima, StateDir: stateDir,
		Limactl: "/opt/homebrew/bin/limactl", VMBinDir: "/nonexistent/bin", VMCPUs: 4, VMMemory: "8GiB",
	}
	err := serveLimaRunner(context.Background(), "/etc/runner.json", cfg, nil, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "/etc/runner.json") || !strings.Contains(err.Error(), "too long") {
		t.Errorf("err %v, want a refusal naming the config and the long home", err)
	}
	if _, err := os.Stat(stateDir); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("state_dir was made: %v", err)
	}
}
