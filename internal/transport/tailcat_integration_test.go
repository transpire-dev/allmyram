//go:build integration

// These tests reach Tailscale's public DERP relays, so they need the internet.
package transport

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"tailscale.com/types/key"

	"allmyram/internal/sshsrv"
	"allmyram/internal/trust"
	"allmyram/internal/trust/trusttest"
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
	hostKey := trusttest.Ed25519Signer(t)
	hostCert, err := day.SignHost(hostKey.PublicKey(), "runner-1", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	srv, err := sshsrv.NewServer(sshsrv.Config{
		Name:        "runner-1",
		Owner:       o.Pub,
		HostKey:     hostKey,
		HostCert:    hostCert,
		Revocations: trust.NewRevocations(o.Pub),
		Store:       discardStore{},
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

// discardStore is an sshsrv.Store that keeps nothing.
type discardStore struct{}

func (discardStore) SaveRevocations(*trust.Revocations) error { return nil }
func (discardStore) SaveHostCert(*ssh.Certificate) error      { return nil }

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
	addr, err := Listen(ctx, filepath.Join(dir, "server.key"), []key.NodePublic{clientPub},
		func(c net.Conn) { srv.ServeConn(ctx, c) })
	if err != nil {
		t.Fatal(err)
	}

	// The allowed client reaches the runner and runs a command.
	conn, err := Dial(ctx, addr, clientKeyFile, nil)
	if err != nil {
		t.Fatal(err)
	}
	sshKey := func() ssh.Signer {
		s := trusttest.Ed25519Signer(t)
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
		return trust.CheckHostCert(tr.owner.PublicKey(), cert, time.Now(), trust.HostCheck{Name: "runner-1", HostKey: tr.hostKey})
	}
	cc, chans, reqs, err := ssh.NewClientConn(conn, "runner-1:22", &ssh.ClientConfig{
		User:            "client",
		Auth:            []ssh.AuthMethod{ssh.PublicKeys(sshKey)},
		HostKeyCallback: checkHost,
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

	// A client whose key is not allowed gets nowhere.
	shortCtx, shortCancel := context.WithTimeout(ctx, 10*time.Second)
	defer shortCancel()
	if c, err := Dial(shortCtx, addr, filepath.Join(dir, "stranger.key"), nil); err == nil {
		c.Close()
		t.Error("a client outside the allow list connected")
	}
}

func TestListenAddressStableAcrossRestarts(t *testing.T) {
	dir := t.TempDir()
	keyFile := filepath.Join(dir, "server.key")
	noop := func(net.Conn) {}
	allowed := []key.NodePublic{key.NewNode().Public()}

	ctx1, cancel1 := context.WithTimeout(context.Background(), 60*time.Second)
	first, err := Listen(ctx1, keyFile, allowed, noop)
	if err != nil {
		t.Fatal(err)
	}
	cancel1()
	time.Sleep(time.Second) // let the first server release its resources

	ctx2, cancel2 := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel2()
	second, err := Listen(ctx2, keyFile, allowed, noop)
	if err != nil {
		t.Fatal(err)
	}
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
	addr, err := Listen(ctx, keyFile, []key.NodePublic{key.NewNode().Public()}, func(net.Conn) {})
	if err != nil {
		t.Fatal(err)
	}

	saved, err := os.ReadFile(keyFile + ".addr")
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(saved)) != string(addr) {
		t.Error(".addr file does not hold the full address")
	}
	info, err := os.Stat(keyFile + ".addr")
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf(".addr mode = %v, want 0600", info.Mode().Perm())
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
	got, err := Listen(ctx, keyFile, []key.NodePublic{key.NewNode().Public()}, func(net.Conn) {})
	if err != nil {
		t.Fatal(err)
	}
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
	go func() {
		c.Write(want)
		drainCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		c.Drain(drainCtx)
		c.Close()
	}()
	got, err := io.ReadAll(sc)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("laptop read %d bytes, want %d", len(got), len(want))
	}
}
