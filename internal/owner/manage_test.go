// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package owner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"tailscale.com/types/key"

	"allmyram.org/internal/client"
	"allmyram.org/internal/laptopdir"
	"allmyram.org/internal/sinkquery"
	"allmyram.org/internal/sshsrv"
	"allmyram.org/internal/transport"
	"allmyram.org/internal/trust"
	"allmyram.org/internal/trust/trusttest"
)

// runnerNet is a set of in-process runners the laptop reaches through
// Laptop.Dial, each served by sshsrv on loopback and named in client.json.
type runnerNet struct {
	t      *testing.T
	l      *Laptop
	mu     sync.Mutex
	byAddr map[string]*testRunner
	// sinkQuery, if set before addSink, is the query command the sink
	// offers; without it the sink is one older than query.
	sinkQuery sshsrv.Handler
	// sinkFollow, if set before addSink, is the follow command the sink
	// offers; without it the sink is one older than follow.
	sinkFollow sshsrv.Handler
	// runnerCommands, if set before add, are the commands each runner
	// offers.
	runnerCommands map[string]sshsrv.Handler
}

// testRunner is one runner of a runnerNet.
type testRunner struct {
	name    string
	addr    string
	hostKey ssh.Signer
	// cert is the host certificate it started with.
	cert  *ssh.Certificate
	srv   *sshsrv.Server
	store *savedTrust
	logs  *lockedLog
	down  atomic.Bool // dials fail while set
	dials atomic.Int32
	// failDials is how many more dials fail before the member answers.
	failDials atomic.Int32
	// lists is what a sink was sent by runner-list; nil for a runner.
	lists *runnerLists
}

// newRunnerNet makes l dial the runners it will hold. l must be on the real
// clock: runners check certificates against time.Now.
func newRunnerNet(t *testing.T, l *Laptop) *runnerNet {
	t.Helper()
	// client.Load needs the laptop's tailcat identity, though nothing here
	// dials through tailcat.
	_, err := transport.ClientPublicKey(l.Dir.File(laptopdir.TailcatKeyFile))
	must(t, err)
	n := &runnerNet{t: t, l: l, byAddr: map[string]*testRunner{}}
	l.Dial = n.dial
	return n
}

func (n *runnerNet) dial(ctx context.Context, addr, _ string, _ io.Writer) (net.Conn, error) {
	n.mu.Lock()
	r := n.byAddr[addr]
	n.mu.Unlock()
	if r == nil {
		return nil, fmt.Errorf("test: no runner at %s", addr)
	}
	r.dials.Add(1)
	if r.down.Load() {
		return nil, fmt.Errorf("test: runner %s is offline", r.name)
	}
	if r.failDials.Load() > 0 {
		r.failDials.Add(-1)
		return nil, fmt.Errorf("test: runner %s is not up yet", r.name)
	}
	var d net.Dialer
	return d.DialContext(ctx, "tcp", r.addr)
}

// reachAt makes dials to addr, such as a joined runner's tailcat address,
// reach r.
func (n *runnerNet) reachAt(addr string, r *testRunner) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.byAddr[addr] = r
}

// add starts a runner called name with a host certificate from the laptop's
// day key, and names it in client.json.
func (n *runnerNet) add(name string) *testRunner {
	n.t.Helper()
	day, err := n.l.CurrentDayKey()
	must(n.t, err)
	hostKey := trusttest.HybridSigner(n.t)
	cert, err := day.SignHost(hostKey.PublicKey(), name, trust.RoleRunner, time.Now())
	must(n.t, err)
	return n.addWithCert(name, hostKey, cert)
}

// addWithCert is add with a host certificate the test made.
func (n *runnerNet) addWithCert(name string, hostKey ssh.Signer, cert *ssh.Certificate) *testRunner {
	n.t.Helper()
	r := n.serve(name, hostKey, cert, sshsrv.Config{
		Role:     trust.RoleRunner,
		Commands: n.runnerCommands,
		// Saving is the store's job; nothing here acts on a new record.
		OnSinkRecord: func(trust.SinkRecord) {},
	})
	setRunner(n.t, n.l, name, laptopdir.RunnerEntry{Address: r.addr, HostKey: authorizedLine(hostKey.PublicKey())})
	return r
}

// addSink starts a sink called name with a host certificate from the
// laptop's day key, offering runner-list as the sink does, and names it
// under sinks in client.json.
func (n *runnerNet) addSink(name string) *testRunner {
	n.t.Helper()
	day, err := n.l.CurrentDayKey()
	must(n.t, err)
	hostKey := trusttest.HybridSigner(n.t)
	cert, err := day.SignHost(hostKey.PublicKey(), name, trust.RoleSink, time.Now())
	must(n.t, err)
	return n.addSinkWithCert(name, hostKey, cert)
}

// addSinkWithCert is addSink with a host certificate the test made.
func (n *runnerNet) addSinkWithCert(name string, hostKey ssh.Signer, cert *ssh.Certificate) *testRunner {
	t := n.t
	t.Helper()
	lists := &runnerLists{}
	commands := map[string]sshsrv.Handler{"runner-list": lists.handle}
	if n.sinkQuery != nil {
		commands["query"] = n.sinkQuery
	}
	if n.sinkFollow != nil {
		commands[sinkquery.FollowCommand] = n.sinkFollow
	}
	r := n.serve(name, hostKey, cert, sshsrv.Config{Role: trust.RoleSink, Commands: commands})
	r.lists = lists
	node := key.NewNode().Public()
	must(t, n.l.Dir.UpdateConfig(func(c *laptopdir.Config) error {
		return c.AddSink(name, laptopdir.SinkEntry{
			Address: r.addr, HostKey: authorizedLine(hostKey.PublicKey()), ClientNodeKey: node.String(),
		})
	}))
	writeSinkRecord(t, n.l, node)
	return r
}

// writeSinkRecord saves on the laptop a record naming node as the sink,
// signed now, as SetSink would but without pushing it.
func writeSinkRecord(t *testing.T, l *Laptop, node key.NodePublic) {
	t.Helper()
	rec, err := trust.SignSinkRecord(ownerSigner(t, l), time.Now(), node)
	must(t, err)
	ownerPub, err := l.Dir.OwnerPub()
	must(t, err)
	must(t, l.Dir.UpdateSinkRecord(ownerPub, func(*trust.SinkRecord) (*trust.SinkRecord, error) { return &rec, nil }))
}

// captureAgentLog keeps the log line the in-process agent writes for each
// refused signature out of the test output, and returns a func failing the
// test unless one was written.
func captureAgentLog(t *testing.T) (wantRefusalLogged func()) {
	t.Helper()
	var logged lockedLog
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	return func() {
		t.Helper()
		if !strings.Contains(logged.String(), "trusttest: signing refused") {
			t.Errorf("the agent did not log the refusal: %q", logged.String())
		}
	}
}

// serve serves a member called name over sshsrv on loopback, with cfg's
// role, commands and sink-record handling.
func (n *runnerNet) serve(name string, hostKey ssh.Signer, cert *ssh.Certificate, cfg sshsrv.Config) *testRunner {
	t := n.t
	t.Helper()
	ownerPub, err := n.l.Dir.OwnerPub()
	must(t, err)
	r := &testRunner{name: name, hostKey: hostKey, cert: cert, store: &savedTrust{}, logs: &lockedLog{}}
	cfg.Name = name
	cfg.Owner = ownerPub
	cfg.HostKey = hostKey
	cfg.HostCert = cert
	cfg.Revocations = trust.NewRevocations(ownerPub)
	cfg.Store = r.store
	cfg.Log = slog.New(slog.NewTextHandler(r.logs, nil))
	r.srv, err = sshsrv.NewServer(cfg)
	must(t, err)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	r.addr = ln.Addr().String()
	ctx, cancel := context.WithCancel(context.Background())
	var served sync.WaitGroup
	served.Add(1)
	go func() {
		defer served.Done()
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			served.Add(1)
			go func() {
				defer served.Done()
				r.srv.ServeConn(ctx, c)
			}()
		}
	}()
	t.Cleanup(func() {
		ln.Close()
		cancel()
		served.Wait()
		if t.Failed() {
			t.Logf("runner %s logs:\n%s", name, r.logs.String())
		}
	})
	n.mu.Lock()
	n.byAddr[r.addr] = r
	n.mu.Unlock()
	return r
}

// runnerLists is a sink's runner-list command, keeping each list it is
// sent. Like the sink's, it takes a JSON array of every runner's name and
// address and prints nothing.
type runnerLists struct {
	mu  sync.Mutex
	raw [][]byte
}

// listedRunner is one runner in a runner list.
type listedRunner struct {
	Name    string `json:"name"`
	Address string `json:"address"`
}

func (l *runnerLists) handle(_ context.Context, s sshsrv.Session) error {
	b, err := io.ReadAll(io.LimitReader(s.Stdin(), 64<<10+1))
	if err != nil {
		return err
	}
	if len(b) > 64<<10 {
		return errors.New("the runner list is over 64 KiB")
	}
	var list []listedRunner
	if err := json.Unmarshal(b, &list); err != nil {
		return err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.raw = append(l.raw, b)
	return nil
}

// received is every list the sink was sent, as sent.
func (l *runnerLists) received() [][]byte {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.raw)
}

// last is the last list the sink was sent, decoded; it fails the test if
// none was.
func (l *runnerLists) last(t *testing.T) []listedRunner {
	t.Helper()
	got := l.received()
	if len(got) == 0 {
		t.Fatal("the sink was sent no runner list")
	}
	var list []listedRunner
	must(t, json.Unmarshal(got[len(got)-1], &list))
	return list
}

// connectAs makes an SSH connection to r with a client certificate for key
// signed by the laptop's day key, carrying approval.
func (r *testRunner) connectAs(t *testing.T, l *Laptop, key ssh.Signer, approval trust.Approval) error {
	t.Helper()
	day, err := l.CurrentDayKey()
	must(t, err)
	cert, err := day.SignClient(key.PublicKey(), approval, time.Now())
	must(t, err)
	certSigner, err := ssh.NewCertSigner(cert, key)
	must(t, err)
	c, err := ssh.Dial("tcp", r.addr, &ssh.ClientConfig{
		User:              trust.ClientPrincipal,
		Auth:              []ssh.AuthMethod{ssh.PublicKeys(certSigner)},
		HostKeyAlgorithms: []string{ssh.CertAlgoMLDSA87P384},
		HostKeyCallback:   ssh.InsecureIgnoreHostKey(), // the test's own runner
		Timeout:           5 * time.Second,
	})
	if err != nil {
		return err
	}
	return c.Close()
}

// holds reports whether the runner has saved a revocation of key.
func (r *testRunner) holds(key ssh.PublicKey) bool {
	revs := r.store.revocations()
	return revs != nil && revs.Has(key)
}

// savedTrust is an sshsrv.Store that keeps what the runner saved in memory.
type savedTrust struct {
	mu   sync.Mutex
	revs *trust.Revocations
	sink *trust.SinkRecord
	// certs are the host certificates saved, in order.
	certs []*ssh.Certificate
	// sinkFails, if set, is what saving a sink record returns.
	sinkFails error
}

func (s *savedTrust) SaveRevocations(r *trust.Revocations) error {
	cp, err := trust.ParseRevocations(r.Owner(), r.Marshal())
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.revs = cp
	return nil
}

func (s *savedTrust) SaveHostCert(c *ssh.Certificate) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.certs = append(s.certs, c)
	return nil
}

// hostCerts are the host certificates the member saved, in order.
func (s *savedTrust) hostCerts() []*ssh.Certificate {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.certs)
}

func (s *savedTrust) SaveSinkRecord(r trust.SinkRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sinkFails != nil {
		return s.sinkFails
	}
	s.sink = &r
	return nil
}

// sinkRecord is the sink record the runner last saved, or nil.
func (s *savedTrust) sinkRecord() *trust.SinkRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sink
}

func (s *savedTrust) revocations() *trust.Revocations {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.revs
}

type lockedLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedLog) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedLog) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// activeKey is the laptop's client key.
func activeKey(t *testing.T, l *Laptop) ssh.PublicKey {
	t.Helper()
	cfg, err := l.Dir.ReadConfig()
	must(t, err)
	k, err := l.clientKey(cfg)
	must(t, err)
	return k.PublicKey()
}

func laptopRevocations(t *testing.T, l *Laptop) *trust.Revocations {
	t.Helper()
	revs, err := l.Dir.Revocations()
	must(t, err)
	return revs
}

// signsDuring reports how many signatures f asked of the agent.
func signsDuring(a *trusttest.Agent, f func()) int {
	before := a.Signs()
	f()
	return a.Signs() - before
}

func TestRevokeRefusesActiveKey(t *testing.T) {
	l, agent := newLaptop(t, 20*time.Hour)
	var err error
	n := signsDuring(agent, func() { _, err = l.Revoke(ctx, activeKey(t, l)) })
	if !errors.Is(err, ErrActiveKey) {
		t.Fatalf("Revoke(active key) = %v, want ErrActiveKey", err)
	}
	if want := "`" + cmdFor(l, "rotate-client-key") + "`"; !strings.Contains(err.Error(), want) {
		t.Errorf("error %q should say to run %s", err, want)
	}
	if n != 0 {
		t.Errorf("%d signatures asked for; refusing must not prompt", n)
	}
	if laptopRevocations(t, l).Len() != 0 {
		t.Error("a revocation was saved")
	}
}

func TestRevokeRefusesNonEd25519Key(t *testing.T) {
	l, agent := newLaptop(t, 20*time.Hour)
	p256 := agent.AddP256Owner(t) // any P-256 key will do
	var err error
	n := signsDuring(agent, func() { _, err = l.Revoke(ctx, p256) })
	if err == nil || !strings.Contains(err.Error(), "ssh-ed25519") {
		t.Fatalf("Revoke(P-256 key) = %v, want a refusal naming ssh-ed25519", err)
	}
	if n != 0 {
		t.Errorf("%d signatures asked for; refusing must not prompt", n)
	}
}

func TestRevokePushesAndReports(t *testing.T) {
	l, agent := newJoinLaptop(t, 20*time.Hour)
	rn := newRunnerNet(t, l)
	a := rn.add("a")
	b := rn.add("b")
	b.down.Store(true)

	victim := trusttest.HybridSigner(t)
	approval, err := trust.SignApproval(ownerSigner(t, l), victim.PublicKey())
	must(t, err)
	if err := a.connectAs(t, l, victim, approval); err != nil {
		t.Fatalf("before the revocation, a refused the key: %v", err)
	}

	var rep PushReport
	n := signsDuring(agent, func() { rep, err = l.Revoke(ctx, victim.PublicKey()) })
	must(t, err)
	if n != 1 {
		t.Errorf("%d signatures asked for, want 1 (the revocation)", n)
	}
	if !slices.Equal(rep.Reached, []string{"a"}) {
		t.Errorf("Reached = %v, want [a]", rep.Reached)
	}
	if len(rep.NotReached) != 1 || rep.NotReached["b"] == nil {
		t.Errorf("NotReached = %v, want b with its error", rep.NotReached)
	} else if !strings.Contains(rep.NotReached["b"].Error(), "offline") {
		t.Errorf("b's error %q should be why it was not reached", rep.NotReached["b"])
	}
	if !laptopRevocations(t, l).Has(victim.PublicKey()) {
		t.Error("the laptop did not keep the revocation")
	}
	if !a.holds(victim.PublicKey()) {
		t.Error("a did not save the revocation")
	}
	if err := a.connectAs(t, l, victim, approval); err == nil {
		t.Error("a still admits the revoked key")
	}
	if b.holds(victim.PublicKey()) {
		t.Error("b holds the revocation, though it was offline")
	}
}

func TestRevokeAgainDoesNotPrompt(t *testing.T) {
	l, agent := newLaptop(t, 20*time.Hour)
	victim := trusttest.Ed25519Signer(t).PublicKey()
	_, err := l.Revoke(ctx, victim)
	must(t, err)
	n := signsDuring(agent, func() { _, err = l.Revoke(ctx, victim) })
	must(t, err)
	if n != 0 {
		t.Errorf("revoking a revoked key asked for %d signatures, want 0", n)
	}
	if laptopRevocations(t, l).Len() != 1 {
		t.Error("the set changed")
	}
}

// fillRevocations gives the laptop trust.MaxRevocations revocations.
func fillRevocations(t *testing.T, l *Laptop) {
	t.Helper()
	owner := ownerSigner(t, l)
	var rs []trust.Revocation
	for range trust.MaxRevocations {
		r, err := trust.SignRevocation(owner, trusttest.Ed25519Signer(t).PublicKey())
		must(t, err)
		rs = append(rs, r)
	}
	must(t, l.Dir.UpdateRevocations(func(revs *trust.Revocations) error {
		_, err := revs.Merge(rs)
		return err
	}))
}

// wantFullSetError checks err is the refusal of a full revocation set.
func wantFullSetError(t *testing.T, l *Laptop, err error) {
	t.Helper()
	if !errors.Is(err, trust.ErrTooManyRevocations) {
		t.Fatalf("err = %v, want trust.ErrTooManyRevocations", err)
	}
	if want := "`" + cmdFor(l, "init", "--new-owner", "--owner-key", "SHA256:...") + "`"; !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), "rejoin") {
		t.Errorf("error %q should say to run %s with a new owner key and rejoin", err, want)
	}
}

func TestRevokeAtCap(t *testing.T) {
	l, agent := newLaptop(t, 20*time.Hour)
	fillRevocations(t, l)
	var err error
	n := signsDuring(agent, func() { _, err = l.Revoke(ctx, trusttest.Ed25519Signer(t).PublicKey()) })
	wantFullSetError(t, l, err)
	if n != 0 {
		t.Errorf("%d signatures asked for at the cap, want 0", n)
	}
}

func TestRotateReachesOfflineRunnerLater(t *testing.T) {
	l, _ := newJoinLaptop(t, 20*time.Hour)
	rn := newRunnerNet(t, l)
	a := rn.add("a")
	b := rn.add("b")
	b.down.Store(true)
	old := activeKey(t, l)

	rep, err := l.RotateClientKey(ctx, true)
	must(t, err)
	if !slices.Equal(rep.Reached, []string{"a"}) || len(rep.NotReached) != 1 || rep.NotReached["b"] == nil {
		t.Errorf("report = %+v, want a reached and b not", rep)
	}
	if bytes.Equal(activeKey(t, l).Marshal(), old.Marshal()) {
		t.Fatal("the client key file still holds the old key")
	}
	if !a.holds(old) {
		t.Error("a did not get the old key's revocation")
	}

	// b comes back: one connection as the new key gets in and hands b the
	// old key's revocation.
	b.down.Store(false)
	c, err := client.Load(l.Dir.ConfigPath, "b", client.Options{Dial: l.Dial})
	must(t, err)
	if err := c.SyncTrust(ctx); err != nil {
		t.Fatalf("b refused the new key: %v", err)
	}
	if !b.holds(old) {
		t.Error("b does not hold the old key's revocation after one connection")
	}
}

func TestRotatePrompts(t *testing.T) {
	l, agent := newLaptop(t, 20*time.Hour)
	ownerPub, err := l.Dir.OwnerPub()
	must(t, err)
	old := activeKey(t, l)
	n := signsDuring(agent, func() { _, err = l.RotateClientKey(ctx, true) })
	must(t, err)
	if n != 2 {
		t.Errorf("%d signatures asked for with a valid day key, want 2 (approval, revocation)", n)
	}
	now := activeKey(t, l)
	cert := clientCert(t, l)
	if !bytes.Equal(cert.Key.Marshal(), now.Marshal()) {
		t.Error("the client certificate is not for the new key")
	}
	if _, err := trust.CheckClientCert(ownerPub, cert, l.Now(), laptopRevocations(t, l).Has); err != nil {
		t.Errorf("the new client certificate does not check: %v", err)
	}
	approvalBytes, err := os.ReadFile(l.Dir.File(laptopdir.ApprovalFile))
	must(t, err)
	approval, err := trust.ParseApproval(approvalBytes)
	must(t, err)
	if !bytes.Equal(approval.Key.Marshal(), now.Marshal()) || approval.Verify(ownerPub) != nil {
		t.Error("the saved approval is not the owner's approval of the new key")
	}
	if !laptopRevocations(t, l).Has(old) {
		t.Error("the laptop holds no revocation of the old key")
	}
}

func TestRotateRenewsShortDayKey(t *testing.T) {
	l, agent := newLaptop(t, time.Hour)
	var err error
	n := signsDuring(agent, func() { _, err = l.RotateClientKey(ctx, true) })
	must(t, err)
	if n != 3 {
		t.Errorf("%d signatures asked for with an hour left on the day key, want 3 (approval, day key, revocation)", n)
	}
}

func TestRotateKeepsShortDayKeyWithoutTerminal(t *testing.T) {
	l, agent := newLaptop(t, time.Hour)
	var err error
	n := signsDuring(agent, func() { _, err = l.RotateClientKey(ctx, false) })
	must(t, err)
	if n != 2 {
		t.Errorf("%d signatures asked for with an hour left on the day key and no terminal, want 2 (approval, revocation)", n)
	}
}

func TestRotateWithALockedAgentChangesNothing(t *testing.T) {
	l, agent := newLaptop(t, 20*time.Hour)
	keyBefore, err := os.ReadFile(l.Dir.File(laptopdir.ClientKeyFile))
	must(t, err)
	certBefore, err := os.ReadFile(l.Dir.File(laptopdir.ClientCertFile))
	must(t, err)
	must(t, agent.Lock([]byte("locked")))
	if _, err := l.RotateClientKey(ctx, true); err == nil {
		t.Fatal("RotateClientKey succeeded with the agent locked")
	}
	keyAfter, err := os.ReadFile(l.Dir.File(laptopdir.ClientKeyFile))
	must(t, err)
	certAfter, err := os.ReadFile(l.Dir.File(laptopdir.ClientCertFile))
	must(t, err)
	if !bytes.Equal(keyBefore, keyAfter) || !bytes.Equal(certBefore, certAfter) {
		t.Error("the client key or certificate changed")
	}
}

// The owner refusing to approve the new client key (cancelling Touch ID)
// stops the rotation before it writes anything: the key, its certificate,
// its approval and the revocations stay as they were.
func TestRotateRefusedApprovalChangesNothing(t *testing.T) {
	l, agent := newLaptop(t, 20*time.Hour)
	// A revocation held from before, which the refusal must leave alone.
	r, err := trust.SignRevocation(ownerSigner(t, l), trusttest.Ed25519Signer(t).PublicKey())
	must(t, err)
	must(t, l.Dir.UpdateRevocations(func(revs *trust.Revocations) error {
		_, err := revs.Merge([]trust.Revocation{r})
		return err
	}))
	files := []string{laptopdir.ClientKeyFile, laptopdir.ClientCertFile, laptopdir.ApprovalFile, laptopdir.RevocationsFile}
	read := func() map[string]string {
		got := map[string]string{}
		for _, f := range files {
			b, err := os.ReadFile(l.Dir.File(f))
			must(t, err)
			got[f] = string(b)
		}
		return got
	}
	before := read()
	wantRefusalLogged := captureAgentLog(t)
	agent.RefuseAfter(0)
	n := signsDuring(agent, func() { _, err = l.RotateClientKey(ctx, true) })
	if err == nil {
		t.Fatal("RotateClientKey succeeded though the owner refused the approval")
	}
	if n != 1 {
		t.Errorf("%d signatures asked for, want 1 (the refused approval)", n)
	}
	wantRefusalLogged()
	after := read()
	for _, f := range files {
		if before[f] != after[f] {
			t.Errorf("%s changed after a refused approval", f)
		}
	}
}

func TestRotateAtCap(t *testing.T) {
	l, agent := newLaptop(t, 20*time.Hour)
	fillRevocations(t, l)
	old := activeKey(t, l)
	var err error
	n := signsDuring(agent, func() { _, err = l.RotateClientKey(ctx, true) })
	wantFullSetError(t, l, err)
	if n != 0 {
		t.Errorf("%d signatures asked for at the cap, want 0", n)
	}
	if !bytes.Equal(activeKey(t, l).Marshal(), old.Marshal()) {
		t.Error("the client key changed")
	}
}

func TestRotateWithOwnKeyRevoked(t *testing.T) {
	// A restored laptop learns its key is revoked; rotating replaces it
	// without signing the revocation again.
	l, agent := newLaptop(t, 20*time.Hour)
	old := activeKey(t, l)
	r, err := trust.SignRevocation(ownerSigner(t, l), old)
	must(t, err)
	must(t, l.Dir.UpdateRevocations(func(revs *trust.Revocations) error {
		_, err := revs.Merge([]trust.Revocation{r})
		return err
	}))
	n := signsDuring(agent, func() { _, err = l.RotateClientKey(ctx, true) })
	must(t, err)
	if n != 1 {
		t.Errorf("%d signatures asked for, want 1 (the approval)", n)
	}
	if laptopRevocations(t, l).Has(activeKey(t, l)) {
		t.Error("the new key is revoked")
	}
}

func TestRenewAfterExpiry(t *testing.T) {
	l, _ := newJoinLaptop(t, 20*time.Hour)
	rn := newRunnerNet(t, l)
	// A host certificate from a day key made 31 days ago has expired.
	then := time.Now().Add(-31 * 24 * time.Hour)
	oldDay, _, err := trust.NewDayKey(ownerSigner(t, l), then)
	must(t, err)
	hostKey := trusttest.HybridSigner(t)
	expired, err := oldDay.SignHost(hostKey.PublicKey(), "a", trust.RoleRunner, then)
	must(t, err)
	a := rn.addWithCert("a", hostKey, expired)
	if !strings.Contains(a.logs.String(), "the host certificate has expired") {
		t.Errorf("runner logs %q, want its warning about the expired certificate", a.logs.String())
	}

	connect := func() error {
		c, err := client.Load(l.Dir.ConfigPath, "a", client.Options{Dial: l.Dial})
		must(t, err)
		return c.SyncTrust(ctx)
	}
	if err := connect(); err == nil || !strings.Contains(err.Error(), "renew") {
		t.Fatalf("connecting with an expired host certificate = %v, want a refusal pointing to renew", err)
	}
	must(t, l.Renew(ctx, "a"))
	if err := connect(); err != nil {
		t.Fatalf("after Renew, connecting = %v", err)
	}
}

func TestRenewUnknownRunner(t *testing.T) {
	l, _ := newJoinLaptop(t, 20*time.Hour)
	newRunnerNet(t, l)
	if err := l.Renew(ctx, "nobody"); err == nil || !strings.Contains(err.Error(), "nobody") {
		t.Fatalf("Renew(unknown) = %v, want an error naming it", err)
	}
}

func TestRemove(t *testing.T) {
	l, _ := newJoinLaptop(t, 20*time.Hour)
	rn := newRunnerNet(t, l)
	a := rn.add("a")
	rn.add("b")
	_, err := l.Remove(ctx, "a")
	must(t, err)
	rs := runners(t, l)
	if _, ok := rs["a"]; ok {
		t.Error("a is still in client.json")
	}
	if _, ok := rs["b"]; !ok {
		t.Error("b was dropped too")
	}
	if a.dials.Load() != 0 {
		t.Errorf("Remove dialled the runner %d times; it changes nothing there", a.dials.Load())
	}
	if _, err := l.Remove(ctx, "a"); err == nil || !strings.Contains(err.Error(), `"a"`) {
		t.Errorf("removing a again = %v, want an error naming it", err)
	}
}

func TestRotateKeepsOldKeyWhenRevocationRefused(t *testing.T) {
	l, agent := newLaptop(t, 20*time.Hour)
	old := activeKey(t, l)
	agent.RefuseAfter(1) // the approval is signed; the revocation is refused
	wantRefusalLogged := captureAgentLog(t)
	_, err := l.RotateClientKey(ctx, true)
	wantRefusalLogged()
	var rerr *RotateRevokeError
	if !errors.As(err, &rerr) {
		t.Fatalf("RotateClientKey = %v, want a *RotateRevokeError", err)
	}
	if !bytes.Equal(rerr.OldKey.Marshal(), old.Marshal()) {
		t.Error("the error does not carry the old key")
	}
	line := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(old)))
	if !strings.Contains(err.Error(), cmdFor(l, "revoke", line)) || !strings.Contains(err.Error(), "the new key is in place") {
		t.Errorf("error %q should say the new key is in place and give the revoke command with the old key's line", err)
	}
	if bytes.Equal(activeKey(t, l).Marshal(), old.Marshal()) {
		t.Error("the old key is still active; the new one should be in place")
	}
	if laptopRevocations(t, l).Len() != 0 {
		t.Error("a revocation was saved")
	}

	// The owner pastes the line into revoke.
	agent.RefuseAfter(1 << 20)
	pasted, _, _, _, err := ssh.ParseAuthorizedKey([]byte(line))
	must(t, err)
	if _, err := l.Revoke(ctx, pasted); err != nil {
		t.Fatalf("Revoke(old key) = %v", err)
	}
	if !laptopRevocations(t, l).Has(old) {
		t.Error("the old key is not revoked")
	}
}

// laptopSinkRecord is the sink record the laptop holds, or nil.
func laptopSinkRecord(t *testing.T, l *Laptop) *trust.SinkRecord {
	t.Helper()
	ownerPub, err := l.Dir.OwnerPub()
	must(t, err)
	rec, err := l.Dir.ReadSinkRecord(ownerPub)
	must(t, err)
	return rec
}

// holdsSinkRecord reports whether every runner saved rec.
func holdsSinkRecord(t *testing.T, rec *trust.SinkRecord, runners ...*testRunner) {
	t.Helper()
	for _, r := range runners {
		if got := r.store.sinkRecord(); got == nil || rec == nil || !bytes.Equal(got.Marshal(), rec.Marshal()) {
			t.Errorf("runner %s does not hold the laptop's record", r.name)
		}
	}
}

func TestSetSinkPushes(t *testing.T) {
	l, agent := newJoinLaptop(t, 20*time.Hour)
	rn := newRunnerNet(t, l)
	runners := []*testRunner{rn.add("a"), rn.add("b")}
	// Every record is signed within one second of the laptop's clock: each
	// must still replace the one before.
	stopped := time.Now()
	l.Now = func() time.Time { return stopped }

	for _, sink := range []key.NodePublic{key.NewNode().Public(), key.NewNode().Public(), {}} {
		var rep PushReport
		var err error
		n := signsDuring(agent, func() { rep, err = l.SetSink(ctx, sink) })
		must(t, err)
		if n != 1 {
			t.Errorf("%d signatures asked for, want 1 (the record)", n)
		}
		if !slices.Equal(rep.Reached, []string{"a", "b"}) || len(rep.NotReached) != 0 || len(rep.SinkRecordFailed) != 0 {
			t.Errorf("report %+v; want both reached", rep)
		}
		held := laptopSinkRecord(t, l)
		if held == nil || held.NodeKey != sink {
			t.Fatalf("the laptop holds %v, want a record naming %v", held, sink)
		}
		holdsSinkRecord(t, held, runners...)
	}
}

// A runner holding a record signed after the laptop's clock keeps it: the
// laptop adopts it and SetSink says so; set again, it signs after it.
func TestSetSinkBehindARunnersRecord(t *testing.T) {
	l, _ := newJoinLaptop(t, 20*time.Hour)
	rn := newRunnerNet(t, l)
	a := rn.add("a")
	now := time.Now()
	l.Now = func() time.Time { return now.Add(time.Hour) }
	_, err := l.SetSink(ctx, key.NewNode().Public())
	must(t, err)
	ahead := laptopSinkRecord(t, l)
	// Another laptop, or this one with its record lost, with the right clock.
	must(t, os.Remove(l.Dir.File(laptopdir.SinkRecordFile)))
	l.Now = func() time.Time { return now }

	sink := key.NewNode().Public()
	_, err = l.SetSink(ctx, sink)
	if err == nil || !strings.Contains(err.Error(), "signed later") {
		t.Fatalf("SetSink = %v, want a failure naming the later record", err)
	}
	if got := laptopSinkRecord(t, l); got == nil || !bytes.Equal(got.Marshal(), ahead.Marshal()) {
		t.Error("the laptop did not adopt the runner's later record")
	}
	holdsSinkRecord(t, ahead, a)

	_, err = l.SetSink(ctx, sink)
	must(t, err)
	held := laptopSinkRecord(t, l)
	if held == nil || held.NodeKey != sink || !held.Signed.After(ahead.Signed) {
		t.Errorf("the laptop holds %v, want a record naming the sink, signed after %v", held, ahead.Signed)
	}
	holdsSinkRecord(t, held, a)
}

// A runner that is reached but cannot take the sink record is reported
// apart from the runners revocations did not reach.
func TestSetSinkReportsSinkRecordFailure(t *testing.T) {
	l, _ := newJoinLaptop(t, 20*time.Hour)
	rn := newRunnerNet(t, l)
	a, b := rn.add("a"), rn.add("b")
	b.store.sinkFails = errors.New("disk full")
	rep, err := l.SetSink(ctx, key.NewNode().Public())
	must(t, err)
	if !slices.Equal(rep.Reached, []string{"a", "b"}) || len(rep.NotReached) != 0 {
		t.Errorf("Reached = %v, NotReached = %v; want both reached", rep.Reached, rep.NotReached)
	}
	if len(rep.SinkRecordFailed) != 1 || rep.SinkRecordFailed["b"] == nil || !strings.Contains(rep.SinkRecordFailed["b"].Error(), "disk full") {
		t.Errorf("SinkRecordFailed = %v, want b's failure", rep.SinkRecordFailed)
	}
	holdsSinkRecord(t, laptopSinkRecord(t, l), a)
}
