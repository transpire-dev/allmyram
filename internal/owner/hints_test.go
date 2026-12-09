// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package owner

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"allmyram.org/internal/join"
	"allmyram.org/internal/laptopdir"
	"allmyram.org/internal/trust"
)

// cmdFor is the command a hint should tell the user to run for l, which the
// tests keep at a path that is not the default config.
func cmdFor(l *Laptop, sub string, args ...string) string {
	words := append([]string{"allmyram", sub, "--config", laptopdir.ShellWord(l.Dir.ConfigPath)}, args...)
	for i := 4; i < len(words); i++ {
		words[i] = laptopdir.ShellWord(words[i])
	}
	return strings.Join(words, " ")
}

// A hint for a laptop whose config is the default names no --config.
func TestHintsOfTheDefaultConfigNameNoConfig(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	l, _ := newJoinLaptop(t, 20*time.Hour)
	l.Dir.ConfigPath = filepath.Join(home, ".config", "allmyram", "client.json")
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	err := l.SyncNewSink(cancelled)
	if err == nil || !strings.Contains(err.Error(), "run `allmyram sync-sink`") {
		t.Errorf("SyncNewSink = %v, want it to say to run `allmyram sync-sink`", err)
	}
	if err != nil && strings.Contains(err.Error(), "--config") {
		t.Errorf("SyncNewSink = %v, which names a config though the laptop uses the default", err)
	}
}

// A runner holding a revocation of the laptop's client key stops the join,
// and the laptop's error says how to replace the key, for its own config.
func TestWaitRevokedClientKeyNamesTheConfig(t *testing.T) {
	l, _ := newJoinLaptop(t, 20*time.Hour)
	rev, err := trust.SignRevocation(ownerSigner(t, l), activeKey(t, l))
	must(t, err)
	p := newRunner(t, "smaug")
	p.Owner, err = l.Dir.OwnerPub()
	must(t, err)
	p.Revocations = trust.NewRevocations(p.Owner)
	_, err = p.Revocations.Merge([]trust.Revocation{rev})
	must(t, err)

	i, _, rc := startPipeInvite(t, l, InviteOptions{Approve: approveAll}, p.NodeKey, 0)
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer rc.Close()
		join.RunRunner(ctx, rc, i.Invite, p, func(join.RunnerResult) error { return nil })
	}()
	_, err = i.Wait(ctx)
	<-done
	if !errors.Is(err, join.ErrClientKeyRevoked) {
		t.Fatalf("Wait = %v, want join.ErrClientKeyRevoked", err)
	}
	if want := "`" + cmdFor(l, "rotate-client-key") + "`"; !strings.Contains(err.Error(), want) {
		t.Errorf("Wait = %v, want it to say to run %s", err, want)
	}
}
