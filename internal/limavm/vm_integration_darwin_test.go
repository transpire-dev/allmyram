// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

//go:build integration && darwin

package limavm

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"allmyram.org/internal/egress"
	"allmyram.org/internal/vmimage"
	"allmyram.org/internal/vmpayload"
	"allmyram.org/internal/warden"
)

// These tests start a real Lima VM and take a few minutes. Run them with
// `just test-mac ./internal/limavm/`.
//
// ALLMYRAM_TEST_VMIMAGE must name the VM image's .raw.zst (`just vm-image`
// writes one into dist/vmimage/). It must be the image internal/vmimage pins:
// the tests take it through vmimage.Ensure, as the runner does, into a
// scratch cache, so its sha512 is checked against the pin. The VM's BinDir
// gets linux/arm64 builds of allmyram and allmyram-warden, made here, with
// the runner's warden.json and SHA256SUMS. ALLMYRAM_TEST_LIMACTL overrides
// the limactl path (default /opt/homebrew/bin/limactl), and
// ALLMYRAM_TEST_TMPDIR the directory the Lima homes and scratch files go in
// (default /tmp). Setting KEEPVM leaves the VM and its Lima home in place for
// debugging; delete them by hand.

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

// imageCache is the scratch cache the tests' VM image is unpacked into,
// once for all of them.
var imageCache string

func TestMain(m *testing.M) {
	var err error
	if othersBefore, err = listOthers(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	code := m.Run()
	if imageCache != "" {
		os.RemoveAll(imageCache)
	}
	os.Exit(code)
}

// testImage returns the raw VM image, unpacked from ALLMYRAM_TEST_VMIMAGE by
// vmimage.Ensure on first use.
func testImage(t *testing.T) string {
	t.Helper()
	zst := os.Getenv("ALLMYRAM_TEST_VMIMAGE")
	if zst == "" {
		t.Fatal("set ALLMYRAM_TEST_VMIMAGE to the VM image's .raw.zst (just vm-image)")
	}
	if imageCache == "" {
		dir, err := os.MkdirTemp(testTmp(), "limavmimage")
		if err != nil {
			t.Fatal(err)
		}
		imageCache = dir
	}
	// The "download" reads the local file; Ensure checks it against the pin.
	fromFile := func(ctx context.Context, url string) (io.ReadCloser, error) {
		return os.Open(zst)
	}
	raw, err := vmimage.Ensure(context.Background(), imageCache, fromFile)
	if err != nil {
		t.Fatalf("ALLMYRAM_TEST_VMIMAGE=%s: %v", zst, err)
	}
	return raw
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

// buildBinDir makes a BinDir as the runner's vmpayload.Assemble does, from
// linux/arm64 builds made here.
func buildBinDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp(testTmp(), "limavmbin")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	for _, cmdName := range []string{"allmyram", "allmyram-warden"} {
		build := exec.Command("go", "build", "-o", filepath.Join(dir, cmdName), "allmyram.org/cmd/"+cmdName)
		build.Env = append(os.Environ(), "GOOS=linux", "GOARCH=arm64", "CGO_ENABLED=0")
		if out, err := build.CombinedOutput(); err != nil {
			t.Fatalf("build %s: %v\n%s", cmdName, err, out)
		}
	}
	if err := vmpayload.AddWardenConfig(dir, vmpayload.WardenConfig(nil)); err != nil {
		t.Fatal(err)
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
	cfg.Image = testImage(t)
	cfg.ImageSHA512 = vmimage.SHA512
	if err := os.MkdirAll(cfg.ShareDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// The VM's proxy refuses every request without the Mac's networks.
	writeHostNetworks(t, cfg.ShareDir)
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

	// Job data is on the data disk, which every recreate keeps. Synced: the
	// forced stop below kills the guest. Read as root: /var/lib/allmyram is
	// 0750 root:allmyram-share.
	const dataCanary = "/var/lib/allmyram/warden/test-canary"
	if out, err := v.run(ctx, "shell", instanceName, "findmnt", "-n", "-o", "FSTYPE", "/var/lib/allmyram/warden"); err != nil || strings.TrimSpace(string(out)) != "xfs" {
		t.Errorf("/var/lib/allmyram/warden is %q, %v; want the XFS data disk", out, err)
	}
	if _, err := v.run(ctx, "shell", instanceName, "sudo", "sh", "-c", "touch "+dataCanary+" && sync"); err != nil {
		t.Fatal(err)
	}
	dataCanaryPresent := func() bool {
		t.Helper()
		out, err := v.run(ctx, "shell", instanceName, "sudo", "sh", "-c", "if test -e "+dataCanary+"; then echo yes; else echo no; fi")
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(out)) == "yes"
	}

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
	if !dataCanaryPresent() {
		t.Error("the VM recreated after a forced stop lost the data disk's contents")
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
	if !dataCanaryPresent() {
		t.Error("the data disk's contents did not survive the recreates and Rebuild")
	}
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

// writeHostNetworks lists the Mac's networks in share, as the runner does.
func writeHostNetworks(t *testing.T, share string) {
	t.Helper()
	nets, err := egress.HostNetworks()
	if err != nil {
		t.Fatal(err)
	}
	if err := egress.WriteNetworksFile(filepath.Join(share, HostNetworksFile), nets); err != nil {
		t.Fatal(err)
	}
}
