// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package owner

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"os"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tailscale/tailcat"
	"golang.org/x/crypto/ssh"
	"tailscale.com/types/key"

	"allmyram.org/internal/filelock"
	"allmyram.org/internal/join"
	"allmyram.org/internal/laptopdir"
	"allmyram.org/internal/transport"
	"allmyram.org/internal/trust"
	"allmyram.org/internal/trust/trusttest"
)

// newJoinLaptop is newLaptop on the real clock: the runner's side of a join
// checks the host certificate against time.Now.
func newJoinLaptop(t *testing.T, dayLeft time.Duration) (*Laptop, *trusttest.Agent) {
	t.Helper()
	l, agent := newLaptopAt(t, time.Now(), dayLeft)
	l.Now = time.Now
	return l, agent
}

func testAddr(t *testing.T) tailcat.Addr {
	t.Helper()
	ci := &tailcat.ConnInfo{
		ServerPublic:      tailcat.NodePublic{NodePublic: key.NewNode().Public()},
		ServerDiscoPublic: tailcat.DiscoPublic{DiscoPublic: key.NewDisco().Public()},
		PresharedKey:      tailcat.NewPresharedKey(),
		RegionID:          1,
	}
	return ci.Addr()
}

// newRunner is a runner called name joining for the first time.
func newRunner(t *testing.T, name string) join.RunnerParams {
	t.Helper()
	return join.RunnerParams{
		Name:            name,
		HostKey:         trusttest.HybridSigner(t),
		Address:         testAddr(t),
		NodeKey:         key.NewNode().Public(),
		ShowFingerprint: func(string) {},
	}
}

// ownerSigner reaches the owner key in the laptop's agent. Each signature
// counts in agent.Signs().
func ownerSigner(t *testing.T, l *Laptop) ssh.Signer {
	t.Helper()
	socket, err := l.Dir.AgentSocket()
	must(t, err)
	pub, err := l.Dir.OwnerPub()
	must(t, err)
	o, err := trust.ConnectOwner(socket, pub)
	must(t, err)
	t.Cleanup(func() { o.Close() })
	return o.Signer()
}

func approveAll(context.Context, join.Pending) (bool, error) { return true, nil }

func runners(t *testing.T, l *Laptop) map[string]laptopdir.RunnerEntry {
	t.Helper()
	cfg, err := l.Dir.ReadConfig()
	must(t, err)
	return cfg.Runners
}

func setRunner(t *testing.T, l *Laptop, name string, e laptopdir.RunnerEntry) {
	t.Helper()
	must(t, l.Dir.UpdateConfig(func(c *laptopdir.Config) error {
		if c.Runners == nil {
			c.Runners = map[string]laptopdir.RunnerEntry{}
		}
		c.Runners[name] = e
		return nil
	}))
}

// joinRun is how one join ended on each side.
type joinRun struct {
	pending   join.Pending
	laptopErr error
	result    join.RunnerResult
	runnerErr error
}

// joinOpts adjust runJoin: onSave runs as the runner saves, beforeRelease
// once RunLaptop has returned but before the hooks' lock is released.
type joinOpts struct {
	approve       func(context.Context, join.Pending) (bool, error)
	onSave        func()
	beforeRelease func()
}

// runJoin runs the laptop's hooks under join.RunLaptop against join.RunRunner
// over net.Pipe.
func runJoin(t *testing.T, l *Laptop, p join.RunnerParams, o joinOpts) joinRun {
	t.Helper()
	if o.approve == nil {
		o.approve = approveAll
	}
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	must(t, err)
	inv := join.Invite{Addr: testAddr(t), SignKey: pub}
	hello, err := l.laptopHello()
	must(t, err)
	hooks, release := l.joinHooks(o.approve, true)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	lc, rc := net.Pipe()
	var run joinRun
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer rc.Close()
		run.result, run.runnerErr = join.RunRunner(ctx, rc, inv, p, func(join.RunnerResult) error {
			if o.onSave != nil {
				o.onSave()
			}
			return nil
		})
	}()
	run.pending, run.laptopErr = join.RunLaptop(ctx, lc, transport.NodeAddr(p.NodeKey), inv, priv, hello, hooks)
	if o.beforeRelease != nil {
		o.beforeRelease()
	}
	release()
	lc.Close()
	<-done
	return run
}

func mustJoin(t *testing.T, run joinRun) {
	t.Helper()
	if run.laptopErr != nil || run.runnerErr != nil {
		t.Fatalf("join: laptop %v, runner %v", run.laptopErr, run.runnerErr)
	}
}

func TestJoinWritesClientJSONAfterAck(t *testing.T) {
	l, agent := newJoinLaptop(t, 20*time.Hour)
	balrog := laptopdir.RunnerEntry{Address: string(testAddr(t)), HostKey: authorizedLine(trusttest.Ed25519Signer(t).PublicKey())}
	setRunner(t, l, "balrog", balrog)
	p := newRunner(t, "smaug")

	var savedBeforeEntry atomic.Bool
	run := runJoin(t, l, p, joinOpts{onSave: func() {
		_, ok := runners(t, l)["smaug"]
		savedBeforeEntry.Store(!ok)
	}})
	mustJoin(t, run)
	if !savedBeforeEntry.Load() {
		t.Error("client.json named smaug before the runner had saved")
	}
	if run.pending.Replacement {
		t.Error("a first join is reported as a replacement")
	}
	rs := runners(t, l)
	want := laptopdir.RunnerEntry{Address: string(p.Address), HostKey: authorizedLine(p.HostKey.PublicKey())}
	if rs["smaug"] != want {
		t.Errorf("smaug's entry = %+v, want %+v", rs["smaug"], want)
	}
	if rs["balrog"] != balrog {
		t.Errorf("balrog's entry = %+v, want it kept as %+v", rs["balrog"], balrog)
	}
	if m := mode(t, l.Dir.ConfigPath); m != 0o600 {
		t.Errorf("client.json has mode %04o, want 0600", m)
	}
	wantSigns(t, agent, 0) // a valid day key: no prompt
}

func TestJoinReplacementUpdatesEntry(t *testing.T) {
	l, _ := newJoinLaptop(t, 20*time.Hour)
	setRunner(t, l, "smaug", laptopdir.RunnerEntry{Address: string(testAddr(t)), HostKey: authorizedLine(trusttest.Ed25519Signer(t).PublicKey())})
	p := newRunner(t, "smaug")

	var asked atomic.Bool
	run := runJoin(t, l, p, joinOpts{approve: func(_ context.Context, pd join.Pending) (bool, error) {
		asked.Store(pd.Replacement)
		return true, nil
	}})
	mustJoin(t, run)
	if !asked.Load() || !run.pending.Replacement {
		t.Error("a runner with a known name and another host key is not a replacement")
	}
	rs := runners(t, l)
	want := laptopdir.RunnerEntry{Address: string(p.Address), HostKey: authorizedLine(p.HostKey.PublicKey())}
	if len(rs) != 1 || rs["smaug"] != want {
		t.Errorf("runners = %+v, want only smaug as %+v", rs, want)
	}
}

func TestJoinSameRunnerAgainIsNoReplacement(t *testing.T) {
	l, _ := newJoinLaptop(t, 20*time.Hour)
	p := newRunner(t, "smaug")
	setRunner(t, l, "smaug", laptopdir.RunnerEntry{Address: string(p.Address), HostKey: authorizedLine(p.HostKey.PublicKey())})
	run := runJoin(t, l, p, joinOpts{})
	mustJoin(t, run)
	if run.pending.Replacement {
		t.Error("the same name, host key and address is reported as a replacement")
	}
}

func TestRefuseEd25519HostBeforeRenewing(t *testing.T) {
	l, agent := newJoinLaptop(t, -time.Hour)
	p := newRunner(t, "smaug")
	p.HostKey = trusttest.Ed25519Signer(t)
	run := runJoin(t, l, p, joinOpts{approve: approveAll})
	if run.laptopErr == nil || !strings.Contains(run.laptopErr.Error(), ssh.KeyAlgoMLDSA87P384) || run.runnerErr == nil || len(runners(t, l)) != 0 {
		t.Fatalf("join: laptop %v, runner %v", run.laptopErr, run.runnerErr)
	}
	wantSigns(t, agent, 0)
}

func TestRefusedJoinWritesNothing(t *testing.T) {
	l, agent := newJoinLaptop(t, -time.Hour)
	run := runJoin(t, l, newRunner(t, "smaug"), joinOpts{approve: func(context.Context, join.Pending) (bool, error) { return false, nil }})
	if !errors.Is(run.laptopErr, join.ErrRefused) || !errors.Is(run.runnerErr, join.ErrRefused) {
		t.Fatalf("join: laptop %v, runner %v; want both refused", run.laptopErr, run.runnerErr)
	}
	if rs := runners(t, l); len(rs) != 0 {
		t.Errorf("runners = %+v after a refusal", rs)
	}
	wantSigns(t, agent, 0) // no day key is made for a refused join
}

// The join judges the runner's clock against the laptop's own clock.
func TestJoinComparesClocksByTheLaptopsClock(t *testing.T) {
	l, agent := newJoinLaptop(t, -time.Hour)
	l.Now = func() time.Time { return time.Now().Add(-7 * time.Minute) }
	l.NTPQuery = func(string) (time.Duration, error) { return -7 * time.Minute, nil }
	run := runJoin(t, l, newRunner(t, "smaug"), joinOpts{})
	if !errors.Is(run.laptopErr, join.ErrClockSkew) || !errors.Is(run.runnerErr, join.ErrLaptopRefusedClock) {
		t.Fatalf("join: laptop %v, runner %v; want both to stop on the clocks", run.laptopErr, run.runnerErr)
	}
	if !strings.Contains(run.laptopErr.Error(), "set the clock right on this laptop") {
		t.Errorf("laptop error %q does not name this laptop's clock, which NTP finds slow", run.laptopErr)
	}
	if rs := runners(t, l); len(rs) != 0 {
		t.Errorf("runners = %+v after a refusal", rs)
	}
	wantSigns(t, agent, 0)
}

func TestRevokeDuringApprovalIncluded(t *testing.T) {
	l, _ := newJoinLaptop(t, 20*time.Hour)
	owner := ownerSigner(t, l)
	revoked := trusttest.Ed25519Signer(t).PublicKey()
	run := runJoin(t, l, newRunner(t, "smaug"), joinOpts{approve: func(context.Context, join.Pending) (bool, error) {
		// The owner revokes a key in another window while this one waits.
		r, err := trust.SignRevocation(owner, revoked)
		if err != nil {
			return false, err
		}
		return true, l.Dir.UpdateRevocations(func(revs *trust.Revocations) error {
			_, err := revs.Merge([]trust.Revocation{r})
			return err
		})
	}})
	mustJoin(t, run)
	if !run.result.Revocations.Has(revoked) {
		t.Error("a revocation made during the approval did not reach the runner")
	}
}

func TestJoinAddsRunnersRevocations(t *testing.T) {
	l, _ := newJoinLaptop(t, 20*time.Hour)
	owner := ownerSigner(t, l)
	revoked := trusttest.Ed25519Signer(t).PublicKey()
	r, err := trust.SignRevocation(owner, revoked)
	must(t, err)
	held := trust.NewRevocations(owner.PublicKey())
	_, err = held.Merge([]trust.Revocation{r})
	must(t, err)
	p := newRunner(t, "smaug")
	p.Owner, p.Revocations = owner.PublicKey(), held

	mustJoin(t, runJoin(t, l, p, joinOpts{}))
	revs, err := l.Dir.Revocations()
	must(t, err)
	if !revs.Has(revoked) {
		t.Error("the laptop did not keep the revocation the runner held")
	}
}

func TestRevocationLockHeldUntilCommit(t *testing.T) {
	l, _ := newJoinLaptop(t, 20*time.Hour)
	var revoked atomic.Bool
	revokeDone := make(chan struct{})
	run := runJoin(t, l, newRunner(t, "smaug"), joinOpts{
		onSave: func() {
			// A revoke started after the laptop sent its revocations.
			go func() {
				defer close(revokeDone)
				unlock, err := filelock.Lock(l.Dir.File(laptopdir.RevocationsLock))
				if err != nil {
					t.Error(err)
					return
				}
				revoked.Store(true)
				unlock()
			}()
		},
		beforeRelease: func() {
			time.Sleep(100 * time.Millisecond)
			if revoked.Load() {
				t.Error("a revoke got the revocation lock before the join had recorded the runner")
			}
			if _, ok := runners(t, l)["smaug"]; !ok {
				t.Error("smaug is not recorded when the join returns")
			}
		},
	})
	mustJoin(t, run)
	select {
	case <-revokeDone:
	case <-time.After(5 * time.Second):
		t.Fatal("the revocation lock was not released after the join")
	}
}

// A join that fails after Finish took the revocation lock releases it once
// Wait returns, so a later revoke or join is not stuck behind it.
func TestFinishErrorReleasesLock(t *testing.T) {
	// A lock handle nobody unlocked becomes garbage once the join returns,
	// and collecting it closes its file and so frees the lock; with the
	// collector off, only an unlock frees it.
	defer debug.SetGCPercent(debug.SetGCPercent(-1))
	l, agent := newJoinLaptop(t, -time.Hour)
	must(t, agent.RemoveAll()) // the day key cannot be renewed
	p := newRunner(t, "smaug")
	i, _, rc := startPipeInvite(t, l, InviteOptions{Approve: approveAll}, p.NodeKey, 0)
	var runnerErr error
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer rc.Close()
		_, runnerErr = join.RunRunner(ctx, rc, i.Invite, p, func(join.RunnerResult) error { return nil })
	}()
	_, err := i.Wait(ctx)
	<-done
	if err == nil || !errors.Is(runnerErr, join.ErrLaptopFailed) {
		t.Fatalf("join: Wait %v, runner %v; want the laptop's failure", err, runnerErr)
	}
	if rs := runners(t, l); len(rs) != 0 {
		t.Errorf("runners = %+v after a failed join", rs)
	}
	locked := make(chan error, 1)
	go func() {
		unlock, err := filelock.Lock(l.Dir.File(laptopdir.RevocationsLock))
		if err == nil {
			unlock()
		}
		locked <- err
	}()
	select {
	case err := <-locked:
		if err != nil {
			t.Fatalf("taking the revocation lock after the failed join: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the revocation lock is still held after a failed join")
	}
}

func TestJoinSignsHostCertWithDayKey(t *testing.T) {
	l, agent := newJoinLaptop(t, -time.Hour) // expired
	p := newRunner(t, "smaug")
	run := runJoin(t, l, p, joinOpts{})
	mustJoin(t, run)
	wantSigns(t, agent, 1)
	day, err := l.CurrentDayKey()
	must(t, err)
	got, err := trust.DayCertOf(run.result.HostCert)
	must(t, err)
	if string(got.Marshal()) != string(day.Cert.Marshal()) {
		t.Error("the host certificate is not from the new day key")
	}
	ownerPub, err := l.Dir.OwnerPub()
	must(t, err)
	must(t, trust.CheckHostCert(ownerPub, run.result.HostCert, time.Now(), trust.HostCheck{Name: "smaug", HostKey: p.HostKey.PublicKey(), Role: trust.RoleRunner}))
}

// pipeListener is an invite listener that hands out one end of a net.Pipe,
// reporting remote as the runner's address.
type pipeListener struct {
	conn            net.Conn
	drained, closed atomic.Bool
	acceptOnce      sync.Once
}

type remoteConn struct {
	net.Conn
	remote net.Addr
	// failWrite, when above zero, makes that write (counted from 1) and the
	// ones after it fail.
	failWrite, writes int
}

func (c *remoteConn) RemoteAddr() net.Addr { return c.remote }

func (c *remoteConn) Write(p []byte) (int, error) {
	c.writes++
	if c.failWrite > 0 && c.writes >= c.failWrite {
		c.Conn.Close()
		return 0, errors.New("connection lost")
	}
	return c.Conn.Write(p)
}

func (p *pipeListener) Accept(ctx context.Context) (net.Conn, error) {
	var c net.Conn
	p.acceptOnce.Do(func() { c = p.conn })
	if c == nil {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return c, nil
}

func (p *pipeListener) Drain(context.Context) error { p.drained.Store(true); return nil }
func (p *pipeListener) Close() error                { p.closed.Store(true); return nil }

// startPipeInvite is StartInvite with a pipeListener in place of tailcat. It
// returns the runner's end, or nil when conn is nil (no runner comes).
func startPipeInvite(t *testing.T, l *Laptop, opts InviteOptions, runnerNode key.NodePublic, failWrite int) (*Inviting, *pipeListener, net.Conn) {
	t.Helper()
	i, err := l.prepareInvite(opts)
	must(t, err)
	ln := &pipeListener{}
	var rc net.Conn
	if !runnerNode.IsZero() {
		var lc net.Conn
		lc, rc = net.Pipe()
		ln.conn = &remoteConn{
			Conn:      lc,
			remote:    &net.TCPAddr{IP: transport.NodeAddr(runnerNode).AsSlice(), Port: 49152},
			failWrite: failWrite,
		}
	}
	i.listen(ln, testAddr(t))
	return i, ln, rc
}

func TestWaitJoinsAndClosesListener(t *testing.T) {
	l, _ := newJoinLaptop(t, 20*time.Hour)
	p := newRunner(t, "smaug")
	i, ln, rc := startPipeInvite(t, l, InviteOptions{Approve: approveAll}, p.NodeKey, 0)
	var res join.RunnerResult
	var runnerErr error
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer rc.Close()
		res, runnerErr = join.RunRunner(ctx, rc, i.Invite, p, func(join.RunnerResult) error { return nil })
	}()
	pd, err := i.Wait(ctx)
	<-done
	if err != nil || runnerErr != nil {
		t.Fatalf("join: Wait %v, runner %v", err, runnerErr)
	}
	if pd.Name != "smaug" {
		t.Errorf("Wait = %q, want smaug", pd.Name)
	}
	if _, ok := runners(t, l)["smaug"]; !ok {
		t.Error("smaug is not in client.json")
	}
	_, err = join.VerifyBundle(i.Invite, res.Bundle, "smaug", p.HostKey.PublicKey(), trust.RoleRunner)
	must(t, err)
	if !ln.drained.Load() || !ln.closed.Load() {
		t.Errorf("listener drained %v, closed %v; want both", ln.drained.Load(), ln.closed.Load())
	}
}

// InviteOptions.AtTerminal reaches the join: at a terminal, a day key with
// under EarlyRenewal left is renewed as the join finishes.
func TestWaitPassesAtTerminal(t *testing.T) {
	for _, tc := range []struct {
		atTerminal bool
		signs      int
	}{{false, 0}, {true, 1}} {
		t.Run(fmt.Sprintf("atTerminal=%v", tc.atTerminal), func(t *testing.T) {
			l, agent := newJoinLaptop(t, time.Hour)
			p := newRunner(t, "smaug")
			i, _, rc := startPipeInvite(t, l, InviteOptions{Approve: approveAll, AtTerminal: tc.atTerminal}, p.NodeKey, 0)
			done := make(chan error, 1)
			go func() {
				defer rc.Close()
				_, err := join.RunRunner(ctx, rc, i.Invite, p, func(join.RunnerResult) error { return nil })
				done <- err
			}()
			_, err := i.Wait(ctx)
			if rerr := <-done; err != nil || rerr != nil {
				t.Fatalf("join: Wait %v, runner %v", err, rerr)
			}
			wantSigns(t, agent, tc.signs)
		})
	}
}

func TestWaitGivesUpWithoutRunner(t *testing.T) {
	l, _ := newJoinLaptop(t, 20*time.Hour)
	i, ln, _ := startPipeInvite(t, l, InviteOptions{Approve: approveAll, Wait: 50 * time.Millisecond}, key.NodePublic{}, 0)
	_, err := i.Wait(ctx)
	if err == nil || !strings.Contains(err.Error(), "no runner joined") {
		t.Fatalf("Wait = %v, want no runner joined", err)
	}
	if want := "run `" + cmdFor(l, "invite") + "` again"; !strings.Contains(err.Error(), want) {
		t.Errorf("Wait = %v, want it to say to %s", err, want)
	}
	if !ln.closed.Load() {
		t.Error("the listener is still open")
	}
}

func writeEd25519Client(t *testing.T, l *Laptop) {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	must(t, err)
	block, err := ssh.MarshalPrivateKey(priv, "client")
	must(t, err)
	must(t, os.WriteFile(l.Dir.File(laptopdir.ClientKeyFile), pem.EncodeToMemory(block), 0600))
}

func TestPrepareInviteRefusesEd25519Client(t *testing.T) {
	l, _ := newJoinLaptop(t, 20*time.Hour)
	writeEd25519Client(t, l)
	if _, err := l.prepareInvite(InviteOptions{Approve: approveAll}); err == nil || !strings.Contains(err.Error(), ssh.KeyAlgoMLDSA87P384) {
		t.Fatalf("invite refusal: %v", err)
	}
}

func TestPrepareInviteDefaultWait(t *testing.T) {
	l, _ := newJoinLaptop(t, 20*time.Hour)
	i, err := l.prepareInvite(InviteOptions{Approve: approveAll})
	must(t, err)
	if i.wait != 15*time.Minute {
		t.Errorf("wait = %s, want 15m", i.wait)
	}
}

func TestWaitAckLostIsRecorded(t *testing.T) {
	l, _ := newJoinLaptop(t, 20*time.Hour)
	p := newRunner(t, "smaug")
	// The laptop's fourth message is the acknowledgement.
	i, _, rc := startPipeInvite(t, l, InviteOptions{Approve: approveAll}, p.NodeKey, 4)
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer rc.Close()
		join.RunRunner(ctx, rc, i.Invite, p, func(join.RunnerResult) error { return nil })
	}()
	pd, err := i.Wait(ctx)
	<-done
	if pd.Name != "smaug" || !errors.Is(err, join.ErrAckLost) {
		t.Fatalf("Wait = %q, %v; want the runner together with join.ErrAckLost", pd.Name, err)
	}
	if !strings.Contains(err.Error(), "recorded on the laptop") || !strings.Contains(err.Error(), "may not have heard back") {
		t.Errorf("Wait's error %q should say the runner is recorded but may not have heard back", err)
	}
	if _, ok := runners(t, l)["smaug"]; !ok {
		t.Error("smaug is not in client.json")
	}
}

// StartInvite without Approve fails on that, before it listens: the error
// names Approve, which a failure to reach DERP would not.
func TestStartInviteNeedsApprove(t *testing.T) {
	l, _ := newJoinLaptop(t, 20*time.Hour)
	i, err := l.StartInvite(ctx, InviteOptions{})
	if i != nil {
		i.ln.Close()
	}
	if err == nil || !strings.Contains(err.Error(), "Approve") {
		t.Fatalf("StartInvite without Approve = %v, want an error naming Approve", err)
	}
}
