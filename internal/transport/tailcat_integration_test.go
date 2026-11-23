//go:build integration

// These tests reach Tailscale's public DERP relays, so they need the internet.
package transport

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"tailscale.com/types/key"

	"allmyram/internal/ca"
	"allmyram/internal/sshsrv"
)

func sshServer(t *testing.T) (*sshsrv.Server, ssh.Signer) {
	t.Helper()
	caSigner, _, err := ca.NewCA()
	if err != nil {
		t.Fatal(err)
	}
	_, hostPriv, _ := ed25519.GenerateKey(rand.Reader)
	hostKey, err := ssh.NewSignerFromKey(hostPriv)
	if err != nil {
		t.Fatal(err)
	}
	hostCert, err := ca.SignHost(caSigner, hostKey.PublicKey(), "runner-1", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	hostSigner, err := ssh.NewCertSigner(hostCert, hostKey)
	if err != nil {
		t.Fatal(err)
	}
	srv := sshsrv.NewServer(caSigner.PublicKey(), hostSigner, map[string]sshsrv.Handler{
		"echo-args": func(ctx context.Context, s sshsrv.Session) error {
			_, err := io.WriteString(s.Stdout(), strings.Join(s.Args(), " "))
			return err
		},
	})
	return srv, caSigner
}

func TestSSHOverTailcat(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	dir := t.TempDir()

	srv, caSigner := sshServer(t)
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
		_, priv, _ := ed25519.GenerateKey(rand.Reader)
		s, _ := ssh.NewSignerFromKey(priv)
		cert, err := ca.SignClient(caSigner, s.PublicKey(), "test", time.Now())
		if err != nil {
			t.Fatal(err)
		}
		cs, err := ssh.NewCertSigner(cert, s)
		if err != nil {
			t.Fatal(err)
		}
		return cs
	}()
	checker := &ssh.CertChecker{IsHostAuthority: func(a ssh.PublicKey, _ string) bool {
		return bytes.Equal(a.Marshal(), caSigner.PublicKey().Marshal())
	}}
	cc, chans, reqs, err := ssh.NewClientConn(conn, "runner-1:22", &ssh.ClientConfig{
		User:            "client",
		Auth:            []ssh.AuthMethod{ssh.PublicKeys(sshKey)},
		HostKeyCallback: checker.CheckHostKey,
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
