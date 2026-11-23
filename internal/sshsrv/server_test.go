package sshsrv

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"fmt"
	"net"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"allmyram/internal/ca"
)

func newSigner(t *testing.T) ssh.Signer {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	s, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func certSigner(t *testing.T, key ssh.Signer, cert *ssh.Certificate) ssh.Signer {
	t.Helper()
	s, err := ssh.NewCertSigner(cert, key)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

type rig struct {
	t       *testing.T
	ca      ssh.Signer
	addr    string
	runner  string
	handler map[string]Handler

	started   chan struct{} // closed-by-send when "block" starts
	cancelled chan struct{} // receives when the "block" handler's ctx is cancelled
	served    sync.WaitGroup
}

// newRig starts a Server on a loopback TCP listener whose host key is
// certified by the rig's CA for the name "runner-1".
func newRig(t *testing.T) *rig {
	t.Helper()
	caSigner, _, err := ca.NewCA()
	if err != nil {
		t.Fatal(err)
	}
	hostKey := newSigner(t)
	hostCert, err := ca.SignHost(caSigner, hostKey.PublicKey(), "runner-1", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{}, 1)
	cancelled := make(chan struct{}, 1)
	commands := map[string]Handler{
		"block": func(ctx context.Context, s Session) error {
			started <- struct{}{}
			<-ctx.Done()
			cancelled <- struct{}{}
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
		"fail": func(ctx context.Context, s Session) error {
			return fmt.Errorf("boom")
		},
	}
	srv := NewServer(caSigner.PublicKey(), certSigner(t, hostKey, hostCert), commands)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	r := &rig{t: t, ca: caSigner, addr: ln.Addr().String(), runner: "runner-1", started: started, cancelled: cancelled}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			r.served.Add(1)
			go func() {
				defer r.served.Done()
				srv.ServeConn(context.Background(), c)
			}()
		}
	}()
	return r
}

func (r *rig) hostCallback() ssh.HostKeyCallback {
	checker := &ssh.CertChecker{
		IsHostAuthority: func(auth ssh.PublicKey, address string) bool {
			return string(auth.Marshal()) == string(r.ca.PublicKey().Marshal())
		},
	}
	return checker.CheckHostKey
}

func (r *rig) connect(user string, auth ssh.Signer) (*ssh.Client, error) {
	r.t.Helper()
	cfg := &ssh.ClientConfig{
		User:            user,
		Auth:            []ssh.AuthMethod{ssh.PublicKeys(auth)},
		HostKeyCallback: r.hostCallback(),
		Timeout:         5 * time.Second,
	}
	nc, err := net.Dial("tcp", r.addr)
	if err != nil {
		return nil, err
	}
	cc, chans, reqs, err := ssh.NewClientConn(nc, r.runner+":22", cfg)
	if err != nil {
		nc.Close()
		return nil, err
	}
	return ssh.NewClient(cc, chans, reqs), nil
}

// run executes command on a fresh session and returns stdout, stderr and the exit status.
func run(t *testing.T, c *ssh.Client, command string) (stdout, stderr string, status int) {
	t.Helper()
	sess, err := c.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()
	var out, errb strings.Builder
	sess.Stdout, sess.Stderr = &out, &errb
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

func (r *rig) clientCert(keyID string, now time.Time) ssh.Signer {
	key := newSigner(r.t)
	cert, err := ca.SignClient(r.ca, key.PublicKey(), keyID, now)
	if err != nil {
		r.t.Fatal(err)
	}
	return certSigner(r.t, key, cert)
}

func TestClientCertAccepted(t *testing.T) {
	r := newRig(t)
	c, err := r.connect("client", r.clientCert("gavin-laptop", time.Now()))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	out, _, status := run(t, c, "echo-args a b")
	if out != "a b" || status != 0 {
		t.Errorf("echo-args: out=%q status=%d", out, status)
	}
	out, _, _ = run(t, c, "who")
	if out != "gavin-laptop" {
		t.Errorf("KeyID = %q", out)
	}
}

func TestHandlerErrorExitsNonzeroWithMessage(t *testing.T) {
	r := newRig(t)
	c, err := r.connect("client", r.clientCert("k", time.Now()))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_, stderr, status := run(t, c, "fail")
	if status != 1 || !strings.Contains(stderr, "boom") {
		t.Errorf("status=%d stderr=%q", status, stderr)
	}
}

func TestRejected(t *testing.T) {
	r := newRig(t)

	otherCA, _, err := ca.NewCA()
	if err != nil {
		t.Fatal(err)
	}
	signWith := func(signer ssh.Signer, principal string, now time.Time) ssh.Signer {
		key := newSigner(t)
		cert, err := ca.SignClient(signer, key.PublicKey(), "k", now)
		if err != nil {
			t.Fatal(err)
		}
		cert.ValidPrincipals = []string{principal}
		if err := cert.SignCert(rand.Reader, signer); err != nil {
			t.Fatal(err)
		}
		return certSigner(t, key, cert)
	}

	signCustom := func(mutate func(*ssh.Certificate)) ssh.Signer {
		key := newSigner(t)
		cert, err := ca.SignClient(r.ca, key.PublicKey(), "k", time.Now())
		if err != nil {
			t.Fatal(err)
		}
		mutate(cert)
		if err := cert.SignCert(rand.Reader, r.ca); err != nil {
			t.Fatal(err)
		}
		return certSigner(t, key, cert)
	}

	cases := map[string]ssh.Signer{
		"source-address option": signCustom(func(c *ssh.Certificate) {
			c.CriticalOptions = map[string]string{"source-address": "10.0.0.0/8"}
		}),
		"force-command option": signCustom(func(c *ssh.Certificate) {
			c.CriticalOptions = map[string]string{"force-command": "true"}
		}),
		"host cert as client cert": signCustom(func(c *ssh.Certificate) { c.CertType = ssh.HostCert }),
		"other CA":                 signWith(otherCA, "client", time.Now()),
		"expired":                  signWith(r.ca, "client", time.Now().Add(-48*time.Hour)),
		"wrong principal":          signWith(r.ca, "runner", time.Now()),
		"plain key, no cert":       newSigner(t),
	}
	for name, signer := range cases {
		t.Run(name, func(t *testing.T) {
			c, err := r.connect("client", signer)
			if err == nil {
				c.Close()
				t.Fatal("connection was accepted")
			}
			if !strings.Contains(err.Error(), "unable to authenticate") {
				t.Errorf("want an authentication failure, got %v", err)
			}
		})
	}
}

func TestWrongLoginNameRejected(t *testing.T) {
	r := newRig(t)
	if c, err := r.connect("root", r.clientCert("k", time.Now())); err == nil {
		c.Close()
		t.Error("login as root accepted")
	}
}

func TestBadQuotingExitsTwo(t *testing.T) {
	r := newRig(t)
	c, err := r.connect("client", r.clientCert("k", time.Now()))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_, stderr, status := run(t, c, "echo-args 'unterminated")
	if status != 2 || !strings.Contains(stderr, "bad command line") {
		t.Errorf("status=%d stderr=%q", status, stderr)
	}
}

func TestDisconnectMidCommandCancelsHandler(t *testing.T) {
	r := newRig(t)
	c, err := r.connect("client", r.clientCert("k", time.Now()))
	if err != nil {
		t.Fatal(err)
	}
	sess, err := c.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	if err := sess.Start("block"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-r.started:
	case <-time.After(5 * time.Second):
		t.Fatal("handler never started")
	}
	// Flood the session with requests the server must keep draining.
	for i := 0; i < 40; i++ {
		sess.SendRequest("env", false, ssh.Marshal(struct{ N, V string }{"A", "b"}))
	}
	c.Close()
	select {
	case <-r.cancelled:
	case <-time.After(5 * time.Second):
		t.Fatal("handler context was not cancelled after the client disconnected")
	}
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
	c, err := r.connect("client", r.clientCert("k", time.Now()))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	for _, cmd := range []string{"nope", "nope a b", ""} {
		_, stderr, status := run(t, c, cmd)
		if status != 127 || strings.TrimSpace(stderr) != "unknown command" {
			t.Errorf("%q: status=%d stderr=%q", cmd, status, stderr)
		}
	}
}

func TestHostCertVerifiedByClient(t *testing.T) {
	r := newRig(t)
	conn := func(name string) error {
		nc, err := net.Dial("tcp", r.addr)
		if err != nil {
			t.Fatal(err)
		}
		defer nc.Close()
		cfg := &ssh.ClientConfig{
			User:    "client",
			Auth:    []ssh.AuthMethod{ssh.PublicKeys(r.clientCert("k", time.Now()))},
			Timeout: 5 * time.Second,
		}
		checker := &ssh.CertChecker{
			IsHostAuthority: func(auth ssh.PublicKey, _ string) bool {
				return string(auth.Marshal()) == string(r.ca.PublicKey().Marshal())
			},
		}
		cfg.HostKeyCallback = checker.CheckHostKey
		cc, chans, reqs, err := ssh.NewClientConn(nc, name+":22", cfg)
		if err == nil {
			ssh.NewClient(cc, chans, reqs).Close()
		}
		return err
	}
	if err := conn("runner-1"); err != nil {
		t.Errorf("own name refused: %v", err)
	}
	if err := conn("runner-2"); err == nil {
		t.Error("another name accepted")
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
