//go:build integration && darwin

package limavm

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"allmyram/internal/warden"
)

// These tests start a real Lima VM and take a few minutes. Run them with
// `just test-mac ./internal/limavm/`.
//
// The VM's provisioning needs linux/arm64 builds of allmyram and
// allmyram-warden plus install.sh and its siblings. The test builds the
// binaries and copies deploy/linux. If ALLMYRAM_TEST_GVISOR names a
// gvisor.tar.zstd, that is copied in too. ALLMYRAM_TEST_LIMACTL overrides the
// limactl path (default /opt/homebrew/bin/limactl). Setting KEEPVM leaves the
// VM and its Lima home in place for debugging; delete them by hand.

func limactlPath() string {
	if p := os.Getenv("ALLMYRAM_TEST_LIMACTL"); p != "" {
		return p
	}
	return "/opt/homebrew/bin/limactl"
}

// otherLimaHomes are the Lima homes the owner has that allmyram must not
// touch: the default one (LIMA_HOME unset) and Rancher Desktop's, if present.
func otherLimaHomes() []string {
	homes := []string{""}
	if h, err := os.UserHomeDir(); err == nil {
		rd := filepath.Join(h, "Library", "Application Support", "rancher-desktop", "lima")
		if _, err := os.Stat(rd); err == nil {
			homes = append(homes, rd)
		}
	}
	return homes
}

// listOthers is `limactl list --json` for each of the owner's own Lima homes.
// It only reads.
func listOthers() (map[string]string, error) {
	out := map[string]string{}
	for _, home := range otherLimaHomes() {
		cmd := exec.Command(limactlPath(), "list", "--json")
		for _, kv := range os.Environ() {
			if !strings.HasPrefix(kv, "LIMA_HOME=") && !strings.HasPrefix(kv, "LIMA_INSTANCE=") {
				cmd.Env = append(cmd.Env, kv)
			}
		}
		if home != "" {
			cmd.Env = append(cmd.Env, "LIMA_HOME="+home)
		}
		b, err := cmd.Output()
		if err != nil {
			return nil, fmt.Errorf("limactl list in %q: %w", home, err)
		}
		out[home] = string(b)
	}
	return out, nil
}

var othersBefore map[string]string

func TestMain(m *testing.M) {
	var err error
	if othersBefore, err = listOthers(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(m.Run())
}

// virtualizationProcesses counts the macOS processes that run VMs.
func virtualizationProcesses(t *testing.T) int {
	t.Helper()
	b, err := exec.Command("ps", "-axo", "command").Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.Count(string(b), "com.apple.Virtualization.VirtualMachine")
}

// buildBinDir makes a BinDir: linux/arm64 builds, deploy/linux's files and,
// if given, a gvisor tarball.
func buildBinDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "limavmbin")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	for _, cmdName := range []string{"allmyram", "allmyram-warden"} {
		build := exec.Command("go", "build", "-o", filepath.Join(dir, cmdName), "allmyram/cmd/"+cmdName)
		build.Env = append(os.Environ(), "GOOS=linux", "GOARCH=arm64", "CGO_ENABLED=0")
		if out, err := build.CombinedOutput(); err != nil {
			t.Fatalf("build %s: %v\n%s", cmdName, err, out)
		}
	}
	entries, err := os.ReadDir("../../deploy/linux")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		src := filepath.Join("../../deploy/linux", e.Name())
		info, err := e.Info()
		if err != nil {
			t.Fatal(err)
		}
		if err := copyFile(src, filepath.Join(dir, e.Name()), info.Mode().Perm()); err != nil {
			t.Fatal(err)
		}
	}
	if g := os.Getenv("ALLMYRAM_TEST_GVISOR"); g != "" {
		if err := copyFile(g, filepath.Join(dir, "gvisor.tar.zstd"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// integrationConfig is a Config for a real VM in its own short temp Lima
// home, whose instance is stopped and deleted when the test ends (unless
// KEEPVM is set). The VM is not created yet.
func integrationConfig(t *testing.T) Config {
	t.Helper()
	cfg := testConfig(t)
	cfg.Limactl = limactlPath()
	cfg.BinDir = buildBinDir(t)
	if err := os.MkdirAll(cfg.ShareDir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if os.Getenv("KEEPVM") != "" {
			t.Logf("KEEP home %s", cfg.Home)
			return
		}
		ctx := context.Background()
		v := mustNew(t, cfg)
		state, err := v.State(ctx)
		if err != nil {
			t.Logf("cleanup: %v", err)
			return
		}
		if err := v.destroy(ctx, state); err != nil {
			t.Errorf("cleanup: %v", err)
		}
	})
	return cfg
}

func TestStartStopRebuild(t *testing.T) {
	cfg := integrationConfig(t)
	v := mustNew(t, cfg)
	ctx := context.Background()

	assertState := func(want State) {
		t.Helper()
		got, err := v.State(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Fatalf("state = %q, want %q", got, want)
		}
	}
	assertState(Absent)
	vmsBefore := virtualizationProcesses(t)

	if err := v.Start(ctx); err != nil {
		t.Fatalf("Start from Absent: %v", err)
	}
	assertState(Running)

	// The warden answers through the forwarded socket.
	status, err := warden.Client{Socket: v.WardenSocket()}.Status(ctx, "r-0000000000000000")
	if err != nil {
		journal, _ := v.run(ctx, "shell", instanceName, "sudo", "journalctl", "-u", "allmyram-warden", "-n", "30", "--no-pager")
		t.Fatalf("warden Status: %v\nwarden journal:\n%s", err, journal)
	}
	if status.State != warden.StateUnknown {
		t.Errorf("Status of an unknown run = %q, want %q", status.State, warden.StateUnknown)
	}
	if gw, err := v.Gateway(ctx); err != nil || !gw.Is4() {
		t.Errorf("Gateway = %v, %v", gw, err)
	}

	// A file on the VM's own disk shows whether a later Start booted this
	// VM or rebuilt it.
	const canary = "/var/lib/allmyram-test-canary"
	writeCanary := func() {
		t.Helper()
		if _, err := v.run(ctx, "shell", instanceName, "sudo", "touch", canary); err != nil {
			t.Fatal(err)
		}
	}
	canaryPresent := func() bool {
		t.Helper()
		out, err := v.run(ctx, "shell", instanceName, "sh", "-c", "if test -e "+canary+"; then echo yes; else echo no; fi")
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(out)) == "yes"
	}
	writeCanary()

	if err := v.Stop(ctx); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	assertState(Stopped)
	if n := virtualizationProcesses(t); n != vmsBefore {
		t.Errorf("%d virtualization processes after Stop, %d before Start", n, vmsBefore)
	}

	begin := time.Now()
	if err := v.Start(ctx); err != nil {
		t.Fatalf("Start from Stopped: %v", err)
	}
	if d := time.Since(begin); d > 15*time.Second {
		t.Errorf("Start of a stopped VM took %v, want under 15s", d)
	}
	assertState(Running)
	if !canaryPresent() {
		t.Error("Start after a clean Stop rebuilt the VM")
	}

	// After a forced stop, Start rebuilds the VM.
	if _, err := v.run(ctx, "stop", "-f", instanceName); err != nil {
		t.Fatal(err)
	}
	assertState(Stopped)
	if err := v.Start(ctx); err != nil {
		t.Fatalf("Start after a forced stop: %v", err)
	}
	assertState(Running)
	if canaryPresent() {
		t.Error("Start after a forced stop booted the old VM")
	}

	// A guest that ignores the request to power off is killed by limactl
	// stop, which still exits 0. Start rebuilds that VM too.
	writeCanary()
	if _, err := v.run(ctx, "shell", instanceName, "sudo", "sh", "-c",
		"mkdir -p /etc/systemd/logind.conf.d && printf '[Login]\\nHandlePowerKey=ignore\\n' > /etc/systemd/logind.conf.d/ignore-power-key.conf && systemctl restart systemd-logind"); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	prevLog := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	err = v.Stop(ctx)
	slog.SetDefault(prevLog)
	if err != nil {
		t.Fatalf("Stop of a guest that won't power off: %v", err)
	}
	if !strings.Contains(logs.String(), "the VM did not power off by itself") {
		t.Errorf("Stop did not log that Lima killed the guest: %s", logs.String())
	}
	assertState(Stopped)
	if v.stoppedCleanly() {
		t.Error("a stop that killed the guest was recorded as clean")
	}
	if err := v.Start(ctx); err != nil {
		t.Fatalf("Start after the guest was killed: %v", err)
	}
	assertState(Running)
	if canaryPresent() {
		t.Error("Start after the guest was killed booted the old VM")
	}

	// A changed template recreates the VM.
	hashBefore := v.storedHash()
	cfg.Memory = "4GiB"
	v = mustNew(t, cfg)
	if err := v.Start(ctx); err != nil {
		t.Fatalf("Start after changing Memory: %v", err)
	}
	assertState(Running)
	if hashAfter := v.storedHash(); hashAfter == "" || hashAfter == hashBefore {
		t.Errorf("template hash %q after the change, %q before: VM not recreated", hashAfter, hashBefore)
	}

	if err := v.Rebuild(ctx); err != nil {
		t.Fatalf("Rebuild: %v", err)
	}
	assertState(Running)
}

// TestOtherLimaUntouched runs last: the owner's Lima VMs are as they were
// when the tests began.
func TestOtherLimaUntouched(t *testing.T) {
	after, err := listOthers()
	if err != nil {
		t.Fatal(err)
	}
	for home, before := range othersBefore {
		if after[home] != before {
			t.Errorf("limactl list for LIMA_HOME=%q changed:\nbefore: %s\nafter:  %s", home, before, after[home])
		}
	}
}
