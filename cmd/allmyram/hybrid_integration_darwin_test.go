// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

//go:build integration && darwin

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tailscale/tailcat"
	"golang.org/x/crypto/ssh"

	"allmyram.org/internal/join"
	"allmyram.org/internal/laptopdir"
	"allmyram.org/internal/owner"
	"allmyram.org/internal/runner"
	"allmyram.org/internal/transport"
	"allmyram.org/internal/trust"
	"allmyram.org/internal/vmimage"
)

// TestHybridHoard uses a just build-darwin binary and the pinned local
// ALLMYRAM_TEST_VMIMAGE. All identities, services and VM state are disposable.
func TestHybridHoard(t *testing.T) {
	image := os.Getenv("ALLMYRAM_TEST_VMIMAGE")
	if image == "" {
		t.Skip("set ALLMYRAM_TEST_VMIMAGE to " + vmimage.File)
	}
	binary, err := filepath.Abs("../../dist/darwin-arm64/allmyram")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(binary); err != nil {
		t.Fatal("run just build-darwin first: ", err)
	}
	root, err := os.MkdirTemp("/private/tmp", "amr-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(root); err != nil {
			t.Error(err)
		}
	})
	config, agent := newHybridLaptop(t)
	t.Setenv("SSH_AUTH_SOCK", agent.Socket)
	cfg := joinRunnerAt(t, config, root)
	cfg.Backend = runner.BackendLima
	cfg.Limactl, err = exec.LookPath("limactl")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(cfg.RepoDir, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := vmimage.Ensure(t.Context(), filepath.Join(cfg.StateDir, "cache"), func(context.Context, string) (io.ReadCloser, error) { return os.Open(image) }); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "runner.json")
	if err := runner.WriteConfig(path, cfg); err != nil {
		t.Fatal(err)
	}
	start := func(role string, args ...string) (string, func() bool) {
		t.Helper()
		logPath := filepath.Join(root, role+".log")
		f, err := os.OpenFile(logPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		cmd := exec.Command(binary, append([]string{role}, args...)...)
		cmd.Stdout, cmd.Stderr = f, f
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		done := make(chan struct{})
		var exit error
		go func() {
			exit = cmd.Wait()
			close(done)
		}()
		running := func() bool {
			select {
			case <-done:
				return false
			default:
				return true
			}
		}
		t.Cleanup(func() {
			if running() {
				if err := cmd.Process.Signal(os.Interrupt); err != nil {
					t.Error(err)
				}
			}
			<-done
			if exit != nil {
				t.Errorf("%s: %v", role, exit)
			}
			if t.Failed() {
				data, _ := os.ReadFile(logPath)
				for line := range strings.SplitSeq(string(data), "\n") {
					if strings.Contains(line, " ERROR ") || strings.HasPrefix(line, "allmyram ") {
						t.Logf("%s: %s", role, line)
					}
				}
			}
		})
		return logPath, running
	}
	logPath, running := start("runner", "--config", path)
	if v := waitForVerdict(logPath, 0, running, 5*time.Minute, 5*time.Minute, 500*time.Millisecond, io.Discard, false); v != verdictPassed {
		t.Fatal(v)
	}
	t.Log("runner joined and VM passed its egress check")
	laptop, err := owner.Open(config)
	if err != nil {
		t.Fatal(err)
	}
	laptop.Dial = func(ctx context.Context, addr, key string, logs io.Writer) (net.Conn, error) {
		return transport.Dial(ctx, tailcat.Addr(addr), key, logs)
	}
	invite, err := laptop.StartInvite(t.Context(), owner.InviteOptions{Role: trust.RoleSink, Approve: func(_ context.Context, p join.Pending) (bool, error) {
		return p.Name == "collector" && p.Role == trust.RoleSink, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	joined := make(chan error, 1)
	go func() {
		_, err := invite.Wait(t.Context())
		joined <- err
	}()
	sinkDir := filepath.Join(root, "sink")
	if err := os.Mkdir(sinkDir, 0700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), binary, "join", "--sink", "--name", "collector", "--state-dir", sinkDir)
	cmd.Stdin = strings.NewReader(invite.Invite.String() + "\n")
	var joinErr bytes.Buffer
	cmd.Stderr = &joinErr
	if err := cmd.Run(); err != nil {
		t.Fatalf("join sink: %v %s", err, joinErr.String())
	}
	if err := <-joined; err != nil {
		t.Fatal(err)
	}
	if invite.SinkErr != nil || len(invite.SinkPush.Reached) != 1 {
		t.Fatalf("sink assignment: %v %v", invite.SinkErr, invite.SinkPush.NotReached)
	}
	start("sink", "--name", "collector", "--state-dir", sinkDir, "--dir", filepath.Join(root, "data"))
	if err := laptop.SyncNewSink(t.Context()); err != nil {
		t.Fatal(err)
	}
	runCLI := func(args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), binary, args...)
		var errs bytes.Buffer
		cmd.Stderr = &errs
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("%s: %v %s", args[0], err, errs.String())
		}
		return string(out)
	}
	t.Log("sink joined and received runner list")
	repoWith(t, map[string]string{"message": "hybrid hoard\n"})
	if out, err := exec.Command("git", "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "--allow-empty", "-m", "initial").CombinedOutput(); err != nil {
		t.Fatalf("commit: %v %s", err, out)
	}
	submit := func() string {
		return strings.TrimSpace(runCLI("run", "--config", config, "--runner", "smaug", "--image", "docker.io/library/alpine:3.20", "--detach", "--", "sh", "-c", `cat message > "$ALLMYRAM_ARTIFACTS/out.txt"`))
	}
	id := submit()
	// Advance the age of the test key without changing the certificate clock.
	keyPath := filepath.Join(filepath.Dir(config), "artifact-keys.json")
	var keys []map[string]json.RawMessage
	if err := json.Unmarshal([]byte(readFile(t, keyPath)), &keys); err != nil || len(keys) != 1 {
		t.Fatal("missing first recipient")
	}
	keys[0]["created"], err = json.Marshal(time.Now().UTC().Add(-7 * 24 * time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(keys)
	if err != nil {
		t.Fatal(err)
	}
	if err := laptopdir.WriteSecret(keyPath, data); err != nil {
		t.Fatal(err)
	}
	second := submit()
	if err := json.Unmarshal([]byte(readFile(t, keyPath)), &keys); err != nil || len(keys) != 2 {
		t.Fatal("key did not rotate")
	}
	store := runner.Store{Dir: filepath.Join(cfg.StateDir, "runs")}
	var firstRecipient string
	for _, run := range []string{id, second} {
		rec, err := store.Get(run)
		if err != nil {
			t.Fatal(err)
		}
		if rec.ArtifactRecipient == "" || rec.ArtifactRecipient == firstRecipient || rec.ArtifactKeyExpires.IsZero() {
			t.Fatal("jobs must have distinct artifact recipients and a key expiry")
		}
		firstRecipient = rec.ArtifactRecipient
		runCLI("attach", "--config", config, "--runner", "smaug", "--artifacts-dir", root, run)
		if got := readFile(t, filepath.Join(root, run, "out.txt")); got != "hybrid hoard\n" {
			t.Fatal("wrong artifact")
		}
	}
	t.Log("fetched and verified both jobs across rotation")
	old := parsePub(t, filepath.Join(filepath.Dir(config), laptopdir.ClientCertFile)).(*ssh.Certificate).Key
	runCLI("rotate-client-key", "--config", config)
	owner := parsePub(t, filepath.Join(filepath.Dir(config), "owner.pub"))
	for _, dir := range []string{cfg.StateDir, sinkDir} {
		_, revs, err := runner.LoadTrustState(runner.Config{StateDir: dir, Owner: owner})
		if err != nil || !revs.Has(old) {
			t.Fatalf("revocation missing at %s: %v", dir, err)
		}
	}
	t.Log("runner and sink both revoked the original client")
}
