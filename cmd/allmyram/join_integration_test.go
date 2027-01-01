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

	"golang.org/x/crypto/ssh"

	"allmyram.org/internal/hosttrust"
	"allmyram.org/internal/laptopdir"
	"allmyram.org/internal/owner"
	"allmyram.org/internal/runner"
	"allmyram.org/internal/transport"
	"allmyram.org/internal/trust"
	"allmyram.org/internal/trust/trusttest"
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
	return startCLIInviteArgs(t, answer, "invite", "--config", configPath)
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
// its state and prints a bundle that the installer accepts, and
// the laptop records the runner.
func TestInviteAndJoinOverTailcat(t *testing.T) {
	configPath, _ := laptopWithDayKey(t, time.Hour)
	checkRunnerJoin(t, configPath)
}

func TestHybridDayKeyJoinsOverTailcat(t *testing.T) {
	path, agent := newHybridLaptop(t)
	checkRunnerJoin(t, path)
	checkSinkJoin(t, path, agent)
}

func newHybridLaptop(t *testing.T) (string, *trusttest.Agent) {
	t.Helper()
	agent := trusttest.StartAgent(t)
	priv, err := ssh.GenerateCompositeKey(ssh.KeyAlgoMLDSA87P384)
	if err != nil {
		t.Fatal(err)
	}
	pub := agent.AddKey(t, priv)
	path := filepath.Join(t.TempDir(), "allmyram", "client.json")
	_, err = owner.Init(t.Context(), owner.InitOptions{
		ConfigPath: path, AgentSocket: agent.Socket, OwnerFingerprint: ssh.FingerprintSHA256(pub),
	})
	if err != nil {
		t.Fatal(err)
	}
	return path, agent
}

func checkRunnerJoin(t *testing.T, configPath string) {
	t.Helper()
	joinRunnerAt(t, configPath, t.TempDir())
}

func joinRunnerAt(t *testing.T, configPath, dir string) runner.Config {
	t.Helper()
	inv := startCLIInvite(t, configPath, "y\n")
	invite := inv.invite

	stateDir := filepath.Join(dir, "state")
	if err := os.Mkdir(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	host := newHostKey(t, dir)
	// join makes the runner's tailcat identity, which logs; keep that out of
	// the test output.
	var logged bytes.Buffer
	log.SetOutput(&logged)
	defer log.SetOutput(os.Stderr)
	code, bundle, errs := runCmdIn(t, invite+"\n", "join", "--name", "smaug", "--host-key", host,
		"--state-dir", stateDir, "--trust-file", filepath.Join(dir, "no-trust.json"))
	if code != 0 {
		t.Fatalf("join: code=%d stderr=%q", code, errs)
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
	parsedInvite, err := hosttrust.CheckInvite(strings.NewReader(invite + "\n"))
	if err != nil {
		t.Fatal(err)
	}
	writeTrustFromBundle(t, etc, "smaug", host+".pub", bundlePath, parsedInvite)

	cfg, err := laptopdir.ReadConfig(configPath)
	if err != nil {
		t.Fatal(err)
	}
	entry, ok := cfg.Runners["smaug"]
	if !ok || entry.HostKey != authorizedLine(parsePub(t, host+".pub")) {
		t.Errorf("client.json smaug = %+v, want the runner's host key", entry)
	}
	return runner.Config{Name: "smaug", StateDir: stateDir, RepoDir: filepath.Join(dir, "repos"), HostKey: host, TrustFile: filepath.Join(etc, hosttrust.TrustFileName)}
}

// A rejoin over real tailcat sends the laptop what the runner already
// trusts: `allmyram join --trust-file` reads the owner key from the first
// join's trust.json and the revocations kept in the state directory, and the
// laptop adds a revocation it lacks to its own set.
func TestRejoinOverTailcatSendsTheRunnersRevocations(t *testing.T) {
	configPath, agent := laptopWithDayKey(t, time.Hour)
	dir := t.TempDir()
	stateDir := filepath.Join(dir, "state")
	if err := os.Mkdir(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	host := newHostKey(t, dir)
	etc := t.TempDir()
	trustFile := filepath.Join(etc, hosttrust.TrustFileName)
	var logged bytes.Buffer
	log.SetOutput(&logged)
	defer log.SetOutput(os.Stderr)

	joinOnce := func() {
		t.Helper()
		inv := startCLIInvite(t, configPath, "y\n")
		code, bundle, errs := runCmdIn(t, inv.invite+"\n", "join", "--name", "smaug", "--host-key", host,
			"--state-dir", stateDir, "--trust-file", trustFile)
		if code != 0 {
			t.Fatalf("join: code=%d stderr=%q", code, errs)
		}
		if c := <-inv.code; c != 0 {
			t.Fatalf("invite: code=%d stderr=%q", c, inv.stderr.String())
		}
		<-inv.rest
		bundlePath := filepath.Join(dir, "bundle")
		if err := os.WriteFile(bundlePath, []byte(bundle), 0o600); err != nil {
			t.Fatal(err)
		}
		parsed, err := hosttrust.CheckInvite(strings.NewReader(inv.invite + "\n"))
		if err != nil {
			t.Fatal(err)
		}
		writeTrustFromBundle(t, etc, "smaug", host+".pub", bundlePath, parsed)
	}
	joinOnce()

	// The runner holds a revocation the laptop lost: signed by the owner
	// key, saved in the runner's state directory only.
	lapDir, err := laptopdir.Open(configPath)
	if err != nil {
		t.Fatal(err)
	}
	ownerPub, err := lapDir.OwnerPub()
	if err != nil {
		t.Fatal(err)
	}
	o, err := trust.ConnectOwner(agent.Socket, ownerPub)
	if err != nil {
		t.Fatal(err)
	}
	revoked := trusttest.Ed25519Signer(t).PublicKey()
	rev, err := trust.SignRevocation(o.Signer(), revoked)
	o.Close()
	if err != nil {
		t.Fatal(err)
	}
	held := trust.NewRevocations(ownerPub)
	if _, err := held.Merge([]trust.Revocation{rev}); err != nil {
		t.Fatal(err)
	}
	if err := (runner.FileStore{Config: runner.Config{StateDir: stateDir}}).SaveRevocations(held); err != nil {
		t.Fatal(err)
	}

	joinOnce()
	revs, err := lapDir.Revocations()
	if err != nil {
		t.Fatal(err)
	}
	if !revs.Has(revoked) {
		t.Errorf("after the rejoin the laptop holds %d revocations, without the runner's", revs.Len())
	}
}

// A laptop that holds a sink record tries to give a runner it has just
// joined that record. No runner service runs here, so invite keeps trying
// until it gives up, warns that the runner lacks the record, and still exits
// 0: the runner has joined.
func TestInviteOverTailcatGivesTheRunnerTheSinkRecord(t *testing.T) {
	configPath, _ := laptopWithDayKey(t, time.Hour)
	setSink(t, configPath, addSink(t, configPath, "collector"))
	inv := startCLIInvite(t, configPath, "y\n")
	dir := t.TempDir()
	stateDir := filepath.Join(dir, "state")
	if err := os.Mkdir(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	host := newHostKey(t, dir)
	var logged bytes.Buffer
	log.SetOutput(&logged)
	defer log.SetOutput(os.Stderr)
	code, _, errs := runCmdIn(t, inv.invite+"\n", "join", "--name", "balrog", "--host-key", host,
		"--state-dir", stateDir, "--trust-file", filepath.Join(dir, "no-trust.json"))
	if code != 0 {
		t.Fatalf("join: code=%d stderr=%q", code, errs)
	}
	if c := <-inv.code; c != 0 {
		t.Fatalf("invite: code=%d stderr=%q", c, inv.stderr.String())
	}
	out := strings.Join(<-inv.rest, "\n")
	if !strings.Contains(out, "balrog joined") || strings.Contains(out, "gave the runner the sink record") {
		t.Errorf("invite's output %q, want it to say balrog joined and nothing of the sink record", out)
	}
	if !strings.Contains(inv.stderr.String(), `runner "balrog" does not hold the sink record yet`) {
		t.Errorf("invite's stderr %q does not warn that balrog lacks the sink record", inv.stderr.String())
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
	checkSinkJoin(t, configPath, agent)
}

func checkSinkJoin(t *testing.T, configPath string, agent *trusttest.Agent) {
	t.Helper()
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
	out = strings.Join(<-inv.rest, "\n")
	if !strings.Contains(out, "sink collector joined") {
		t.Errorf("invite's output %q does not say the sink joined", out)
	}
	// No sink service runs here, so invite tries to send it the runner list
	// until it gives up, and says how to send it later.
	if strings.Contains(out, "sent the sink the runner list") || !strings.Contains(inv.stderr.String(), "run `allmyram sync-sink --config "+laptopdir.ShellWord(configPath)+"`") {
		t.Errorf("invite --sink: stdout %q, stderr %q; want a warning naming `allmyram sync-sink` after the runner list could not be sent", out, inv.stderr.String())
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
