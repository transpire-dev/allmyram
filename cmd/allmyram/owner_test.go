// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"tailscale.com/types/key"

	"allmyram.org/internal/join"
	"allmyram.org/internal/laptopdir"
	"allmyram.org/internal/owner"
	"allmyram.org/internal/skew"
	"allmyram.org/internal/trust"
	"allmyram.org/internal/trust/trusttest"
	"allmyram.org/internal/version"
)

func TestRemovedCommandsFail(t *testing.T) {
	for _, args := range [][]string{{"ca", "init", "--dir", t.TempDir()}, {"keygen", "--out", filepath.Join(t.TempDir(), "k")}} {
		code, _, errs := runCmd(t, args...)
		if code != 2 || !strings.Contains(errs, "unknown command") {
			t.Errorf("%v: code=%d stderr=%q, want 2 with unknown command", args, code, errs)
		}
	}
}

func TestOwnerCommandsHelp(t *testing.T) {
	for _, tc := range []struct {
		args  []string
		flags []string
	}{
		{[]string{"init", "-h"}, []string{"-owner-key", "-agent-socket", "-new-owner", "-json", "-config"}},
		{[]string{"setup-state", "-h"}, []string{"-config"}},
		{[]string{"invite", "-h"}, []string{"-sink", "-config"}},
		{[]string{"revoke", "-h"}, []string{"-config"}},
		{[]string{"rotate-client-key", "-h"}, []string{"-config"}},
		{[]string{"renew", "-h"}, []string{"-config"}},
		{[]string{"remove", "-h"}, []string{"-config"}},
		{[]string{"renew-day-key", "-h"}, []string{"-config"}},
		{[]string{"info", "-h"}, []string{"-config"}},
		{[]string{"sync-sink", "-h"}, []string{"-config"}},
	} {
		code, out, errs := runCmd(t, tc.args...)
		if code != 0 || out != "" {
			t.Errorf("%v: code=%d stdout=%q", tc.args, code, out)
		}
		for _, want := range append([]string{"usage: allmyram " + tc.args[0], "Use ", "flags:"}, tc.flags...) {
			if !strings.Contains(errs, want) {
				t.Errorf("%v: stderr lacks %q: %q", tc.args, want, errs)
			}
		}
	}
}

func TestOwnerCommandsUsageErrors(t *testing.T) {
	for _, args := range [][]string{
		{"revoke"},
		{"revoke", "a", "b"},
		{"renew"},
		{"remove"},
		{"rotate-client-key", "stray"},
		{"info", "stray"},
		{"sync-sink", "stray"},
		{"invite", "--tailnet-peer", "nope"},
	} {
		code, _, errs := runCmd(t, args...)
		if code != 2 {
			t.Errorf("%v: code=%d stderr=%q, want 2", args, code, errs)
		}
	}
}

func TestInitCommand(t *testing.T) {
	agent := trusttest.StartAgent(t)
	ownerPub := agent.AddEd25519Owner(t)
	configPath := filepath.Join(t.TempDir(), "allmyram", "client.json")
	code, out, errs := runCmd(t, "init", "--config", configPath, "--agent-socket", agent.Socket, "--owner-key", ssh.FingerprintSHA256(ownerPub))
	if code != 0 {
		t.Fatalf("init: code=%d stderr=%q", code, errs)
	}
	if !strings.Contains(out, ssh.FingerprintSHA256(ownerPub)) || !strings.Contains(out, "client key") {
		t.Errorf("init output %q should name the owner key and the client key", out)
	}
	if _, err := os.Stat(configPath); err != nil {
		t.Errorf("init wrote no client.json: %v", err)
	}
	if agent.Signs() != 2 {
		t.Errorf("init asked for %d signatures, want 2", agent.Signs())
	}

	other := agent.AddEd25519Owner(t)
	code, _, errs = runCmd(t, "init", "--config", configPath, "--agent-socket", agent.Socket, "--owner-key", ssh.FingerprintSHA256(other))
	if code != 1 || !strings.Contains(errs, "--new-owner") {
		t.Errorf("init over another owner without --new-owner: code=%d stderr=%q, want 1 naming --new-owner", code, errs)
	}
}

func TestInitReportsDroppedRunners(t *testing.T) {
	configPath, agent := laptopWithDayKey(t, time.Hour)
	addSink(t, configPath, "collector")
	other := agent.AddEd25519Owner(t)
	code, out, errs := runCmd(t, "init", "--config", configPath, "--agent-socket", agent.Socket, "--owner-key", ssh.FingerprintSHA256(other), "--new-owner")
	if code != 0 {
		t.Fatalf("init --new-owner: code=%d stderr=%q", code, errs)
	}
	if !strings.Contains(out, "smaug") || !strings.Contains(out, "rejoin") || !strings.Contains(out, "`allmyram invite --config "+laptopdir.ShellWord(configPath)+"`") {
		t.Errorf("init --new-owner output %q should say smaug must rejoin, with `allmyram invite` for this config", out)
	}
	if !strings.Contains(out, "dropped sinks") || !strings.Contains(out, "collector") || !strings.Contains(out, "`allmyram invite --config "+laptopdir.ShellWord(configPath)+" --sink`") || !strings.Contains(out, "`sudo allmyram-warden install --role sink --name NAME --join` (`allmyram install --role sink --name NAME --join` on a Mac)") || strings.Contains(out, "join --sink") {
		t.Errorf("init --new-owner output %q should say the sink collector must rejoin", out)
	}
}

// addSink names a sink called name in the laptop's client.json, at an
// address nothing answers, and returns its client node key.
func addSink(t *testing.T, configPath, name string) key.NodePublic {
	t.Helper()
	dir, err := laptopdir.Open(configPath)
	if err != nil {
		t.Fatal(err)
	}
	node := key.NewNode().Public()
	err = dir.UpdateConfig(func(c *laptopdir.Config) error {
		return c.AddSink(name, laptopdir.SinkEntry{
			Address: unreachable, HostKey: authorizedLine(trusttest.HybridSigner(t).PublicKey()), ClientNodeKey: node.String(),
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	return node
}

// infoLine returns the line of info's output that starts with label.
func infoLine(t *testing.T, out, label string) string {
	t.Helper()
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, label) {
			return line
		}
	}
	t.Errorf("info output has no %q line:\n%s", label, out)
	return ""
}

func TestInfoOutput(t *testing.T) {
	configPath, agent := laptopWithDayKey(t, time.Hour)
	dir, err := laptopdir.Open(configPath)
	if err != nil {
		t.Fatal(err)
	}
	ownerPub, err := dir.OwnerPub()
	if err != nil {
		t.Fatal(err)
	}
	if err := dir.RecordHostExpiry("smaug", time.Now().Add(29*24*time.Hour+time.Hour)); err != nil {
		t.Fatal(err)
	}
	err = dir.UpdateConfig(func(c *laptopdir.Config) error {
		c.Runners["balrog"] = laptopdir.RunnerEntry{Address: unreachable, HostKey: authorizedLine(trusttest.HybridSigner(t).PublicKey())}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	addSink(t, configPath, "collector")
	before := agent.Signs()
	code, out, errs := runCmd(t, "info", "--config", configPath)
	if code != 0 {
		t.Fatalf("info: code=%d stderr=%q", code, errs)
	}
	if agent.Signs() != before {
		t.Error("info asked the agent to sign")
	}
	if lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n"); len(lines) != 11 {
		t.Errorf("info printed %d lines, want 11 (allmyram, owner, agent, client key, day key, client cert, 2 runners, a sink, revocations, laptop clock):\n%s", len(lines), out)
	}
	checks := []struct{ label, want string }{
		{"allmyram:", version.Summary()},
		{"owner key:", ssh.FingerprintSHA256(ownerPub)},
		{"agent:", "offers the owner key"},
		{"client key:", "approval valid, not revoked"},
		{"day key:", "left"},
		{"client cert:", "left"},
		{"runner balrog:", "not seen yet"},
		{"runner smaug:", "29d"},
		{"sink collector:", "host certificate not seen yet"},
		{"revocations:", "0"},
		{"laptop clock:", "not measured (no disagreement seen)"},
	}
	for _, c := range checks {
		if line := infoLine(t, out, c.label); !strings.Contains(line, c.want) {
			t.Errorf("info %q line %q lacks %q", c.label, line, c.want)
		}
	}
	if strings.Index(out, "runner balrog:") > strings.Index(out, "runner smaug:") {
		t.Errorf("runners are not sorted by name:\n%s", out)
	}

	// An agent that no longer offers the owner key, or cannot be reached.
	if err := agent.RemoveAll(); err != nil {
		t.Fatal(err)
	}
	_, out, _ = runCmd(t, "info", "--config", configPath)
	if line := infoLine(t, out, "agent:"); !strings.Contains(line, "does not offer the owner key") {
		t.Errorf("agent line %q, want it to say the owner key is missing", line)
	}
	err = dir.UpdateConfig(func(c *laptopdir.Config) error {
		c.OwnerAgentSocket = filepath.Join(t.TempDir(), "gone.sock")
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	code, out, _ = runCmd(t, "info", "--config", configPath)
	if line := infoLine(t, out, "agent:"); code != 0 || !strings.Contains(line, "cannot be reached") {
		t.Errorf("info with no agent: code=%d agent line %q, want 0 and cannot be reached", code, line)
	}
}

func TestDescribeExpiry(t *testing.T) {
	now := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		end  time.Time
		want string
	}{
		{time.Time{}, "none"},
		{now.Add(-time.Minute), "expired"},
		{now.Add(23*time.Hour + 59*time.Minute), "23h59m left"},
		{now.Add(29*24*time.Hour + 3*time.Hour), "29d3h left"},
	} {
		if got := describeExpiry(tc.end, now); !strings.Contains(got, tc.want) {
			t.Errorf("describeExpiry(%v) = %q, want it to contain %q", tc.end, got, tc.want)
		}
	}
}

func TestRevokeParsesKeyFileAndLine(t *testing.T) {
	spare := trusttest.Ed25519Signer(t).PublicKey()
	file := filepath.Join(t.TempDir(), "spare.pub")
	if err := os.WriteFile(file, append(ssh.MarshalAuthorizedKey(spare)[:len(ssh.MarshalAuthorizedKey(spare))-1], []byte(" spare@laptop\n")...), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, arg := range []string{file, authorizedLine(spare), " " + authorizedLine(spare) + " comment\n"} {
		k, err := parseRevokeKey(arg)
		if err != nil || !keysEqual(k, spare) {
			t.Errorf("parseRevokeKey(%q) = %v, %v; want the spare key", arg, k, err)
		}
	}
	for _, arg := range []string{filepath.Join(t.TempDir(), "missing.pub"), "ssh-ed25519 AAAAnotbase64"} {
		if _, err := parseRevokeKey(arg); err == nil {
			t.Errorf("parseRevokeKey(%q) succeeded", arg)
		}
	}
	if _, err := parseRevokeKey(file + "x"); err == nil || !strings.Contains(err.Error(), file+"x") {
		t.Errorf("a missing file's error %v should name it", err)
	}
}

func TestRevokeCommand(t *testing.T) {
	configPath, agent := laptopWithDayKey(t, time.Hour)
	spare := trusttest.Ed25519Signer(t).PublicKey()
	file := filepath.Join(t.TempDir(), "spare.pub")
	if err := os.WriteFile(file, ssh.MarshalAuthorizedKey(spare), 0o644); err != nil {
		t.Fatal(err)
	}
	before := agent.Signs()
	code, out, errs := runCmd(t, "revoke", "--config", configPath, file)
	if code != 0 {
		t.Fatalf("revoke: code=%d stderr=%q", code, errs)
	}
	if agent.Signs()-before != 1 {
		t.Errorf("revoke asked for %d signatures, want 1", agent.Signs()-before)
	}
	if !strings.Contains(out+errs, "smaug") || !strings.Contains(errs, "not reached") {
		t.Errorf("revoke should name smaug as not reached: stdout=%q stderr=%q", out, errs)
	}
	// The same key again, as a line, is pushed without a prompt.
	code, _, errs = runCmd(t, "revoke", "--config", configPath, authorizedLine(spare))
	if code != 0 || agent.Signs()-before != 1 {
		t.Errorf("revoke again: code=%d stderr=%q signs=%d", code, errs, agent.Signs()-before)
	}
	_, out, _ = runCmd(t, "info", "--config", configPath)
	if line := infoLine(t, out, "revocations:"); !strings.Contains(line, "1") {
		t.Errorf("after revoke, info says %q", line)
	}

	code, _, errs = runCmd(t, "revoke", "--config", configPath, "not a key")
	if code != 1 || !strings.Contains(errs, "not a key") {
		t.Errorf("revoke of garbage: code=%d stderr=%q", code, errs)
	}
}

func TestRotateClientKeyCommand(t *testing.T) {
	configPath, agent := laptopWithDayKey(t, time.Hour)
	_, out, _ := runCmd(t, "info", "--config", configPath)
	oldLine := infoLine(t, out, "client key:")
	code, out, errs := runCmd(t, "rotate-client-key", "--config", configPath)
	if code != 0 {
		t.Fatalf("rotate-client-key: code=%d stderr=%q", code, errs)
	}
	if !strings.Contains(errs, "smaug") {
		t.Errorf("rotate-client-key should name smaug as not reached: stdout=%q stderr=%q", out, errs)
	}
	_, info, _ := runCmd(t, "info", "--config", configPath)
	if infoLine(t, info, "client key:") == oldLine {
		t.Error("the client key did not change")
	}

	// The owner refuses the old key's revocation: the paste-able revoke
	// line is printed and the command fails.
	agent.RefuseAfter(1)
	// The agent server logs the refused request.
	var logged strings.Builder
	log.SetOutput(&logged)
	defer log.SetOutput(os.Stderr)
	code, _, errs = runCmd(t, "rotate-client-key", "--config", configPath)
	if !strings.Contains(logged.String(), "trusttest: signing refused") {
		t.Errorf("the agent did not log the refusal: %q", logged.String())
	}
	if code != 1 || !strings.Contains(errs, "allmyram revoke --config "+laptopdir.ShellWord(configPath)+" 'ssh-mldsa87-p384 ") {
		t.Errorf("rotate with the revocation refused: code=%d stderr=%q, want 1 with the revoke line", code, errs)
	}
}

func TestRemoveCommand(t *testing.T) {
	configPath, _ := laptopWithDayKey(t, time.Hour)
	code, out, errs := runCmd(t, "remove", "--config", configPath, "smaug")
	if code != 0 || out != "removed smaug\n" || errs != "" {
		t.Errorf("remove smaug: code=%d stdout=%q stderr=%q", code, out, errs)
	}
	_, out, _ = runCmd(t, "info", "--config", configPath)
	if strings.Contains(out, "runner smaug") {
		t.Errorf("smaug is still listed after remove:\n%s", out)
	}
	if code, _, errs := runCmd(t, "remove", "--config", configPath, "smaug"); code != 1 || !strings.Contains(errs, "smaug") {
		t.Errorf("removing an unknown runner: code=%d stderr=%q", code, errs)
	}
}

// Removing a runner while the sink cannot be reached still removes it, with
// one warning saying how to send the sink its runner list later.
func TestRemoveRunnerWarnsOfUnreachableSink(t *testing.T) {
	configPath, _ := laptopWithDayKey(t, time.Hour)
	setSink(t, configPath, addSink(t, configPath, "collector"))
	code, out, errs := runCmd(t, "remove", "--config", configPath, "smaug")
	if code != 0 || out != "removed smaug\n" {
		t.Errorf("remove smaug: code=%d stdout=%q stderr=%q, want 0", code, out, errs)
	}
	lines := strings.Split(strings.TrimSuffix(errs, "\n"), "\n")
	if len(lines) != 1 || !strings.Contains(lines[0], "warning") || !strings.Contains(lines[0], "`allmyram sync-sink --config "+laptopdir.ShellWord(configPath)+"`") {
		t.Errorf("stderr %q, want one warning naming sync-sink", errs)
	}
}

// A revocation the sink cannot be reached for still succeeds, with a
// warning saying how to send it later; so does rotating the client key.
func TestRevocationsWarnOfUnreachableSink(t *testing.T) {
	configPath, _ := laptopWithDayKey(t, time.Hour)
	setSink(t, configPath, addSink(t, configPath, "collector"))
	for _, args := range [][]string{
		{"revoke", "--config", configPath, authorizedLine(trusttest.Ed25519Signer(t).PublicKey())},
		{"rotate-client-key", "--config", configPath},
	} {
		code, _, errs := runCmd(t, args...)
		if code != 0 || !strings.Contains(errs, `warning: the sink has not got the revocations`) || !strings.Contains(errs, "`allmyram sync-sink --config "+laptopdir.ShellWord(configPath)+"`") {
			t.Errorf("%s: code=%d stderr=%q, want 0 with a warning naming sync-sink", args[0], code, errs)
		}
	}
}

// Removing a sink the runners' record does not name drops it without a
// prompt; removing the one it names signs a record naming no sink (one
// prompt) and says which runners it reached.
func TestRemoveSinkCommand(t *testing.T) {
	configPath, agent := laptopWithDayKey(t, time.Hour)
	addSink(t, configPath, "old")
	before := agent.Signs()
	code, out, errs := runCmd(t, "remove", "--config", configPath, "old")
	if code != 0 || out != "removed sink old\n" || errs != "" || agent.Signs() != before {
		t.Errorf("remove old: code=%d stdout=%q stderr=%q signs=%d", code, out, errs, agent.Signs()-before)
	}

	setSink(t, configPath, addSink(t, configPath, "collector"))
	before = agent.Signs()
	code, out, errs = runCmd(t, "remove", "--config", configPath, "collector")
	if code != 0 || agent.Signs()-before != 1 {
		t.Fatalf("remove collector: code=%d signs=%d stderr=%q, want 0 with one prompt", code, agent.Signs()-before, errs)
	}
	if !strings.Contains(out, "removed sink collector; the runners now have no sink") {
		t.Errorf("stdout %q", out)
	}
	for _, want := range []string{"allmyram remove: not reached: smaug", "runners not reached keep their old sink until the laptop next connects to them"} {
		if !strings.Contains(errs, want) {
			t.Errorf("stderr %q lacks %q", errs, want)
		}
	}
	_, out, _ = runCmd(t, "info", "--config", configPath)
	if strings.Contains(out, "sink collector") {
		t.Errorf("collector is still listed after remove:\n%s", out)
	}
}

// setSink makes the sink with client key node the runners' sink, as a sink
// join does (one prompt; the push reaches no runner).
func setSink(t *testing.T, configPath string, node key.NodePublic) {
	t.Helper()
	laptop, err := owner.Open(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := laptop.SetSink(context.Background(), node); err != nil {
		t.Fatal(err)
	}
}

func TestSyncSinkCommand(t *testing.T) {
	configPath, _ := laptopWithDayKey(t, time.Hour)
	const none = "no sink to send the runner list to: the laptop's sink record names none in client.json\n"
	code, out, errs := runCmd(t, "sync-sink", "--config", configPath)
	if code != 0 || out != none || errs != "" {
		t.Errorf("sync-sink without a sink: code=%d stdout=%q stderr=%q", code, out, errs)
	}
	// A sink the record does not name is not the runners' sink.
	node := addSink(t, configPath, "collector")
	code, out, errs = runCmd(t, "sync-sink", "--config", configPath)
	if code != 0 || out != none || errs != "" {
		t.Errorf("sync-sink with a sink not in use: code=%d stdout=%q stderr=%q", code, out, errs)
	}
	setSink(t, configPath, node)
	code, out, errs = runCmd(t, "sync-sink", "--config", configPath)
	if code != 1 || out != "" || !strings.HasPrefix(errs, "allmyram sync-sink: ") || !strings.Contains(errs, `sink "collector"`) {
		t.Errorf("sync-sink with the sink unreachable: code=%d stdout=%q stderr=%q, want 1 naming it", code, out, errs)
	}
}

func TestRenewCommandFailureNamesTheRunner(t *testing.T) {
	configPath, _ := laptopWithDayKey(t, time.Hour)
	code, out, errs := runCmd(t, "renew", "--config", configPath, "smaug")
	if code != 1 || out != "" || !strings.Contains(errs, "smaug") {
		t.Errorf("renew of an unreachable runner: code=%d stdout=%q stderr=%q, want 1 naming smaug", code, out, errs)
	}
	// The failure is renew's dial to smaug's address, which never parses.
	if !strings.Contains(errs, `could not reach runner "smaug"`) {
		t.Errorf("renew's error %q does not say it could not reach smaug", errs)
	}
}

func TestRenewDayKeyCommand(t *testing.T) {
	configPath, agent := laptopWithDayKey(t, 2*time.Hour)
	before := agent.Signs()
	code, out, errs := runCmd(t, "renew-day-key", "--config", configPath)
	if code != 0 || !strings.Contains(out, "23h") {
		t.Errorf("renew-day-key: code=%d stdout=%q stderr=%q, want 0 with about 24h left", code, out, errs)
	}
	if agent.Signs()-before != 1 {
		t.Errorf("renew-day-key asked for %d signatures, want 1", agent.Signs()-before)
	}
}

// A renewal reads back the day key alone: a fault elsewhere in the
// laptop's files, such as an unreadable host-expiry.json, doesn't hide its
// new end.
func TestRenewDayKeyCommandSaysTheEndWhateverElseCannotBeRead(t *testing.T) {
	configPath, agent := laptopWithDayKey(t, 2*time.Hour)
	if err := os.Mkdir(filepath.Join(filepath.Dir(configPath), laptopdir.HostExpiryFile), 0o700); err != nil {
		t.Fatal(err)
	}
	before := agent.Signs()
	code, out, errs := runCmd(t, "renew-day-key", "--config", configPath)
	if code != 0 || !strings.Contains(out, "23h") || errs != "" {
		t.Errorf("renew-day-key: code=%d stdout=%q stderr=%q, want 0 with about 24h left and no warning", code, out, errs)
	}
	if agent.Signs()-before != 1 {
		t.Errorf("renew-day-key asked for %d signatures, want 1", agent.Signs()-before)
	}
}

// A renewal that worked exits 0 even when its end can't be read back, so a
// caller such as Hoard doesn't take it for a failure; it says so on stderr.
func TestSayRenewedWhenTheEndCannotBeRead(t *testing.T) {
	var out, errs bytes.Buffer
	if code := sayRenewed(&out, &errs, time.Time{}, errors.New("day-key-cert.pub: no key found")); code != 0 {
		t.Errorf("sayRenewed = %d, want 0", code)
	}
	if out.String() != "day key: renewed\n" {
		t.Errorf("stdout = %q, want %q", out.String(), "day key: renewed\n")
	}
	if want := "allmyram renew-day-key: warning: the new day key's end could not be read: day-key-cert.pub: no key found\n"; errs.String() != want {
		t.Errorf("stderr = %q, want %q", errs.String(), want)
	}
}

func TestInviteNeedsTerminal(t *testing.T) {
	prev := stdinIsTerminal
	stdinIsTerminal = func() bool { return false }
	t.Cleanup(func() { stdinIsTerminal = prev })
	configPath, agent := laptopWithDayKey(t, time.Hour)
	before := agent.Signs()
	start := time.Now()
	code, out, errs := runCmd(t, "invite", "--config", configPath)
	if code != 1 || out != "" || !strings.Contains(errs, "terminal") {
		t.Errorf("invite without a terminal: code=%d stdout=%q stderr=%q, want 1 saying it needs a terminal", code, out, errs)
	}
	if time.Since(start) > 2*time.Second || agent.Signs() != before {
		t.Error("invite did work before refusing")
	}
}

func TestApprovePrompt(t *testing.T) {
	for _, tc := range []struct {
		answer      string
		replacement bool
		want        bool
		prompt      string
	}{
		{"y\n", false, true, "Approve smaug (new runner), fingerprint ABCD-EFGH? [y/N] "},
		{"YES\n", true, true, "Approve smaug (replacement for smaug), fingerprint ABCD-EFGH? [y/N] "},
		{"\n", false, false, ""},
		{"n\n", false, false, ""},
		{"", false, false, ""},
	} {
		var stderr strings.Builder
		got, err := askApproval(strings.NewReader(tc.answer), &stderr, trust.RoleRunner, "smaug", tc.replacement, "ABCD-EFGH")
		if err != nil || got != tc.want {
			t.Errorf("answer %q: askApproval = %v, %v; want %v", tc.answer, got, err, tc.want)
		}
		if tc.prompt != "" && stderr.String() != tc.prompt {
			t.Errorf("prompt = %q, want %q", stderr.String(), tc.prompt)
		}
	}
}

// How an invite ended, as Wait reports it: joined, recorded with the
// acknowledgement lost (still 0, said once), or refused (1).
func TestReportInvite(t *testing.T) {
	smaug := join.Pending{Name: "smaug"}
	var out, errb strings.Builder
	if code := reportInvite("", smaug, nil, &out, &errb); code != 0 || out.String() != "smaug joined\n" || errb.String() != "" {
		t.Errorf("joined: code=%d stdout=%q stderr=%q", code, out.String(), errb.String())
	}

	out.Reset()
	errb.Reset()
	ackLost := fmt.Errorf("runner %q is recorded on the laptop; the runner may not have heard back, so check that its join finished: %w", "smaug", join.ErrAckLost)
	code := reportInvite("/srv/laptop/client.json", smaug, ackLost, &out, &errb)
	if code != 0 {
		t.Errorf("ack lost: code=%d, want 0", code)
	}
	if out.String() != "" {
		t.Errorf("ack lost: stdout %q, want nothing: stderr already says the runner is recorded", out.String())
	}
	for _, want := range []string{"recorded on the laptop", "may not have heard back", "If allmyram-warden install on smaug did not finish, run `allmyram invite --config /srv/laptop/client.json` and `allmyram-warden install --join` again."} {
		if !strings.Contains(errb.String(), want) {
			t.Errorf("ack lost: stderr %q lacks %q", errb.String(), want)
		}
	}

	out.Reset()
	errb.Reset()
	if code := reportInvite("", join.Pending{}, join.ErrRefused, &out, &errb); code != 1 || out.String() != "" || !strings.Contains(errb.String(), "refused") {
		t.Errorf("refused: code=%d stdout=%q stderr=%q, want 1 saying refused", code, out.String(), errb.String())
	}
}

// info shows the laptop's last measurement of its clock without measuring,
// and says when the measurement is off.
func TestInfoShowsLaptopClock(t *testing.T) {
	configPath, _ := laptopWithDayKey(t, time.Hour)
	dir, err := laptopdir.Open(configPath)
	if err != nil {
		t.Fatal(err)
	}
	taken := time.Now().Add(-10 * time.Minute)
	skew.LaptopOffset(dir.File(laptopdir.ClockOffsetFile), "time.example.org",
		func(string) (time.Duration, error) { return -7 * time.Minute, nil }, taken)
	_, out, _ := runCmd(t, "info", "--config", configPath)
	line := infoLine(t, out, "laptop clock:")
	if !strings.Contains(line, "7m0s slow by NTP") || !strings.Contains(line, taken.Local().Format("2006-01-02 15:04")) {
		t.Errorf("laptop clock line %q, want the measurement and when it was taken", line)
	}
	failed := taken.Add(-2 * time.Hour)
	if err := os.Remove(dir.File(laptopdir.ClockOffsetFile)); err != nil {
		t.Fatal(err)
	}
	skew.LaptopOffset(dir.File(laptopdir.ClockOffsetFile), "time.example.org",
		func(string) (time.Duration, error) { return 0, errors.New("timeout") }, failed)
	_, out, _ = runCmd(t, "info", "--config", configPath)
	if line := infoLine(t, out, "laptop clock:"); !strings.Contains(line, "last check failed at "+failed.Local().Format("2006-01-02 15:04")) {
		t.Errorf("laptop clock line %q, want the failed check and its time", line)
	}
	err = dir.UpdateConfig(func(c *laptopdir.Config) error { c.NTPServer = "off"; return nil })
	if err != nil {
		t.Fatal(err)
	}
	_, out, _ = runCmd(t, "info", "--config", configPath)
	if line := infoLine(t, out, "laptop clock:"); !strings.Contains(line, "ntp_server is off") {
		t.Errorf("laptop clock line %q, want it to say NTP is off", line)
	}
}

// The laptop's output says "sink" for a sink: the approval prompt, how the
// invite ended, and which runners the new sink record reached.
func TestInviteOutputNamesSink(t *testing.T) {
	var stderr strings.Builder
	if _, err := askApproval(strings.NewReader("y\n"), &stderr, trust.RoleSink, "collector", false, "ABCD-EFGH"); err != nil {
		t.Fatal(err)
	}
	if want := "Approve collector (new sink), fingerprint ABCD-EFGH? [y/N] "; stderr.String() != want {
		t.Errorf("prompt = %q, want %q", stderr.String(), want)
	}

	collector := join.Pending{Role: trust.RoleSink, Name: "collector"}
	var out, errb strings.Builder
	if code := reportInvite("", collector, nil, &out, &errb); code != 0 || out.String() != "sink collector joined\n" || errb.String() != "" {
		t.Errorf("joined: code=%d stdout=%q stderr=%q", code, out.String(), errb.String())
	}
	out.Reset()
	errb.Reset()
	if code := reportInvite("", collector, fmt.Errorf("lost: %w", join.ErrAckLost), &out, &errb); code != 0 ||
		!strings.Contains(errb.String(), "If the install on collector did not finish, run `allmyram invite --sink` and `sudo allmyram-warden install --role sink --name collector --join` (`allmyram install --role sink --name collector --join` on a Mac) again.") {
		t.Errorf("ack lost: code=%d stderr=%q", code, errb.String())
	}

	out.Reset()
	errb.Reset()
	printSinkPush(&out, &errb, "invite", owner.PushReport{
		Reached:    []string{"a"},
		NotReached: map[string]error{"b": errors.New("asleep")},
	})
	if out.String() != "reached: a\n" {
		t.Errorf("stdout %q", out.String())
	}
	for _, want := range []string{"allmyram invite: not reached: b: asleep", "runners not reached keep their old sink until the laptop next connects to them"} {
		if !strings.Contains(errb.String(), want) {
			t.Errorf("stderr %q lacks %q", errb.String(), want)
		}
	}
	if strings.Contains(errb.String(), "revoked") {
		t.Errorf("stderr %q speaks of revocations", errb.String())
	}

	// reportSinkSet exits 1 when making the sink the runners' sink failed.
	out.Reset()
	errb.Reset()
	sinkErr := errors.New(`sink "collector" is recorded on the laptop, but making it the runners' sink failed: no agent`)
	if code := reportSinkSet(owner.PushReport{}, sinkErr, &out, &errb); code != 1 || out.String() != "" ||
		errb.String() != "allmyram invite: "+sinkErr.Error()+"\n" {
		t.Errorf("sink not set: code=%d stdout=%q stderr=%q, want 1 with the error", code, out.String(), errb.String())
	}
	out.Reset()
	errb.Reset()
	if code := reportSinkSet(owner.PushReport{Reached: []string{"a"}}, nil, &out, &errb); code != 0 || out.String() != "reached: a\n" {
		t.Errorf("sink set: code=%d stdout=%q stderr=%q", code, out.String(), errb.String())
	}
}

// A newly joined sink that never takes the runner list is a warning naming
// sync-sink, and invite still exits 0: the sink joined and is set.
func TestReportSinkSync(t *testing.T) {
	var out, errb strings.Builder
	err := errors.New("could not send the sink the runner list: context canceled; once the sink's service runs, run `allmyram sync-sink`")
	if code := reportSinkSync(err, &out, &errb); code != 0 || out.String() != "" ||
		errb.String() != "allmyram invite: warning: "+err.Error()+"\n" {
		t.Errorf("failed: code=%d stdout=%q stderr=%q, want 0 with the warning", code, out.String(), errb.String())
	}
	out.Reset()
	errb.Reset()
	if code := reportSinkSync(nil, &out, &errb); code != 0 || out.String() != "sent the sink the runner list\n" || errb.String() != "" {
		t.Errorf("sent: code=%d stdout=%q stderr=%q", code, out.String(), errb.String())
	}
}

// A newly joined runner that never takes the sink record is a warning, and
// invite still exits 0: the runner joined.
func TestReportRunnerSinkRecord(t *testing.T) {
	var out, errb strings.Builder
	err := errors.New(`runner "smaug" does not hold the sink record yet, so the sink can't collect from it: context canceled; it gets the record the next time the laptop connects to it`)
	if code := reportRunnerSinkRecord(err, &out, &errb); code != 0 || out.String() != "" ||
		errb.String() != "allmyram invite: warning: "+err.Error()+"\n" {
		t.Errorf("failed: code=%d stdout=%q stderr=%q, want 0 with the warning", code, out.String(), errb.String())
	}
	out.Reset()
	errb.Reset()
	if code := reportRunnerSinkRecord(nil, &out, &errb); code != 0 || out.String() != "gave the runner the sink record\n" || errb.String() != "" {
		t.Errorf("given: code=%d stdout=%q stderr=%q", code, out.String(), errb.String())
	}
}

func TestPushReportWarnsOfSinkRecordFailures(t *testing.T) {
	var stdout, stderr strings.Builder
	printPushReport(&stdout, &stderr, "revoke", owner.PushReport{
		Reached:          []string{"a", "b"},
		SinkRecordFailed: map[string]error{"b": errors.New("disk full")},
	})
	if stdout.String() != "reached: a, b\n" {
		t.Errorf("stdout %q", stdout.String())
	}
	want := "allmyram revoke: warning: b did not take the sink record, and gets it on the next connection: disk full\n"
	if stderr.String() != want {
		t.Errorf("stderr %q, want %q", stderr.String(), want)
	}
}

// The invite output tells a sink's owner to paste the invite into the
// install command, which is what runs the join on the sink.
func TestInviteOutputNamesTheInstallCommand(t *testing.T) {
	out := inviteOutput(true, join.Invite{})
	if !strings.Contains(out, "`sudo allmyram-warden install --role sink --name NAME --join` (`allmyram install --role sink --name NAME --join` on a Mac)") || strings.Contains(out, "join --sink") || !strings.HasSuffix(out, "\n"+join.Invite{}.String()+"\n") {
		t.Errorf("invite --sink output = %q", out)
	}
}

// revoke and rotate-client-key report the runners they could not reach on
// stderr, each line prefixed by the command's name, and say on stderr that
// those runners still admit the revoked key; stdout carries only what was
// reached. The command still exits 0.
func TestRevokeAndRotatePrintPushWarningsOnStderr(t *testing.T) {
	configPath, _ := laptopWithDayKey(t, time.Hour)
	spare := trusttest.Ed25519Signer(t).PublicKey()
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"revoke", []string{"revoke", "--config", configPath, authorizedLine(spare)}},
		{"rotate-client-key", []string{"rotate-client-key", "--config", configPath}},
	} {
		code, out, errs := runCmd(t, tc.args...)
		if code != 0 {
			t.Fatalf("%s: code=%d stderr=%q", tc.name, code, errs)
		}
		lines := strings.Split(strings.TrimSuffix(errs, "\n"), "\n")
		if len(lines) != 2 || !strings.HasPrefix(lines[0], "allmyram "+tc.name+": not reached: smaug: ") ||
			lines[1] != "allmyram "+tc.name+": runners not reached still admit the revoked key while its certificate lasts; they get the revocation on the next connection" {
			t.Errorf("%s: stderr %q, want the smaug line and then the summary", tc.name, errs)
		}
		if strings.Contains(out, "not reached") || strings.Contains(out, "reached:") {
			t.Errorf("%s: stdout %q reports runners; with none reached it should not", tc.name, out)
		}
	}
}

// A sink's host certificate with under client.HostRenewBefore left, or
// expired, comes with how to renew it; runners renew on any connection and
// get no such hint.
func TestInfoHintsSinkRenewal(t *testing.T) {
	now := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	info := owner.Info{
		Runners: []owner.MemberInfo{{Name: "smaug", HostCertExpires: now.Add(9 * 24 * time.Hour)}},
		Sinks: []owner.MemberInfo{
			{Name: "fresh", HostCertExpires: now.Add(20 * 24 * time.Hour)},
			{Name: "gone", HostCertExpires: now.Add(-time.Hour)},
			{Name: "short", HostCertExpires: now.Add(9 * 24 * time.Hour)},
		},
	}
	var b strings.Builder
	printInfo(&b, info, "", now)
	out := b.String()
	for _, c := range []struct{ label, want string }{
		{"sink short:", "(9d0h left); `allmyram renew short` renews it now"},
		{"sink gone:", "(expired); run `allmyram renew gone`"},
	} {
		if line := infoLine(t, out, c.label); !strings.Contains(line, c.want) {
			t.Errorf("info %q line %q lacks %q", c.label, line, c.want)
		}
	}
	// A laptop run with another config gets hints that name it, and the
	// flag comes before the sink's name.
	b.Reset()
	printInfo(&b, info, "/srv/laptop/client.json", now)
	for _, c := range []struct{ label, want string }{
		{"sink short:", "`allmyram renew --config /srv/laptop/client.json short` renews it now"},
		{"sink gone:", "run `allmyram renew --config /srv/laptop/client.json gone`"},
	} {
		if line := infoLine(t, b.String(), c.label); !strings.Contains(line, c.want) {
			t.Errorf("info with another config, %q line %q lacks %q", c.label, line, c.want)
		}
	}
	for _, label := range []string{"sink fresh:", "runner smaug:"} {
		if line := infoLine(t, out, label); strings.Contains(line, "renew") {
			t.Errorf("info %q line %q has a renewal hint", label, line)
		}
	}
}

// info's hints about the agent and a revoked client key name the command for
// the laptop's config, when it is not the default.
func TestInfoHintsNameTheConfig(t *testing.T) {
	info := owner.Info{OwnerFingerprint: "SHA256:owner", ClientKeyFingerprint: "SHA256:client", ClientKeyRevoked: true}
	for _, tc := range []struct{ configPath, init, rotate string }{
		{"", "`allmyram init --new-owner --owner-key SHA256:...`", "run `allmyram rotate-client-key`"},
		{"/srv/laptop/client.json", "`allmyram init --config /srv/laptop/client.json --new-owner --owner-key SHA256:...`", "run `allmyram rotate-client-key --config /srv/laptop/client.json`"},
	} {
		var b strings.Builder
		printInfo(&b, info, tc.configPath, time.Now())
		if !strings.Contains(infoLine(t, b.String(), "agent:"), tc.init) || !strings.Contains(infoLine(t, b.String(), "client key:"), tc.rotate) {
			t.Errorf("config %q: info\n%s\nwant %s and %s", tc.configPath, b.String(), tc.init, tc.rotate)
		}
	}
}

// A laptop at the default config path gets hints with no --config, whether
// or not the command was given the default path explicitly.
func TestHintsOfTheDefaultConfigNameNoConfig(t *testing.T) {
	for name, withFlag := range map[string]bool{"no flag": false, "the default as the flag": true} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			defaultPath, err := laptopdir.DefaultConfigPath()
			if err != nil {
				t.Fatal(err)
			}
			configPath, _ := laptopWithDayKeyAt(t, defaultPath, time.Hour)
			setSink(t, configPath, addSink(t, configPath, "collector"))
			args := []string{"remove", "smaug"}
			if withFlag {
				args = []string{"remove", "--config", defaultPath, "smaug"}
			}
			code, _, errs := runCmd(t, args...)
			if code != 0 || !strings.Contains(errs, "run `allmyram sync-sink` to send it again") || strings.Contains(errs, "--config") {
				t.Errorf("%v: code=%d stderr=%q, want the warning to say to run `allmyram sync-sink`, with no --config", args, code, errs)
			}
		})
	}
}

// scratchHome points HOME at a short scratch directory, where Hoard's socket
// path still fits a unix socket's length limit, so that init never looks at
// the real Hoard.
func scratchHome(t *testing.T) string {
	t.Helper()
	home, err := os.MkdirTemp("/tmp", "h")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	t.Setenv("HOME", home)
	return home
}

func TestInitCommandWithoutKeyNeedsHoard(t *testing.T) {
	scratchHome(t)
	configPath := filepath.Join(t.TempDir(), "allmyram", "client.json")
	code, _, errs := runCmd(t, "init", "--config", configPath)
	if code != 1 {
		t.Errorf("init without a key: code=%d stderr=%q, want 1", code, errs)
	}
	// Off a Mac there is no Hoard to name; the other text holds there too.
	if runtime.GOOS == "darwin" && !strings.Contains(errs, "open Hoard and choose Set Up, or pass --owner-key") {
		t.Errorf("stderr %q lacks the way forward", errs)
	}
	if _, err := os.Stat(filepath.Dir(configPath)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("init wrote files after a refusal (stat: %v)", err)
	}
}

func TestInitCommandUsesHoardKeyAndPrintsJSON(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("Hoard is a Mac app")
	}
	home := scratchHome(t)
	hoard := trusttest.StartAgent(t)
	ownerPub := hoard.AddP256Owner(t)
	socket := laptopdir.HoardAgentSocket(home)
	if err := os.MkdirAll(filepath.Dir(socket), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(hoard.Socket, socket); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(t.TempDir(), "allmyram", "client.json")
	code, out, errs := runCmd(t, "init", "--json", "--config", configPath)
	if code != 0 {
		t.Fatalf("init: code=%d stderr=%q", code, errs)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("init --json printed %q: %v", out, err)
	}
	if got["owner_fingerprint"] != ssh.FingerprintSHA256(ownerPub) || got["client_key_fingerprint"] == "" {
		t.Errorf("init --json = %v", got)
	}
	for _, k := range []string{"dropped_runners", "dropped_sinks"} {
		if list, ok := got[k].([]any); !ok || len(list) != 0 {
			t.Errorf("%s = %#v, want []", k, got[k])
		}
	}
	if !strings.Contains(out, `"dropped_runners":[]`) {
		t.Errorf("output %q should show an empty array, not null", out)
	}
}

// init --json names each dropped runner and sink in its own array.
func TestInitJSONReportsDroppedRunnersAndSinks(t *testing.T) {
	configPath, agent := laptopWithDayKey(t, time.Hour)
	addSink(t, configPath, "collector")
	other := agent.AddEd25519Owner(t)
	code, out, errs := runCmd(t, "init", "--json", "--config", configPath, "--agent-socket", agent.Socket, "--owner-key", ssh.FingerprintSHA256(other), "--new-owner")
	if code != 0 {
		t.Fatalf("init --json --new-owner: code=%d stderr=%q", code, errs)
	}
	var got struct {
		OwnerFingerprint string   `json:"owner_fingerprint"`
		DroppedRunners   []string `json:"dropped_runners"`
		DroppedSinks     []string `json:"dropped_sinks"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("output %q: %v", out, err)
	}
	if got.OwnerFingerprint != ssh.FingerprintSHA256(other) || !slices.Equal(got.DroppedRunners, []string{"smaug"}) || !slices.Equal(got.DroppedSinks, []string{"collector"}) {
		t.Errorf("init --json = %+v, want runner smaug and sink collector in their own arrays", got)
	}
}

// info's agent line says what is wrong in the words of the agent the owner
// key is in: Hoard's key is lost in Hoard's Settings, another agent's is
// replaced by naming the new key to init.
func TestInfoAgentLineWords(t *testing.T) {
	info := owner.Info{OwnerFingerprint: "SHA256:owner", ClientKeyFingerprint: "SHA256:client"}
	for _, tc := range []struct {
		name  string
		info  owner.Info
		want  []string
		avoid []string
	}{
		{"another agent without the key", info,
			[]string{"does not offer the owner key", "--owner-key SHA256:...", "--agent-socket"}, []string{"Secretive", "Hoard"}},
		{"Hoard without the key", withHoard(info, nil),
			[]string{"Hoard does not offer the owner key: it is lost (make a new one in Hoard's Settings)"}, []string{"init", "Secretive"}},
		{"Hoard not running", withHoard(info, owner.ErrHoardNotRunning),
			[]string{"Hoard isn't running"}, []string{"init", "failed"}},
		{"Hoard would not start", withHoard(info, fmt.Errorf("%w: %w", owner.ErrHoardNotRunning, errors.New("open: no such app"))),
			[]string{"Hoard isn't running, and starting it failed: open: no such app"}, []string{"init"}},
		{"Hoard open with a silent agent", withHoard(info, owner.ErrHoardAgentSilent),
			[]string{"Hoard was opened, but its ssh-agent did not answer"}, []string{"isn't running", "cannot be reached"}},
		{"Hoard that can't use the key just now", withHoard(info, owner.ErrHoardCanNotUseKey),
			[]string{"Hoard could not use the owner key just now; the Mac may be locked: unlock it and try again"},
			[]string{"lost", "cannot be reached", "new one"}},
		{"Hoard with the key", func() owner.Info { i := withHoard(info, nil); i.OwnerInAgent = true; return i }(),
			[]string{"offers the owner key"}, nil},
	} {
		var b strings.Builder
		printInfo(&b, tc.info, "", time.Now())
		line := infoLine(t, b.String(), "agent:")
		for _, w := range tc.want {
			if !strings.Contains(line, w) {
				t.Errorf("%s: agent line %q lacks %q", tc.name, line, w)
			}
		}
		for _, w := range tc.avoid {
			if strings.Contains(line, w) {
				t.Errorf("%s: agent line %q has %q", tc.name, line, w)
			}
		}
	}
}

func withHoard(i owner.Info, agentErr error) owner.Info {
	i.OwnerAgentIsHoard, i.AgentErr = true, agentErr
	return i
}

func TestSetupStateNotSetUp(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "allmyram", "client.json")
	code, out, errs := runCmd(t, "setup-state", "--config", configPath)
	if code != 0 || errs != "" {
		t.Fatalf("setup-state: code=%d stderr=%q", code, errs)
	}
	want := `{"set_up":false,"owner_fingerprint":"","owner_agent_socket":"","runners":[],"sinks":[]}` + "\n"
	if out != want {
		t.Errorf("setup-state = %q, want %q", out, want)
	}
	if _, err := os.Stat(filepath.Dir(configPath)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("setup-state made files (stat: %v)", err)
	}
}

func TestSetupStateSetUp(t *testing.T) {
	configPath, agent := laptopWithDayKey(t, time.Hour)
	addSink(t, configPath, "collector")
	signsBefore := agent.Signs()
	code, out, errs := runCmd(t, "setup-state", "--config", configPath)
	if code != 0 || errs != "" {
		t.Fatalf("setup-state: code=%d stderr=%q", code, errs)
	}
	var got struct {
		SetUp            bool     `json:"set_up"`
		OwnerFingerprint string   `json:"owner_fingerprint"`
		OwnerAgentSocket string   `json:"owner_agent_socket"`
		Runners          []string `json:"runners"`
		Sinks            []string `json:"sinks"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("setup-state printed %q: %v", out, err)
	}
	keys, err := agent.List()
	if err != nil || len(keys) != 1 {
		t.Fatalf("agent keys %v, %v", keys, err)
	}
	if !got.SetUp || got.OwnerFingerprint != ssh.FingerprintSHA256(keys[0]) ||
		got.OwnerAgentSocket != agent.Socket || !slices.Equal(got.Runners, []string{"smaug"}) || !slices.Equal(got.Sinks, []string{"collector"}) {
		t.Errorf("setup-state = %+v", got)
	}
	if agent.Signs() != signsBefore {
		t.Errorf("setup-state asked the agent to sign")
	}
}

func TestSetupStateTakesNoArguments(t *testing.T) {
	if code, _, _ := runCmd(t, "setup-state", "extra"); code != 2 {
		t.Errorf("setup-state extra: code = %d, want 2", code)
	}
}

// A key named in Hoard's own agent starts Hoard, as an unnamed key does.
func TestInitNamedKeyInHoardsAgentStartsHoard(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("Hoard is a Mac app")
	}
	home := scratchHome(t)
	hoard := trusttest.StartAgent(t)
	ownerPub := hoard.AddP256Owner(t)
	socket := laptopdir.HoardAgentSocket(home)
	if err := os.MkdirAll(filepath.Dir(socket), 0o700); err != nil {
		t.Fatal(err)
	}
	starts := 0
	old := startHoard
	t.Cleanup(func() { startHoard = old })
	// Launching Hoard brings its socket up.
	startHoard = func(context.Context) error { starts++; return os.Symlink(hoard.Socket, socket) }
	configPath := filepath.Join(t.TempDir(), "allmyram", "client.json")
	code, _, errs := runCmd(t, "init", "--config", configPath, "--agent-socket", socket, "--owner-key", ssh.FingerprintSHA256(ownerPub))
	if code != 0 || starts != 1 {
		t.Fatalf("init: code=%d starts=%d stderr=%q", code, starts, errs)
	}
}

// Init with an external agent never starts Hoard, and needs no home directory.
func TestInitNamedKeyOtherAgentWithoutHome(t *testing.T) {
	t.Setenv("HOME", "")
	agent := trusttest.StartAgent(t)
	ownerPub := agent.AddP256Owner(t)
	old := startHoard
	t.Cleanup(func() { startHoard = old })
	startHoard = func(context.Context) error { t.Error("started Hoard for another agent"); return nil }
	configPath := filepath.Join(t.TempDir(), "allmyram", "client.json")
	code, _, errs := runCmd(t, "init", "--config", configPath, "--agent-socket", agent.Socket, "--owner-key", ssh.FingerprintSHA256(ownerPub))
	if code != 0 {
		t.Fatalf("init: code=%d stderr=%q", code, errs)
	}
}
