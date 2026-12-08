// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

// Command tailcat_samekey is a throwaway spike for kata x7b8 (see
// docs/experiments/38-two-clients-one-tailcat-key.md). It uses the tailcat
// module directly, with fresh keys and no allmyram code, to see what happens
// when several clients share one tailcat node key.
//
//	tailcat_samekey genkey FILE            create a client key file, print its public key
//	tailcat_samekey serve -allow PUB[,PUB] [-port 7000] [-addrfile F]
//	                                       serve, echo lines, print the address (a secret
//	                                       for this throwaway server only) to -addrfile
//	tailcat_samekey dial -key FILE -addr ADDR [-streams N] [-port 7000] [-secs 60] [-tag T]
//	                                       one tailcat Client, N streams, a line a second
package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/tailscale/tailcat"
	"tailscale.com/types/key"
)

func ts() string { return time.Now().Format("15:04:05.000") }

func say(format string, args ...any) {
	fmt.Printf("%s %s\n", ts(), fmt.Sprintf(format, args...))
}

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: tailcat_samekey genkey|serve|dial ... (see the package comment)")
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "genkey":
		err = genkey(os.Args[2:])
	case "serve":
		err = serve(os.Args[2:])
	case "dial":
		err = dial(os.Args[2:])
	default:
		err = fmt.Errorf("unknown command %q", os.Args[1])
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func readKey(path string) (key.NodePrivate, error) {
	var k key.NodePrivate
	b, err := os.ReadFile(path)
	if err != nil {
		return k, err
	}
	err = k.UnmarshalText([]byte(strings.TrimSpace(string(b))))
	return k, err
}

func genkey(args []string) error {
	if len(args) != 1 {
		return fmt.Errorf("genkey FILE")
	}
	k := key.NewNode()
	t, _ := k.MarshalText()
	if err := os.WriteFile(args[0], append(t, '\n'), 0o600); err != nil {
		return err
	}
	pt, _ := k.Public().MarshalText()
	fmt.Println(string(pt))
	return nil
}

func serve(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	allow := fs.String("allow", "", "comma separated client public keys")
	port := fs.Uint("port", 7000, "port to echo on")
	addrFile := fs.String("addrfile", "addr.txt", "where to write the address (0600)")
	fs.Parse(args)
	var allowed []key.NodePublic
	for _, s := range strings.Split(*allow, ",") {
		var p key.NodePublic
		if err := p.UnmarshalText([]byte(s)); err != nil {
			return fmt.Errorf("-allow %q: %w", s, err)
		}
		allowed = append(allowed, p)
	}
	if len(allowed) == 0 {
		return fmt.Errorf("-allow is required (an empty list admits everyone)")
	}
	var mu sync.Mutex
	nstreams := 0
	srv := &tailcat.Server{
		Key:            key.NewNode(),
		PresharedKey:   tailcat.NewPresharedKey(),
		AllowedClients: allowed,
		Logf:           func(f string, a ...any) { say("tailcat: "+f, a...) },
		OnTCP: func(p uint16) func(net.Conn) {
			if p != uint16(*port) {
				return nil
			}
			return func(c net.Conn) {
				mu.Lock()
				nstreams++
				id := nstreams
				mu.Unlock()
				say("STREAM %d accepted from %v", id, c.RemoteAddr())
				defer say("STREAM %d closed", id)
				defer c.Close()
				// Echo line by line, so each echo is one write.
				r := bufio.NewReader(c)
				for {
					line, err := r.ReadString('\n')
					if err != nil {
						if err != io.EOF {
							say("STREAM %d read: %v", id, err)
						}
						return
					}
					if _, err := c.Write([]byte(line)); err != nil {
						say("STREAM %d write: %v", id, err)
						return
					}
				}
			}
		},
	}
	if err := srv.Start(); err != nil {
		return err
	}
	if err := os.WriteFile(*addrFile, []byte(srv.TailcatAddr()), 0o600); err != nil {
		return err
	}
	say("serving; address in %s", *addrFile)
	// Peer paths: which client keys the server sees, and whether direct or relayed.
	for range time.Tick(5 * time.Second) {
		st := srv.Status()
		for _, p := range st.Peer {
			say("PEER %s curaddr=%q relay=%q rx=%d tx=%d active=%v lastwrite=%s lasthandshake=%s",
				p.PublicKey.ShortString(), p.CurAddr, p.Relay, p.RxBytes, p.TxBytes, p.Active,
				age(p.LastWrite), age(p.LastHandshake))
		}
	}
	return nil
}

func age(t time.Time) string {
	if t.IsZero() {
		return "never"
	}
	return time.Since(t).Round(100*time.Millisecond).String() + " ago"
}

func dial(args []string) error {
	fs := flag.NewFlagSet("dial", flag.ExitOnError)
	keyFile := fs.String("key", "", "client key file")
	addrArg := fs.String("addr", "", "tailcat address, or @FILE to read it")
	port := fs.Uint("port", 7000, "server port")
	streams := fs.Int("streams", 1, "streams to open from this one tailcat Client")
	secs := fs.Int("secs", 60, "seconds to run")
	tag := fs.String("tag", "c", "label in output")
	fs.Parse(args)
	k, err := readKey(*keyFile)
	if err != nil {
		return err
	}
	addr := *addrArg
	if strings.HasPrefix(addr, "@") {
		b, err := os.ReadFile(addr[1:])
		if err != nil {
			return err
		}
		addr = strings.TrimSpace(string(b))
	}
	c := tailcat.NewClient(tailcat.Addr(addr))
	c.Key = k
	c.Logf = func(f string, a ...any) {
		msg := fmt.Sprintf(f, a...)
		// Short key and path lines only; the address is a secret of the throwaway server.
		if strings.Contains(msg, "derp") || strings.Contains(msg, "direct") || strings.Contains(msg, "peer") || strings.Contains(msg, "handshake") {
			say("%s tailcat: %s", *tag, strings.ReplaceAll(msg, addr, "<addr>"))
		}
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(*secs)*time.Second)
	defer cancel()
	start := time.Now()
	say("%s dialing, node key %s", *tag, c.PublicKey().ShortString())
	var wg sync.WaitGroup
	for i := 1; i <= *streams; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			name := fmt.Sprintf("%s/s%d", *tag, i)
			dctx, dcancel := context.WithTimeout(ctx, 120*time.Second)
			conn, err := c.DialTCPPort(dctx, uint16(*port))
			dcancel()
			if err != nil {
				say("%s DIAL FAILED after %v: %v", name, time.Since(start).Round(time.Millisecond), err)
				return
			}
			defer conn.Close()
			say("%s connected after %v", name, time.Since(start).Round(time.Millisecond))
			r := bufio.NewReader(conn)
			nonce := make([]byte, 3)
			rand.Read(nonce)
			for n := 1; ctx.Err() == nil; n++ {
				line := fmt.Sprintf("%s-%x-%d\n", name, nonce, n)
				t0 := time.Now()
				conn.SetDeadline(t0.Add(20 * time.Second))
				if _, err := conn.Write([]byte(line)); err != nil {
					say("%s write %d: %v", name, n, err)
					return
				}
				got, err := r.ReadString('\n')
				if err != nil {
					say("%s echo %d: NO ANSWER after %v: %v", name, n, time.Since(t0).Round(time.Millisecond), err)
					return
				}
				if got != line {
					say("%s echo %d: WRONG %q", name, n, got)
				}
				say("%s echo %d rtt=%v", name, n, time.Since(t0).Round(time.Millisecond))
				select {
				case <-ctx.Done():
				case <-time.After(time.Second):
				}
			}
		}(i)
	}
	wg.Wait()
	say("%s done", *tag)
	return nil
}
