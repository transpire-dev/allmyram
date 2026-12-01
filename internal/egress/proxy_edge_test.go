// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package egress

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"testing"
	"time"
)

func TestTargetParsing(t *testing.T) {
	cases := []struct {
		name, head string
		host       string
		port       int
		wantErr    bool
	}{
		{"connect host:port", "CONNECT example.test:443 HTTP/1.1\r\nHost: example.test:443\r\n\r\n", "example.test", 443, false},
		{"connect ipv6", "CONNECT [2001:db8::1]:8443 HTTP/1.1\r\nHost: x\r\n\r\n", "2001:db8::1", 8443, false},
		{"connect without port", "CONNECT example.test HTTP/1.1\r\nHost: example.test\r\n\r\n", "", 0, true},
		{"connect port zero", "CONNECT example.test:0 HTTP/1.1\r\nHost: x\r\n\r\n", "", 0, true},
		{"connect port too large", "CONNECT example.test:65536 HTTP/1.1\r\nHost: x\r\n\r\n", "", 0, true},
		{"connect empty host", "CONNECT :443 HTTP/1.1\r\nHost: x\r\n\r\n", "", 0, true},
		{"absolute default port", "GET http://example.test/x HTTP/1.1\r\nHost: example.test\r\n\r\n", "example.test", 80, false},
		{"absolute explicit port", "GET http://example.test:8080/x HTTP/1.1\r\nHost: example.test\r\n\r\n", "example.test", 8080, false},
		{"absolute ipv6 default port", "GET http://[2001:db8::1]/x HTTP/1.1\r\nHost: x\r\n\r\n", "2001:db8::1", 80, false},
		{"absolute ipv6 explicit port", "GET http://[2001:db8::1]:81/x HTTP/1.1\r\nHost: x\r\n\r\n", "2001:db8::1", 81, false},
		{"absolute bad port", "GET http://example.test:99999/x HTTP/1.1\r\nHost: x\r\n\r\n", "", 0, true},
		{"https scheme", "GET https://example.test/x HTTP/1.1\r\nHost: x\r\n\r\n", "", 0, true},
		{"origin form", "GET /x HTTP/1.1\r\nHost: example.test\r\n\r\n", "", 0, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req, err := http.ReadRequest(bufio.NewReader(strings.NewReader(tc.head)))
			if err != nil {
				t.Fatal(err)
			}
			host, port, err := target(req)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err %v, wantErr %v", err, tc.wantErr)
			}
			if host != tc.host || port != tc.port {
				t.Errorf("got %q:%d, want %q:%d", host, port, tc.host, tc.port)
			}
		})
	}
}

// A header the client names in Connection is hop-by-hop: it is for the
// proxy, not for the origin.
func TestForwardDropsHeadersNamedInConnection(t *testing.T) {
	got := make(chan http.Header, 1)
	up := upstreamServer(t, func(w http.ResponseWriter, r *http.Request) {
		got <- r.Header.Clone()
		io.WriteString(w, "ok")
	})
	h := startProxy(t, &Proxy{Resolver: resolverOf("example.test", "93.184.216.34")}, up)
	c, err := net.Dial("tcp", h.addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	fmt.Fprint(c, "GET http://example.test/x HTTP/1.1\r\nHost: example.test\r\nConnection: X-Hop, close\r\nConnection: Upgrade\r\nX-Hop: secret\r\nUpgrade: websocket\r\nX-Keep: yes\r\n\r\n")
	if _, err := http.ReadResponse(bufio.NewReader(c), nil); err != nil {
		t.Fatal(err)
	}
	hdr := <-got
	for _, k := range []string{"X-Hop", "Upgrade"} {
		if v := hdr.Get(k); v != "" {
			t.Errorf("forwarded %s: %q", k, v)
		}
	}
	if hdr.Get("X-Keep") != "yes" {
		t.Errorf("X-Keep lost: %v", hdr)
	}
}

type blockingResolver struct{}

func (blockingResolver) LookupNetIP(ctx context.Context, _, _ string) ([]netip.Addr, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestResolveTimesOut(t *testing.T) {
	h := startProxy(t, &Proxy{Resolver: blockingResolver{}, ResolveTimeout: 100 * time.Millisecond}, "127.0.0.1:1")
	_, resp := connect(t, h.addr, "example.test:443")
	if resp.StatusCode != http.StatusBadGateway {
		t.Errorf("status %d", resp.StatusCode)
	}
	if !strings.Contains(h.log.String(), `"rule":"resolve-failed"`) {
		t.Errorf("log %q", h.log.String())
	}
}

// Closing with request bytes unread resets the connection, which can destroy
// the response before the client reads it. Every refusal must survive that.
func TestRefusalsReachClientThatKeepsSending(t *testing.T) {
	junk := strings.Repeat("x", 512<<10)
	cases := []struct {
		name, head string
		status     int
	}{
		{"malformed request", "GET / HTTP/9.9\r\n\r\n", 400},
		{"unsupported target", "GET /x HTTP/1.1\r\nHost: example.test\r\n\r\n", 400},
		{"policy refusal", "POST http://192.168.1.5/ HTTP/1.1\r\nHost: x\r\nContent-Length: 524288\r\n\r\n", 403},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := startProxy(t, &Proxy{Resolver: resolverOf("example.test", "93.184.216.34")}, "127.0.0.1:1")
			c, err := net.Dial("tcp", h.addr)
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			c.SetDeadline(time.Now().Add(5 * time.Second))
			// The client keeps sending after the proxy has answered, as a client
			// with a large body would.
			go fmt.Fprint(c, tc.head+junk)
			time.Sleep(200 * time.Millisecond) // let the proxy answer and close
			resp, err := http.ReadResponse(bufio.NewReader(c), nil)
			if err != nil {
				t.Fatal(err)
			}
			if resp.StatusCode != tc.status {
				t.Errorf("status %d, want %d", resp.StatusCode, tc.status)
			}
		})
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(b []byte) (int, error) { return f(b) }

// A slow log sink must not hold up the per-client connection accounting.
func TestSlowLogDoesNotBlockAdmission(t *testing.T) {
	release := make(chan struct{})
	writing := make(chan struct{})
	p := &Proxy{Log: writerFunc(func(b []byte) (int, error) {
		close(writing)
		<-release
		return len(b), nil
	})}
	defer close(release)
	go p.logDecision(&request{}, "deny", "test")
	<-writing // the log write now holds whatever lock it takes
	done := make(chan struct{})
	go func() {
		p.acquire(netip.MustParseAddr("10.78.0.2"))
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("acquire blocked behind a log write")
	}
}
