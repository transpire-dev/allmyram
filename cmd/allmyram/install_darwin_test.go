package main

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"tailscale.com/types/key"

	"allmyram/internal/runner"
	"allmyram/internal/selfcheck"
)

// installEnv is a scratch HOME for `allmyram install --no-launchd`, with a
// stand-in limactl.
type installEnv struct {
	home, state, limactl string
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
	limactl := filepath.Join(home, "limactl")
	if err := os.WriteFile(limactl, []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return installEnv{home: home, state: filepath.Join(home, "Library", "Application Support", "allmyram"), limactl: limactl}
}

func (e installEnv) path(parts ...string) string {
	return filepath.Join(append([]string{e.state}, parts...)...)
}

func (e installEnv) plist() string {
	return filepath.Join(e.home, "Library", "LaunchAgents", "name.allmyram.runner.plist")
}

// install runs `allmyram install --no-launchd args...`.
func (e installEnv) install(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	return runCmd(t, append([]string{"install", "--no-launchd"}, args...)...)
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func newNodeKey(t *testing.T) string {
	t.Helper()
	b, err := key.NewNode().Public().MarshalText()
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// identity is what the owner brings back from the laptop: the CA's public
// key and the runner's host certificate.
type identity struct{ caDir, caPub, cert string }

// signHostKey makes a CA and signs a copy of pubPath for name, as the owner
// does on the laptop with `allmyram ca`.
func signHostKey(t *testing.T, pubPath, name string) identity {
	t.Helper()
	dir := t.TempDir()
	caDir := filepath.Join(dir, "ca")
	mustRun(t, "ca", "init", "--dir", caDir)
	copyPub := filepath.Join(dir, name+"-host.pub")
	if err := os.WriteFile(copyPub, []byte(readFile(t, pubPath)), 0o644); err != nil {
		t.Fatal(err)
	}
	mustRun(t, "ca", "sign-host", "--ca", caDir, "--key", copyPub, "--name", name)
	return identity{caDir: caDir, caPub: filepath.Join(caDir, "ca.pub"), cert: filepath.Join(dir, name+"-host-cert.pub")}
}

// installConfigured installs a runner named mac with every identity input,
// and returns the client node key it allows.
func installConfigured(t *testing.T, e installEnv, extra ...string) string {
	t.Helper()
	if code, _, errs := e.install(t, "--limactl", e.limactl, "--name", "mac"); code != 2 {
		t.Fatalf("first install = %d, want 2; stderr: %s", code, errs)
	}
	id := signHostKey(t, e.path("runner-host-key.pub"), "mac")
	nk := newNodeKey(t)
	args := append([]string{"--ca-pub", id.caPub, "--host-cert", id.cert, "--allowed", nk, "--tailnet-peer", "100.64.0.2"}, extra...)
	if code, out, errs := e.install(t, args...); code != 0 {
		t.Fatalf("install with identity = %d, want 0\nstdout: %s\nstderr: %s", code, out, errs)
	}
	return nk
}

// loadWrittenConfig loads the runner.json install wrote, as the runner does.
//
// MERGE WITH TASK 7a: 7a removes Config.VMBinDir and makes LoadConfig refuse
// vm_bin_dir. Until it is merged LoadConfig still requires vm_bin_dir with
// the lima backend, which install no longer writes, so while the field
// exists this loads a copy with vm_bin_dir added. Once 7a is merged, delete
// this shim and load path itself.
func loadWrittenConfig(t *testing.T, path string) runner.Config {
	t.Helper()
	if _, ok := reflect.TypeOf(runner.Config{}).FieldByName("VMBinDir"); ok {
		var fields map[string]any
		if err := json.Unmarshal([]byte(readFile(t, path)), &fields); err != nil {
			t.Fatal(err)
		}
		fields["vm_bin_dir"] = "/until-7a-merges"
		b, err := json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		path = filepath.Join(t.TempDir(), "runner.json")
		if err := os.WriteFile(path, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cfg, err := runner.LoadConfig(path)
	if err != nil {
		t.Fatalf("runner.LoadConfig refuses the config install wrote: %v", err)
	}
	return cfg
}

// Without the identity inputs, install sets up everything but the agent,
// prints the host key to sign and the next command, and exits 2.
func TestInstallFirstRunAwaitsIdentity(t *testing.T) {
	e := newInstallEnv(t)
	code, out, errs := e.install(t, "--limactl", e.limactl, "--name", "mac")
	if code != 2 {
		t.Fatalf("exit %d, want 2; stderr: %s", code, errs)
	}
	pub := strings.TrimSpace(readFile(t, e.path("runner-host-key.pub")))
	if !strings.Contains(out, pub) {
		t.Errorf("the host public key is not printed:\n%s", out)
	}
	for _, want := range []string{"allmyram ca sign-host", "--name mac", "allmyram install --ca-pub"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if exists(e.plist()) || exists(e.path("runner.json")) {
		t.Error("the agent's plist or the runner's config was written before the runner has its identity")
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

// With the identity inputs install writes a config the runner loads, whose
// keys and certificate the runner accepts, and the agent's plist.
func TestInstallWritesConfigThatLoads(t *testing.T) {
	e := newInstallEnv(t)
	regs := filepath.Join(t.TempDir(), "registries")
	if err := os.WriteFile(regs, []byte("# ours\nghcr.io\nregistry.example.com:5000  # with a port\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	nk := installConfigured(t, e, "--registries", regs)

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
		cfg.Limactl != e.limactl || cfg.EgressCheckTailnetPeer != "100.64.0.2" ||
		len(cfg.Allowed) != 1 || cfg.Allowed[0] != nk ||
		cfg.CAPublicKey != e.path("ca.pub") || cfg.HostKey != e.path("runner-host-key") || cfg.HostCert != e.path("runner-host-key-cert.pub") {
		t.Errorf("config %+v", cfg)
	}
	if _, _, err := loadSSHKeys(cfg); err != nil {
		t.Errorf("the runner would refuse its identity: %v", err)
	}
	if got := readFile(t, e.path("registries")); got != readFile(t, regs) {
		t.Errorf("stored registries %q", got)
	}
	plist := readFile(t, e.plist())
	for _, want := range []string{e.path("bin", "allmyram"), e.path("runner.json"), "<key>KeepAlive</key>"} {
		if !strings.Contains(plist, want) {
			t.Errorf("plist lacks %q:\n%s", want, plist)
		}
	}
}

// A rerun without flags keeps what earlier runs were given. A new host key
// without a certificate for it drops the old certificate, and with it the
// agent.
func TestInstallRerunKeepsValues(t *testing.T) {
	e := newInstallEnv(t)
	installConfigured(t, e)
	config, hostKey := readFile(t, e.path("runner.json")), readFile(t, e.path("runner-host-key"))

	if code, out, errs := e.install(t); code != 0 {
		t.Fatalf("rerun = %d, want 0\nstdout: %s\nstderr: %s", code, out, errs)
	}
	if got := readFile(t, e.path("runner.json")); got != config {
		t.Errorf("rerun changed the config:\n%s\nwas\n%s", got, config)
	}
	if readFile(t, e.path("runner-host-key")) != hostKey {
		t.Error("rerun replaced the host key")
	}

	newKey := filepath.Join(t.TempDir(), "new-host-key")
	mustRun(t, "keygen", "--out", newKey)
	code, out, errs := e.install(t, "--host-key", newKey)
	if code != 2 {
		t.Fatalf("install with a new host key = %d, want 2\nstdout: %s\nstderr: %s", code, out, errs)
	}
	if readFile(t, e.path("runner-host-key")) != readFile(t, newKey) {
		t.Error("the given host key was not installed")
	}
	if exists(e.path("runner-host-key-cert.pub")) {
		t.Error("the old key's certificate was kept")
	}
	if exists(e.plist()) {
		t.Error("the agent's plist was kept for a runner without a certificate")
	}
	if !strings.Contains(out, strings.TrimSpace(readFile(t, newKey+".pub"))) {
		t.Errorf("the new host key is not printed:\n%s", out)
	}
}

// Every input is checked before anything is changed: a refusal leaves no
// state directory behind.
func TestInstallRefusesBadInputs(t *testing.T) {
	nk := newNodeKey(t)
	for name, tc := range map[string]struct {
		args func(e installEnv) []string
		want string
	}{
		"no limactl":       {func(e installEnv) []string { return nil }, "--limactl"},
		"relative limactl": {func(e installEnv) []string { return []string{"--limactl", "bin/limactl"} }, "absolute"},
		"missing limactl":  {func(e installEnv) []string { return []string{"--limactl", "/nonexistent/limactl"} }, "/nonexistent/limactl"},
		"bad node key":     {func(e installEnv) []string { return []string{"--limactl", e.limactl, "--allowed", "nodekey:zz"} }, "nodekey:zz"},
		"bad peer":         {func(e installEnv) []string { return []string{"--limactl", e.limactl, "--tailnet-peer", "laptop"} }, "laptop"},
		"bad name":         {func(e installEnv) []string { return []string{"--limactl", e.limactl, "--name", "Mac_Book"} }, "Mac_Book"},
		"missing CA": {func(e installEnv) []string {
			return []string{"--limactl", e.limactl, "--ca-pub", "/nonexistent/ca.pub"}
		}, "/nonexistent/ca.pub"},
		"CA not a key": {func(e installEnv) []string { return []string{"--limactl", e.limactl, "--ca-pub", e.limactl} }, "ca-pub"},
		"missing host cert": {func(e installEnv) []string {
			return []string{"--limactl", e.limactl, "--host-cert", "/nonexistent/c.pub"}
		}, "/nonexistent/c.pub"},
		"missing host key":   {func(e installEnv) []string { return []string{"--limactl", e.limactl, "--host-key", "/nonexistent/k"} }, "/nonexistent/k"},
		"missing registries": {func(e installEnv) []string { return []string{"--limactl", e.limactl, "--registries", "/nonexistent/r"} }, "/nonexistent/r"},
		"bad registry": {func(e installEnv) []string {
			p := filepath.Join(e.home, "regs")
			if err := os.WriteFile(p, []byte("ghcr.io/owner\n"), 0o644); err != nil {
				panic(err)
			}
			return []string{"--limactl", e.limactl, "--registries", p}
		}, "ghcr.io/owner"},
		"--dist, which is gone": {func(e installEnv) []string {
			return []string{"--limactl", e.limactl, "--allowed", nk, "--dist", "dist"}
		}, "dist"},
	} {
		t.Run(name, func(t *testing.T) {
			e := newInstallEnv(t)
			code, _, errs := e.install(t, tc.args(e)...)
			if code != 1 || !strings.Contains(errs, tc.want) {
				t.Errorf("exit %d, stderr %q; want 1 and a message naming %q", code, errs, tc.want)
			}
			if _, err := os.Stat(e.path()); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("the state directory was made: %v", err)
			}
		})
	}
}

// A host certificate that does not certify this runner is refused before
// anything changes: the runner would refuse it at start.
func TestInstallRefusesAHostCertForAnotherRunner(t *testing.T) {
	e := newInstallEnv(t)
	if code, _, errs := e.install(t, "--limactl", e.limactl, "--name", "mac"); code != 2 {
		t.Fatalf("first install = %d; stderr: %s", code, errs)
	}
	id := signHostKey(t, e.path("runner-host-key.pub"), "other")
	code, _, errs := e.install(t, "--ca-pub", id.caPub, "--host-cert", id.cert, "--allowed", newNodeKey(t), "--tailnet-peer", "100.64.0.2")
	if code != 1 || !strings.Contains(errs, "mac") {
		t.Errorf("exit %d, stderr %q; want 1 and a refusal naming the runner", code, errs)
	}
	if exists(e.path("ca.pub")) || exists(e.path("runner-host-key-cert.pub")) || exists(e.path("runner.json")) {
		t.Error("a refused install changed the state directory")
	}
}

// --no-launchd is for tests; -h does not offer it.
func TestInstallHelpHidesTestFlag(t *testing.T) {
	code, _, errs := runCmd(t, "install", "-h")
	if code != 0 || !strings.Contains(errs, "-limactl") {
		t.Errorf("exit %d, help:\n%s", code, errs)
	}
	if strings.Contains(errs, "no-launchd") {
		t.Errorf("help offers the test-only flag:\n%s", errs)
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
		"Label":              "name.allmyram.runner",
		"ProgramArguments.0": odd + "/bin/allmyram",
		"ProgramArguments.1": "runner",
		"ProgramArguments.2": "--config",
		"ProgramArguments.3": odd + "/runner.json",
		"WorkingDirectory":   odd,
		"KeepAlive":          "true",
		"RunAtLoad":          "true",
		"ExitTimeOut":        "150",
		"StandardOutPath":    "/Users/a&b/Library/Logs/allmyram/runner.log",
		"StandardErrorPath":  "/Users/a&b/Library/Logs/allmyram/runner.log",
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

	path, _ := runnerLog(t)
	// An earlier run's verdict, before this start.
	logEgressReport(slog.Default(), selfcheck.Report{Passed: true, RunID: "r-0000000000000001"})
	start := logSize(t, path)
	// A first failing check is not final: the backend rebuilds the VM and
	// checks again. A client's string, logged as a value, is no verdict.
	logEgressReport(slog.Default(), selfcheck.Report{Passed: false, RunID: "r-0000000000000002"})
	slog.Info("run submitted", "cmd", "x\negress self-check passed=true")
	slog.Info("run submitted", "cmd", "egress self-check passed=true")
	if v := waitForVerdict(path, start, loaded, short, poll); v != verdictTimedOut {
		t.Fatalf("before the second check: %v, want %v\n%s", v, verdictTimedOut, readFile(t, path))
	}
	logEgressReport(slog.Default(), selfcheck.Report{Passed: true, RunID: "r-0000000000000003"})
	if v := waitForVerdict(path, start, loaded, short, poll); v != verdictPassed {
		t.Errorf("after the second check passed: %v, want %v\n%s", v, verdictPassed, readFile(t, path))
	}

	// The failure line: Warm returned an error after the rebuild.
	start = logSize(t, path)
	warmInBackground(context.Background(), warmFunc(func(context.Context) error {
		return errors.New("egress self-check failed: proxy to localhost: expected 403, got 200")
	}), slog.Default())()
	if v := waitForVerdict(path, start, loaded, short, poll); v != verdictFailed {
		t.Errorf("after the start-up failure: %v, want %v\n%s", v, verdictFailed, readFile(t, path))
	}

	// The agent going away ends the wait.
	start = logSize(t, path)
	began := time.Now()
	if v := waitForVerdict(path, start, func() bool { return false }, time.Minute, poll); v != verdictAgentGone {
		t.Errorf("with the agent gone: %v, want %v", v, verdictAgentGone)
	}
	if time.Since(began) > 5*time.Second {
		t.Error("the wait outlasted the agent")
	}

	// No log yet is no verdict yet.
	if v := waitForVerdict(filepath.Join(t.TempDir(), "none.log"), 0, loaded, short, poll); v != verdictTimedOut {
		t.Errorf("without a log: %v, want %v", v, verdictTimedOut)
	}
}
