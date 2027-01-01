// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

//go:build integration

// These tests reach Tailscale's public DERP relays, so they need the internet.
package transport

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tailscale/tailcat"
	"golang.org/x/crypto/ssh"
	"tailscale.com/types/key"

	"allmyram.org/internal/sshsrv"
	"allmyram.org/internal/trust"
	"allmyram.org/internal/trust/trusttest"
)

// testRunner is an sshsrv server whose trust chain the test can sign for.
type testRunner struct {
	srv     *sshsrv.Server
	owner   ssh.Signer
	day     trust.DayKey
	hostKey ssh.PublicKey
}

func sshServer(t *testing.T) testRunner {
	t.Helper()
	agent := trusttest.StartAgent(t)
	o, err := trust.ConnectOwner(agent.Socket, agent.AddEd25519Owner(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { o.Close() })
	day, _, err := trust.NewDayKey(o.Signer(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	hostKey := trusttest.HybridSigner(t)
	hostCert, err := day.SignHost(hostKey.PublicKey(), "runner-1", trust.RoleRunner, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	srv, err := sshsrv.NewServer(sshsrv.Config{
		Role:        trust.RoleRunner,
		Name:        "runner-1",
		Owner:       o.Pub,
		HostKey:     hostKey,
		HostCert:    hostCert,
		Revocations: trust.NewRevocations(o.Pub),
		Store:       trusttest.DiscardStore{},
		Commands: map[string]sshsrv.Handler{
			"echo-args": func(ctx context.Context, s sshsrv.Session) error {
				_, err := io.WriteString(s.Stdout(), strings.Join(s.Args(), " "))
				return err
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return testRunner{srv: srv, owner: o.Signer(), day: day, hostKey: hostKey.PublicKey()}
}

func TestSSHOverTailcat(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	dir := t.TempDir()

	tr := sshServer(t)
	srv := tr.srv
	clientKeyFile := filepath.Join(dir, "client.key")
	clientPub, err := ClientPublicKey(clientKeyFile)
	if err != nil {
		t.Fatal(err)
	}
	l, err := Listen(ctx, filepath.Join(dir, "server.key"), []key.NodePublic{clientPub},
		map[uint16]func(net.Conn){SSHPort: func(c net.Conn) { srv.ServeConn(ctx, c) }})
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr

	// The allowed client reaches the runner and runs a command.
	conn, err := DialPort(ctx, addr, SSHPort, clientKeyFile, nil)
	if err != nil {
		t.Fatal(err)
	}
	sshKey := func() ssh.Signer {
		s := trusttest.HybridSigner(t)
		approval, err := trust.SignApproval(tr.owner, s.PublicKey())
		if err != nil {
			t.Fatal(err)
		}
		cert, err := tr.day.SignClient(s.PublicKey(), approval, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		cs, err := ssh.NewCertSigner(cert, s)
		if err != nil {
			t.Fatal(err)
		}
		return cs
	}()
	checkHost := func(_ string, _ net.Addr, key ssh.PublicKey) error {
		cert, ok := key.(*ssh.Certificate)
		if !ok {
			return fmt.Errorf("host presented a plain key")
		}
		return trust.CheckHostCert(tr.owner.PublicKey(), cert, time.Now(), trust.HostCheck{Name: "runner-1", HostKey: tr.hostKey, Role: trust.RoleRunner})
	}
	cc, chans, reqs, err := ssh.NewClientConn(conn, "runner-1:22", &ssh.ClientConfig{
		User:              "client",
		Auth:              []ssh.AuthMethod{ssh.PublicKeys(sshKey)},
		HostKeyAlgorithms: []string{ssh.CertAlgoMLDSA87P384},
		HostKeyCallback:   checkHost,
	})
	if err != nil {
		t.Fatal(err)
	}
	client := ssh.NewClient(cc, chans, reqs)
	defer client.Close()
	sess, err := client.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	out, err := sess.Output("echo-args a b")
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != "a b" {
		t.Errorf("output = %q", out)
	}
}

func TestListenAddressStableAcrossRestarts(t *testing.T) {
	dir := t.TempDir()
	keyFile := filepath.Join(dir, "server.key")
	allowed := []key.NodePublic{key.NewNode().Public()}

	ctx1, cancel1 := context.WithTimeout(context.Background(), 60*time.Second)
	l1, err := Listen(ctx1, keyFile, allowed, nil)
	if err != nil {
		t.Fatal(err)
	}
	first := l1.Addr
	cancel1()
	time.Sleep(time.Second) // let the first server release its resources

	ctx2, cancel2 := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel2()
	l2, err := Listen(ctx2, keyFile, allowed, nil)
	if err != nil {
		t.Fatal(err)
	}
	second := l2.Addr
	if first != second {
		t.Errorf("address changed across restarts:\n first  %.12s…\n second %.12s…", first, second)
	}
}

func TestAddressNeverLoggedInFull(t *testing.T) {
	var logged bytes.Buffer
	log.SetOutput(&logged)
	defer log.SetOutput(os.Stderr)

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	keyFile := filepath.Join(t.TempDir(), "server.key")
	// An older version saved the address beside the key; nothing reads it
	// now, and it is a secret, so Listen removes it and writes none.
	if err := os.WriteFile(keyFile+".addr", []byte("stale\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	l, err := Listen(ctx, keyFile, []key.NodePublic{key.NewNode().Public()}, nil)
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr
	if _, err := os.Stat(keyFile + ".addr"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("%s.addr: %v; want no address file", keyFile, err)
	}
	if len(addr) <= 13 {
		t.Fatalf("address implausibly short: %d", len(addr))
	}
	if strings.Contains(logged.String(), string(addr)[:13]) {
		t.Errorf("log shows more than the first 12 characters of the address:\n%s", logged.String())
	}
	if logged.Len() == 0 {
		t.Error("expected Listen to log something, so this test can see logging")
	}

	// The region pinned in the key file is the one Listen reported choosing.
	sk, err := loadServerKey(keyFile)
	if err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("tailcat DERP region %d (%s) chosen", sk.Region.RegionID, sk.Region.RegionName)
	if !strings.Contains(logged.String(), want) {
		t.Errorf("log lacks %q:\n%s", want, logged.String())
	}
}

func listenInviteForTest(t *testing.T, ctx context.Context) *InviteListener {
	t.Helper()
	l, err := ListenInvite(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	return l
}

func TestInviteRemoteAddrIsNodeAddr(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	l := listenInviteForTest(t, ctx)

	c, pub, err := DialInvite(ctx, l.Addr, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	sc, err := l.Accept(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer sc.Close()

	ap, err := netip.ParseAddrPort(sc.RemoteAddr().String())
	if err != nil {
		t.Fatalf("remote address %q: %v", sc.RemoteAddr(), err)
	}
	if ap.Addr() != NodeAddr(pub) {
		t.Errorf("remote address %v, want NodeAddr(dial key) %v", ap.Addr(), NodeAddr(pub))
	}
}

func TestInviteAcceptsOneConnection(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	l := listenInviteForTest(t, ctx)

	first, _, err := DialInvite(ctx, l.Addr, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	sc, err := l.Accept(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer sc.Close()

	// The second dial either fails or is closed at once by the listener.
	second, _, err := DialInvite(ctx, l.Addr, nil)
	if err != nil {
		return
	}
	defer second.Close()
	second.SetReadDeadline(time.Now().Add(20 * time.Second))
	if _, err := second.Read(make([]byte, 1)); err == nil {
		t.Error("second connection got data instead of being closed")
	} else if ne, ok := err.(net.Error); ok && ne.Timeout() {
		t.Error("second connection stayed open")
	}

	// The first still works.
	if _, err := first.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	b := make([]byte, 1)
	if _, err := io.ReadFull(sc, b); err != nil || b[0] != 'x' {
		t.Errorf("first connection broke: %q, %v", b, err)
	}
}

func TestInviteWritesNoFiles(t *testing.T) {
	home, cwd := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Chdir(cwd)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	l := listenInviteForTest(t, ctx)

	c, _, err := DialInvite(ctx, l.Addr, nil)
	if err != nil {
		t.Fatal(err)
	}
	sc, err := l.Accept(ctx)
	if err != nil {
		t.Fatal(err)
	}
	sc.Close()
	c.Close()
	l.Close()

	for _, dir := range []string{home, cwd} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 0 {
			t.Errorf("%s holds %d entries after an invite, want none", dir, len(entries))
		}
	}
}

func TestServerAddressMatchesListen(t *testing.T) {
	log.SetOutput(io.Discard) // Listen logs tailcat startup
	defer log.SetOutput(os.Stderr)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	keyFile := filepath.Join(t.TempDir(), "server.key")

	before, err := ServerAddress(ctx, keyFile)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Second) // let the throwaway server release its resources
	l, err := Listen(ctx, keyFile, []key.NodePublic{key.NewNode().Public()}, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := l.Addr
	if before != got {
		t.Errorf("ServerAddress and Listen differ:\n before %.12s…\n listen %.12s…", before, got)
	}
}

func TestInviteDrainDeliversLastBytes(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	l := listenInviteForTest(t, ctx)

	c, _, err := DialInvite(ctx, l.Addr, nil)
	if err != nil {
		t.Fatal(err)
	}
	sc, err := l.Accept(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer sc.Close()

	want := bytes.Repeat([]byte("last words "), 5000)
	sent := make(chan error, 1)
	go func() {
		_, werr := c.Write(want)
		drainCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		derr := c.Drain(drainCtx)
		sent <- errors.Join(werr, derr, c.Close())
	}()
	got, err := io.ReadAll(sc)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("laptop read %d bytes, want %d", len(got), len(want))
	}
	if err := <-sent; err != nil {
		t.Errorf("the runner's Write, Drain or Close failed: %v", err)
	}
}

// greeter answers every connection with greeting and closes it.
func greeter(greeting string) func(net.Conn) {
	return func(c net.Conn) {
		defer c.Close()
		io.WriteString(c, greeting)
	}
}

func readGreeting(t *testing.T, ctx context.Context, addr tailcat.Addr, port uint16, clientKey string) string {
	t.Helper()
	c, err := DialPort(ctx, addr, port, clientKey, nil)
	if err != nil {
		t.Fatalf("dial port %d: %v", port, err)
	}
	defer c.Close()
	b, err := io.ReadAll(c)
	if err != nil {
		t.Fatalf("read port %d: %v", port, err)
	}
	return string(b)
}

func TestTelemetryPortServed(t *testing.T) {
	log.SetOutput(io.Discard) // Listen logs tailcat startup
	defer log.SetOutput(os.Stderr)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	dir := t.TempDir()
	firstKey := filepath.Join(dir, "first.key")
	firstPub, err := ClientPublicKey(firstKey)
	if err != nil {
		t.Fatal(err)
	}
	type peerCheck struct{ isDialer, isOther bool }
	peers := make(chan peerCheck, 4)
	l, err := Listen(ctx, filepath.Join(dir, "server.key"), []key.NodePublic{firstPub}, map[uint16]func(net.Conn){
		SSHPort: greeter("ssh hello"),
		TelemetryPort: func(c net.Conn) {
			peers <- peerCheck{isDialer: PeerIs(c, firstPub), isOther: PeerIs(c, key.NewNode().Public())}
			greeter("telemetry hello")(c)
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	if got := readGreeting(t, ctx, l.Addr, SSHPort, firstKey); got != "ssh hello" {
		t.Errorf("ssh port greeting = %q", got)
	}
	if got := readGreeting(t, ctx, l.Addr, TelemetryPort, firstKey); got != "telemetry hello" {
		t.Errorf("telemetry port greeting = %q", got)
	}
	if pc := <-peers; !pc.isDialer || pc.isOther {
		t.Errorf("PeerIs on a real connection: dialer = %v (want true), other key = %v (want false)", pc.isDialer, pc.isOther)
	}

	// A key not on the list at start is refused until AllowClient adds it.
	lateKey := filepath.Join(dir, "late.key")
	latePub, err := ClientPublicKey(lateKey)
	if err != nil {
		t.Fatal(err)
	}
	shortCtx, shortCancel := context.WithTimeout(ctx, 10*time.Second)
	defer shortCancel()
	if c, err := DialPort(shortCtx, l.Addr, TelemetryPort, lateKey, nil); err == nil {
		c.Close()
		t.Fatal("a client outside the allow list connected")
	} else if strings.Contains(err.Error(), "runner") {
		t.Errorf("a failed dial says %q; the peer may be a sink", err)
	}
	l.AllowClient(latePub)
	if got := readGreeting(t, ctx, l.Addr, TelemetryPort, lateKey); got != "telemetry hello" {
		t.Errorf("late client greeting = %q", got)
	}
}

// TestListenRefusesClientsNotAllowed has an allowed and a stranger client dial
// the same listener. The allowed client's connection reaching the handler shows
// the listener, the key files and the network are fine, so the stranger's
// refusal is down to the allow list.
func TestListenRefusesClientsNotAllowed(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	dir := t.TempDir()

	allowedKeyFile := filepath.Join(dir, "allowed.key")
	allowedPub, err := ClientPublicKey(allowedKeyFile)
	if err != nil {
		t.Fatal(err)
	}
	strangerKeyFile := filepath.Join(dir, "stranger.key")
	if _, err := ClientPublicKey(strangerKeyFile); err != nil { // creates the identity
		t.Fatal(err)
	}
	l, err := Listen(ctx, filepath.Join(dir, "server.key"), []key.NodePublic{allowedPub},
		map[uint16]func(net.Conn){SSHPort: func(c net.Conn) {
			defer c.Close()
			io.WriteString(c, "hello")
		}})
	if err != nil {
		t.Fatal(err)
	}

	conn, err := DialPort(ctx, l.Addr, SSHPort, allowedKeyFile, nil)
	if err != nil {
		t.Fatalf("allowed client refused: %v", err)
	}
	got, err := io.ReadAll(conn)
	conn.Close()
	if err != nil || string(got) != "hello" {
		t.Fatalf("allowed client read %q, %v; want hello", got, err)
	}

	shortCtx, shortCancel := context.WithTimeout(ctx, 10*time.Second)
	defer shortCancel()
	conn, err = DialPort(shortCtx, l.Addr, SSHPort, strangerKeyFile, nil)
	if err == nil {
		conn.Close()
		t.Fatal("a client outside the allow list connected")
	}
	if errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("stranger dial failed before reaching the network: %v", err)
	}
}
