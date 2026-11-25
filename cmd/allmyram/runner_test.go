package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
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
		Limactl: "/opt/homebrew/bin/limactl", VMCPUs: 4, VMMemory: "8GiB",
	}
	err := serveLimaRunner(context.Background(), "/etc/runner.json", cfg, nil, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "/etc/runner.json") || !strings.Contains(err.Error(), "too long") {
		t.Errorf("err %v, want a refusal naming the config and the long home", err)
	}
	if _, err := os.Stat(stateDir); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("state_dir was made: %v", err)
	}
}

// The share holds staged workspaces, logs and the pod map; the VM enforces
// no permission bits on it, so on the Mac only the runner's user may enter
// it. A running workspace is on the VM's own disk, so the share has no
// workspaces/.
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
	for _, dir := range []string{cfg.ShareDir(), cfg.StagingRoot, filepath.Join(cfg.ShareDir(), "logs"), cfg.PodMapDir} {
		fi, err := os.Stat(dir)
		if err != nil {
			t.Errorf("%s: %v", dir, err)
			continue
		}
		if !fi.IsDir() || fi.Mode().Perm() != 0o700 {
			t.Errorf("%s: mode %v, want a directory with 0700", dir, fi.Mode())
		}
	}
	if _, err := os.Lstat(filepath.Join(cfg.ShareDir(), "workspaces")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the share has a workspaces/: %v", err)
	}
}

func writeLimaConfig(t *testing.T, stateDir string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "runner.json")
	body := `{"name":"mac","backend":"lima","state_dir":"` + stateDir + `","repo_dir":"/r",
		"limactl":"/opt/homebrew/bin/limactl",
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

// httpFetch hands back a 200's body and refuses any other status.
func TestHTTPFetch(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/allmyram-vm.raw.zst" {
			http.NotFound(w, r)
			return
		}
		io.WriteString(w, "image")
	}))
	defer srv.Close()
	body, err := httpFetch(context.Background(), srv.URL+"/allmyram-vm.raw.zst")
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(body)
	body.Close()
	if err != nil || string(b) != "image" {
		t.Errorf("body %q, %v", b, err)
	}
	// Errors leave the URL to the caller, which names it.
	if _, err := httpFetch(context.Background(), srv.URL+"/missing"); err == nil || !strings.Contains(err.Error(), "404") || strings.Contains(err.Error(), srv.URL) {
		t.Errorf("err %v, want one naming the 404 and not the URL", err)
	}
	srv.Close()
	if _, err := httpFetch(context.Background(), srv.URL+"/allmyram-vm.raw.zst"); err == nil || strings.Contains(err.Error(), srv.URL) {
		t.Errorf("err %v, want a refused connection without the URL", err)
	}
}

// The owner's registry allowlist, if the state dir has one, goes into the
// VM's warden.json, read as install.sh reads one: a host[:port] per line, #
// comments and spaces dropped. No file means the warden's defaults; a file
// with no registry in it allows none.
func TestOwnerRegistries(t *testing.T) {
	stateDir := t.TempDir()
	if got, err := ownerRegistries(stateDir); got != nil || err != nil {
		t.Errorf("no file: %#v, %v; want nil, nil", got, err)
	}
	for text, want := range map[string][]string{
		"ghcr.io\n": {"ghcr.io"},
		"# the owner's\n ghcr.io # images\n\nregistry.example:5000": {"ghcr.io", "registry.example:5000"},
		"":                {},
		"# none at all\n": {},
	} {
		if err := os.WriteFile(filepath.Join(stateDir, "registries"), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		if got, err := ownerRegistries(stateDir); !reflect.DeepEqual(got, want) || err != nil {
			t.Errorf("file %q: %#v, %v; want %#v", text, got, err, want)
		}
	}
	if err := os.WriteFile(filepath.Join(stateDir, "registries"), []byte("ghcr.io\nhttps://evil/\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ownerRegistries(stateDir); err == nil || !strings.Contains(err.Error(), "https://evil/ is not a registry host[:port]") {
		t.Errorf("bad line: err %v, want one naming it", err)
	}
}
