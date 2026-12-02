// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

//go:build integration

// These tests reach Tailscale's public DERP relays, so they need the internet.
package main

import (
	"bufio"
	"bytes"
	"io"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"allmyram.org/internal/hosttrust"
	"allmyram.org/internal/laptopdir"
	"allmyram.org/internal/transport"
)

// cliInvite is `allmyram invite` running in the background.
type cliInvite struct {
	invite string
	code   chan int
	stderr *bytes.Buffer // read only after code
	rest   chan []string // stdout after the invite, once it ends
}

// startCLIInvite runs `allmyram invite` at a claimed terminal, answering the
// approval prompt with answer, and waits for it to print the invite.
func startCLIInvite(t *testing.T, configPath, answer string) *cliInvite {
	t.Helper()
	return startCLIInviteArgs(t, answer, "invite", "--config", configPath, "--tailnet-peer", "100.64.1.2")
}

// startCLIInviteArgs is startCLIInvite running the command line args.
func startCLIInviteArgs(t *testing.T, answer string, args ...string) *cliInvite {
	t.Helper()
	claimTerminal(t)
	pr, pw := io.Pipe()
	c := &cliInvite{code: make(chan int, 1), stderr: &bytes.Buffer{}, rest: make(chan []string, 1)}
	go func() {
		defer pw.Close()
		c.code <- run(args, strings.NewReader(answer), pw, c.stderr)
	}()
	var out []string
	sc := bufio.NewScanner(pr)
	for c.invite == "" && sc.Scan() {
		out = append(out, sc.Text())
		if strings.HasPrefix(sc.Text(), "allmyram-invite-v1:") {
			c.invite = sc.Text()
		}
	}
	if c.invite == "" {
		t.Fatalf("invite printed no invite: stdout %q, exit %d, stderr %q", out, <-c.code, c.stderr.String())
	}
	go func() {
		var lines []string
		for sc.Scan() {
			lines = append(lines, sc.Text())
		}
		c.rest <- lines
	}()
	return c
}

// `allmyram invite` and `allmyram join` over real tailcat: the runner saves
// its state and prints a bundle that install-step write-trust accepts, and
// the laptop records the runner.
func TestInviteAndJoinOverTailcat(t *testing.T) {
	configPath, _ := laptopWithDayKey(t, time.Hour)
	inv := startCLIInvite(t, configPath, "y\n")
	invite := inv.invite

	dir := t.TempDir()
	stateDir := filepath.Join(dir, "state")
	if err := os.Mkdir(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	host := newHostKey(t, dir)
	// join makes the runner's tailcat identity, which logs the DERP region
	// it chose.
	var logged bytes.Buffer
	log.SetOutput(&logged)
	defer log.SetOutput(os.Stderr)
	code, bundle, errs := runCmdIn(t, invite+"\n", "join", "--name", "smaug", "--host-key", host,
		"--state-dir", stateDir, "--trust-file", filepath.Join(dir, "no-trust.json"))
	if code != 0 {
		t.Fatalf("join: code=%d stderr=%q", code, errs)
	}
	if !strings.Contains(logged.String(), "chosen for the new address") {
		t.Errorf("join did not make a tailcat identity: log %q", logged.String())
	}
	if c := <-inv.code; c != 0 {
		t.Fatalf("invite: code=%d stderr=%q", c, inv.stderr.String())
	}
	if out := strings.Join(<-inv.rest, "\n"); !strings.Contains(out, "smaug joined") {
		t.Errorf("invite's output %q does not say smaug joined", out)
	}
	m := regexp.MustCompile(`fingerprint: (\S+)`).FindStringSubmatch(errs)
	if m == nil {
		t.Fatalf("join showed no fingerprint: %q", errs)
	}
	if fp := m[1]; !strings.Contains(inv.stderr.String(), "fingerprint "+fp+"?") {
		t.Errorf("the screens differ: join showed %q, invite asked %q", fp, inv.stderr.String())
	}
	for _, f := range []string{"host-cert.pub", "revocations", "tailcat-key.json"} {
		assertMode(t, filepath.Join(stateDir, f), 0o600)
	}

	bundlePath := filepath.Join(dir, "bundle")
	if err := os.WriteFile(bundlePath, []byte(bundle), 0o600); err != nil {
		t.Fatal(err)
	}
	etc := t.TempDir()
	if code, _, errs := runCmdIn(t, invite+"\n", "install-step", "write-trust", "--etc", etc, "--name", "smaug",
		"--host-key", host+".pub", "--bundle", bundlePath); code != 0 {
		t.Fatalf("write-trust: code=%d stderr=%q", code, errs)
	}
	if got := loadTrustJSON(t, etc).EgressCheckTailnetPeer; got != "100.64.1.2" {
		t.Errorf("trust.json tailnet peer = %q, want 100.64.1.2", got)
	}

	cfg, err := laptopdir.ReadConfig(configPath)
	if err != nil {
		t.Fatal(err)
	}
	entry, ok := cfg.Runners["smaug"]
	if !ok || entry.HostKey != authorizedLine(parsePub(t, host+".pub")) {
		t.Errorf("client.json smaug = %+v, want the runner's host key", entry)
	}
}

// The owner answers no: invite and join both fail saying so, the runner's
// state directory gets nothing but its tailcat key, and the laptop does not
// record the runner.
func TestInviteRefusedOverTailcat(t *testing.T) {
	configPath, _ := laptopWithDayKey(t, time.Hour)
	inv := startCLIInvite(t, configPath, "n\n")
	dir := t.TempDir()
	stateDir := filepath.Join(dir, "state")
	if err := os.Mkdir(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	host := newHostKey(t, dir)
	var logged bytes.Buffer
	log.SetOutput(&logged)
	defer log.SetOutput(os.Stderr)
	code, bundle, errs := runCmdIn(t, inv.invite+"\n", "join", "--name", "balrog", "--host-key", host,
		"--state-dir", stateDir, "--trust-file", filepath.Join(dir, "no-trust.json"))
	if !strings.Contains(logged.String(), "chosen for the new address") {
		t.Errorf("join did not make a tailcat identity: log %q", logged.String())
	}
	if code != 1 || bundle != "" || !strings.Contains(errs, "refused") {
		t.Errorf("join refused: code=%d stdout=%q stderr=%q, want 1 saying refused", code, bundle, errs)
	}
	if c := <-inv.code; c != 1 || !strings.Contains(inv.stderr.String(), "refused") {
		t.Errorf("invite refused: code=%d stderr=%q, want 1 saying refused", c, inv.stderr.String())
	}
	if out := strings.Join(<-inv.rest, "\n"); out != "" {
		t.Errorf("invite printed %q after the invite, want nothing", out)
	}
	entries, err := os.ReadDir(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "tailcat-key.json" {
		t.Errorf("the state directory holds %v, want only tailcat-key.json", entries)
	}
	cfg, err := laptopdir.ReadConfig(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := cfg.Runners["balrog"]; ok {
		t.Error("client.json names balrog after a refusal")
	}
}

// `allmyram invite --sink` and `allmyram join --sink` over real tailcat: the
// sink makes its three key files and writes its own trust.json, all 0600,
// prints its trust bundle on stdout, and the laptop records it under sinks and signs a sink
// record naming its lasting client key.
func TestInviteAndJoinSinkOverTailcat(t *testing.T) {
	configPath, agent := laptopWithDayKey(t, time.Hour)
	inv := startCLIInviteArgs(t, "y\n", "invite", "--sink", "--config", configPath)
	stateDir := filepath.Join(t.TempDir(), "sink")
	if err := os.Mkdir(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	var logged bytes.Buffer
	log.SetOutput(&logged)
	defer log.SetOutput(os.Stderr)
	signsBefore := agent.Signs()
	code, out, errs := runCmdIn(t, inv.invite+"\n", "join", "--sink", "--name", "collector", "--state-dir", stateDir)
	if code != 0 {
		t.Fatalf("join --sink: code=%d stdout=%q stderr=%q", code, out, errs)
	}
	// stdout holds the signed bundle, which names the laptop's owner key.
	sinkInvite, err := hosttrust.CheckInvite(strings.NewReader(inv.invite + "\n"))
	if err != nil {
		t.Fatal(err)
	}
	bundleOwner, err := hosttrust.SinkOwnerKey(sinkInvite, []byte(out), "collector", parsePub(t, filepath.Join(stateDir, "host_key.pub")))
	if err != nil {
		t.Fatalf("join --sink's stdout is not the sink's trust bundle: %v", err)
	}
	if c := <-inv.code; c != 0 {
		t.Fatalf("invite --sink: code=%d stderr=%q", c, inv.stderr.String())
	}
	if out := strings.Join(<-inv.rest, "\n"); !strings.Contains(out, "sink collector joined") {
		t.Errorf("invite's output %q does not say the sink joined", out)
	}
	if !strings.Contains(inv.stderr.String(), "(new sink)") {
		t.Errorf("invite's prompt %q does not say a new sink", inv.stderr.String())
	}
	for _, f := range []string{"host_key", "host_key.pub", "tailcat-key.json", "tailcat-client.json", "trust.json", "host-cert.pub", "revocations"} {
		assertMode(t, filepath.Join(stateDir, f), 0o600)
	}

	clientKey, err := transport.LoadClientPublicKey(filepath.Join(stateDir, "tailcat-client.json"))
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := laptopdir.ReadConfig(configPath)
	if err != nil {
		t.Fatal(err)
	}
	entry, ok := cfg.Sinks["collector"]
	if !ok || entry.HostKey != authorizedLine(parsePub(t, filepath.Join(stateDir, "host_key.pub"))) || entry.ClientNodeKey != clientKey.String() {
		t.Errorf("client.json collector = %+v, want the sink's host key and client key %s", entry, clientKey)
	}
	if _, ok := cfg.Runners["collector"]; ok {
		t.Error("client.json lists the sink as a runner")
	}
	dir, err := laptopdir.Open(configPath)
	if err != nil {
		t.Fatal(err)
	}
	ownerPub, err := dir.OwnerPub()
	if err != nil {
		t.Fatal(err)
	}
	if !keysEqual(ownerPub, bundleOwner) {
		t.Errorf("the bundle's owner key is %s, want the laptop's %s", authorizedLine(bundleOwner), authorizedLine(ownerPub))
	}
	rec, err := dir.ReadSinkRecord(ownerPub)
	if err != nil || rec == nil || rec.NodeKey != clientKey {
		t.Errorf("the laptop's sink record = %v, %v; want one naming %s", rec, err, clientKey)
	}
	if n := agent.Signs() - signsBefore; n != 1 {
		t.Errorf("the owner key signed %d times, want 1 (the sink record)", n)
	}
}
