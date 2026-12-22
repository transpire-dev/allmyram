// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"tailscale.com/types/key"

	"allmyram.org/internal/hosttrust"
	"allmyram.org/internal/runner"
	"allmyram.org/internal/skew"
	"allmyram.org/internal/version"
	"allmyram.org/internal/vmimage"
)

func TestLoadHostKey(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	hostKey := filepath.Join(dir, "host")
	if err := hosttrust.GenerateHostKey(hostKey); err != nil {
		t.Fatal(err)
	}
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
	hostToolsDir(t, "git version 2.47.3")
	dir := t.TempDir()
	hostKey := filepath.Join(dir, "host")
	if err := hosttrust.GenerateHostKey(hostKey); err != nil {
		t.Fatal(err)
	}
	trustPath := writeTestTrustFile(t, dir)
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
	if err == nil || !strings.Contains(err.Error(), "allmyram-warden install --join") {
		t.Errorf("serveRunner = %v, want an error saying to run allmyram-warden install --join", err)
	}
}

func TestParseNodeKeys(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
	stateDir := filepath.Join(t.TempDir(), strings.Repeat("d", 100))
	cfg := runner.Config{
		Backend: runner.BackendLima, StateDir: stateDir,
		Limactl: "/opt/homebrew/bin/limactl", VMCPUs: 4, VMMemory: "8GiB",
	}
	err := serveLimaRunner(context.Background(), "/etc/runner.json", cfg, runnerIdentity{})
	if err == nil || !strings.Contains(err.Error(), "/etc/runner.json") || !strings.Contains(err.Error(), "too long") {
		t.Errorf("err %v, want a refusal naming the config and the long home", err)
	}
	if _, err := os.Stat(stateDir); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("state_dir was made: %v", err)
	}
}

// A VM left running from before a restart is stopped first, before the
// runner fetches the image or assembles anything, so it stops even when the
// download fails.
func TestServeLimaRunnerStopsTheOldVMBeforeTheImage(t *testing.T) {
	t.Parallel()
	stateDir, err := os.MkdirTemp("/tmp", "amr-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(stateDir) })
	// A file where the cache should be makes vmimage.Ensure fail.
	if err := os.WriteFile(filepath.Join(stateDir, "cache"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	stub := t.TempDir()
	argvLog, status := filepath.Join(stub, "argv"), filepath.Join(stub, "status")
	if err := os.WriteFile(status, []byte("Running\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// limactl as Lima 2.3.0 answers: list reports the VM's status, and a
	// stop logs the guest's power-off in the host agent's log.
	limactl := filepath.Join(stub, "limactl")
	script := `#!/bin/sh
echo "$1" >> "` + argvLog + `"
case "$1" in
list) printf '{"name":"allmyram","status":"%s"}\n' "$(cat "` + status + `")" ;;
stop)
  mkdir -p "$LIMA_HOME/allmyram"
  echo '{"level":"info","msg":"[VZ] - vm state change: stopped"}' >> "$LIMA_HOME/allmyram/ha.stderr.log"
  echo Stopped > "` + status + `" ;;
*) exit 1 ;;
esac
`
	if err := os.WriteFile(limactl, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := runner.Config{
		Backend: runner.BackendLima, StateDir: stateDir,
		Limactl: limactl, VMCPUs: 4, VMMemory: "8GiB",
	}
	err = serveLimaRunner(context.Background(), "/etc/runner.json", cfg, runnerIdentity{})
	if err == nil || !strings.Contains(err.Error(), "vmimage") {
		t.Fatalf("err %v, want vmimage's", err)
	}
	b, err := os.ReadFile(argvLog)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(strings.Fields(string(b)), "stop") {
		t.Errorf("limactl calls %q, want a stop before the image's failure", strings.Fields(string(b)))
	}
	if _, err := os.Stat(cfg.VMBinDir()); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("vm-bin was assembled before the image was there: %v", err)
	}
}

// The share holds staged workspaces, logs and the pod map; the VM enforces
// no permission bits on it, so on the Mac only the runner's user may enter
// it. A running workspace is on the VM's own disk, so the share has no
// workspaces/.
func TestPrepareShareDirs(t *testing.T) {
	t.Parallel()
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
		"trust_file":"` + writeTestTrustFile(t, t.TempDir()) + `","host_key":"/hk"}`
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
	t.Parallel()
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

	// Ending ctx aborts it: the runner is stopping, which is logged as info.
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
	t.Parallel()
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

// A 200 with a web page, as Forgejo serves for an unpublished release's
// attachment, is vmimage.ErrWebPage.
func TestHTTPFetchRefusesWebPage(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		io.WriteString(w, "<!DOCTYPE html><html><title>Sign in</title></html>")
	}))
	defer srv.Close()
	body, err := httpFetch(context.Background(), srv.URL+"/allmyram-vm.raw.zst")
	if err == nil {
		body.Close()
	}
	if !errors.Is(err, vmimage.ErrWebPage) || !strings.Contains(err.Error(), "text/html") {
		t.Errorf("err %v, want vmimage.ErrWebPage naming the Content-Type", err)
	}
}

// The owner's registry allowlist, if the state dir has one, goes into the
// VM's warden.json, read as the installer reads one (registries.Parse). No
// file means the warden's defaults; a file with no registry in it allows
// none.
func TestOwnerRegistries(t *testing.T) {
	t.Parallel()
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
	if _, err := ownerRegistries(stateDir); err == nil || !strings.Contains(err.Error(), "registries: line 2 is not host[:port]") {
		t.Errorf("bad line: err %v, want one naming the file and the line's number", err)
	}
}

// The runner's clock check asks the server runner.json names, or none when
// it says "off", and reads the kernel where it can.
func TestNewRunnerClock(t *testing.T) {
	// skew.KernelSynced is nil off Linux; a stand-in shows it is passed on
	// on every OS.
	prev := skew.KernelSynced
	errMarker := errors.New("the stand-in kernel check")
	skew.KernelSynced = func() (bool, error) { return false, errMarker }
	t.Cleanup(func() { skew.KernelSynced = prev })
	for setting, want := range map[string]string{"": skew.DefaultNTPServer, "off": "", "time.example.org": "time.example.org"} {
		c := newRunnerClock(runner.Config{NTPServer: setting})
		if c.Server != want {
			t.Errorf("ntp_server %q: Server = %q, want %q", setting, c.Server, want)
		}
		if c.Query == nil || c.Now == nil || c.Log == nil {
			t.Errorf("ntp_server %q: Query, Now or Log unset", setting)
		}
		if c.KernelSynced == nil {
			t.Errorf("ntp_server %q: kernel check not passed on", setting)
		} else if _, err := c.KernelSynced(); !errors.Is(err, errMarker) {
			t.Errorf("ntp_server %q: kernel check is not skew.KernelSynced (it returned %v)", setting, err)
		}
	}
}

// writeTestTrustFile writes a valid trust.json in dir, with a new owner key
// and one allowed client, and returns its path.
func writeTestTrustFile(t *testing.T, dir string) string {
	t.Helper()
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
		OwnerPublicKey: string(ssh.MarshalAuthorizedKey(ownerSigner.PublicKey())),
		Allowed:        []string{string(nodeKey)},
	})
	if err != nil {
		t.Fatal(err)
	}
	trustPath := filepath.Join(dir, "trust.json")
	if err := os.WriteFile(trustPath, trustJSON, 0o640); err != nil {
		t.Fatal(err)
	}
	return trustPath
}

// A runner logs its version once, before anything that can fail, so a start
// that stops on a bad config still says which version it was.
func TestServeRunnerLogsVersionFirst(t *testing.T) {
	var buf bytes.Buffer
	// slog.SetDefault also redirects the log package, so restore both.
	prev, prevOut, prevFlags := slog.Default(), log.Writer(), log.Flags()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev); log.SetOutput(prevOut); log.SetFlags(prevFlags) })

	err := serveRunner(context.Background(), filepath.Join(t.TempDir(), "missing.json"), io.Discard)
	if err == nil {
		t.Fatal("serveRunner with a missing config returned nil")
	}
	want := "allmyram runner starting"
	if got := strings.Count(buf.String(), want); got != 1 || !strings.Contains(buf.String(), "version="+version.Version()) {
		t.Errorf("log = %q, want %q once with the version", buf.String(), want)
	}
}
