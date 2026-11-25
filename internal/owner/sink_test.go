package owner

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"tailscale.com/types/key"

	"allmyram/internal/join"
	"allmyram/internal/laptopdir"
	"allmyram/internal/trust"
	"allmyram/internal/trust/trusttest"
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
	if i.TailnetPeer.IsValid() {
		t.Errorf("a sink invite has tailnet peer %s, want none", i.TailnetPeer)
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
	i, _, rc := startPipeInvite(t, l, InviteOptions{Role: role, TailnetPeer: testTailnetPeer, Approve: approveAll}, p.NodeKey, 0)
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
	cfg, err := l.Dir.ReadConfig()
	must(t, err)
	if _, ok := cfg.Sinks["collector"]; !ok {
		t.Error("the sink is not recorded")
	}
	if held := laptopSinkRecord(t, l); held != nil {
		t.Errorf("a sink record was saved: %v", held)
	}
}
