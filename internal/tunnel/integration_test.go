// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

//go:build integration

// These tests run real tailcat servers and reach Tailscale's public DERP
// relays, so they need the internet.
package tunnel

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"math/rand"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"tailscale.com/types/key"

	"allmyram.org/internal/transport"
)

func init() {
	childModes["echo-server"] = echoServerMain
	childModes["echo-client"] = echoClientMain
}

// echoConn echoes every byte back and half-closes when the sender does, as
// sshd would not but a byte-exact copy test needs.
func echoConn(c net.Conn) {
	defer c.Close()
	io.Copy(c, c)
	if cw, ok := c.(interface{ CloseWrite() error }); ok {
		cw.CloseWrite()
	}
}

// echoServerMain is `echo-server KEYFILE CLIENTPUB ADDRFILE`: a tailcat server
// whose SSH port echoes. Restarting it with the same key file keeps its
// address.
func echoServerMain(args []string) int {
	var pub key.NodePublic
	if err := pub.UnmarshalText([]byte(args[1])); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	l, err := transport.Listen(context.Background(), args[0], []key.NodePublic{pub}, map[uint16]func(net.Conn){transport.SSHPort: echoConn})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	os.WriteFile(args[2], []byte(l.Addr), 0o600)
	select {}
}

// echoClientMain is `echo-client CONFIG NAME SECONDS`, a client process: it
// dials the member and sends a line a second for SECONDS, printing "ok RTT"
// for each echo and "dialed RTT" first. A line unanswered for 5 s prints
// "no answer" and fails.
func echoClientMain(args []string) int {
	var secs int
	fmt.Sscan(args[2], &secs)
	t0 := time.Now()
	c, err := Dial(context.Background(), args[0], args[1], nil)
	if err != nil {
		fmt.Println("dial failed:", err)
		return 1
	}
	defer c.Close()
	fmt.Println("dialed", time.Since(t0).Round(time.Millisecond))
	r := bufio.NewReader(c)
	for i := 0; i < secs; i++ {
		t := time.Now()
		c.SetDeadline(t.Add(5 * time.Second))
		fmt.Fprintf(c, "line %d\n", i)
		if _, err := r.ReadString('\n'); err != nil {
			fmt.Println("no answer:", err)
			return 1
		}
		fmt.Println("ok", time.Since(t).Round(time.Millisecond))
		time.Sleep(time.Second)
	}
	return 0
}

// startEchoServer runs a tailcat echo server in its own process, admitting the
// client key of cfg, and returns a function that restarts it (same key file,
// same address) and its address.
func startEchoServer(t *testing.T, dir string, cfg string) (addr string, restart func()) {
	t.Helper()
	s, err := Load(cfg)
	if err != nil {
		t.Fatal(err)
	}
	pub, err := transport.LoadClientPublicKey(s.KeyPath)
	if err != nil {
		t.Fatal(err)
	}
	keyFile, addrFile := filepath.Join(dir, "server.key"), filepath.Join(dir, "server.addr")
	var cmd *exec.Cmd
	start := func() {
		os.Remove(addrFile)
		cmd = exec.Command(os.Args[0], "echo-server", keyFile, pub.String(), addrFile)
		cmd.Stderr = os.Stderr // why a server that never gives its address failed
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		started := cmd
		t.Cleanup(func() { started.Process.Kill(); started.Wait() }) // before it is known to be ready
		waitFor(t, "the echo server's address", func() bool { b, _ := os.ReadFile(addrFile); return len(b) > 0 })
	}
	start()
	b, _ := os.ReadFile(addrFile)
	return string(b), func() {
		cmd.Process.Kill()
		cmd.Wait()
		start()
	}
}

// echoConfig makes a client config with a key, an echo server and one member,
// "smaug", that is the server.
func echoConfig(t *testing.T) (cfg string, restart func()) {
	home := shortHome(t)
	dir := filepath.Join(home, "c")
	cfg = writeConfig(t, dir, "tc.json", map[string]string{"smaug": "placeholder"})
	addr, restart := startEchoServer(t, home, cfg)
	writeConfig(t, dir, "tc.json", map[string]string{"smaug": addr})
	killHolders(t, cfg)
	return cfg, restart
}

// exchangeBytes sends n pseudo-random bytes down c, half-closes, and checks
// that the echo is the same bytes.
func exchangeBytes(c net.Conn, n int64, seed int64) error {
	sent, recv := sha256.New(), sha256.New()
	werr := make(chan error, 1)
	go func() {
		r := rand.New(rand.NewSource(seed))
		buf := make([]byte, 32<<10)
		for left := n; left > 0; {
			b := buf
			if int64(len(b)) > left {
				b = b[:left]
			}
			r.Read(b)
			sent.Write(b)
			if _, err := c.Write(b); err != nil {
				werr <- err
				return
			}
			left -= int64(len(b))
		}
		werr <- c.(interface{ CloseWrite() error }).CloseWrite()
	}()
	got, err := io.Copy(recv, c)
	if e := <-werr; e != nil {
		return e
	}
	if err != nil {
		return err
	}
	if got != n || !bytes.Equal(sent.Sum(nil), recv.Sum(nil)) {
		return fmt.Errorf("echo of %d bytes came back as %d bytes, or differently", n, got)
	}
	return nil
}

// Experiment 38's case b through the tunnel: two client processes with one
// key to one server. Without the tunnel the earlier one stalls.
func TestTwoClientProcessesOneKeyOneServerBothKeepWorking(t *testing.T) {
	cfg, _ := echoConfig(t)
	type result struct {
		out string
		err error
	}
	results := make(chan result, 2)
	start := func(secs string) {
		cmd := exec.Command(os.Args[0], "echo-client", cfg, "smaug", secs)
		out, err := cmd.CombinedOutput()
		results <- result{string(out), err}
	}
	go start("20")
	time.Sleep(10 * time.Second) // the first has traffic flowing
	go start("12")
	for i := 0; i < 2; i++ {
		r := <-results
		if r.err != nil || strings.Contains(r.out, "no answer") || strings.Contains(r.out, "dial failed") {
			t.Errorf("a client process failed: %v\n%s", r.err, r.out)
		}
		if got := strings.Count(r.out, "ok "); got < 11 {
			t.Errorf("a client process got %d echoes:\n%s", got, r.out)
		}
	}
}

func TestConcurrentConnectionsToOneRunnerAllComplete(t *testing.T) {
	cfg, _ := echoConfig(t)
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, err := Dial(context.Background(), cfg, "smaug", nil)
			if err != nil {
				errs <- err
				return
			}
			defer c.Close()
			if err := exchangeBytes(c, 8<<20, int64(i)); err != nil {
				errs <- fmt.Errorf("connection %d: %w", i, err)
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}

// A Client whose server has restarted answers nothing for minutes, where a
// new Client connects at once; the holder replaces it after a failed dial and
// the connection that found it dead succeeds.
func TestDialAfterTheRunnerRestartedSucceeds(t *testing.T) {
	t.Setenv("TUNNEL_TEST_DIAL_TIMEOUT", "4s")
	cfg, restart := echoConfig(t)
	c, err := Dial(context.Background(), cfg, "smaug", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := exchangeBytes(c, 1<<10, 1); err != nil {
		t.Fatalf("before the restart: %v", err)
	}
	c.Close()
	restart()
	start := time.Now()
	c, err = Dial(context.Background(), cfg, "smaug", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err := exchangeBytes(c, 1<<10, 2); err != nil {
		t.Fatalf("after the restart (%v): %v", time.Since(start).Round(time.Second), err)
	}
	t.Logf("first connection after the restart took %v", time.Since(start).Round(time.Millisecond))
}

// The runner restarts (or the laptop sleeps) while an attach stream is open
// on the Client. The next command's dial fails on the dead Client; the old
// stream has heard nothing for deadSilence, so the holder closes the Client
// and its stream at once, and the command connects on its second attempt
// rather than failing until the old stream's keepalive gives up. The echo
// stream has no SSH keepalive, so deadSilence is shortened to less than the
// dial timeout: the old stream is silent from the restart on.
func TestDialWithAStreamOpenAcrossARunnerRestartSucceeds(t *testing.T) {
	t.Setenv("TUNNEL_TEST_DIAL_TIMEOUT", "4s")
	t.Setenv("TUNNEL_TEST_DEAD_SILENCE", "2s")
	cfg, restart := echoConfig(t)
	old, err := Dial(context.Background(), cfg, "smaug", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	r := bufio.NewReader(old)
	fmt.Fprint(old, "before\n")
	old.SetReadDeadline(time.Now().Add(10 * time.Second))
	if _, err := r.ReadString('\n'); err != nil {
		t.Fatalf("before the restart: %v", err)
	}
	old.SetReadDeadline(time.Time{})
	oldEnded := make(chan error, 1)
	go func() {
		_, err := r.ReadString('\n')
		oldEnded <- err
	}()

	restart()
	start := time.Now()
	c, err := Dial(context.Background(), cfg, "smaug", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err := exchangeBytes(c, 1<<10, 2); err != nil {
		t.Fatalf("after the restart, with the old stream open (%v): %v", time.Since(start).Round(time.Second), err)
	}
	t.Logf("first connection after the restart took %v", time.Since(start).Round(time.Millisecond))
	select {
	case err := <-oldEnded:
		if err == nil {
			t.Error("the old stream read a line from a server that restarted")
		}
	case <-time.After(5 * time.Second):
		t.Error("the old stream on the closed Client is still open")
	}
	s, _ := Load(cfg)
	log, _ := os.ReadFile(s.LogPath())
	if !strings.Contains(string(log), "closed the client and its streams") {
		t.Errorf("the log does not show the dead Client closed:\n%s", log)
	}
}

func TestHolderClosesItsClientAndExitsWhenIdle(t *testing.T) {
	t.Setenv("TUNNEL_TEST_CLIENT_IDLE", "1s")
	t.Setenv("TUNNEL_TEST_MIN_LIFE", "500ms")
	cfg, _ := echoConfig(t)
	c, err := Dial(context.Background(), cfg, "smaug", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := exchangeBytes(c, 1<<10, 1); err != nil {
		t.Fatal(err)
	}
	c.Close()
	waitFor(t, "the holder to exit", func() bool { return len(tunnelProcesses(t, cfg)) == 0 })
	s, _ := Load(cfg)
	log, _ := os.ReadFile(s.LogPath())
	if !strings.Contains(string(log), "idle, closing client") {
		t.Errorf("the log does not show the idle close:\n%s", log)
	}
}

// A follow stream to the sink sends nothing for long stretches. The holder
// counts the open stream, not traffic, so it keeps the Client however long
// the stream is quiet, and lets it go only after the stream closes.
func TestHolderKeepsAQuietStreamOpenToASink(t *testing.T) {
	t.Setenv("TUNNEL_TEST_CLIENT_IDLE", "1s")
	t.Setenv("TUNNEL_TEST_MIN_LIFE", "500ms")
	home := shortHome(t)
	dir := filepath.Join(home, "c")
	sinks := func(addr string) map[string]string { return map[string]string{"collector": addr} }
	cfg := writeConfigWithSinks(t, dir, "tc.json", nil, sinks("placeholder"))
	addr, _ := startEchoServer(t, home, cfg)
	writeConfigWithSinks(t, dir, "tc.json", nil, sinks(addr))
	killHolders(t, cfg)

	c, err := Dial(context.Background(), cfg, "collector", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	r := bufio.NewReader(c)
	echo := func(line string) {
		t.Helper()
		c.SetDeadline(time.Now().Add(10 * time.Second))
		if _, err := fmt.Fprint(c, line); err != nil {
			t.Fatalf("sending %q: %v", line, err)
		}
		got, err := r.ReadString('\n')
		if err != nil || got != line {
			t.Fatalf("echo of %q came back as %q, %v", line, got, err)
		}
	}
	echo("before the quiet\n")
	time.Sleep(5 * time.Second) // five times the Client's idle limit
	echo("after the quiet\n")

	s, err := Load(cfg)
	if err != nil {
		t.Fatal(err)
	}
	log, err := os.ReadFile(s.LogPath())
	if err != nil {
		t.Fatalf("the holder log: %v", err)
	}
	if strings.Contains(string(log), "idle, closing client") {
		t.Errorf("the holder closed its Client while the stream was open:\n%s", log)
	}
	c.Close()
	waitFor(t, "the holder to exit", func() bool { return len(tunnelProcesses(t, cfg)) == 0 })
}

// holderRSS is the holder's resident memory in MiB, from ps.
func holderRSS(t *testing.T, cfg string) float64 {
	t.Helper()
	pid := holderPid(t, cfg)
	out, err := exec.Command("ps", "-o", "rss=", "-p", fmt.Sprint(pid)).Output()
	if err != nil {
		t.Fatal(err)
	}
	var kib float64
	fmt.Sscan(string(out), &kib)
	return kib / 1024
}

// TestHolderMemory reports (it asserts nothing) the holder's memory with no
// Client, one, three, and during a large transfer; run it with -v.
func TestHolderMemory(t *testing.T) {
	t.Setenv("TUNNEL_TEST_CLIENT_IDLE", "2s")
	t.Setenv("TUNNEL_TEST_MIN_LIFE", "5m")
	home := shortHome(t)
	dir := filepath.Join(home, "c")
	cfg := writeConfig(t, dir, "tc.json", map[string]string{"a": "x"})
	// Three servers, each a process with its own address.
	var addrs [3]string
	pub, _ := transport.LoadClientPublicKey(filepath.Join(dir, "tc.json"))
	for i := range addrs {
		keyFile, addrFile := filepath.Join(home, fmt.Sprintf("s%d.key", i)), filepath.Join(home, fmt.Sprintf("s%d.addr", i))
		cmd := exec.Command(os.Args[0], "echo-server", keyFile, pub.String(), addrFile)
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
		waitFor(t, "an echo server", func() bool { b, _ := os.ReadFile(addrFile); return len(b) > 0 })
		b, _ := os.ReadFile(addrFile)
		addrs[i] = string(b)
	}
	writeConfig(t, dir, "tc.json", map[string]string{"a": addrs[0], "b": addrs[1], "c": addrs[2]})
	killHolders(t, cfg)

	use := func(name string) net.Conn {
		c, err := Dial(context.Background(), cfg, name, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := exchangeBytes(c, 1<<10, 1); err != nil {
			t.Fatal(err)
		}
		return c
	}
	use("a").Close()
	t.Logf("holder RSS with one Client: %.1f MiB", holderRSS(t, cfg))
	use("b").Close()
	use("c").Close()
	t.Logf("holder RSS with three Clients: %.1f MiB", holderRSS(t, cfg))
	time.Sleep(5 * time.Second) // each Client idles out after 2 s
	t.Logf("holder RSS with no Client: %.1f MiB", holderRSS(t, cfg))

	c, err := Dial(context.Background(), cfg, "a", nil)
	if err != nil {
		t.Fatal(err)
	}
	var peak float64
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-time.After(200 * time.Millisecond):
				if r := holderRSS(t, cfg); r > peak {
					peak = r
				}
			case <-stop:
				return
			}
		}
	}()
	start := time.Now()
	err = exchangeBytes(c, 512<<20, 9)
	close(stop)
	<-done
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("512 MiB each way through the holder took %v; peak holder RSS %.1f MiB", time.Since(start).Round(time.Millisecond), peak)
}
