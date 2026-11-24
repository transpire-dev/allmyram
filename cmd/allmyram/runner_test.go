package main

import (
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
	caKey, hostSigner, hostCert, err := loadSSHKeys(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := caKey.Marshal(), parsePub(t, cfg.CAPublicKey).Marshal(); string(got) != string(want) {
		t.Error("CA key differs from ca.pub")
	}
	if string(hostCert.Key.Marshal()) != string(hostSigner.PublicKey().Marshal()) {
		t.Error("host certificate does not certify the host key")
	}

	wrongName := cfg
	wrongName.Name = "other"
	if _, _, _, err := loadSSHKeys(wrongName); err == nil || !strings.Contains(err.Error(), "other") {
		t.Errorf("certificate for another runner: err %v", err)
	}
	clientCert := cfg
	clientCert.HostCert = clientKey + "-cert.pub"
	if _, _, _, err := loadSSHKeys(clientCert); err == nil || !strings.Contains(err.Error(), "not an SSH host certificate") {
		t.Errorf("client certificate as host certificate: err %v", err)
	}
	otherKey := cfg
	otherKey.HostKey = clientKey
	if _, _, _, err := loadSSHKeys(otherKey); err == nil {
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
