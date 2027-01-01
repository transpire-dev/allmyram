// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package owner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"tailscale.com/types/key"

	"allmyram.org/internal/client"
	"allmyram.org/internal/filelock"
	"allmyram.org/internal/join"
	"allmyram.org/internal/laptopdir"
	"allmyram.org/internal/sink"
	"allmyram.org/internal/sinkquery"
	"allmyram.org/internal/sshsrv"
	"allmyram.org/internal/telemetry"
	"allmyram.org/internal/trust"
	"allmyram.org/internal/trust/trusttest"
)

// newSink is a sink called name joining for the first time, with a lasting
// client key.
func newSink(t *testing.T, name string) join.RunnerParams {
	t.Helper()
	p := newRunner(t, name)
	p.Role = trust.RoleSink
	p.ClientNodeKey = key.NewNode().Public()
	return p
}

// joinSink runs a sink invite with p answering it, and returns what Wait
// returned, what the member saved and how it ended.
func joinSink(t *testing.T, l *Laptop, p join.RunnerParams) (*Inviting, join.Pending, error, join.RunnerResult, error) {
	t.Helper()
	i, _, rc := startPipeInvite(t, l, InviteOptions{Role: trust.RoleSink, Approve: approveAll}, p.NodeKey, 0)
	var res join.RunnerResult
	var memberErr error
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer rc.Close()
		res, memberErr = join.RunRunner(ctx, rc, i.Invite, p, func(join.RunnerResult) error { return nil })
	}()
	pd, err := i.Wait(ctx)
	<-done
	return i, pd, err, res, memberErr
}

// Committing a sink saves it under sinks in client.json, with its host
// certificate in role sink, and has the owner key sign a sink record naming
// its lasting client key (one prompt), which the laptop keeps and pushes.
func TestCommitSinkSignsRecord(t *testing.T) {
	l, agent := newJoinLaptop(t, 20*time.Hour)
	rn := newRunnerNet(t, l)
	runner := rn.add("smaug")
	p := newSink(t, "collector")

	i, pd, err, res, sinkErr := joinSink(t, l, p)
	if err != nil || sinkErr != nil {
		t.Fatalf("join: Wait %v, sink %v", err, sinkErr)
	}
	if pd.Role != trust.RoleSink || pd.ClientNodeKey != p.ClientNodeKey {
		t.Errorf("Wait = %+v, want the sink and its client key", pd)
	}
	cfg, err := l.Dir.ReadConfig()
	must(t, err)
	want := laptopdir.SinkEntry{Address: string(p.Address), HostKey: authorizedLine(p.HostKey.PublicKey()), ClientNodeKey: p.ClientNodeKey.String()}
	if cfg.Sinks["collector"] != want {
		t.Errorf("collector's entry = %+v, want %+v", cfg.Sinks["collector"], want)
	}
	if _, ok := cfg.Runners["collector"]; ok {
		t.Error("the sink is listed as a runner too")
	}
	owner, err := l.Dir.OwnerPub()
	must(t, err)
	if err := trust.CheckHostCert(owner, res.HostCert, time.Now(), trust.HostCheck{Name: "collector", HostKey: p.HostKey.PublicKey(), Role: trust.RoleSink}); err != nil {
		t.Errorf("the sink's host certificate: %v", err)
	}

	held := laptopSinkRecord(t, l)
	if held == nil || held.NodeKey != p.ClientNodeKey {
		t.Fatalf("the laptop holds sink record %v, want one naming %s", held, p.ClientNodeKey)
	}
	wantSigns(t, agent, 1) // the sink record; the day key is valid
	if len(i.SinkPush.Reached) != 1 || i.SinkPush.Reached[0] != "smaug" {
		t.Errorf("the sink record push reached %v, want smaug", i.SinkPush.Reached)
	}
	holdsSinkRecord(t, held, runner)
}

// A sink named like a runner is refused before it saves anything, and the
// laptop records nothing; the same goes for a runner named like a sink.
func TestJoinRefusesNameOfOtherKind(t *testing.T) {
	l, agent := newJoinLaptop(t, 20*time.Hour)
	smaug := laptopdir.RunnerEntry{Address: string(testAddr(t)), HostKey: authorizedLine(trusttest.Ed25519Signer(t).PublicKey())}
	setRunner(t, l, "smaug", smaug)

	var saved bool
	run := runJoinRole(t, l, newSink(t, "smaug"), trust.RoleSink, func() { saved = true })
	if run.laptopErr == nil || !strings.Contains(run.laptopErr.Error(), `"smaug" is a runner`) {
		t.Errorf("laptop: %v, want a refusal naming the runner", run.laptopErr)
	}
	if !errors.Is(run.runnerErr, join.ErrLaptopFailed) || saved {
		t.Errorf("sink: %v, saved %v; want ErrLaptopFailed with nothing saved", run.runnerErr, saved)
	}
	cfg, err := l.Dir.ReadConfig()
	must(t, err)
	if len(cfg.Sinks) != 0 || cfg.Runners["smaug"] != smaug {
		t.Errorf("client.json changed: runners %+v, sinks %+v", cfg.Runners, cfg.Sinks)
	}
	if held := laptopSinkRecord(t, l); held != nil {
		t.Errorf("a sink record was signed: %v", held)
	}

	_, _, err, _, sinkErr := joinSink(t, l, newSink(t, "collector"))
	if err != nil || sinkErr != nil {
		t.Fatalf("join collector: Wait %v, sink %v", err, sinkErr)
	}
	saved = false
	run = runJoinRole(t, l, newRunner(t, "collector"), trust.RoleRunner, func() { saved = true })
	if run.laptopErr == nil || !strings.Contains(run.laptopErr.Error(), `"collector" is a sink`) || saved {
		t.Errorf("a runner named like a sink: laptop %v, saved %v", run.laptopErr, saved)
	}
	if _, ok := runners(t, l)["collector"]; ok {
		t.Error("client.json lists collector as a runner")
	}
	wantSigns(t, agent, 1) // collector's sink record only
}

// runJoinRole is runJoin for an invite in role.
func runJoinRole(t *testing.T, l *Laptop, p join.RunnerParams, role trust.Role, onSave func()) joinRun {
	t.Helper()
	i, _, rc := startPipeInvite(t, l, InviteOptions{Role: role, Approve: approveAll}, p.NodeKey, 0)
	var run joinRun
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer rc.Close()
		run.result, run.runnerErr = join.RunRunner(ctx, rc, i.Invite, p, func(join.RunnerResult) error {
			onSave()
			return nil
		})
	}()
	run.pending, run.laptopErr = i.Wait(ctx)
	<-done
	return run
}

// When the sink's acknowledgement is lost and setting it as the sink fails
// too, Wait's error is the lost acknowledgement alone and the SetSink
// failure is SinkErr, so neither hides the other.
func TestWaitKeepsSetSinkErrorApart(t *testing.T) {
	l, _ := newJoinLaptop(t, 20*time.Hour)
	// No agent to sign the sink record with; the join itself needs none
	// while the day key is valid.
	must(t, l.Dir.UpdateConfig(func(c *laptopdir.Config) error {
		c.OwnerAgentSocket = filepath.Join(t.TempDir(), "no-agent.sock")
		return nil
	}))
	p := newSink(t, "collector")
	// The laptop's fourth message is the acknowledgement.
	i, _, rc := startPipeInvite(t, l, InviteOptions{Role: trust.RoleSink, Approve: approveAll}, p.NodeKey, 4)
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer rc.Close()
		join.RunRunner(ctx, rc, i.Invite, p, func(join.RunnerResult) error { return nil })
	}()
	pd, err := i.Wait(ctx)
	<-done
	if pd.Name != "collector" || !errors.Is(err, join.ErrAckLost) {
		t.Fatalf("Wait = %q, %v; want the sink with join.ErrAckLost", pd.Name, err)
	}
	if strings.Contains(err.Error(), "runners' sink") {
		t.Errorf("Wait's error %q carries the SetSink failure", err)
	}
	if i.SinkErr == nil || !strings.Contains(i.SinkErr.Error(), `sink "collector" is recorded on the laptop, but making it the runners' sink failed`) {
		t.Errorf("SinkErr = %v, want the SetSink failure", i.SinkErr)
	}
	if want := "`" + cmdFor(l, "invite", "--sink") + "`"; !strings.Contains(i.SinkErr.Error(), want) {
		t.Errorf("SinkErr = %v, want it to say to run %s", i.SinkErr, want)
	}
	cfg, err := l.Dir.ReadConfig()
	must(t, err)
	if _, ok := cfg.Sinks["collector"]; !ok {
		t.Error("the sink is not recorded")
	}
	if held := laptopSinkRecord(t, l); held != nil {
		t.Errorf("a sink record was saved: %v", held)
	}
}

// SyncSink connects to the sink in its own role, swapping revocations as
// every connection does, and sends it every runner in client.json with its
// address.
func TestSyncSinkPushesRunnerList(t *testing.T) {
	l, _ := newJoinLaptop(t, 20*time.Hour)
	rn := newRunnerNet(t, l)
	b, a := rn.add("b"), rn.add("a")
	sink := rn.addSink("collector")
	revoked := trusttest.Ed25519Signer(t).PublicKey()
	r, err := trust.SignRevocation(ownerSigner(t, l), revoked)
	must(t, err)
	must(t, l.Dir.UpdateRevocations(func(revs *trust.Revocations) error {
		_, err := revs.Merge([]trust.Revocation{r})
		return err
	}))

	must(t, l.SyncSink(ctx))
	want := []listedRunner{{Name: "a", Address: a.addr}, {Name: "b", Address: b.addr}}
	if got := sink.lists.last(t); !slices.Equal(got, want) {
		t.Errorf("the sink was sent %+v, want %+v", got, want)
	}
	if !sink.holds(revoked) {
		t.Error("the sink did not get the laptop's revocation")
	}
	if a.dials.Load() != 0 || b.dials.Load() != 0 {
		t.Error("SyncSink dialled a runner")
	}
}

// With no sink in client.json, SyncSink does nothing.
func TestSyncSinkWithoutSink(t *testing.T) {
	l, agent := newJoinLaptop(t, 20*time.Hour)
	rn := newRunnerNet(t, l)
	a := rn.add("a")
	if err := l.SyncSink(ctx); err != nil {
		t.Fatalf("SyncSink = %v, want nil", err)
	}
	if a.dials.Load() != 0 || agent.Signs() != 0 {
		t.Errorf("SyncSink dialled %d times and signed %d times, want neither", a.dials.Load(), agent.Signs())
	}
}

// A runner listed as the sink is refused: the laptop trusts the sink only
// if its host certificate is in the sink's role.
func TestSyncSinkRefusesRunnerCertificate(t *testing.T) {
	l, _ := newJoinLaptop(t, 20*time.Hour)
	rn := newRunnerNet(t, l)
	r := rn.add("collector")
	node := key.NewNode().Public()
	must(t, l.Dir.UpdateConfig(func(c *laptopdir.Config) error {
		delete(c.Runners, "collector")
		return c.AddSink("collector", laptopdir.SinkEntry{
			Address: r.addr, HostKey: authorizedLine(r.hostKey.PublicKey()), ClientNodeKey: node.String(),
		})
	}))
	writeSinkRecord(t, l, node)
	if err := l.SyncSink(ctx); err == nil || !strings.Contains(err.Error(), "host check") || !strings.Contains(err.Error(), `role is "runner"`) {
		t.Fatalf("SyncSink = %v, want a failed host check naming the role", err)
	}
}

// A runner joining is sent to the sink, and so is a runner removed: the
// last one gone leaves an empty list, not null.
func TestRunnerJoinSyncsSink(t *testing.T) {
	l, _ := newJoinLaptop(t, 20*time.Hour)
	rn := newRunnerNet(t, l)
	sink := rn.addSink("collector")
	var warn lockedLog
	l.Warn = &warn

	p := newRunner(t, "smaug")
	run := runJoinRole(t, l, p, trust.RoleRunner, func() {})
	if run.laptopErr != nil || run.runnerErr != nil {
		t.Fatalf("join: laptop %v, runner %v", run.laptopErr, run.runnerErr)
	}
	want := []listedRunner{{Name: "smaug", Address: string(p.Address)}}
	if got := sink.lists.last(t); !slices.Equal(got, want) {
		t.Errorf("after the join the sink was sent %+v, want %+v", got, want)
	}

	rep, err := l.Remove(ctx, "smaug")
	must(t, err)
	if rep != nil {
		t.Errorf("removing a runner pushed a sink record: %+v", rep)
	}
	got := sink.lists.received()
	if len(got) != 2 || string(got[1]) != "[]" {
		t.Errorf("the sink was sent %q, want the join's list then []", got)
	}
	if warn.String() != "" {
		t.Errorf("warnings: %q", warn.String())
	}
}

// An unreachable sink does not fail removing a runner: the laptop warns
// once, saying how to try again.
func TestSyncSinkFailureWarns(t *testing.T) {
	l, _ := newJoinLaptop(t, 20*time.Hour)
	rn := newRunnerNet(t, l)
	rn.add("a")
	sink := rn.addSink("collector")
	sink.down.Store(true)
	var warn lockedLog
	l.Warn = &warn

	if _, err := l.Remove(ctx, "a"); err != nil {
		t.Fatalf("Remove = %v, want success with the sink unreachable", err)
	}
	if _, ok := runners(t, l)["a"]; ok {
		t.Error("a is still in client.json")
	}
	lines := strings.Split(strings.TrimSuffix(warn.String(), "\n"), "\n")
	if len(lines) != 1 || !strings.Contains(lines[0], "collector") || !strings.Contains(lines[0], "`"+cmdFor(l, "sync-sink")+"`") {
		t.Errorf("warnings %q, want one line naming the sink and sync-sink", warn.String())
	}
	if strings.Contains(warn.String(), sink.addr) {
		t.Errorf("the warning %q shows the sink's address", warn.String())
	}
}

// SyncNewSink keeps trying a sink whose service has not started yet, and
// gives up after the wait, saying to run sync-sink.
func TestSyncNewSinkRetries(t *testing.T) {
	l, _ := newJoinLaptop(t, 20*time.Hour)
	rn := newRunnerNet(t, l)
	rn.add("a")
	sink := rn.addSink("collector")
	defer setStartWait(10*time.Millisecond, 5*time.Second)()

	sink.failDials.Store(3)
	must(t, l.SyncNewSink(ctx))
	if len(sink.lists.received()) != 1 || sink.dials.Load() != 4 {
		t.Errorf("the sink was sent %d lists after %d dials, want 1 after 4", len(sink.lists.received()), sink.dials.Load())
	}

	// Each attempt verifies the signed sink record and loads the hybrid
	// client identity before dialing. Allow the same margin under -race
	// as TestGiveNewRunnerSinkRecordGivesUp.
	defer setStartWait(10*time.Millisecond, 500*time.Millisecond)()
	sink.down.Store(true)
	before := sink.dials.Load()
	err := l.SyncNewSink(ctx)
	if err == nil || !strings.Contains(err.Error(), "`"+cmdFor(l, "sync-sink")+"`") {
		t.Fatalf("SyncNewSink = %v, want a failure saying to run sync-sink", err)
	}
	if n := sink.dials.Load() - before; n < 2 {
		t.Errorf("SyncNewSink tried %d times, want several", n)
	}

	// The owner ending the wait gets the same advice.
	defer setStartWait(time.Hour, 2*time.Hour)()
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	err = l.SyncNewSink(cancelled)
	if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "`"+cmdFor(l, "sync-sink")+"`") {
		t.Errorf("SyncNewSink cancelled = %v, want context.Canceled saying to run sync-sink", err)
	}
}

// Only the sink the laptop's sink record names is sent the runner list;
// with a record naming no sink, none is.
func TestSyncSinkOnlyToRecordedSink(t *testing.T) {
	l, _ := newJoinLaptop(t, 20*time.Hour)
	rn := newRunnerNet(t, l)
	rn.add("a")
	old := rn.addSink("old")
	current := rn.addSink("new") // its record replaces old's

	if name, err := l.CurrentSink(); err != nil || name != "new" {
		t.Errorf("CurrentSink = %q, %v; want new", name, err)
	}
	must(t, l.SyncSink(ctx))
	if len(current.lists.received()) != 1 || len(old.lists.received()) != 0 || old.dials.Load() != 0 {
		t.Errorf("new was sent %d lists, old %d (dialled %d times); want 1 and none", len(current.lists.received()), len(old.lists.received()), old.dials.Load())
	}

	writeSinkRecord(t, l, key.NodePublic{})
	if name, err := l.CurrentSink(); err != nil || name != "" {
		t.Errorf("CurrentSink = %q, %v; want none", name, err)
	}
	must(t, l.SyncSink(ctx))
	if len(current.lists.received()) != 1 || old.dials.Load() != 0 {
		t.Error("a sink was sent a list though the record names none")
	}
}

// A sink's host certificate with under client.HostRenewBefore left is
// renewed, in the sink's role, when SyncSink connects.
func TestSyncSinkRenewsHostCert(t *testing.T) {
	l, _ := newJoinLaptop(t, 20*time.Hour)
	rn := newRunnerNet(t, l)
	day, err := l.CurrentDayKey()
	must(t, err)
	hostKey := trusttest.HybridSigner(t)
	// Signed as if 21 days ago, it has 9 days left.
	short, err := day.SignHost(hostKey.PublicKey(), "collector", trust.RoleSink, time.Now().Add(-21*24*time.Hour))
	must(t, err)
	if left := time.Until(time.Unix(int64(short.ValidBefore), 0)); left >= client.HostRenewBefore {
		t.Fatalf("the certificate has %s left, want under %s", left, client.HostRenewBefore)
	}
	sink := rn.addSinkWithCert("collector", hostKey, short)
	var warn lockedLog
	l.Warn = &warn

	must(t, l.SyncSink(ctx))
	certs := sink.store.hostCerts()
	if len(certs) != 1 {
		t.Fatalf("the sink saved %d host certificates, want 1", len(certs))
	}
	owner, err := l.Dir.OwnerPub()
	must(t, err)
	if err := trust.CheckHostCert(owner, certs[0], time.Now(), trust.HostCheck{Name: "collector", HostKey: hostKey.PublicKey(), Role: trust.RoleSink}); err != nil {
		t.Errorf("the renewed certificate: %v", err)
	}
	if left := time.Until(time.Unix(int64(certs[0].ValidBefore), 0)); left < client.HostRenewBefore {
		t.Errorf("the renewed certificate has %s left", left)
	}
	if warn.String() != "" {
		t.Errorf("warnings: %q", warn.String())
	}
}

// setStartWait shortens how often and how long the laptop retries a member
// that has just joined, and
// returns a func restoring them.
func setStartWait(every, within time.Duration) func() {
	oldEvery, oldWithin := startRetry, startWait
	startRetry, startWait = every, within
	return func() { startRetry, startWait = oldEvery, oldWithin }
}

// Removing the sink has the owner key sign a record naming no sink (one
// prompt), pushes it to every runner, and drops the sink from client.json.
func TestRemoveSinkRetires(t *testing.T) {
	l, agent := newJoinLaptop(t, 20*time.Hour)
	rn := newRunnerNet(t, l)
	a, b := rn.add("a"), rn.add("b")
	p := newSink(t, "collector")
	if _, _, err, _, sinkErr := joinSink(t, l, p); err != nil || sinkErr != nil {
		t.Fatalf("join: Wait %v, sink %v", err, sinkErr)
	}
	set := laptopSinkRecord(t, l)

	var rep *PushReport
	var err error
	n := signsDuring(agent, func() { rep, err = l.Remove(ctx, "collector") })
	must(t, err)
	if n != 1 {
		t.Errorf("%d signatures asked for, want 1 (the record)", n)
	}
	if rep == nil || !slices.Equal(rep.Reached, []string{"a", "b"}) {
		t.Errorf("push report %+v, want both runners reached", rep)
	}
	held := laptopSinkRecord(t, l)
	if held == nil || !held.NodeKey.IsZero() || !held.Signed.After(set.Signed) {
		t.Fatalf("the laptop holds %v, want a later record naming no sink", held)
	}
	holdsSinkRecord(t, held, a, b)
	cfg, err := l.Dir.ReadConfig()
	must(t, err)
	if _, ok := cfg.Sinks["collector"]; ok {
		t.Error("client.json still lists the sink")
	}
	if _, err := l.Remove(ctx, "collector"); err == nil || !strings.Contains(err.Error(), `"collector"`) {
		t.Errorf("removing it again = %v, want an error naming it", err)
	}
}

// A sink the runners' record does not name is dropped without a prompt:
// signing "no sink" would retire the sink that is in use.
func TestRemoveOtherSinkKeepsRecord(t *testing.T) {
	l, agent := newJoinLaptop(t, 20*time.Hour)
	rn := newRunnerNet(t, l)
	rn.add("a")
	if _, _, err, _, sinkErr := joinSink(t, l, newSink(t, "old")); err != nil || sinkErr != nil {
		t.Fatalf("join old: Wait %v, sink %v", err, sinkErr)
	}
	if _, _, err, _, sinkErr := joinSink(t, l, newSink(t, "new")); err != nil || sinkErr != nil {
		t.Fatalf("join new: Wait %v, sink %v", err, sinkErr)
	}
	current := laptopSinkRecord(t, l)

	var rep *PushReport
	var err error
	n := signsDuring(agent, func() { rep, err = l.Remove(ctx, "old") })
	must(t, err)
	if n != 0 || rep != nil {
		t.Errorf("removing a sink not in use asked for %d signatures and pushed %+v, want neither", n, rep)
	}
	if held := laptopSinkRecord(t, l); !bytes.Equal(held.Marshal(), current.Marshal()) {
		t.Errorf("the laptop's record changed to %v", held)
	}
	cfg, err := l.Dir.ReadConfig()
	must(t, err)
	if _, ok := cfg.Sinks["old"]; ok {
		t.Error("client.json still lists old")
	}
	if _, ok := cfg.Sinks["new"]; !ok {
		t.Error("client.json lost new")
	}
}

// When the record naming no sink cannot be signed, the sink stays in
// client.json, so removing it can be tried again.
func TestRemoveSinkRefusedKeepsEntry(t *testing.T) {
	l, agent := newJoinLaptop(t, 20*time.Hour)
	if _, _, err, _, sinkErr := joinSink(t, l, newSink(t, "collector")); err != nil || sinkErr != nil {
		t.Fatalf("join: Wait %v, sink %v", err, sinkErr)
	}
	agent.RefuseAfter(0)
	wantRefusalLogged := captureAgentLog(t)
	_, err := l.Remove(ctx, "collector")
	if err == nil || !strings.Contains(err.Error(), "run `"+cmdFor(l, "remove", "collector")+"` again") {
		t.Fatalf("Remove = %v, want a failure saying to remove again, naming the config and the sink", err)
	}
	wantRefusalLogged()
	cfg, err := l.Dir.ReadConfig()
	must(t, err)
	if _, ok := cfg.Sinks["collector"]; !ok {
		t.Error("the sink was dropped though it was not retired")
	}
}

// Renew reaches a sink whose host certificate has expired, and sends it a
// new one in the sink's role.
func TestRenewSinkAfterExpiry(t *testing.T) {
	l, _ := newJoinLaptop(t, 20*time.Hour)
	rn := newRunnerNet(t, l)
	then := time.Now().Add(-31 * 24 * time.Hour)
	oldDay, _, err := trust.NewDayKey(ownerSigner(t, l), then)
	must(t, err)
	hostKey := trusttest.HybridSigner(t)
	expired, err := oldDay.SignHost(hostKey.PublicKey(), "collector", trust.RoleSink, then)
	must(t, err)
	sink := rn.addSinkWithCert("collector", hostKey, expired)

	if err := l.SyncSink(ctx); err == nil || !strings.Contains(err.Error(), "renew") {
		t.Fatalf("SyncSink with an expired host certificate = %v, want a refusal pointing to renew", err)
	}
	must(t, l.Renew(ctx, "collector"))
	certs := sink.store.hostCerts()
	if len(certs) != 1 {
		t.Fatalf("the sink saved %d host certificates, want 1", len(certs))
	}
	owner, err := l.Dir.OwnerPub()
	must(t, err)
	if err := trust.CheckHostCert(owner, certs[0], time.Now(), trust.HostCheck{Name: "collector", HostKey: hostKey.PublicKey(), Role: trust.RoleSink}); err != nil {
		t.Errorf("the renewed certificate: %v", err)
	}
}

// joinAndServeRunner joins p as a runner and serves it on rn under the host
// certificate the join gave it, reachable at its tailcat address.
func joinAndServeRunner(t *testing.T, l *Laptop, rn *runnerNet, p join.RunnerParams) *testRunner {
	t.Helper()
	run := runJoinRole(t, l, p, trust.RoleRunner, func() {})
	if run.laptopErr != nil || run.runnerErr != nil {
		t.Fatalf("join: laptop %v, runner %v", run.laptopErr, run.runnerErr)
	}
	r := rn.serve(p.Name, p.HostKey, run.result.HostCert, sshsrv.Config{Role: trust.RoleRunner, OnSinkRecord: func(trust.SinkRecord) {}})
	rn.reachAt(string(p.Address), r)
	return r
}

// A runner that has just joined is given the laptop's sink record once its
// service answers, so the sink can collect from it at once.
func TestGiveNewRunnerSinkRecord(t *testing.T) {
	l, _ := newJoinLaptop(t, 20*time.Hour)
	rn := newRunnerNet(t, l)
	rn.addSink("collector")
	r := joinAndServeRunner(t, l, rn, newRunner(t, "smaug"))
	defer setStartWait(10*time.Millisecond, 5*time.Second)()

	r.failDials.Store(3) // the service is still starting
	must(t, l.GiveNewRunnerSinkRecord(ctx, "smaug"))
	holdsSinkRecord(t, laptopSinkRecord(t, l), r)
	if n := r.dials.Load(); n != 4 {
		t.Errorf("the runner was dialled %d times, want 4", n)
	}
}

// A runner whose service never answers is given up on after the wait, with
// an error saying when it gets the record, and without its address.
func TestGiveNewRunnerSinkRecordGivesUp(t *testing.T) {
	l, _ := newJoinLaptop(t, 20*time.Hour)
	rn := newRunnerNet(t, l)
	rn.addSink("collector")
	p := newRunner(t, "smaug")
	r := joinAndServeRunner(t, l, rn, p)
	// Long enough for a second try when a loaded machine makes the first
	// slow.
	defer setStartWait(10*time.Millisecond, 500*time.Millisecond)()

	r.down.Store(true)
	err := l.GiveNewRunnerSinkRecord(ctx, "smaug")
	if err == nil || !strings.Contains(err.Error(), `runner "smaug" does not hold the sink record`) || !strings.Contains(err.Error(), "next time the laptop connects") {
		t.Fatalf("GiveNewRunnerSinkRecord = %v, want an error saying smaug gets the record later", err)
	}
	if strings.Contains(err.Error(), string(p.Address)) {
		t.Errorf("the error %q shows the runner's address", err)
	}
	if n := r.dials.Load(); n < 2 {
		t.Errorf("the runner was dialled %d times, want several tries", n)
	}
}

// HoldsSinkRecord says whether the laptop holds a record, one naming no sink
// included.
func TestHoldsSinkRecord(t *testing.T) {
	l, _ := newJoinLaptop(t, 20*time.Hour)
	if held, err := l.HoldsSinkRecord(); held || err != nil {
		t.Errorf("HoldsSinkRecord with none = %v, %v; want false", held, err)
	}
	writeSinkRecord(t, l, key.NodePublic{})
	if held, err := l.HoldsSinkRecord(); !held || err != nil {
		t.Errorf("HoldsSinkRecord with a record naming no sink = %v, %v; want true", held, err)
	}
}

// shortSink adds a sink called collector whose host certificate has under
// client.HostRenewBefore left.
func shortSink(t *testing.T, l *Laptop, rn *runnerNet) *testRunner {
	t.Helper()
	day, err := l.CurrentDayKey()
	must(t, err)
	hostKey := trusttest.HybridSigner(t)
	// Signed as if 21 days ago, it has 9 days left.
	short, err := day.SignHost(hostKey.PublicKey(), "collector", trust.RoleSink, time.Now().Add(-21*24*time.Hour))
	must(t, err)
	return rn.addSinkWithCert("collector", hostKey, short)
}

// A revocation pushed to the runners also reaches the sink, whose host
// certificate is renewed on that connection.
func TestRevokeReachesSink(t *testing.T) {
	l, _ := newJoinLaptop(t, 20*time.Hour)
	rn := newRunnerNet(t, l)
	a := rn.add("a")
	sink := shortSink(t, l, rn)
	var warn lockedLog
	l.Warn = &warn

	victim := trusttest.Ed25519Signer(t).PublicKey()
	_, err := l.Revoke(ctx, victim)
	must(t, err)
	if !a.holds(victim) || !sink.holds(victim) {
		t.Errorf("revocation held by runner %v, sink %v; want both", a.holds(victim), sink.holds(victim))
	}
	if n := len(sink.store.hostCerts()); n != 1 {
		t.Errorf("the sink saved %d host certificates, want the renewal", n)
	}
	if warn.String() != "" {
		t.Errorf("warnings: %q", warn.String())
	}
}

// An unreachable sink does not fail a revocation: the laptop warns once,
// saying how to try again, without the sink's address.
func TestRevokeWarnsOfUnreachableSink(t *testing.T) {
	l, _ := newJoinLaptop(t, 20*time.Hour)
	rn := newRunnerNet(t, l)
	rn.add("a")
	sink := rn.addSink("collector")
	sink.down.Store(true)
	var warn lockedLog
	l.Warn = &warn

	rep, err := l.Revoke(ctx, trusttest.Ed25519Signer(t).PublicKey())
	must(t, err)
	if !slices.Equal(rep.Reached, []string{"a"}) {
		t.Errorf("Reached = %v, want [a]", rep.Reached)
	}
	lines := strings.Split(strings.TrimSuffix(warn.String(), "\n"), "\n")
	if len(lines) != 1 || !strings.Contains(lines[0], `sink "collector"`) || !strings.Contains(lines[0], "`"+cmdFor(l, "sync-sink")+"`") {
		t.Errorf("warnings %q, want one line naming the sink and sync-sink", warn.String())
	}
	if strings.Contains(warn.String(), sink.addr) {
		t.Errorf("the warning %q shows the sink's address", warn.String())
	}
}

// Rotating the client key revokes the old one on the sink too.
func TestRotateClientKeyReachesSink(t *testing.T) {
	l, _ := newJoinLaptop(t, 20*time.Hour)
	rn := newRunnerNet(t, l)
	sink := rn.addSink("collector")
	cfg, err := l.Dir.ReadConfig()
	must(t, err)
	old, err := l.clientKey(cfg)
	must(t, err)

	_, err = l.RotateClientKey(ctx, false)
	must(t, err)
	if !sink.holds(old.PublicKey()) {
		t.Error("the sink does not hold the old client key's revocation")
	}
}

// Setting the sink pushes only to the runners: a sink just joined is not up
// yet, and SyncNewSink reaches it.
func TestSetSinkLeavesSinkAlone(t *testing.T) {
	l, _ := newJoinLaptop(t, 20*time.Hour)
	rn := newRunnerNet(t, l)
	rn.add("a")
	sink := rn.addSink("collector")
	cfg, err := l.Dir.ReadConfig()
	must(t, err)
	var node key.NodePublic
	must(t, node.UnmarshalText([]byte(cfg.Sinks["collector"].ClientNodeKey)))
	var warn lockedLog
	l.Warn = &warn

	_, err = l.SetSink(ctx, node)
	must(t, err)
	if n := sink.dials.Load(); n != 0 {
		t.Errorf("SetSink dialled the sink %d times, want none", n)
	}
	if warn.String() != "" {
		t.Errorf("warnings: %q", warn.String())
	}
}

// recordExpiry notes in the expiry cache when member's certificate ends, as a
// connection to it would have.
func recordExpiry(t *testing.T, l *Laptop, member string, cert *ssh.Certificate) {
	t.Helper()
	must(t, l.Dir.RecordHostExpiry(member, time.Unix(int64(cert.ValidBefore), 0)))
}

// A sink whose certificate the laptop last saw with under
// client.HostRenewBefore left is renewed, in its role, from the day key
// alone: the owner key is not asked to sign.
func TestSinkRenewalHasSeparateConnectionDeadline(t *testing.T) {
	l, _ := newJoinLaptop(t, 20*time.Hour)
	rn := newRunnerNet(t, l)
	sink := shortSink(t, l, rn)
	recordExpiry(t, l, "collector", sink.cert)
	var connection context.Context
	l.Dial = func(ctx context.Context, addr, key string, logs io.Writer) (net.Conn, error) {
		deadline, ok := ctx.Deadline()
		if !ok || time.Until(deadline) > 30*time.Second {
			t.Fatal("sink connection must be bounded")
		}
		connection = ctx
		return rn.dial(ctx, addr, key, logs)
	}
	// Signing the renewal calls the laptop clock after the revocation swap.
	now := l.Now
	var released bool
	l.Now = func() time.Time {
		if connection != nil && connection.Err() != nil {
			released = true
		}
		return now()
	}
	if _, err := l.renewSinkCertIfDue(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !released || len(sink.store.hostCerts()) != 1 {
		t.Fatal("connection timeout still covers the trust exchange")
	}
}

func TestRenewSinkCertIfDueRenews(t *testing.T) {
	l, agent := newJoinLaptop(t, 20*time.Hour)
	rn := newRunnerNet(t, l)
	sink := shortSink(t, l, rn)
	recordExpiry(t, l, "collector", sink.cert)
	var warn lockedLog
	l.Warn = &warn

	if n := signsDuring(agent, func() { l.RenewSinkCertIfDue(ctx) }); n != 0 {
		t.Errorf("the owner key was asked for %d signatures, want none", n)
	}
	certs := sink.store.hostCerts()
	if len(certs) != 1 {
		t.Fatalf("the sink saved %d host certificates, want 1", len(certs))
	}
	owner, err := l.Dir.OwnerPub()
	must(t, err)
	if err := trust.CheckHostCert(owner, certs[0], time.Now(), trust.HostCheck{Name: "collector", HostKey: sink.hostKey.PublicKey(), Role: trust.RoleSink}); err != nil {
		t.Errorf("the renewed certificate: %v", err)
	}
	expiries, err := l.Dir.HostExpiries()
	must(t, err)
	if got, want := expiries["collector"], time.Unix(int64(certs[0].ValidBefore), 0); !got.Equal(want) {
		t.Errorf("the expiry cache says %s, want the renewed certificate's %s", got, want)
	}
	if warn.String() != "" {
		t.Errorf("warnings: %q", warn.String())
	}
}

// A sink whose certificate the laptop last saw with HostRenewBefore or more
// left is not dialled.
func TestRenewSinkCertIfDueLeavesLongCert(t *testing.T) {
	l, _ := newJoinLaptop(t, 20*time.Hour)
	rn := newRunnerNet(t, l)
	sink := rn.addSink("collector")
	recordExpiry(t, l, "collector", sink.cert)

	l.RenewSinkCertIfDue(ctx)
	if n := sink.dials.Load(); n != 0 {
		t.Errorf("the sink was dialled %d times, want none", n)
	}
}

// A sink whose certificate the laptop has never seen is dialled once to
// learn when it ends, and renewed only if that is soon.
func TestRenewSinkCertIfDueLearnsUnknownExpiry(t *testing.T) {
	l, _ := newJoinLaptop(t, 20*time.Hour)
	rn := newRunnerNet(t, l)
	sink := rn.addSink("collector")

	l.RenewSinkCertIfDue(ctx)
	if n := sink.dials.Load(); n != 1 {
		t.Errorf("the sink was dialled %d times, want 1", n)
	}
	if n := len(sink.store.hostCerts()); n != 0 {
		t.Errorf("the sink saved %d host certificates, want none: it had 30 days left", n)
	}
	expiries, err := l.Dir.HostExpiries()
	must(t, err)
	if want := time.Unix(int64(sink.cert.ValidBefore), 0); !expiries["collector"].Equal(want) {
		t.Errorf("the expiry cache says %s, want %s", expiries["collector"], want)
	}
	l.RenewSinkCertIfDue(ctx)
	if n := sink.dials.Load(); n != 1 {
		t.Errorf("after the expiry was learnt the sink was dialled again (%d dials)", n)
	}
}

// Without a sink, nothing is dialled.
func TestRenewSinkCertIfDueWithoutSink(t *testing.T) {
	l, _ := newJoinLaptop(t, 20*time.Hour)
	rn := newRunnerNet(t, l)
	a := rn.add("a")
	var warn lockedLog
	l.Warn = &warn

	l.RenewSinkCertIfDue(ctx)
	if a.dials.Load() != 0 || warn.String() != "" {
		t.Errorf("dialled a runner %d times, warned %q; want neither", a.dials.Load(), warn.String())
	}
}

// An unreachable sink is one warning naming the sink and renew, without
// its address, and is not tried again until sinkRenewRetry has passed, so a
// sink that is off does not slow every command.
func TestRenewSinkCertIfDueUnreachable(t *testing.T) {
	l, _ := newJoinLaptop(t, 20*time.Hour)
	rn := newRunnerNet(t, l)
	sink := shortSink(t, l, rn)
	recordExpiry(t, l, "collector", sink.cert)
	sink.down.Store(true)
	var warn lockedLog
	l.Warn = &warn
	// The last attempt is on the real clock, which the sink judges the
	// renewed certificate by.
	start := time.Now().Add(-sinkRenewRetry)
	l.Now = func() time.Time { return start }

	l.RenewSinkCertIfDue(ctx)
	lines := strings.Split(strings.TrimSuffix(warn.String(), "\n"), "\n")
	if len(lines) != 1 || !strings.Contains(lines[0], `"collector"`) || !strings.Contains(lines[0], "`"+cmdFor(l, "renew", "collector")+"`") {
		t.Errorf("warnings %q, want one line naming the sink and renew", warn.String())
	}
	if strings.Contains(warn.String(), sink.addr) {
		t.Errorf("the warning %q shows the sink's address", warn.String())
	}

	l.Now = func() time.Time { return start.Add(sinkRenewRetry - time.Minute) }
	l.RenewSinkCertIfDue(ctx)
	if n := sink.dials.Load(); n != 1 {
		t.Errorf("tried again within sinkRenewRetry: %d dials, want 1", n)
	}

	sink.down.Store(false)
	l.Now = func() time.Time { return start.Add(sinkRenewRetry) }
	l.RenewSinkCertIfDue(ctx)
	if n := sink.dials.Load(); n != 2 {
		t.Errorf("after sinkRenewRetry: %d dials, want 2", n)
	}
	if n := len(sink.store.hostCerts()); n != 1 {
		t.Errorf("the sink saved %d host certificates, want the renewal", n)
	}
}

// With the day key expired, the renewal fails with a warning instead of
// asking the owner key for a new day key: only commands the owner runs
// prompt.
func TestRenewSinkCertIfDueNeverPrompts(t *testing.T) {
	l, agent := newJoinLaptop(t, 20*time.Hour)
	rn := newRunnerNet(t, l)
	sink := shortSink(t, l, rn)
	recordExpiry(t, l, "collector", sink.cert)
	var warn lockedLog
	l.Warn = &warn
	// By the laptop's clock the day key has ended; the sink, on the real
	// clock, still accepts the client certificate.
	later := time.Now().Add(21 * time.Hour)
	l.Now = func() time.Time { return later }

	if n := signsDuring(agent, func() { l.RenewSinkCertIfDue(ctx) }); n != 0 {
		t.Errorf("the owner key was asked for %d signatures, want none", n)
	}
	if n := len(sink.store.hostCerts()); n != 0 {
		t.Errorf("the sink saved %d host certificates, want none", n)
	}
	if !strings.Contains(warn.String(), "day key has expired") {
		t.Errorf("warnings %q, want one saying the day key has expired", warn.String())
	}
}

// A sink whose certificate has expired cannot be renewed by a connection,
// which refuses it: the laptop warns, naming renew, at most once per
// sinkRenewRetry.
func TestRenewSinkCertIfDueExpired(t *testing.T) {
	l, _ := newJoinLaptop(t, 20*time.Hour)
	rn := newRunnerNet(t, l)
	day, err := l.CurrentDayKey()
	must(t, err)
	hostKey := trusttest.HybridSigner(t)
	// Signed as if 31 days ago, it ended a day ago.
	expired, err := day.SignHost(hostKey.PublicKey(), "collector", trust.RoleSink, time.Now().Add(-31*24*time.Hour))
	must(t, err)
	sink := rn.addSinkWithCert("collector", hostKey, expired)
	recordExpiry(t, l, "collector", expired)
	var warn lockedLog
	l.Warn = &warn

	l.RenewSinkCertIfDue(ctx)
	l.RenewSinkCertIfDue(ctx)
	if n := sink.dials.Load(); n != 1 {
		t.Errorf("the sink was dialled %d times, want 1", n)
	}
	if n := len(sink.store.hostCerts()); n != 0 {
		t.Errorf("the sink saved %d host certificates, want none", n)
	}
	lines := strings.Split(strings.TrimSuffix(warn.String(), "\n"), "\n")
	if len(lines) != 1 || !strings.Contains(lines[0], `"collector"`) || !strings.Contains(lines[0], "`"+cmdFor(l, "renew", "collector")+"`") {
		t.Errorf("warnings %q, want one line naming the sink and renew", warn.String())
	}
}

// The expiry cache can be out of date, as when a sink rejoined under its
// old name: a cached expiry that has passed still dials, and the
// connection learns the certificate the sink holds.
func TestRenewSinkCertIfDueStaleExpiry(t *testing.T) {
	l, _ := newJoinLaptop(t, 20*time.Hour)
	rn := newRunnerNet(t, l)
	sink := rn.addSink("collector")
	must(t, l.Dir.RecordHostExpiry("collector", time.Now().Add(-24*time.Hour)))
	var warn lockedLog
	l.Warn = &warn

	l.RenewSinkCertIfDue(ctx)
	if n := sink.dials.Load(); n != 1 {
		t.Errorf("the sink was dialled %d times, want 1", n)
	}
	expiries, err := l.Dir.HostExpiries()
	must(t, err)
	if want := time.Unix(int64(sink.cert.ValidBefore), 0); !expiries["collector"].Equal(want) {
		t.Errorf("the expiry cache says %s, want %s", expiries["collector"], want)
	}
	if warn.String() != "" {
		t.Errorf("warnings: %q", warn.String())
	}
}

// usageRow is the one row usageQuery answers with.
const usageRow = `{"runner":"alpha","bytes":4096}` + "\n"

// usageQuery is a sink's query command that answers `usage 24` with
// usageRow and refuses anything else.
func usageQuery(_ context.Context, s sshsrv.Session) error {
	if !slices.Equal(s.Args(), []string{"usage", "24"}) {
		return fmt.Errorf("query: unexpected %q", s.Args())
	}
	_, err := io.WriteString(s.Stdout(), usageRow)
	return err
}

// QuerySink asks the laptop's sink, and only the sink.
func TestQuerySinkReachesTheSink(t *testing.T) {
	l, _ := newJoinLaptop(t, 20*time.Hour)
	rn := newRunnerNet(t, l)
	a := rn.add("a")
	rn.sinkQuery = usageQuery
	rn.addSink("collector")

	out, err := l.QuerySink(ctx, sinkquery.Request{Name: sinkquery.Usage, Hours: 24})
	must(t, err)
	if string(out) != usageRow {
		t.Errorf("QuerySink = %q, want %q", out, usageRow)
	}
	if n := a.dials.Load(); n != 0 {
		t.Errorf("QuerySink dialled a runner %d times", n)
	}
}

// With no sink, QuerySink says so and dials nothing.
func TestQuerySinkWithoutSink(t *testing.T) {
	l, _ := newJoinLaptop(t, 20*time.Hour)
	rn := newRunnerNet(t, l)
	a := rn.add("a")
	_, err := l.QuerySink(ctx, sinkquery.Request{Name: sinkquery.Runners})
	if err == nil || !strings.Contains(err.Error(), "the laptop has no sink") {
		t.Fatalf("QuerySink = %v, want an error saying the laptop has no sink", err)
	}
	if n := a.dials.Load(); n != 0 {
		t.Errorf("QuerySink dialled a runner %d times", n)
	}
}

// With the day key expired, QuerySink fails naming renew-day-key, without
// asking the owner key for a new day key or dialling the sink.
func TestQuerySinkNeverAsksTheAgent(t *testing.T) {
	l, agent := newJoinLaptop(t, 20*time.Hour)
	rn := newRunnerNet(t, l)
	rn.sinkQuery = usageQuery
	sink := rn.addSink("collector")
	later := time.Now().Add(21 * time.Hour)
	l.Now = func() time.Time { return later }

	var err error
	if n := signsDuring(agent, func() { _, err = l.QuerySink(ctx, sinkquery.Request{Name: sinkquery.Usage, Hours: 24}) }); n != 0 {
		t.Errorf("the owner key was asked for %d signatures, want none", n)
	}
	if err == nil || !strings.Contains(err.Error(), "renew-day-key") {
		t.Fatalf("QuerySink = %v, want an error naming renew-day-key", err)
	}
	// serve tells Hoard so by this, as day_key_problem.
	if got := laptopdir.DayKeyProblemOf(err); got != laptopdir.DayKeyEnded {
		t.Errorf("QuerySink = %v, day key problem %q, want ended", err, got)
	}
	if n := sink.dials.Load(); n != 0 {
		t.Errorf("QuerySink dialled the sink %d times", n)
	}
}

// While another allmyram process holds the day key lock (as across a Touch
// ID prompt), QuerySink waits for it only until ctx ends, and says why; once
// the lock is free the same query works.
func TestQuerySinkGivesUpWhileTheDayKeyIsLocked(t *testing.T) {
	l, _ := newJoinLaptop(t, 20*time.Hour)
	rn := newRunnerNet(t, l)
	rn.sinkQuery = usageQuery
	sink := rn.addSink("collector")
	release, err := filelock.Lock(l.Dir.File(laptopdir.DayKeyLock))
	must(t, err)

	short, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	result := make(chan error, 1)
	go func() {
		_, err := l.QuerySink(short, sinkquery.Request{Name: sinkquery.Usage, Hours: 24})
		result <- err
	}()
	select {
	case err = <-result:
	case <-time.After(2 * time.Second):
		release()
		t.Fatal("QuerySink did not return within 2s while the day key was locked")
	}
	if err == nil || !strings.Contains(err.Error(), "day key") || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("QuerySink = %v, want an error naming the day key and wrapping context.DeadlineExceeded", err)
	}
	if n := sink.dials.Load(); n != 0 {
		t.Errorf("QuerySink dialled the sink %d times", n)
	}

	release()
	again, cancel2 := context.WithTimeout(ctx, 5*time.Second)
	defer cancel2()
	out, err := l.QuerySink(again, sinkquery.Request{Name: sinkquery.Usage, Hours: 24})
	must(t, err)
	if string(out) != usageRow {
		t.Errorf("QuerySink = %q, want %q", out, usageRow)
	}
}

// A query leaves a sink's host certificate as it is, even one due for
// renewal: only commands the owner runs renew it.
func TestQuerySinkDoesNotRenewTheHostCert(t *testing.T) {
	l, agent := newJoinLaptop(t, 20*time.Hour)
	rn := newRunnerNet(t, l)
	day, err := l.CurrentDayKey()
	must(t, err)
	hostKey := trusttest.HybridSigner(t)
	// Signed as if 25 days ago, it has 5 days left.
	short, err := day.SignHost(hostKey.PublicKey(), "collector", trust.RoleSink, time.Now().Add(-25*24*time.Hour))
	must(t, err)
	if left := time.Until(time.Unix(int64(short.ValidBefore), 0)); left >= client.HostRenewBefore {
		t.Fatalf("the certificate has %s left, want under %s", left, client.HostRenewBefore)
	}
	rn.sinkQuery = usageQuery
	sink := rn.addSinkWithCert("collector", hostKey, short)

	var out []byte
	if n := signsDuring(agent, func() { out, err = l.QuerySink(ctx, sinkquery.Request{Name: sinkquery.Usage, Hours: 24}) }); n != 0 {
		t.Errorf("the owner key was asked for %d signatures, want none", n)
	}
	must(t, err)
	if string(out) != usageRow {
		t.Errorf("QuerySink = %q, want %q", out, usageRow)
	}
	if n := len(sink.store.hostCerts()); n != 0 {
		t.Errorf("the sink saved %d host certificates, want none", n)
	}
	if !bytes.Equal(sink.presentedHostKey(t).Marshal(), short.Marshal()) {
		t.Error("the sink presents a new host certificate")
	}
}

// presentedHostKey is the host key r presents to a new connection.
func (r *testRunner) presentedHostKey(t *testing.T) ssh.PublicKey {
	t.Helper()
	var presented ssh.PublicKey
	// No client authentication: the handshake shows the host key first,
	// and the refusal that follows is expected.
	_, _ = ssh.Dial("tcp", r.addr, &ssh.ClientConfig{
		User: trust.ClientPrincipal,
		HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			presented = key
			return nil
		},
		HostKeyAlgorithms: []string{ssh.CertAlgoMLDSA87P384},
		Timeout:           5 * time.Second,
	})
	if presented == nil {
		t.Fatalf("%s presented no host key", r.name)
	}
	return presented
}

// A sink older than its query command is reported as such, naming the sink
// once.
func TestQuerySinkOlderSink(t *testing.T) {
	l, _ := newJoinLaptop(t, 20*time.Hour)
	rn := newRunnerNet(t, l)
	rn.addSink("collector")
	_, err := l.QuerySink(ctx, sinkquery.Request{Name: sinkquery.Runners})
	if !errors.Is(err, sinkquery.ErrUnsupported) {
		t.Fatalf("QuerySink = %v, want sinkquery.ErrUnsupported", err)
	}
	if n := strings.Count(err.Error(), "collector"); n != 1 {
		t.Errorf("QuerySink = %q, naming the sink %d times, want once", err.Error(), n)
	}
}

// openWriter is a session's standard output as the hub's io.WriteCloser.
// Closing it does nothing: the session ends when the handler returns.
type openWriter struct{ io.Writer }

func (openWriter) Close() error { return nil }

// followHub gives the sink rn will add a follow command served by a real
// hub, and returns the store that feeds it.
func followHub(t *testing.T, rn *runnerNet) *sink.Store {
	t.Helper()
	hub := sink.NewHub(sink.HubOptions{})
	store, err := sink.OpenStore(sink.StoreOptions{Dir: t.TempDir(), Hub: hub})
	must(t, err)
	rn.sinkFollow = func(ctx context.Context, s sshsrv.Session) error {
		return hub.Serve(ctx, openWriter{s.Stdout()})
	}
	return store
}

// sinkFollowing is a FollowSink running aside, with the lines it was handed.
// err is its result once done is closed.
type sinkFollowing struct {
	cancel context.CancelFunc
	lines  chan sinkquery.FollowLine
	done   chan struct{}
	err    error
}

func startFollowSink(t *testing.T, l *Laptop) *sinkFollowing {
	t.Helper()
	fctx, cancel := context.WithCancel(ctx)
	f := &sinkFollowing{cancel: cancel, lines: make(chan sinkquery.FollowLine, 16), done: make(chan struct{})}
	go func() {
		defer close(f.done)
		f.err = l.FollowSink(fctx, func(b []byte) error {
			fl, err := sinkquery.DecodeFollowLine(b)
			if err != nil {
				return err
			}
			f.lines <- fl
			return nil
		})
	}()
	t.Cleanup(func() {
		cancel()
		<-f.done
	})
	return f
}

// next is the next line, which must be of type typ.
func (f *sinkFollowing) next(t *testing.T, typ string) sinkquery.FollowLine {
	t.Helper()
	select {
	case fl := <-f.lines:
		if fl.Type != typ {
			t.Fatalf("got a %q line, want %q", fl.Type, typ)
		}
		return fl
	case <-f.done:
		t.Fatalf("FollowSink ended before a %s line: %v", typ, f.err)
	case <-time.After(5 * time.Second):
		t.Fatalf("no %s line within 5s", typ)
	}
	return sinkquery.FollowLine{}
}

func (f *sinkFollowing) result(t *testing.T, within time.Duration) error {
	t.Helper()
	select {
	case <-f.done:
		return f.err
	case <-time.After(within):
		t.Fatalf("FollowSink did not return within %s", within)
		return nil
	}
}

// FollowSink follows the laptop's sink: a snapshot first, then a heartbeat
// the sink stores, and only the sink is dialled. Connecting, the trust
// exchange and the stream ask the owner key for nothing.
func TestFollowSinkCarriesAStoredHeartbeat(t *testing.T) {
	l, agent := newJoinLaptop(t, 20*time.Hour)
	rn := newRunnerNet(t, l)
	a := rn.add("alpha")
	store := followHub(t, rn)
	rn.addSink("collector")

	at := time.Now().UTC()
	var hb *sinkquery.Heartbeat
	var err error
	signs := signsDuring(agent, func() {
		f := startFollowSink(t, l)
		f.next(t, sinkquery.FollowSnapshot)
		must(t, store.Append("alpha", "metrics", telemetry.HeartbeatMetrics(telemetry.Resource{Runner: "alpha"}, telemetry.Heartbeat{At: at, Uptime: time.Hour})))
		hb = f.next(t, sinkquery.FollowHeartbeat).Heartbeat
		f.cancel()
		err = f.result(t, 2*time.Second)
	})
	if signs != 0 {
		t.Errorf("the owner key was asked for %d signatures, want none", signs)
	}
	if hb == nil || hb.Runner != "alpha" || !hb.Time.Equal(at) {
		t.Errorf("heartbeat = %+v, want alpha's at %v", hb, at)
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("FollowSink = %v, want context.Canceled", err)
	}
	if n := a.dials.Load(); n != 0 {
		t.Errorf("FollowSink dialled a runner %d times", n)
	}
}

// With the day key expired, FollowSink fails naming renew-day-key, without
// asking the owner key for a new day key or dialling the sink.
func TestFollowSinkNeverAsksTheAgent(t *testing.T) {
	l, agent := newJoinLaptop(t, 20*time.Hour)
	rn := newRunnerNet(t, l)
	followHub(t, rn)
	sink := rn.addSink("collector")
	later := time.Now().Add(21 * time.Hour)
	l.Now = func() time.Time { return later }

	var err error
	if n := signsDuring(agent, func() { err = l.FollowSink(ctx, func([]byte) error { return nil }) }); n != 0 {
		t.Errorf("the owner key was asked for %d signatures, want none", n)
	}
	if err == nil || !strings.Contains(err.Error(), "renew-day-key") {
		t.Fatalf("FollowSink = %v, want an error naming renew-day-key", err)
	}
	// serve tells Hoard so by this, as day_key_problem.
	if got := laptopdir.DayKeyProblemOf(err); got != laptopdir.DayKeyEnded {
		t.Errorf("FollowSink = %v, day key problem %q, want ended", err, got)
	}
	if n := sink.dials.Load(); n != 0 {
		t.Errorf("FollowSink dialled the sink %d times", n)
	}
}

// While another allmyram process holds the day key lock (as across a Touch
// ID prompt), FollowSink waits for it only lockWait, and says why;
// once the lock is free it streams.
func TestFollowSinkGivesUpWhileTheDayKeyIsLocked(t *testing.T) {
	l, _ := newJoinLaptop(t, 20*time.Hour)
	rn := newRunnerNet(t, l)
	followHub(t, rn)
	sink := rn.addSink("collector")
	was := lockWait
	lockWait = 200 * time.Millisecond
	t.Cleanup(func() { lockWait = was })
	release, err := filelock.Lock(l.Dir.File(laptopdir.DayKeyLock))
	must(t, err)

	result := make(chan error, 1)
	go func() { result <- l.FollowSink(ctx, func([]byte) error { return nil }) }()
	select {
	case err = <-result:
	case <-time.After(2 * time.Second):
		release()
		t.Fatal("FollowSink did not return within 2s while the day key was locked")
	}
	if !errors.Is(err, laptopdir.ErrDayKeyBusy) {
		t.Fatalf("FollowSink = %v, want laptopdir.ErrDayKeyBusy", err)
	}
	if n := sink.dials.Load(); n != 0 {
		t.Errorf("FollowSink dialled the sink %d times", n)
	}

	release()
	f := startFollowSink(t, l)
	f.next(t, sinkquery.FollowSnapshot)
}

// While the stream is open FollowSink holds no day key lock: another
// process can take it at once.
func TestFollowSinkHoldsNoDayKeyLockWhileStreaming(t *testing.T) {
	l, _ := newJoinLaptop(t, 20*time.Hour)
	rn := newRunnerNet(t, l)
	followHub(t, rn)
	rn.addSink("collector")

	f := startFollowSink(t, l)
	f.next(t, sinkquery.FollowSnapshot)
	short, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	unlock, err := l.Dir.LockDayKey(short)
	if err != nil {
		t.Fatalf("taking the day key lock while following: %v", err)
	}
	unlock()
}

// With no sink, FollowSink says so and dials nothing.
func TestFollowSinkWithoutSink(t *testing.T) {
	l, _ := newJoinLaptop(t, 20*time.Hour)
	rn := newRunnerNet(t, l)
	a := rn.add("alpha")
	err := l.FollowSink(ctx, func([]byte) error { return nil })
	if err == nil || !strings.Contains(err.Error(), "the laptop has no sink") {
		t.Fatalf("FollowSink = %v, want an error saying the laptop has no sink", err)
	}
	if n := a.dials.Load(); n != 0 {
		t.Errorf("FollowSink dialled a runner %d times", n)
	}
}

// A sink older than its follow command is reported as such, naming the
// sink once.
func TestFollowSinkOlderSink(t *testing.T) {
	l, _ := newJoinLaptop(t, 20*time.Hour)
	rn := newRunnerNet(t, l)
	rn.addSink("collector")
	err := l.FollowSink(ctx, func([]byte) error { return nil })
	if !errors.Is(err, sinkquery.ErrFollowUnsupported) {
		t.Fatalf("FollowSink = %v, want sinkquery.ErrFollowUnsupported", err)
	}
	if n := strings.Count(err.Error(), "collector"); n != 1 {
		t.Errorf("FollowSink = %q, naming the sink %d times, want once", err.Error(), n)
	}
}

// A client config that names no sink has none, whatever else the laptop
// lacks: the owner key is not needed to say so. One that names a sink
// still needs the owner key to read the sink record.
func TestCurrentSinkWithoutAnOwnerKey(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "allmyram")
	must(t, os.Mkdir(dir, 0o700))
	config := filepath.Join(dir, "client.json")
	must(t, os.WriteFile(config, []byte("{}\n"), 0o600))
	l, err := Open(config)
	must(t, err)
	if name, err := l.CurrentSink(); err != nil || name != "" {
		t.Errorf("no sink in client.json: CurrentSink = %q, %v; want none", name, err)
	}

	must(t, os.WriteFile(config, []byte(`{"sinks":{"collector":{"address":"collector:22"}}}`+"\n"), 0o600))
	if name, err := l.CurrentSink(); err == nil || !strings.Contains(err.Error(), "owner key") {
		t.Errorf("a sink in client.json, no owner key: CurrentSink = %q, %v; want the owner key's error", name, err)
	}
}
