// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

// Command tailcat_shared checks what the client tunnel design (kata x7b8)
// assumes about one tailcat.Client: that it serves many concurrent local
// connections to one server and to two servers at once through
// tailcat.ProxyConns, with half-close, large transfers in both directions and
// one side dying, and how it behaves when a server goes away and comes back.
//
// Everything is in one process on this machine: two tailcat servers (fresh
// keys in a temp dir) that echo, one client key, one tailcat.Client per
// server, and a Unix socket per server in front of each Client that does what
// the holder does: DialTCPPort, then ProxyConns. It reaches Tailscale's DERP
// relays for the first address, so it needs the internet. Set
// TS_DEBUG_ALWAYS_USE_DERP=1 to force relayed paths.
//
//	go run ./spike/tailcat_shared [-mib 64] [-big 512] [-streams 8]
package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"math/rand"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tailscale/tailcat"
	"tailscale.com/types/key"

	"allmyram.org/internal/transport"
)

const port = transport.SSHPort

type server struct {
	name    string
	keyFile string
	proc    *exec.Cmd
	client  *tailcat.Client
	addr    tailcat.Addr
}

// echo reads until EOF writing every byte back, then half-closes: so a
// client that sends everything and CloseWrites still reads the whole echo.
func (s *server) echo(c net.Conn) { echoUntil(c, 0) }

// dyingPort is a port whose echo closes its stream abruptly after 4 MiB.
const dyingPort = port + 1

func echoUntil(c net.Conn, dieAfter int64) {
	defer c.Close()
	var n int64
	buf := make([]byte, 32<<10)
	for {
		m, err := c.Read(buf)
		if m > 0 {
			if _, werr := c.Write(buf[:m]); werr != nil {
				return
			}
			n += int64(m)
			if dieAfter > 0 && n >= dieAfter {
				return // closes with data unread: an abrupt end
			}
		}
		if err != nil {
			if cw, ok := c.(interface{ CloseWrite() error }); ok {
				cw.CloseWrite()
			}
			return
		}
	}
}

// start runs the server as a child process of this one, so that stopping and
// starting it is a real process restart: same key file, so the same address.
func (s *server) start(allowed key.NodePublic) {
	addrFile := s.keyFile + ".addr"
	os.Remove(addrFile)
	cmd := exec.Command(os.Args[0], "-serve", s.keyFile, "-allow", allowed.String(), "-addrfile", addrFile)
	cmd.Stdout, cmd.Stderr = io.Discard, io.Discard
	if err := cmd.Start(); err != nil {
		log.Fatal(err)
	}
	s.proc = cmd
	for i := 0; i < 600; i++ {
		if b, err := os.ReadFile(addrFile); err == nil && len(b) > 0 {
			s.addr = tailcat.Addr(b)
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	log.Fatal("server did not start")
}

func (s *server) stop() {
	s.proc.Process.Kill()
	s.proc.Wait()
}

// runServer is the child: listen on port, echo, until killed.
func runServer(keyFile, allow, addrFile string) {
	var pub key.NodePublic
	if err := pub.UnmarshalText([]byte(allow)); err != nil {
		log.Fatal(err)
	}
	s := &server{}
	l, err := transport.Listen(context.Background(), keyFile, []key.NodePublic{pub}, map[uint16]func(net.Conn){port: s.echo, dyingPort: func(c net.Conn) { echoUntil(c, 4<<20) }})
	if err != nil {
		log.Fatal(err)
	}
	os.WriteFile(addrFile, []byte(l.Addr), 0o600)
	select {}
}

// holder is the holder's loop for one server: one Client, one Unix socket.
type holder struct {
	port   uint16
	client *tailcat.Client
	sock   string
	ln     net.Listener
	dials  atomic.Int64
	fails  atomic.Int64
}

func newHolder(c *tailcat.Client, port uint16, sock string) *holder {
	ln, err := net.Listen("unix", sock)
	if err != nil {
		log.Fatal(err)
	}
	h := &holder{port: port, client: c, sock: sock, ln: ln}
	go func() {
		for {
			lc, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
				defer cancel()
				h.dials.Add(1)
				up, err := h.client.DialTCPPort(ctx, h.port)
				if err != nil {
					h.fails.Add(1)
					lc.Close()
					return
				}
				tailcat.ProxyConns(lc, up)
			}()
		}
	}()
	return h
}

// exchange sends n bytes of deterministic data over a local connection to a
// holder socket, half-closes, and reads the echo to EOF; it returns whether
// the echo matched and how long it took.
func exchange(sock string, n int64, seed int64) (ok bool, d time.Duration, err error) {
	t0 := time.Now()
	c, err := net.Dial("unix", sock)
	if err != nil {
		return false, 0, err
	}
	defer c.Close()
	sent := sha256.New()
	recv := sha256.New()
	werr := make(chan error, 1)
	go func() {
		r := rand.New(rand.NewSource(seed))
		buf := make([]byte, 64<<10)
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
		werr <- c.(*net.UnixConn).CloseWrite()
	}()
	got, rerr := io.Copy(recv, c)
	if e := <-werr; e != nil {
		return false, time.Since(t0), fmt.Errorf("write: %w", e)
	}
	if rerr != nil {
		return false, time.Since(t0), rerr
	}
	return got == n && string(sent.Sum(nil)) == string(recv.Sum(nil)), time.Since(t0), nil
}

func main() {
	mib := flag.Int64("mib", 64, "MiB per concurrent stream")
	big := flag.Int64("big", 512, "MiB for the one large transfer")
	streams := flag.Int("streams", 8, "concurrent local connections per server")
	skip5 := flag.Bool("skip-restart", false, "skip case 5 (a server restarts), which takes minutes")
	serve := flag.String("serve", "", "(internal) run as a server with this key file")
	allow := flag.String("allow", "", "(internal) client public key a -serve server admits")
	addrFile := flag.String("addrfile", "", "(internal) where a -serve server writes its address")
	flag.Parse()
	if *serve != "" {
		runServer(*serve, *allow, *addrFile)
	}
	log.SetFlags(log.Ltime | log.Lmicroseconds)

	dir, err := os.MkdirTemp("", "tcshared")
	if err != nil {
		log.Fatal(err)
	}
	defer os.RemoveAll(dir)
	clientKeyFile := filepath.Join(dir, "client.key")
	pub, err := transport.ClientPublicKey(clientKeyFile)
	if err != nil {
		log.Fatal(err)
	}
	priv, err := readClientKey(clientKeyFile)
	if err != nil {
		log.Fatal(err)
	}
	srvs := []*server{{name: "A", keyFile: filepath.Join(dir, "a.key")}, {name: "B", keyFile: filepath.Join(dir, "b.key")}}
	var hs []*holder
	for i, s := range srvs {
		s.start(pub)
		s.client = newClient(s.addr, priv)
		hs = append(hs, newHolder(s.client, port, filepath.Join(dir, fmt.Sprintf("%d.sock", i))))
	}
	dying := newHolder(srvs[1].client, dyingPort, filepath.Join(dir, "dying.sock"))
	if os.Getenv("TS_DEBUG_ALWAYS_USE_DERP") != "" {
		log.Printf("TS_DEBUG_ALWAYS_USE_DERP set: relayed")
	}

	// 1. First stream per server, alone: connect cost.
	for i, h := range hs {
		ok, d, err := exchange(h.sock, 1<<10, int64(i))
		log.Printf("1. first 1 KiB echo via %s: ok=%v err=%v %v", srvs[i].name, ok, err, d.Round(time.Millisecond))
	}

	// 2. Many concurrent connections to both servers, each half-closing.
	var wg sync.WaitGroup
	var bad atomic.Int64
	t0 := time.Now()
	for i, h := range hs {
		for j := 0; j < *streams; j++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				ok, _, err := exchange(h.sock, *mib<<20, int64(100*i+j))
				if !ok || err != nil {
					bad.Add(1)
					log.Printf("2. server %s stream %d: ok=%v err=%v", srvs[i].name, j, ok, err)
				}
			}()
		}
	}
	wg.Wait()
	total := int64(2**streams) * *mib
	log.Printf("2. %d concurrent connections (%d per server), %d MiB each way each: bad=%d, %v, %.1f MiB/s echoed per direction",
		2**streams, *streams, *mib, bad.Load(), time.Since(t0).Round(time.Millisecond), float64(total)/time.Since(t0).Seconds())

	// 3. One large transfer to A while small ones run on B.
	var smallBad atomic.Int64
	stop := make(chan struct{})
	var smallN atomic.Int64
	var swg sync.WaitGroup
	swg.Add(1)
	go func() {
		defer swg.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			ok, _, err := exchange(hs[1].sock, 1<<10, 7)
			smallN.Add(1)
			if !ok || err != nil {
				smallBad.Add(1)
			}
		}
	}()
	ok, d, err := exchange(hs[0].sock, *big<<20, 999)
	close(stop)
	swg.Wait()
	log.Printf("3. %d MiB each way to A: ok=%v err=%v %v (%.1f MiB/s per direction); meanwhile %d small echoes to B, %d bad",
		*big, ok, err, d.Round(time.Millisecond), float64(*big)/d.Seconds(), smallN.Load(), smallBad.Load())

	// 4. One side dying.
	g0 := runtime.NumGoroutine()
	// 4a. The local client vanishes mid-transfer (closes without reading).
	{
		c, _ := net.Dial("unix", hs[0].sock)
		go func() {
			buf := make([]byte, 64<<10)
			for {
				if _, err := c.Write(buf); err != nil {
					return
				}
			}
		}()
		time.Sleep(500 * time.Millisecond)
		c.Close()
	}
	// 4b. The server side dies mid-stream, while another stream to the same server lives.
	liveOK := make(chan bool, 1)
	go func() { ok, _, _ := exchange(hs[1].sock, 2<<10, 5); liveOK <- ok }() // below dieAfter: lives
	ok, d, err = exchange(dying.sock, 64<<20, 6)
	log.Printf("4b. server closes after 4 MiB: local client's echo complete=%v err=%v after %v; concurrent small stream ok=%v", ok, err, d.Round(time.Millisecond), <-liveOK)
	time.Sleep(7 * time.Second) // ProxyConns drains for up to 5 s
	log.Printf("4. goroutines before %d, after %d (a leak shows as growth)", g0, runtime.NumGoroutine())

	if *skip5 {
		for _, s := range srvs {
			s.stop()
		}
		return
	}
	// 5. A server process dies and comes back (same key file, same address).
	// 5a. Nothing open: does the same Client dial the new process, and when?
	srvs[0].stop()
	time.Sleep(time.Second)
	ok, d, err = exchange(hs[0].sock, 1<<10, 1)
	log.Printf("5a. server A dead: echo ok=%v err=%v after %v (a dial that times out ends the local connection)", ok, err, d.Round(time.Millisecond))
	srvs[0].start(pub)
	started := time.Now()
	for i := 1; i <= 3; i++ {
		ok, d, err = exchange(hs[0].sock, 1<<10, 1)
		log.Printf("5a. server A back (+%v), the old Client, attempt %d: ok=%v err=%v after %v", time.Since(started).Round(time.Second), i, ok, err, d.Round(time.Millisecond))
		if ok {
			break
		}
	}
	// 5b. Replace the Client: close the old, make a new one with the same key.
	if !ok {
		hs[0].client.Close()
		hs[0].client = newClient(srvs[0].addr, priv)
		ok, d, err = exchange(hs[0].sock, 1<<10, 1)
		log.Printf("5b. a new Client for A after closing the old: ok=%v err=%v after %v", ok, err, d.Round(time.Millisecond))
	}
	// 5c. A stream open across a restart of the other server (B): what the
	// stream sees, and whether B's Client recovers by itself.
	c, _ := net.Dial("unix", hs[1].sock)
	c.Write([]byte("hello\n"))
	buf := make([]byte, 6)
	c.SetReadDeadline(time.Now().Add(20 * time.Second))
	if _, err := io.ReadFull(c, buf); err != nil || string(buf) != "hello\n" {
		log.Printf("5c. PRECONDITION NOT MET: no echo before the restart: %v", err)
	}
	srvs[1].stop()
	srvs[1].start(pub)
	c.SetReadDeadline(time.Now().Add(60 * time.Second))
	c.Write([]byte("again\n"))
	t2 := time.Now()
	_, err = io.ReadFull(c, buf)
	log.Printf("5c. open stream across B's restart: err=%v after %v", err, time.Since(t2).Round(time.Millisecond))
	c.Close()
	okA, dA, errA := exchange(hs[0].sock, 1<<20, 3)
	log.Printf("5c. server A meanwhile (replaced Client): ok=%v err=%v %v", okA, errA, dA.Round(time.Millisecond))
	started = time.Now()
	for i := 1; i <= 4; i++ {
		ok, d, err = exchange(hs[1].sock, 1<<10, 1)
		log.Printf("5c. server B (+%v), old Client, attempt %d: ok=%v err=%v after %v", time.Since(started).Round(time.Second), i, ok, err, d.Round(time.Millisecond))
		if ok {
			break
		}
	}
	for _, h := range hs {
		h.ln.Close()
		h.client.Close()
	}
	for _, s := range srvs {
		s.stop()
	}
}

// readClientKey reads the node key transport.ClientPublicKey made in path.
func readClientKey(path string) (key.NodePrivate, error) {
	var f struct{ Private key.NodePrivate }
	b, err := os.ReadFile(path)
	if err != nil {
		return f.Private, err
	}
	err = json.Unmarshal(b, &f)
	return f.Private, err
}

// newClient is one tailcat.Client for the server at addr, with the shared key.
func newClient(addr tailcat.Addr, k key.NodePrivate) *tailcat.Client {
	c := tailcat.NewClient(addr)
	c.Key = k
	c.Logf = func(string, ...any) {}
	return c
}
