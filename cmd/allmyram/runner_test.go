package main

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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

// The share holds job workspaces, logs and the pod map; the VM enforces no
// permission bits on it, so on the Mac only the runner's user may enter it.
func TestPrepareShareDirs(t *testing.T) {
	stateDir := t.TempDir()
	cfg, err := runner.LoadConfig(writeLimaConfig(t, stateDir))
	if err != nil {
		t.Fatal(err)
	}
	// One directory already exists, looser than it should be.
	if err := os.MkdirAll(cfg.PodMapDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(cfg.PodMapDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := prepareShareDirs(cfg); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{cfg.ShareDir(), cfg.StagingRoot, cfg.WorkspaceRoot, filepath.Join(cfg.ShareDir(), "logs"), cfg.PodMapDir} {
		fi, err := os.Stat(dir)
		if err != nil {
			t.Errorf("%s: %v", dir, err)
			continue
		}
		if !fi.IsDir() || fi.Mode().Perm() != 0o700 {
			t.Errorf("%s: mode %v, want a directory with 0700", dir, fi.Mode())
		}
	}
}

func writeLimaConfig(t *testing.T, stateDir string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "runner.json")
	body := `{"name":"mac","backend":"lima","state_dir":"` + stateDir + `","repo_dir":"/r",
		"limactl":"/opt/homebrew/bin/limactl","vm_bin_dir":"/b",
		"allowed":["nodekey:abc"],"ca_public_key":"/ca.pub","host_key":"/hk","host_cert":"/hk-cert.pub",
		"egress_check_tailnet_peer":"100.80.88.77"}`
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// warmFunc is a warm-up that the test controls.
type warmFunc func(context.Context) error

func (f warmFunc) Warm(ctx context.Context) error { return f(ctx) }

// The start-up warm-up runs without holding up the caller, its failure is
// logged, and the wait it returns lasts until it has finished.
func TestWarmInBackground(t *testing.T) {
	var logs bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logs, nil))
	release := make(chan struct{})
	finished := make(chan struct{})
	wait := warmInBackground(context.Background(), warmFunc(func(context.Context) error {
		<-release
		close(finished)
		return errors.New("egress self-check failed: proxy to localhost: expected 403, got 200")
	}), log)
	waited := make(chan struct{})
	go func() { wait(); close(waited) }()
	select {
	case <-waited:
		t.Fatal("wait returned before the warm-up finished")
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	<-waited
	<-finished
	if !strings.Contains(logs.String(), `level=ERROR msg="start-up egress self-check failed"`) || !strings.Contains(logs.String(), "proxy to localhost") {
		t.Errorf("the failure is not logged as an error:\n%s", logs.String())
	}

	// Ending ctx aborts it; that is the runner stopping, not a failure.
	logs.Reset()
	ctx, cancel := context.WithCancel(context.Background())
	wait = warmInBackground(ctx, warmFunc(func(ctx context.Context) error {
		<-ctx.Done()
		return ctx.Err()
	}), log)
	cancel()
	wait()
	if strings.Contains(logs.String(), "level=ERROR") {
		t.Errorf("an aborted warm-up was logged as an error:\n%s", logs.String())
	}
}
