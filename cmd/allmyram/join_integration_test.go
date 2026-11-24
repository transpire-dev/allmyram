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

	"allmyram/internal/laptopdir"
)

// `allmyram invite` and `allmyram join` over real tailcat: the runner saves
// its state and prints a bundle that install-step write-trust accepts, and
// the laptop records the runner.
func TestInviteAndJoinOverTailcat(t *testing.T) {
	configPath, _ := laptopWithDayKey(t, time.Hour)
	claimTerminal(t)

	pr, pw := io.Pipe()
	var inviteErr bytes.Buffer
	inviteCode := make(chan int, 1)
	go func() {
		defer pw.Close()
		inviteCode <- run([]string{"invite", "--config", configPath, "--tailnet-peer", "100.64.1.2"}, strings.NewReader("y\n"), pw, &inviteErr)
	}()
	var inviteOut []string
	var invite string
	sc := bufio.NewScanner(pr)
	for invite == "" && sc.Scan() {
		inviteOut = append(inviteOut, sc.Text())
		if strings.HasPrefix(sc.Text(), "allmyram-invite-v1:") {
			invite = sc.Text()
		}
	}
	if invite == "" {
		t.Fatalf("invite printed no invite: stdout %q stderr %q", inviteOut, inviteErr.String())
	}
	rest := make(chan []string, 1)
	go func() {
		var lines []string
		for sc.Scan() {
			lines = append(lines, sc.Text())
		}
		rest <- lines
	}()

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
	if c := <-inviteCode; c != 0 {
		t.Fatalf("invite: code=%d stderr=%q", c, inviteErr.String())
	}
	if out := strings.Join(<-rest, "\n"); !strings.Contains(out, "smaug joined") {
		t.Errorf("invite's output %q does not say smaug joined", out)
	}
	m := regexp.MustCompile(`fingerprint: (\S+)`).FindStringSubmatch(errs)
	if m == nil {
		t.Fatalf("join showed no fingerprint: %q", errs)
	}
	if fp := m[1]; !strings.Contains(inviteErr.String(), "fingerprint "+fp+"?") {
		t.Errorf("the screens differ: join showed %q, invite asked %q", fp, inviteErr.String())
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
