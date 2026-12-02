// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package join

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"net"
	"net/netip"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"allmyram.org/internal/skew"
	"allmyram.org/internal/transport"
	"allmyram.org/internal/trust"
	"allmyram.org/internal/trust/trusttest"

	"github.com/tailscale/tailcat"
	"golang.org/x/crypto/ssh"
	"tailscale.com/types/key"
)

// rig runs both sides of a join over net.Pipe with real keys and records what
// each hook was given.
type rig struct {
	t           *testing.T
	inv         Invite // the laptop's invite
	runnerInv   Invite // the invite the runner was given
	signPriv    ed25519.PrivateKey
	owner       ssh.Signer
	day         trust.DayKey
	laptopRevs  *trust.Revocations
	hello       LaptopHello
	params      RunnerParams
	peer        netip.Addr
	approve     bool
	replacement bool
	// finishOmitsRunnerRevs makes Finish send only the laptop's own
	// revocations, to show the runner keeps its own regardless.
	finishOmitsRunnerRevs bool
	saveErr               error
	// approveErr and finishErr make those hooks fail; approveDelay makes
	// Approve wait first; onCommit runs inside Commit.
	approveErr   error
	approveDelay time.Duration
	finishErr    error
	onCommit     func()
	// runnerConn is the runner's end of the connection during run.
	runnerConn net.Conn
	// laptopNow is LaptopHooks.Now and laptopOffset LaptopHooks.LaptopOffset;
	// nil leaves them unset.
	laptopNow    func() time.Time
	laptopOffset func() skew.Offset

	mu               sync.Mutex
	replacementAsked []Pending
	approved         []Pending
	committed        []Pending
	finished         [][]trust.Revocation
	saved            []RunnerResult
	shown            []string
}

func newRig(t *testing.T) *rig {
	t.Helper()
	inv, priv := testInvite(t)
	owner := trusttest.Ed25519Signer(t)
	day, _, err := trust.NewDayKey(owner, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	runnerNode := key.NewNode().Public()
	r := &rig{
		t:          t,
		inv:        inv,
		runnerInv:  inv,
		signPriv:   priv,
		owner:      owner,
		day:        day,
		laptopRevs: trust.NewRevocations(owner.PublicKey()),
		peer:       transport.NodeAddr(runnerNode),
		approve:    true,
	}
	r.hello = LaptopHello{
		Owner:       owner.PublicKey(),
		ClientKey:   trusttest.Ed25519Signer(t).PublicKey(),
		Revocations: r.laptopRevs,
		NodeKey:     key.NewNode().Public(),
		TailnetPeer: netip.MustParseAddr("100.64.1.2"),
	}
	r.params = RunnerParams{
		Name:    "smaug",
		HostKey: trusttest.Ed25519Signer(t),
		Address: testAddr(t),
		NodeKey: runnerNode,
		ShowFingerprint: func(fp string) {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.shown = append(r.shown, fp)
		},
	}
	return r
}

// useOwner makes priv the owner key, with a new day key and an empty set of
// laptop revocations.
func (r *rig) useOwner(t *testing.T, priv any) {
	t.Helper()
	owner, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	if r.day, _, err = trust.NewDayKey(owner, time.Now()); err != nil {
		t.Fatal(err)
	}
	r.owner = owner
	r.laptopRevs = trust.NewRevocations(owner.PublicKey())
	r.hello.Owner = owner.PublicKey()
	r.hello.Revocations = r.laptopRevs
}

func (r *rig) hooks() LaptopHooks {
	return LaptopHooks{
		Now:          r.laptopNow,
		LaptopOffset: r.laptopOffset,
		IsReplacement: func(name string, hostKey ssh.PublicKey, addr tailcat.Addr) bool {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.replacementAsked = append(r.replacementAsked, Pending{Name: name, HostKey: hostKey, Address: addr})
			return r.replacement
		},
		Approve: func(_ context.Context, p Pending) (bool, error) {
			time.Sleep(r.approveDelay)
			r.mu.Lock()
			defer r.mu.Unlock()
			r.approved = append(r.approved, p)
			return r.approve, r.approveErr
		},
		Finish: func(_ context.Context, p Pending, runnerRevs []trust.Revocation) (*ssh.Certificate, *trust.Revocations, error) {
			r.mu.Lock()
			r.finished = append(r.finished, runnerRevs)
			r.mu.Unlock()
			if r.finishErr != nil {
				return nil, nil, r.finishErr
			}
			cert, err := r.day.SignHost(p.HostKey, p.Name, p.Role, time.Now())
			if err != nil {
				return nil, nil, err
			}
			revs := trust.NewRevocations(r.owner.PublicKey())
			if _, err := revs.Merge(r.laptopRevs.List()); err != nil {
				return nil, nil, err
			}
			if !r.finishOmitsRunnerRevs {
				if _, err := revs.Merge(runnerRevs); err != nil {
					return nil, nil, err
				}
			}
			return cert, revs, nil
		},
		Commit: func(p Pending) error {
			if r.onCommit != nil {
				r.onCommit()
			}
			r.mu.Lock()
			defer r.mu.Unlock()
			r.committed = append(r.committed, p)
			return nil
		},
	}
}

func (r *rig) save(res RunnerResult) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.saveErr != nil {
		return r.saveErr
	}
	r.saved = append(r.saved, res)
	return nil
}

type outcome struct {
	pending   Pending
	laptopErr error
	result    RunnerResult
	runnerErr error
}

// rewriteFunc may change frame i (counted per direction) passing in dir,
// which is "laptop->runner" or "runner->laptop".
type rewriteFunc func(dir string, i int, frame []byte) []byte

// run runs the laptop and the runner to completion, with a relay between them
// when rewrite is set.
func (r *rig) run(rewrite rewriteFunc) outcome {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	var wg sync.WaitGroup
	laptopConn, runnerConn := net.Pipe()
	if rewrite != nil {
		var relayL, relayR net.Conn
		laptopConn, relayL = net.Pipe()
		relayR, runnerConn = net.Pipe()
		forward := func(src, dst net.Conn, dir string) {
			defer wg.Done()
			defer src.Close()
			defer dst.Close()
			for i := 0; ; i++ {
				f, err := readFrame(src)
				if err != nil {
					return
				}
				if err := writeFrame(dst, rewrite(dir, i, f)); err != nil {
					return
				}
			}
		}
		wg.Add(2)
		go forward(relayL, relayR, "laptop->runner")
		go forward(relayR, relayL, "runner->laptop")
	}

	r.runnerConn = runnerConn
	var o outcome
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer laptopConn.Close()
		o.pending, o.laptopErr = RunLaptop(ctx, laptopConn, r.peer, r.inv, r.signPriv, r.hello, r.hooks())
	}()
	o.result, o.runnerErr = RunRunner(ctx, runnerConn, r.runnerInv, r.params, r.save)
	runnerConn.Close()
	wg.Wait()
	return o
}

func (r *rig) noWrites() {
	r.t.Helper()
	if len(r.saved) != 0 || len(r.committed) != 0 {
		r.t.Fatalf("saved %d times and committed %d times, want neither", len(r.saved), len(r.committed))
	}
}

func TestJoinHappyPath(t *testing.T) {
	r := newRig(t)
	o := r.run(nil)
	if o.laptopErr != nil || o.runnerErr != nil {
		t.Fatalf("laptop: %v; runner: %v", o.laptopErr, o.runnerErr)
	}
	if len(r.shown) != 1 || len(r.approved) != 1 || r.shown[0] != r.approved[0].Fingerprint {
		t.Fatalf("runner showed %q, laptop asked about %+v", r.shown, r.approved)
	}
	if o.pending.Fingerprint != r.shown[0] {
		t.Fatalf("RunLaptop returned fingerprint %q, runner showed %q", o.pending.Fingerprint, r.shown[0])
	}

	if len(r.committed) != 1 {
		t.Fatalf("committed %d times, want 1", len(r.committed))
	}
	c := r.committed[0]
	host := r.params.HostKey.PublicKey()
	if c.Name != "smaug" || c.Address != r.params.Address || !keysEqual(c.HostKey, host) || c.Replacement {
		t.Fatalf("committed %+v", c)
	}

	if len(r.saved) != 1 {
		t.Fatalf("saved %d times, want 1", len(r.saved))
	}
	s := r.saved[0]
	if !keysEqual(s.Owner, r.owner.PublicKey()) {
		t.Fatal("saved another owner")
	}
	if err := trust.CheckHostCert(r.owner.PublicKey(), s.HostCert, time.Now(), trust.HostCheck{Name: "smaug", HostKey: host, Role: trust.RoleRunner}); err != nil {
		t.Fatalf("saved host certificate: %v", err)
	}
	tf, err := VerifyBundle(r.inv, s.Bundle, "smaug", host, trust.RoleRunner)
	if err != nil {
		t.Fatalf("saved bundle: %v", err)
	}
	if len(tf.Allowed) != 1 || tf.Allowed[0] != r.hello.NodeKey.String() {
		t.Fatalf("bundle allows %q, want the laptop's node key %s", tf.Allowed, r.hello.NodeKey)
	}
	if tf.EgressCheckTailnetPeer != "100.64.1.2" {
		t.Fatalf("bundle tailnet peer %q", tf.EgressCheckTailnetPeer)
	}
	if tf.OwnerPublicKey != authorizedLine(r.owner.PublicKey()) {
		t.Fatalf("bundle owner %q", tf.OwnerPublicKey)
	}
	if o.result.Bundle == nil || string(o.result.Bundle) != string(s.Bundle) {
		t.Fatal("RunRunner returned something other than what it saved")
	}
}

func TestRefusalWritesNothing(t *testing.T) {
	r := newRig(t)
	r.approve = false
	o := r.run(nil)
	if !errors.Is(o.laptopErr, ErrRefused) || !errors.Is(o.runnerErr, ErrRefused) {
		t.Fatalf("laptop: %v; runner: %v; want ErrRefused from both", o.laptopErr, o.runnerErr)
	}
	if len(r.finished) != 0 {
		t.Fatal("Finish called after a refusal")
	}
	r.noWrites()
}

func TestSaveFailureCommitsNothing(t *testing.T) {
	r := newRig(t)
	r.saveErr = errors.New("disk full")
	o := r.run(nil)
	if !errors.Is(o.runnerErr, r.saveErr) {
		t.Fatalf("runner: %v, want the save error", o.runnerErr)
	}
	if o.laptopErr == nil {
		t.Fatal("laptop finished although the runner saved nothing")
	}
	if len(r.committed) != 0 {
		t.Fatal("laptop committed although the runner saved nothing")
	}
}

func TestRewrittenMessageChangesFingerprint(t *testing.T) {
	r := newRig(t)
	r.approve = false
	attacker := trusttest.Ed25519Signer(t)
	o := r.run(func(dir string, i int, f []byte) []byte {
		if dir != "runner->laptop" || i != 0 {
			return f
		}
		// A relay that knows the invite cannot sign as the runner's host
		// key, so it substitutes its own and renames the runner.
		var m runnerHelloMsg
		unmarshalT(t, f, &m)
		var body runnerHelloBody
		unmarshalT(t, m.Body, &body)
		body.Name = "evil"
		body.HostKey = authorizedLine(attacker.PublicKey())
		m.Body = marshalT(t, body)
		sig, err := attacker.Sign(nil, append([]byte(runnerHelloTag), m.Body...))
		if err != nil {
			t.Error(err)
			return f
		}
		m.Sig = ssh.Marshal(sig)
		return marshalT(t, m)
	})
	if len(r.approved) != 1 || len(r.shown) != 1 {
		t.Fatalf("approved %d, shown %d; laptop: %v; runner: %v", len(r.approved), len(r.shown), o.laptopErr, o.runnerErr)
	}
	if r.approved[0].Name != "evil" {
		t.Fatalf("laptop saw name %q, want the rewritten one", r.approved[0].Name)
	}
	if r.approved[0].Fingerprint == r.shown[0] {
		t.Fatalf("both screens show %q after a rewrite", r.shown[0])
	}
	r.noWrites()
}

func TestNodeKeyMismatch(t *testing.T) {
	r := newRig(t)
	r.peer = transport.NodeAddr(key.NewNode().Public())
	o := r.run(nil)
	if o.laptopErr == nil || !strings.Contains(o.laptopErr.Error(), "node key") {
		t.Fatalf("laptop: %v, want a node key error", o.laptopErr)
	}
	if o.runnerErr == nil {
		t.Fatal("runner finished")
	}
	if len(r.approved) != 0 {
		t.Fatal("Approve called")
	}
	r.noWrites()
}

func TestInvalidRunnerName(t *testing.T) {
	r := newRig(t)
	o := r.run(func(dir string, i int, f []byte) []byte {
		if dir != "runner->laptop" || i != 0 {
			return f
		}
		var m runnerHelloMsg
		unmarshalT(t, f, &m)
		var body runnerHelloBody
		unmarshalT(t, m.Body, &body)
		body.Name = "Bad_Name"
		m.Body = marshalT(t, body)
		sig, err := r.params.HostKey.Sign(nil, append([]byte(runnerHelloTag), m.Body...))
		if err != nil {
			t.Error(err)
			return f
		}
		m.Sig = ssh.Marshal(sig)
		return marshalT(t, m)
	})
	if o.laptopErr == nil || !strings.Contains(o.laptopErr.Error(), "name") {
		t.Fatalf("laptop: %v, want a name error", o.laptopErr)
	}
	if len(r.approved) != 0 {
		t.Fatal("Approve called")
	}
	r.noWrites()
}

func TestRunnerHelloBadSignature(t *testing.T) {
	r := newRig(t)
	o := r.run(func(dir string, i int, f []byte) []byte {
		if dir != "runner->laptop" || i != 0 {
			return f
		}
		var m runnerHelloMsg
		unmarshalT(t, f, &m)
		var body runnerHelloBody
		unmarshalT(t, m.Body, &body)
		body.Name = "bilbo"
		m.Body = marshalT(t, body)
		return marshalT(t, m)
	})
	if o.laptopErr == nil || !strings.Contains(o.laptopErr.Error(), "signature") {
		t.Fatalf("laptop: %v, want a signature error", o.laptopErr)
	}
	if len(r.approved) != 0 {
		t.Fatal("Approve called")
	}
	r.noWrites()
}

func TestRunnerRevokedClientKey(t *testing.T) {
	r := newRig(t)
	rev, err := trust.SignRevocation(r.owner, r.hello.ClientKey)
	if err != nil {
		t.Fatal(err)
	}
	held := trust.NewRevocations(r.owner.PublicKey())
	if _, err := held.Merge([]trust.Revocation{rev}); err != nil {
		t.Fatal(err)
	}
	r.params.Owner = r.owner.PublicKey()
	r.params.Revocations = held

	o := r.run(nil)
	if !errors.Is(o.laptopErr, ErrClientKeyRevoked) {
		t.Fatalf("laptop: %v, want ErrClientKeyRevoked", o.laptopErr)
	}
	if !strings.Contains(o.laptopErr.Error(), "allmyram rotate-client-key") {
		t.Fatalf("error %q does not point to rotate-client-key", o.laptopErr)
	}
	if !errors.Is(o.runnerErr, ErrLaptopKeyRevoked) {
		t.Fatalf("runner: %v, want ErrLaptopKeyRevoked", o.runnerErr)
	}
	if len(r.approved) != 0 || len(r.shown) != 0 {
		t.Fatalf("approved %d, shown %d; want neither", len(r.approved), len(r.shown))
	}
	r.noWrites()
}

func TestExchangeDeadline(t *testing.T) {
	old := exchangeTimeout
	exchangeTimeout = 100 * time.Millisecond
	t.Cleanup(func() { exchangeTimeout = old })

	r := newRig(t)
	laptopConn, silent := net.Pipe()
	defer silent.Close()
	go func() {
		// Take the commitment, then say nothing.
		readFrame(silent)
	}()
	start := time.Now()
	_, err := RunLaptop(context.Background(), laptopConn, r.peer, r.inv, r.signPriv, r.hello, r.hooks())
	laptopConn.Close()
	if !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("got %v, want a deadline error", err)
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Fatalf("took %v", took)
	}
	if len(r.approved) != 0 {
		t.Fatal("Approve called")
	}
}

// unmarshalT and marshalT report failures with t.Error, so relays running
// outside the test goroutine may use them.
func unmarshalT(t *testing.T, b []byte, v any) {
	t.Helper()
	if err := json.Unmarshal(b, v); err != nil {
		t.Error(err)
	}
}

func marshalT(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Error(err)
	}
	return b
}

func TestLaptopFailureTellsRunner(t *testing.T) {
	failure := errors.New("touch id cancelled")
	for name, set := range map[string]func(*rig){
		"Approve fails": func(r *rig) { r.approveErr = failure },
		"Finish fails":  func(r *rig) { r.finishErr = failure },
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			set(r)
			o := r.run(nil)
			if !errors.Is(o.laptopErr, failure) {
				t.Fatalf("laptop: %v, want the hook's error", o.laptopErr)
			}
			if !errors.Is(o.runnerErr, ErrLaptopFailed) {
				t.Fatalf("runner: %v, want ErrLaptopFailed", o.runnerErr)
			}
			r.noWrites()
		})
	}
}

func TestAckLost(t *testing.T) {
	r := newRig(t)
	// The runner disappears while the laptop records it.
	r.onCommit = func() { r.runnerConn.Close() }
	o := r.run(nil)
	if !errors.Is(o.laptopErr, ErrAckLost) {
		t.Fatalf("laptop: %v, want ErrAckLost", o.laptopErr)
	}
	if o.pending.Name != "smaug" || len(r.committed) != 1 {
		t.Fatalf("laptop returned %+v and committed %d times, want the recorded runner", o.pending, len(r.committed))
	}
	if o.runnerErr == nil {
		t.Fatal("runner reported success without the acknowledgement")
	}
	if len(r.saved) != 1 || o.result.HostCert == nil {
		t.Fatal("runner did not return what it saved")
	}
}

func TestAckTimeout(t *testing.T) {
	old := ackTimeout
	ackTimeout = 100 * time.Millisecond
	t.Cleanup(func() { ackTimeout = old })

	r := newRig(t)
	r.onCommit = func() { time.Sleep(4 * ackTimeout) }
	o := r.run(nil)
	if !errors.Is(o.runnerErr, os.ErrDeadlineExceeded) {
		t.Fatalf("runner: %v, want a deadline error", o.runnerErr)
	}
	if len(r.saved) != 1 || o.result.HostCert == nil {
		t.Fatal("runner did not return what it saved")
	}
	if !errors.Is(o.laptopErr, ErrAckLost) {
		t.Fatalf("laptop: %v, want ErrAckLost", o.laptopErr)
	}
}

// TestApprovalOutlastsExchangeTimeout shows the owner's decision runs under
// no exchange deadline on either side.
func TestApprovalOutlastsExchangeTimeout(t *testing.T) {
	old := exchangeTimeout
	exchangeTimeout = 200 * time.Millisecond
	t.Cleanup(func() { exchangeTimeout = old })

	r := newRig(t)
	r.approveDelay = 3 * exchangeTimeout
	o := r.run(nil)
	if o.laptopErr != nil || o.runnerErr != nil {
		t.Fatalf("laptop: %v; runner: %v", o.laptopErr, o.runnerErr)
	}
	if len(r.saved) != 1 || len(r.committed) != 1 {
		t.Fatalf("saved %d, committed %d; want 1 each", len(r.saved), len(r.committed))
	}
}

func TestRunnerExchangeDeadline(t *testing.T) {
	old := exchangeTimeout
	exchangeTimeout = 100 * time.Millisecond
	t.Cleanup(func() { exchangeTimeout = old })

	r := newRig(t)
	silent, runnerConn := net.Pipe()
	defer silent.Close()
	// The laptop never sends its commitment.
	_, err := RunRunner(context.Background(), runnerConn, r.runnerInv, r.params, r.save)
	runnerConn.Close()
	if !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("got %v, want a deadline error", err)
	}
	if len(r.shown) != 0 {
		t.Fatal("ShowFingerprint called")
	}
	r.noWrites()
}
