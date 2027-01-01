// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"tailscale.com/types/key"

	"allmyram.org/internal/hosttrust"
	"allmyram.org/internal/join"
	"allmyram.org/internal/runner"
	"allmyram.org/internal/transport"
	"allmyram.org/internal/trust"
	"allmyram.org/internal/trust/trusttest"
)

// The sink's side of `allmyram join --sink`: it makes its host key and
// lasting client key in its state directory, joins in role sink, and writes
// the verified trust settings to DIR/trust.json (0600) itself, with the host
// certificate and revocations beside it. A second run keeps the keys.
func TestJoinSinkWritesTrustFile(t *testing.T) {
	t.Parallel()
	checkSinkTrustFile(t, t.TempDir(), trusttest.Ed25519Signer(t))
}

func TestJoinSinkOpenSSHHybridHost(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, sinkHostKeyFile)
	trusttest.GenerateHybridKey(t, path)
	if err := os.Chmod(path+".pub", 0o600); err != nil {
		t.Fatal(err)
	}
	checkSinkTrustFile(t, dir, trusttest.HybridSigner(t))
}

func checkSinkTrustFile(t *testing.T, stateDir string, owner ssh.Signer) {
	t.Helper()
	hostKey, err := sinkHostKey(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	clientKey, err := transport.ClientPublicKey(filepath.Join(stateDir, sinkClientKeyFile))
	if err != nil {
		t.Fatal(err)
	}

	inv, priv := newInvite(t)
	laptop := &laptopSide{role: trust.RoleSink, inv: inv, priv: priv, owner: owner, revs: trust.NewRevocations(owner.PublicKey())}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	laptopConn, sinkConn := net.Pipe()
	sinkNode := key.NewNode().Public()
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer laptopConn.Close()
		laptop.run(t, ctx, laptopConn, sinkNode)
	}()
	var stderr strings.Builder
	bundle, err := joinOver(ctx, sinkConn, inv, join.RunnerParams{
		Role: trust.RoleSink, Name: "collector", HostKey: hostKey, Address: testAddr(t), NodeKey: sinkNode, ClientNodeKey: clientKey,
	}, stateDir, &stderr)
	sinkConn.Close()
	<-done
	if err != nil || laptop.err != nil {
		t.Fatalf("join: sink %v, laptop %v", err, laptop.err)
	}
	line, err := os.ReadFile(filepath.Join(stateDir, sinkHostKeyFile+".pub"))
	if err != nil {
		t.Fatal(err)
	}
	pub, _, _, _, err := ssh.ParseAuthorizedKey(line)
	if err != nil {
		t.Fatal(err)
	}
	verified, err := hosttrust.SinkOwnerKey(inv, bundle, "collector", pub)
	if err != nil || !keysEqual(verified, owner.PublicKey()) {
		t.Fatalf("verify sink bundle with saved host key: %v", err)
	}
	if laptop.pending.Role != trust.RoleSink || laptop.pending.ClientNodeKey != clientKey {
		t.Errorf("the laptop saw %+v, want a sink with its client key", laptop.pending)
	}

	for _, f := range []string{sinkHostKeyFile, sinkHostKeyFile + ".pub", sinkClientKeyFile, hosttrust.TrustFileName, "host-cert.pub", "revocations"} {
		assertMode(t, filepath.Join(stateDir, f), 0o600)
	}
	b, err := os.ReadFile(filepath.Join(stateDir, hosttrust.TrustFileName))
	if err != nil {
		t.Fatal(err)
	}
	var tf runner.TrustFile
	if err := json.Unmarshal(b, &tf); err != nil {
		t.Fatal(err)
	}
	if err := tf.Validate(); err != nil {
		t.Errorf("trust.json: %v", err)
	}
	if tf.OwnerPublicKey != authorizedLine(owner.PublicKey()) {
		t.Errorf("trust.json owner %q, want the laptop's", tf.OwnerPublicKey)
	}
	cfg := runner.Config{StateDir: stateDir, Owner: owner.PublicKey()}
	cert, _, err := runner.LoadTrustState(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := trust.CheckHostCert(owner.PublicKey(), cert, time.Now(), trust.HostCheck{Name: "collector", HostKey: pub, Role: trust.RoleSink}); err != nil {
		t.Errorf("saved host certificate: %v", err)
	}

	again, err := sinkHostKey(stateDir)
	if err != nil || !keysEqual(again.PublicKey(), hostKey.PublicKey()) {
		t.Errorf("a second run made another host key (%v)", err)
	}
	// A rejoin reads the sink's own trust.json.
	prevOwner, prevRevs, err := previousTrust(filepath.Join(stateDir, hosttrust.TrustFileName), stateDir, trust.RoleSink, &stderr)
	if err != nil || !keysEqual(prevOwner, owner.PublicKey()) || prevRevs == nil {
		t.Errorf("previousTrust of the sink = %v, %v, %v; want its owner", prevOwner, prevRevs, err)
	}
}

func TestJoinSinkUsage(t *testing.T) {
	t.Parallel()
	code, _, errs := runCmd(t, "join", "-h")
	if code != 0 || !strings.Contains(errs, "-sink") {
		t.Errorf("join -h: code=%d, stderr lacks -sink: %q", code, errs)
	}
	code, _, errs = runCmd(t, "join", "--sink", "--name", "collector")
	if code != 2 || !strings.Contains(errs, "--state-dir is required") {
		t.Errorf("join --sink without --state-dir: code=%d stderr=%q", code, errs)
	}
	dir := t.TempDir()
	for _, extra := range [][]string{{"--host-key", "/k"}, {"--trust-file", "/t"}} {
		args := append([]string{"join", "--sink", "--name", "collector", "--state-dir", dir}, extra...)
		code, _, errs = runCmdIn(t, "\n", args...)
		if code != 2 || !strings.Contains(errs, extra[0]) {
			t.Errorf("join --sink %s: code=%d stderr=%q, want 2 naming the flag", extra[0], code, errs)
		}
	}
	code, _, errs = runCmdIn(t, "not an invite\n", "join", "--sink", "--name", "collector", "--state-dir", dir)
	if code != 1 || !strings.Contains(errs, "invite") {
		t.Errorf("join --sink with a bad invite: code=%d stderr=%q, want 1 about the invite", code, errs)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Errorf("a bad invite left %v in the state directory", entries)
	}
}

func TestPrepareSinkStateDir(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "state", "deeper")
	if err := prepareSinkStateDir(dir); err != nil {
		t.Fatalf("missing directory: %v", err)
	}
	info, err := os.Stat(dir)
	if err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("created %v, %v; want a 0700 directory", info, err)
	}
	if err := prepareSinkStateDir(dir); err != nil {
		t.Errorf("existing 0700 directory: %v", err)
	}
	open := t.TempDir()
	if err := os.Chmod(open, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := prepareSinkStateDir(open); err == nil || !strings.Contains(err.Error(), "0700") {
		t.Errorf("0755 directory: err = %v, want a refusal naming 0700", err)
	}
	file := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := prepareSinkStateDir(file); err == nil {
		t.Error("a file as the state directory was accepted")
	}
}
