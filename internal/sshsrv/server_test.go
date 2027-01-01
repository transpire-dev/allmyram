// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package sshsrv

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"allmyram.org/internal/trust"
	"allmyram.org/internal/trust/trusttest"
)

const runnerName = "runner-1"

// newOwner returns the owner key's signer, reached through an in-process agent.
func newOwner(t testing.TB) ssh.Signer {
	t.Helper()
	a := trusttest.StartAgent(t)
	o, err := trust.ConnectOwner(a.Socket, a.AddEd25519Owner(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { o.Close() })
	return o.Signer()
}

func newDayKey(t testing.TB, owner ssh.Signer, now time.Time) trust.DayKey {
	t.Helper()
	day, _, err := trust.NewDayKey(owner, now)
	if err != nil {
		t.Fatal(err)
	}
	return day
}

func certSigner(t testing.TB, key ssh.Signer, cert *ssh.Certificate) ssh.Signer {
	t.Helper()
	s, err := ssh.NewCertSigner(cert, key)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// clock is a settable clock for Config.Now.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) Set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = t
}

// memStore records what the server saves.
type memStore struct {
	mu          sync.Mutex
	revs        [][]byte // each saved set, marshalled
	hostCerts   []*ssh.Certificate
	sinkRecords []trust.SinkRecord
}

func (m *memStore) SaveRevocations(r *trust.Revocations) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.revs = append(m.revs, r.Marshal())
	return nil
}

func (m *memStore) SaveHostCert(c *ssh.Certificate) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.hostCerts = append(m.hostCerts, c)
	return nil
}

func (m *memStore) SaveSinkRecord(r trust.SinkRecord) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sinkRecords = append(m.sinkRecords, r)
	return nil
}

func (m *memStore) savedSinkRecords() []trust.SinkRecord {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]trust.SinkRecord(nil), m.sinkRecords...)
}

func (m *memStore) saved() (revs [][]byte, hostCerts []*ssh.Certificate) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([][]byte(nil), m.revs...), append([]*ssh.Certificate(nil), m.hostCerts...)
}

// syncBuffer is a bytes.Buffer safe for the server's goroutines to log into.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

type rig struct {
	t       testing.TB
	role    trust.Role
	owner   ssh.Signer
	day     trust.DayKey
	hostKey ssh.Signer
	clock   *clock
	store   *memStore
	log     *syncBuffer
	srv     *Server
	addr    string

	started   chan struct{} // receives when the "block" handler starts
	cancelled chan struct{} // receives when the "block" handler's ctx is cancelled
	served    sync.WaitGroup
}

// newRig starts a Server on a loopback TCP listener, with an owner, a day
// key, and a host certificate for runnerName from that day key.
func newRig(t *testing.T) *rig { return newRigWith(t, nil) }

// newRigWith is newRig, calling adjust on the server before it serves.
func newRigWith(t *testing.T, adjust func(*Server)) *rig {
	t.Helper()
	return newRigConfig(t, nil, adjust)
}

// newRigConfig is newRigWith, calling configure on the rig and the server's Config
// before making it.
func newRigConfig(t *testing.T, configure func(*rig, *Config), adjust func(*Server)) *rig {
	t.Helper()
	owner := newOwner(t)
	return newRigForDay(t, owner, newDayKey(t, owner, time.Now()), trust.RoleRunner, configure, adjust)
}

func newRigForDay(t testing.TB, owner ssh.Signer, day trust.DayKey, role trust.Role, configure func(*rig, *Config), adjust func(*Server)) *rig {
	t.Helper()
	now := time.Now()
	r := &rig{
		t:         t,
		owner:     owner,
		day:       day,
		role:      role,
		hostKey:   trusttest.HybridSigner(t),
		clock:     &clock{t: now},
		store:     &memStore{},
		log:       &syncBuffer{},
		started:   make(chan struct{}, 1),
		cancelled: make(chan struct{}, 1),
	}
	// Signed as if two hours ago, so a test can renew it with a certificate
	// that ends later even when that one comes from an older day key.
	hostCert, err := r.day.SignHost(r.hostKey.PublicKey(), runnerName, role, now.Add(-2*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	commands := map[string]Handler{
		"block": func(ctx context.Context, s Session) error {
			r.started <- struct{}{}
			<-ctx.Done()
			r.cancelled <- struct{}{}
			return ctx.Err()
		},
		"echo-args": func(ctx context.Context, s Session) error {
			_, err := fmt.Fprint(s.Stdout(), strings.Join(s.Args(), " "))
			return err
		},
		"who": func(ctx context.Context, s Session) error {
			_, err := fmt.Fprint(s.Stdout(), s.KeyID())
			return err
		},
		"client-key": func(ctx context.Context, s Session) error {
			_, err := fmt.Fprintf(s.Stdout(), "%s\n%s", ssh.FingerprintSHA256(s.ClientKey()), s.KeyID())
			return err
		},
		"fail": func(ctx context.Context, s Session) error {
			return fmt.Errorf("boom")
		},
		"fail-75": func(ctx context.Context, s Session) error {
			return fmt.Errorf("wrapped: %w", &StatusError{Status: 75, Msg: "not ready yet"})
		},
	}
	cfg := Config{
		Role:        role,
		Name:        runnerName,
		Owner:       r.owner.PublicKey(),
		HostKey:     r.hostKey,
		HostCert:    hostCert,
		Revocations: trust.NewRevocations(r.owner.PublicKey()),
		Store:       r.store,
		Commands:    commands,
		Now:         r.clock.Now,
		Log:         slog.New(slog.NewTextHandler(r.log, nil)),
	}
	if configure != nil {
		configure(r, &cfg)
	}
	r.srv, err = NewServer(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if adjust != nil {
		adjust(r.srv)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	r.addr = ln.Addr().String()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		ln.Close()
		cancel()
		r.served.Wait()
	})
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			r.served.Add(1)
			go func() {
				defer r.served.Done()
				r.srv.ServeConn(ctx, c)
			}()
		}
	}()
	return r
}

// hostCallback checks the runner's host certificate the way the client does.
// The last certificate it saw is stored in *seen if seen is not nil.
func (r *rig) hostCallback(name string, seen **ssh.Certificate) ssh.HostKeyCallback {
	return func(_ string, _ net.Addr, key ssh.PublicKey) error {
		cert, ok := key.(*ssh.Certificate)
		if !ok {
			return errors.New("host presented a plain key")
		}
		if seen != nil {
			*seen = cert
		}
		return trust.CheckHostCert(r.owner.PublicKey(), cert, time.Now(), trust.HostCheck{Name: name, HostKey: r.hostKey.PublicKey(), Role: r.role})
	}
}

func (r *rig) dial(name, user string, auth ssh.Signer, seen **ssh.Certificate) (*ssh.Client, error) {
	r.t.Helper()
	cfg := &ssh.ClientConfig{
		User:              user,
		Auth:              []ssh.AuthMethod{ssh.PublicKeys(auth)},
		HostKeyAlgorithms: []string{ssh.CertAlgoMLDSA87P384},
		HostKeyCallback:   r.hostCallback(name, seen),
		Timeout:           5 * time.Second,
	}
	nc, err := net.Dial("tcp", r.addr)
	if err != nil {
		return nil, err
	}
	cc, chans, reqs, err := ssh.NewClientConn(nc, name+":22", cfg)
	if err != nil {
		nc.Close()
		return nil, err
	}
	return ssh.NewClient(cc, chans, reqs), nil
}

func (r *rig) connect(user string, auth ssh.Signer) (*ssh.Client, error) {
	r.t.Helper()
	return r.dial(runnerName, user, auth, nil)
}

// mustConnect connects as the client principal and closes the connection
// when the test ends.
func (r *rig) mustConnect(auth ssh.Signer) *ssh.Client {
	r.t.Helper()
	c, err := r.connect(trust.ClientPrincipal, auth)
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { c.Close() })
	return c
}

// client makes a client key with an owner approval and a certificate from the
// rig's day key, returning the certificate signer and the client key.
func (r *rig) client() (ssh.Signer, ssh.PublicKey) {
	return r.clientCert(r.day, time.Now(), nil, nil)
}

// clientCert makes a client key, has the owner approve it, and has day certify
// it at now. If mutate is set, it changes the certificate, which is then
// re-signed by resign (the day key if nil).
func (r *rig) clientCert(day trust.DayKey, now time.Time, mutate func(*ssh.Certificate), resign ssh.Signer) (ssh.Signer, ssh.PublicKey) {
	r.t.Helper()
	key := trusttest.HybridSigner(r.t)
	approval, err := trust.SignApproval(r.owner, key.PublicKey())
	if err != nil {
		r.t.Fatal(err)
	}
	cert, err := day.SignClient(key.PublicKey(), approval, now)
	if err != nil {
		r.t.Fatal(err)
	}
	if mutate != nil {
		mutate(cert)
		if resign == nil {
			resign = day.Signer
		}
		if err := cert.SignCert(rand.Reader, resign); err != nil {
			r.t.Fatal(err)
		}
	}
	return certSigner(r.t, key, cert), key.PublicKey()
}

func (r *rig) revocation(k ssh.PublicKey) trust.Revocation {
	r.t.Helper()
	rev, err := trust.SignRevocation(r.owner, k)
	if err != nil {
		r.t.Fatal(err)
	}
	return rev
}

// run executes command on a fresh session and returns stdout, stderr and the exit status.
func run(t *testing.T, c *ssh.Client, command string) (stdout, stderr string, status int) {
	t.Helper()
	return runIn(t, c, command, nil)
}

// runIn is run with stdin.
func runIn(t *testing.T, c *ssh.Client, command string, stdin []byte) (stdout, stderr string, status int) {
	t.Helper()
	sess, err := c.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()
	var out, errb strings.Builder
	sess.Stdout, sess.Stderr = &out, &errb
	if stdin != nil {
		sess.Stdin = bytes.NewReader(stdin)
	}
	err = sess.Run(command)
	switch e := err.(type) {
	case nil:
	case *ssh.ExitError:
		status = e.ExitStatus()
	default:
		t.Fatalf("run %q: %v", command, err)
	}
	return out.String(), errb.String(), status
}

func TestClientCertAccepted(t *testing.T) {
	r := newRig(t)
	auth, key := r.client()
	c := r.mustConnect(auth)

	out, _, status := run(t, c, "echo-args a b")
	if out != "a b" || status != 0 {
		t.Errorf("echo-args: out=%q status=%d", out, status)
	}
	out, _, _ = run(t, c, "who")
	if want := ssh.FingerprintSHA256(key); out != want {
		t.Errorf("KeyID = %q, want %q", out, want)
	}
}

func TestRefuseEd25519ClientCertificate(t *testing.T) {
	r := newRig(t)
	client := trusttest.Ed25519Signer(t)
	approval, err := trust.SignApproval(r.owner, client.PublicKey())
	if err != nil {
		t.Fatal(err)
	}
	cert, err := r.day.SignClient(client.PublicKey(), approval, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	conn, err := r.connect(trust.ClientPrincipal, certSigner(t, client, cert))
	if err == nil {
		conn.Close()
		t.Fatal("accepted Ed25519 client")
	}
	if !strings.Contains(err.Error(), "unable to authenticate") {
		t.Fatalf("expected authentication refusal: %v", err)
	}
}

func TestHybridClientHandshake(t *testing.T) {
	owner, _, day := hybridOwnerDays(t)
	r := newRigForDay(t, owner, day, trust.RoleRunner, nil, nil)
	client := trusttest.HybridSigner(t)
	approval, err := trust.SignApproval(owner, client.PublicKey())
	if err != nil {
		t.Fatal(err)
	}
	cert, err := day.SignClient(client.PublicKey(), approval, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	auth := certSigner(t, client, cert)
	c := r.mustConnect(auth)
	out, stderr, status := run(t, c, "client-key")
	want := ssh.FingerprintSHA256(client.PublicKey())
	if status != 0 || stderr != "" || out != want+"\n"+want {
		t.Fatalf("client-key: out=%q stderr=%q status=%d", out, stderr, status)
	}
	if _, err := r.srv.AddRevocations([]trust.Revocation{r.revocation(client.PublicKey())}); err != nil {
		t.Fatal(err)
	}
	if next, err := r.connect(trust.ClientPrincipal, auth); err == nil {
		next.Close()
		t.Fatal("revoked hybrid client reconnected")
	}
}

func TestHandlerSeesClientKey(t *testing.T) {
	r := newRig(t)
	auth, key := r.client()
	c := r.mustConnect(auth)

	out, _, status := run(t, c, "client-key")
	want := ssh.FingerprintSHA256(key)
	if status != 0 || out != want+"\n"+want {
		t.Errorf("client-key: out=%q status=%d, want %q twice", out, status, want)
	}
}

func TestHandlerErrorExitsNonzeroWithMessage(t *testing.T) {
	r := newRig(t)
	auth, _ := r.client()
	c := r.mustConnect(auth)
	_, stderr, status := run(t, c, "fail")
	if status != 1 || !strings.Contains(stderr, "boom") {
		t.Errorf("status=%d stderr=%q", status, stderr)
	}
}

func TestHandlerStatusError(t *testing.T) {
	r := newRig(t)
	auth, _ := r.client()
	c := r.mustConnect(auth)
	stdout, stderr, status := run(t, c, "fail-75")
	if status != 75 || stdout != "" || stderr != "wrapped: not ready yet\n" {
		t.Errorf("status=%d stdout=%q stderr=%q, want 75 and the message on stderr", status, stdout, stderr)
	}
}

func TestHandlerPlainErrorStillOne(t *testing.T) {
	r := newRig(t)
	auth, _ := r.client()
	c := r.mustConnect(auth)
	if _, stderr, status := run(t, c, "fail"); status != 1 || stderr != "boom\n" {
		t.Errorf("status=%d stderr=%q, want 1 and the message", status, stderr)
	}
}

func TestRejected(t *testing.T) {
	r := newRig(t)
	now := time.Now()

	revokedAuth, revokedKey := r.client()
	if _, err := r.srv.AddRevocations([]trust.Revocation{r.revocation(revokedKey)}); err != nil {
		t.Fatal(err)
	}
	signed := func(mutate func(*ssh.Certificate)) ssh.Signer {
		s, _ := r.clientCert(r.day, now, mutate, nil)
		return s
	}
	byOwner, _ := r.clientCert(r.day, now, func(*ssh.Certificate) {}, r.owner)
	expiredDay, _ := r.clientCert(newDayKey(t, r.owner, now.Add(-48*time.Hour)), now.Add(-48*time.Hour), nil, nil)

	cases := map[string]ssh.Signer{
		"signed by the owner directly": byOwner,
		"expired day key":              expiredDay,
		"no approval":                  signed(func(c *ssh.Certificate) { delete(c.Extensions, trust.ExtApproval) }),
		"revoked key":                  revokedAuth,
		"source-address option": signed(func(c *ssh.Certificate) {
			c.CriticalOptions = map[string]string{"source-address": "10.0.0.0/8"}
		}),
		"force-command option": signed(func(c *ssh.Certificate) {
			c.CriticalOptions = map[string]string{"force-command": "true"}
		}),
		"host cert as client cert": signed(func(c *ssh.Certificate) { c.CertType = ssh.HostCert }),
		"wrong principal":          signed(func(c *ssh.Certificate) { c.ValidPrincipals = []string{"runner"} }),
		"plain key, no cert":       trusttest.HybridSigner(t),
	}
	for name, signer := range cases {
		t.Run(name, func(t *testing.T) {
			c, err := r.connect(trust.ClientPrincipal, signer)
			if err == nil {
				c.Close()
				t.Fatal("connection was accepted")
			}
			if !strings.Contains(err.Error(), "unable to authenticate") {
				t.Errorf("want an authentication failure, got %v", err)
			}
		})
	}

	t.Run("wrong login name", func(t *testing.T) {
		auth, _ := r.client()
		if c, err := r.connect("root", auth); err == nil {
			c.Close()
			t.Error("login as root accepted")
		}
	})
}

func TestBadQuotingExitsTwo(t *testing.T) {
	r := newRig(t)
	auth, _ := r.client()
	c := r.mustConnect(auth)
	_, stderr, status := run(t, c, "echo-args 'unterminated")
	if status != 2 || !strings.Contains(stderr, "bad command line") {
		t.Errorf("status=%d stderr=%q", status, stderr)
	}
}

// startBlock starts the "block" command on c and waits for its handler.
func (r *rig) startBlock(c *ssh.Client) *ssh.Session {
	r.t.Helper()
	sess, err := c.NewSession()
	if err != nil {
		r.t.Fatal(err)
	}
	if err := sess.Start("block"); err != nil {
		r.t.Fatal(err)
	}
	select {
	case <-r.started:
	case <-time.After(5 * time.Second):
		r.t.Fatal("handler never started")
	}
	return sess
}

// waitCancelled waits for the "block" handler's context to end.
func (r *rig) waitCancelled(within time.Duration, why string) {
	r.t.Helper()
	select {
	case <-r.cancelled:
	case <-time.After(within):
		r.t.Fatalf("handler context was not cancelled after %s", why)
	}
}

func TestDisconnectMidCommandCancelsHandler(t *testing.T) {
	r := newRig(t)
	auth, _ := r.client()
	c, err := r.connect(trust.ClientPrincipal, auth)
	if err != nil {
		t.Fatal(err)
	}
	sess := r.startBlock(c)
	// Flood the session with requests the server must keep draining.
	for i := 0; i < 40; i++ {
		sess.SendRequest("env", false, ssh.Marshal(struct{ N, V string }{"A", "b"}))
	}
	c.Close()
	r.waitCancelled(5*time.Second, "the client disconnected")
	done := make(chan struct{})
	go func() { r.served.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("ServeConn did not return")
	}
}

func TestUnknownCommand(t *testing.T) {
	r := newRig(t)
	auth, _ := r.client()
	c := r.mustConnect(auth)
	for _, cmd := range []string{"nope", "nope a b", ""} {
		_, stderr, status := run(t, c, cmd)
		if status != 127 || strings.TrimSpace(stderr) != "unknown command" {
			t.Errorf("%q: status=%d stderr=%q", cmd, status, stderr)
		}
	}
}

func TestSplitCommand(t *testing.T) {
	cases := []struct {
		in   string
		want []string
	}{
		{"", nil},
		{"  ", nil},
		{"echo-args a b", []string{"echo-args", "a", "b"}},
		{"git-receive-pack '/x'", []string{"git-receive-pack", "/x"}},
		{"git-receive-pack '/a b/c'", []string{"git-receive-pack", "/a b/c"}},
		{`git-upload-pack "/a b"`, []string{"git-upload-pack", "/a b"}},
		{`x 'it'\''s'`, []string{"x", "it's"}},
		{`x "a\"b" c\ d`, []string{"x", `a"b`, "c d"}},
		{`x '' y`, []string{"x", "", "y"}},
		{`x 'a'"b"c`, []string{"x", "abc"}},
	}
	for _, c := range cases {
		got, err := splitCommand(c.in)
		if err != nil {
			t.Errorf("%q: %v", c.in, err)
			continue
		}
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%q = %q, want %q", c.in, got, c.want)
		}
	}
	for _, bad := range []string{`x 'unterminated`, `x "unterminated`, `x \`, "x a\x00b", "x \xff\xfe"} {
		if _, err := splitCommand(bad); err == nil {
			t.Errorf("%q: expected an error", bad)
		}
	}
}

// slowCommand is a handler that counts how many of itself are running and
// blocks until released or its session ends.
type slowCommand struct {
	mu      sync.Mutex
	running int
	most    int
	runs    int
	started chan struct{}
	release chan struct{}
}

func newSlowCommand() *slowCommand {
	return &slowCommand{started: make(chan struct{}, 4), release: make(chan struct{})}
}

func (c *slowCommand) handle(ctx context.Context, s Session) error {
	c.mu.Lock()
	c.running++
	c.runs++
	c.most = max(c.most, c.running)
	c.mu.Unlock()
	c.started <- struct{}{}
	select {
	case <-c.release:
	case <-ctx.Done():
	}
	c.mu.Lock()
	c.running--
	c.mu.Unlock()
	return nil
}

func (c *slowCommand) counts() (running, most, runs int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.running, c.most, c.runs
}

// waitStarted waits for one more slow handler to start.
func (c *slowCommand) waitStarted(t *testing.T, why string) {
	t.Helper()
	select {
	case <-c.started:
	case <-time.After(5 * time.Second):
		t.Fatalf("slow did not start: %s", why)
	}
}

// staysWaiting fails t if a slow handler starts within a short while.
func (c *slowCommand) staysWaiting(t *testing.T, why string) {
	t.Helper()
	select {
	case <-c.started:
		t.Fatalf("slow started: %s", why)
	case <-time.After(200 * time.Millisecond):
	}
}

// newSlowRig is a rig serving slow as a command one connection runs one at
// a time.
func newSlowRig(t *testing.T, slow *slowCommand) *rig {
	return newRigConfig(t, func(_ *rig, cfg *Config) {
		cfg.Commands["slow"] = slow.handle
		cfg.OneAtATime = []string{"slow"}
	}, nil)
}

func startCommand(t *testing.T, c *ssh.Client, command string) *ssh.Session {
	t.Helper()
	sess, err := c.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	if err := sess.Start(command); err != nil {
		t.Fatal(err)
	}
	return sess
}

func waitSession(t *testing.T, sess *ssh.Session) {
	t.Helper()
	if err := sess.Wait(); err != nil {
		t.Errorf("session: %v", err)
	}
}

// A command in OneAtATime runs once at a time on one connection, and the
// next runs when the first ends; on two connections both run, and a command
// not in the list runs alongside.
func TestOneAtATimePerConnection(t *testing.T) {
	slow := newSlowCommand()
	r := newSlowRig(t, slow)
	auth, _ := r.client()
	c := r.mustConnect(auth)

	first := startCommand(t, c, "slow")
	slow.waitStarted(t, "the first on the connection")
	second := startCommand(t, c, "slow")
	slow.staysWaiting(t, "a second on the same connection while the first runs")
	if out, _, status := run(t, c, "echo-args alongside"); status != 0 || out != "alongside" {
		t.Errorf("echo-args while slow runs: out=%q status=%d", out, status)
	}
	slow.release <- struct{}{}
	waitSession(t, first)
	slow.waitStarted(t, "the second once the first ended")
	slow.release <- struct{}{}
	waitSession(t, second)
	if _, most, runs := slow.counts(); most != 1 || runs != 2 {
		t.Errorf("one connection: at most %d running of %d runs, want 1 of 2", most, runs)
	}

	other := r.mustConnect(auth)
	a, b := startCommand(t, c, "slow"), startCommand(t, other, "slow")
	slow.waitStarted(t, "on the first connection")
	slow.waitStarted(t, "on the second connection")
	if running, _, _ := slow.counts(); running != 2 {
		t.Errorf("two connections: %d running, want 2", running)
	}
	slow.release <- struct{}{}
	slow.release <- struct{}{}
	waitSession(t, a)
	waitSession(t, b)
}

// A session waiting its turn that closes leaves the queue: its handler
// never runs.
func TestOneAtATimeWaiterCanLeave(t *testing.T) {
	slow := newSlowCommand()
	r := newSlowRig(t, slow)
	auth, _ := r.client()
	c := r.mustConnect(auth)

	first := startCommand(t, c, "slow")
	slow.waitStarted(t, "the first on the connection")
	waiter := startCommand(t, c, "slow")
	slow.staysWaiting(t, "a second on the same connection while the first runs")
	waiter.Close()
	// The connection handles messages in order: once a later command has
	// answered, the server has seen the waiter's session close.
	if _, _, status := run(t, c, "echo-args after"); status != 0 {
		t.Fatalf("echo-args after the waiter left: status %d", status)
	}
	slow.release <- struct{}{}
	waitSession(t, first)
	slow.staysWaiting(t, "the waiter closed its session before its turn")
	if _, _, runs := slow.counts(); runs != 1 {
		t.Errorf("slow ran %d times, want 1", runs)
	}
}

// A command that waited its turn past the client certificate's expiry is
// refused when its turn comes, as a new one would be.
func TestOneAtATimeRechecksExpiryAfterWaiting(t *testing.T) {
	slow := newSlowCommand()
	r := newSlowRig(t, slow) // the expiry ticker, every 30 s, does not fire during the test
	auth, _ := r.client()
	c := r.mustConnect(auth)

	first := startCommand(t, c, "slow")
	slow.waitStarted(t, "the first on the connection")
	waiter, err := c.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	var waiterErr strings.Builder
	waiter.Stderr = &waiterErr
	if err := waiter.Start("slow"); err != nil {
		t.Fatal(err)
	}
	slow.staysWaiting(t, "a second on the same connection while the first runs")
	r.clock.Set(r.pastDayKey())
	slow.release <- struct{}{}
	waitSession(t, first)
	slow.staysWaiting(t, "the waiter's turn came after the certificate expired")
	err = waiter.Wait()
	if ee, ok := errors.AsType[*ssh.ExitError](err); !ok || ee.ExitStatus() != 1 || strings.TrimSpace(waiterErr.String()) != reasonExpired {
		t.Errorf("the waiter: %v, stderr %q; want exit status 1 and %q", err, waiterErr.String(), reasonExpired)
	}
	if _, _, runs := slow.counts(); runs != 1 {
		t.Errorf("slow ran %d times, want 1", runs)
	}
}

// Session.Close, called from another goroutine, makes a Write blocked on a
// client that does not read return an error, and the session ends.
func TestSessionCloseEndsABlockedWrite(t *testing.T) {
	sessions := make(chan Session, 1)
	written := make(chan error, 1)
	r := newRigConfig(t, func(_ *rig, cfg *Config) {
		cfg.Commands["flood"] = func(ctx context.Context, s Session) error {
			sessions <- s
			// Twice the SSH channel's window: a client that does not read
			// leaves this Write blocked.
			_, err := s.Stdout().Write(make([]byte, 4<<20))
			written <- err
			return err
		}
	}, nil)
	auth, _ := r.client()
	c := r.mustConnect(auth)
	sess, err := c.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()
	// Taken and never read, so the client sends no window adjustments.
	if _, err := sess.StdoutPipe(); err != nil {
		t.Fatal(err)
	}
	if err := sess.Start("flood"); err != nil {
		t.Fatal(err)
	}
	var s Session
	select {
	case s = <-sessions:
	case <-time.After(5 * time.Second):
		t.Fatal("flood never started")
	}
	select {
	case err := <-written:
		t.Fatalf("the write returned %v while the client read nothing; want it blocked", err)
	case <-time.After(200 * time.Millisecond):
	}

	go s.Close()
	select {
	case err := <-written:
		if err == nil {
			t.Error("the blocked write returned no error after Close")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the blocked write did not return after Close")
	}
	ended := make(chan error, 1)
	go func() { ended <- sess.Wait() }()
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Fatal("the session did not end after Close")
	}
	// Close ended the session, not the connection.
	if out, _, status := run(t, c, "echo-args still here"); status != 0 || out != "still here" {
		t.Errorf("after Close, echo-args on the same connection: status %d stdout %q", status, out)
	}
}
