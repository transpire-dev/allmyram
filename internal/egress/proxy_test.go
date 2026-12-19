// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package egress

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type mapResolver struct {
	mu    sync.Mutex
	calls int
	m     map[string][]netip.Addr
}

func (r *mapResolver) LookupNetIP(_ context.Context, _, host string) ([]netip.Addr, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls++
	a, ok := r.m[host]
	if !ok {
		return nil, fmt.Errorf("no such host %s", host)
	}
	return a, nil
}

func (r *mapResolver) lookups() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.calls
}

// rebindingResolver answers public on the first call and private afterwards.
type rebindingResolver struct{ calls atomic.Int32 }

func (r *rebindingResolver) LookupNetIP(context.Context, string, string) ([]netip.Addr, error) {
	if r.calls.Add(1) == 1 {
		return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
	}
	return []netip.Addr{netip.MustParseAddr("192.168.1.5")}, nil
}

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

type harness struct {
	addr   string
	dialed []string
	mu     sync.Mutex
	log    *syncBuffer
	// stop cancels the proxy and reports how long Serve took to return.
	stop func() time.Duration
}

func (h *harness) dials() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.dialed...)
}

// startProxy runs a Proxy on a loopback listener. Its Dial records the address
// it is given and connects to upstream instead; the test never reaches the
// internet.
func startProxy(t *testing.T, p *Proxy, upstream string) *harness {
	t.Helper()
	h := &harness{log: &syncBuffer{}}
	p.Dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
		h.mu.Lock()
		h.dialed = append(h.dialed, addr)
		h.mu.Unlock()
		var d net.Dialer
		return d.DialContext(ctx, "tcp", upstream)
	}
	if p.Log == nil {
		p.Log = h.log
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	h.addr = ln.Addr().String()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- p.serve(ctx, ln) }()
	stopped := false
	h.stop = func() time.Duration {
		start := time.Now()
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("proxy did not stop")
		}
		stopped = true
		return time.Since(start)
	}
	t.Cleanup(func() {
		if !stopped {
			h.stop()
		}
	})
	return h
}

func upstreamServer(t *testing.T, handler http.HandlerFunc) string {
	t.Helper()
	s := httptest.NewServer(handler)
	t.Cleanup(s.Close)
	return s.Listener.Addr().String()
}

func resolverOf(pairs ...string) *mapResolver {
	r := &mapResolver{m: map[string][]netip.Addr{}}
	for i := 0; i < len(pairs); i += 2 {
		r.m[pairs[i]] = append(r.m[pairs[i]], netip.MustParseAddr(pairs[i+1]))
	}
	return r
}

func connect(t *testing.T, proxyAddr, target string) (net.Conn, *http.Response) {
	t.Helper()
	c, err := net.Dial("tcp", proxyAddr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	c.SetDeadline(time.Now().Add(5 * time.Second))
	fmt.Fprintf(c, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", target, target)
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		t.Fatal(err)
	}
	return c, resp
}

func TestConnectAllowedDialsCheckedAddress(t *testing.T) {
	up := upstreamServer(t, func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "hi") })
	h := startProxy(t, &Proxy{Resolver: resolverOf("example.test", "93.184.216.34")}, up)
	c, resp := connect(t, h.addr, "example.test:443")
	if resp.StatusCode != 200 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	if d := h.dials(); len(d) != 1 || d[0] != "93.184.216.34:443" {
		t.Errorf("dialed %v", d)
	}
	// The tunnel carries bytes both ways: speak HTTP to the upstream through it.
	fmt.Fprint(c, "GET / HTTP/1.1\r\nHost: example.test\r\nConnection: close\r\n\r\n")
	r, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := io.ReadAll(r.Body); string(b) != "hi" {
		t.Errorf("tunnel body %q", b)
	}
}

func TestConnectToIPLiteralIsJudgedWithoutLookup(t *testing.T) {
	res := resolverOf()
	h := startProxy(t, &Proxy{Resolver: res}, "127.0.0.1:1")
	_, resp := connect(t, h.addr, "10.78.0.1:22")
	if resp.StatusCode != 403 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	if res.lookups() != 0 || len(h.dials()) != 0 {
		t.Errorf("lookups %d dials %v", res.lookups(), h.dials())
	}
}

func TestHostnameResolvingPrivateRefused(t *testing.T) {
	h := startProxy(t, &Proxy{Resolver: resolverOf("inside.test", "192.168.1.5")}, "127.0.0.1:1")
	_, resp := connect(t, h.addr, "inside.test:443")
	if resp.StatusCode != 403 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	body, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(body), "not-global:192.168.1.5") {
		t.Errorf("body %q", body)
	}
	if d := h.dials(); len(d) != 0 {
		t.Errorf("dialed %v", d)
	}
}

func TestMixedAnswerRefused(t *testing.T) {
	h := startProxy(t, &Proxy{Resolver: resolverOf("mixed.test", "93.184.216.34", "mixed.test", "10.0.0.1")}, "127.0.0.1:1")
	_, resp := connect(t, h.addr, "mixed.test:443")
	if resp.StatusCode != 403 || len(h.dials()) != 0 {
		t.Errorf("status %d dials %v", resp.StatusCode, h.dials())
	}
}

func TestNoRebinding(t *testing.T) {
	up := upstreamServer(t, func(w http.ResponseWriter, r *http.Request) {})
	res := &rebindingResolver{}
	h := startProxy(t, &Proxy{Resolver: res}, up)
	_, resp := connect(t, h.addr, "rebind.test:443")
	if resp.StatusCode != 200 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	if n := res.calls.Load(); n != 1 {
		t.Errorf("%d lookups for one request", n)
	}
	if d := h.dials(); len(d) != 1 || d[0] != "93.184.216.34:443" {
		t.Errorf("dialed %v", d)
	}
}

func TestResolveFailureIsBadGateway(t *testing.T) {
	h := startProxy(t, &Proxy{Resolver: resolverOf()}, "127.0.0.1:1")
	_, resp := connect(t, h.addr, "nowhere.test:443")
	if resp.StatusCode != 502 || len(h.dials()) != 0 {
		t.Errorf("status %d dials %v", resp.StatusCode, h.dials())
	}
	if !strings.Contains(h.log.String(), `"rule":"resolve-failed"`) || strings.Contains(h.log.String(), "no such host") {
		t.Errorf("log %q", h.log.String())
	}
}

func TestDialFailureLogsFixedRule(t *testing.T) {
	// Nothing listens on the upstream address, so the dial fails.
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	dead := ln.Addr().String()
	ln.Close()
	h := startProxy(t, &Proxy{Resolver: resolverOf("example.test", "93.184.216.34")}, dead)
	_, resp := connect(t, h.addr, "example.test:443")
	if resp.StatusCode != 502 {
		t.Errorf("status %d", resp.StatusCode)
	}
	if !strings.Contains(h.log.String(), `"rule":"dial-failed"`) || strings.Contains(h.log.String(), "refused") {
		t.Errorf("log %q", h.log.String())
	}
}

func TestAbsoluteHTTPForwarded(t *testing.T) {
	type seen struct {
		line   string
		header http.Header
		host   string
	}
	got := make(chan seen, 1)
	up := upstreamServer(t, func(w http.ResponseWriter, r *http.Request) {
		got <- seen{r.Method + " " + r.RequestURI + " " + r.Proto, r.Header.Clone(), r.Host}
		io.WriteString(w, "ok")
	})
	h := startProxy(t, &Proxy{Resolver: resolverOf("example.test", "93.184.216.34")}, up)
	c, err := net.Dial("tcp", h.addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	fmt.Fprint(c, "GET http://example.test/x HTTP/1.1\r\nHost: example.test\r\nProxy-Connection: keep-alive\r\nProxy-Authorization: Basic eDp5\r\nX-Keep: yes\r\n\r\n")
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := io.ReadAll(resp.Body); resp.StatusCode != 200 || string(b) != "ok" {
		t.Errorf("status %d body %q", resp.StatusCode, b)
	}
	s := <-got
	if s.line != "GET /x HTTP/1.1" {
		t.Errorf("request line %q", s.line)
	}
	for k := range s.header {
		if strings.HasPrefix(strings.ToLower(k), "proxy-") {
			t.Errorf("forwarded %s", k)
		}
	}
	if s.header.Get("X-Keep") != "yes" || s.host != "example.test" {
		t.Errorf("header %v host %q", s.header, s.host)
	}
	if d := h.dials(); len(d) != 1 || d[0] != "93.184.216.34:80" {
		t.Errorf("dialed %v", d)
	}
}

func TestAbsoluteHTTPForwardsBody(t *testing.T) {
	got := make(chan string, 1)
	up := upstreamServer(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got <- string(b)
	})
	h := startProxy(t, &Proxy{Resolver: resolverOf("example.test", "93.184.216.34")}, up)
	c, err := net.Dial("tcp", h.addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	fmt.Fprint(c, "POST http://example.test:8080/p HTTP/1.1\r\nHost: example.test:8080\r\nContent-Length: 5\r\n\r\nhello")
	if _, err := http.ReadResponse(bufio.NewReader(c), nil); err != nil {
		t.Fatal(err)
	}
	if b := <-got; b != "hello" {
		t.Errorf("body %q", b)
	}
	if d := h.dials(); len(d) != 1 || d[0] != "93.184.216.34:8080" {
		t.Errorf("dialed %v", d)
	}
}

func TestAbsoluteHTTPPrivateRefused(t *testing.T) {
	h := startProxy(t, &Proxy{Resolver: resolverOf("inside.test", "100.97.207.72")}, "127.0.0.1:1")
	c, err := net.Dial("tcp", h.addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	fmt.Fprint(c, "GET http://inside.test/ HTTP/1.1\r\nHost: inside.test\r\n\r\n")
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := io.ReadAll(resp.Body); resp.StatusCode != 403 || !strings.Contains(string(b), "not-global:100.97.207.72") {
		t.Errorf("status %d body %q", resp.StatusCode, b)
	}
	if len(h.dials()) != 0 {
		t.Errorf("dialed %v", h.dials())
	}
}

func TestOriginFormRequestRefused(t *testing.T) {
	h := startProxy(t, &Proxy{Resolver: resolverOf()}, "127.0.0.1:1")
	c, err := net.Dial("tcp", h.addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	fmt.Fprint(c, "GET /x HTTP/1.1\r\nHost: example.test\r\n\r\n")
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 400 {
		t.Errorf("status %d", resp.StatusCode)
	}
}

func TestLogLines(t *testing.T) {
	up := upstreamServer(t, func(w http.ResponseWriter, r *http.Request) {})
	p := &Proxy{
		Resolver: resolverOf("example.test", "93.184.216.34", "inside.test", "192.168.1.5"),
		RunIDFor: func(client netip.Addr) string { return "run-for-" + client.String() },
	}
	h := startProxy(t, p, up)
	connect(t, h.addr, "example.test:443")
	connect(t, h.addr, "inside.test:443")

	lines := strings.Split(strings.TrimSpace(h.log.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("%d log lines: %q", len(lines), lines)
	}
	want := []map[string]any{
		{"run_id": "run-for-127.0.0.1", "client": "127.0.0.1", "host": "example.test", "port": float64(443),
			"resolved": []any{"93.184.216.34"}, "decision": "allow", "rule": "public"},
		{"run_id": "run-for-127.0.0.1", "client": "127.0.0.1", "host": "inside.test", "port": float64(443),
			"resolved": []any{"192.168.1.5"}, "decision": "deny", "rule": "not-global:192.168.1.5"},
	}
	for i, line := range lines {
		var got map[string]any
		if err := json.Unmarshal([]byte(line), &got); err != nil {
			t.Fatalf("line %d not JSON: %q", i, line)
		}
		ts, ok := got["time"].(string)
		if !ok {
			t.Fatalf("line %d has no time: %q", i, line)
		}
		if _, err := time.Parse(time.RFC3339, ts); err != nil {
			t.Errorf("time %q: %v", ts, err)
		}
		delete(got, "time")
		if fmt.Sprint(got) != fmt.Sprint(want[i]) {
			t.Errorf("line %d:\n got %v\nwant %v", i, got, want[i])
		}
	}
}

func TestPerClientCap(t *testing.T) {
	up := upstreamServer(t, func(w http.ResponseWriter, r *http.Request) {})
	h := startProxy(t, &Proxy{Resolver: resolverOf("example.test", "93.184.216.34"), MaxConnsPerClient: 2}, up)
	for i := 0; i < 2; i++ {
		if _, resp := connect(t, h.addr, "example.test:443"); resp.StatusCode != 200 {
			t.Fatalf("tunnel %d: status %d", i, resp.StatusCode)
		}
	}
	if _, resp := connect(t, h.addr, "example.test:443"); resp.StatusCode != 429 {
		t.Errorf("third tunnel: status %d", resp.StatusCode)
	}
}

func TestPerClientCapFreesSlotWhenTunnelCloses(t *testing.T) {
	up := upstreamServer(t, func(w http.ResponseWriter, r *http.Request) {})
	h := startProxy(t, &Proxy{Resolver: resolverOf("example.test", "93.184.216.34"), MaxConnsPerClient: 1}, up)
	c, resp := connect(t, h.addr, "example.test:443")
	if resp.StatusCode != 200 {
		t.Fatal(resp.StatusCode)
	}
	c.Close()
	deadline := time.Now().Add(3 * time.Second)
	for {
		_, resp := connect(t, h.addr, "example.test:443")
		if resp.StatusCode == 200 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("slot never freed: status %d", resp.StatusCode)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestIdleTimeout(t *testing.T) {
	up := upstreamServer(t, func(w http.ResponseWriter, r *http.Request) {})
	h := startProxy(t, &Proxy{Resolver: resolverOf("example.test", "93.184.216.34"), IdleTimeout: 200 * time.Millisecond}, up)
	c, resp := connect(t, h.addr, "example.test:443")
	if resp.StatusCode != 200 {
		t.Fatal(resp.StatusCode)
	}
	start := time.Now()
	c.SetReadDeadline(time.Now().Add(time.Second))
	if _, err := c.Read(make([]byte, 1)); err != io.EOF {
		t.Errorf("read: %v", err)
	}
	if time.Since(start) > time.Second {
		t.Errorf("closed after %v", time.Since(start))
	}
}

func TestRefusesWildcardListen(t *testing.T) {
	for _, s := range []string{"0.0.0.0:3128", "[::]:3128", "[::ffff:0.0.0.0]:3128"} {
		p := &Proxy{Listen: netip.MustParseAddrPort(s), Resolver: resolverOf()}
		done := make(chan error, 1)
		go func() { done <- p.Serve(context.Background()) }()
		select {
		case err := <-done:
			if err == nil {
				t.Errorf("%s: no error", s)
			}
		case <-time.After(2 * time.Second):
			t.Errorf("%s: Serve is listening", s)
		}
	}
}

func TestServeStopsOnContextCancel(t *testing.T) {
	p := &Proxy{Listen: netip.MustParseAddrPort("127.0.0.1:0"), Resolver: resolverOf()}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- p.Serve(ctx) }()
	time.Sleep(50 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("Serve: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Error("Serve did not return")
	}
}

func TestOversizedHeadRefused(t *testing.T) {
	h := startProxy(t, &Proxy{Resolver: resolverOf("example.test", "93.184.216.34")}, "127.0.0.1:1")
	c, err := net.Dial("tcp", h.addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	go fmt.Fprintf(c, "GET http://example.test/ HTTP/1.1\r\nHost: example.test\r\nX-Pad: %s\r\n\r\n", strings.Repeat("a", 100<<10))
	br := bufio.NewReader(c)
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusRequestHeaderFieldsTooLarge {
		t.Errorf("status %d", resp.StatusCode)
	}
	io.Copy(io.Discard, br) // the connection closes
	if len(h.dials()) != 0 {
		t.Errorf("dialed %v", h.dials())
	}
}

func TestOverCapRefusedWithoutReadingTheRequest(t *testing.T) {
	up := upstreamServer(t, func(w http.ResponseWriter, r *http.Request) {})
	h := startProxy(t, &Proxy{Resolver: resolverOf("example.test", "93.184.216.34"), MaxConnsPerClient: 1}, up)
	connect(t, h.addr, "example.test:443")
	c, err := net.Dial("tcp", h.addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	// No request at all: the 429 still arrives.
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil || resp.StatusCode != 429 {
		t.Errorf("resp %v err %v", resp, err)
	}
}

// A peer that stops reading must not hold a tunnel, or its cap slot, forever.
func TestStalledUpstreamWriteReleasesTunnelAndSlot(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() { // accepts, never reads
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			defer c.Close()
		}
	}()
	h := startProxy(t, &Proxy{Resolver: resolverOf("example.test", "93.184.216.34"),
		MaxConnsPerClient: 1, IdleTimeout: 200 * time.Millisecond}, ln.Addr().String())
	c, resp := connect(t, h.addr, "example.test:443")
	if resp.StatusCode != 200 {
		t.Fatal(resp.StatusCode)
	}
	go func() { // fills every buffer on the path
		chunk := make([]byte, 1<<20)
		for i := 0; i < 256; i++ {
			if _, err := c.Write(chunk); err != nil {
				return
			}
		}
	}()
	deadline := time.Now().Add(3 * time.Second)
	for {
		_, resp := connect(t, h.addr, "example.test:443")
		if resp.StatusCode == 200 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("slot still held: status %d", resp.StatusCode)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestStalledForwardTimesOut(t *testing.T) {
	up := upstreamServer(t, func(w http.ResponseWriter, r *http.Request) {})
	h := startProxy(t, &Proxy{Resolver: resolverOf("example.test", "93.184.216.34"), IdleTimeout: 200 * time.Millisecond}, up)
	c, err := net.Dial("tcp", h.addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	// Promises a body, sends part of it, then stalls.
	fmt.Fprint(c, "POST http://example.test/ HTTP/1.1\r\nHost: example.test\r\nContent-Length: 100\r\n\r\npart")
	c.SetReadDeadline(time.Now().Add(time.Second))
	if _, err := io.Copy(io.Discard, c); err != nil {
		t.Errorf("connection not closed within 1s: %v", err)
	}
}

func TestServeStopsWithStalledForwardInFlight(t *testing.T) {
	up := upstreamServer(t, func(w http.ResponseWriter, r *http.Request) {})
	h := startProxy(t, &Proxy{Resolver: resolverOf("example.test", "93.184.216.34")}, up) // default 5 min idle
	c, err := net.Dial("tcp", h.addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	fmt.Fprint(c, "POST http://example.test/ HTTP/1.1\r\nHost: example.test\r\nContent-Length: 100\r\n\r\npart")
	for i := 0; len(h.dials()) == 0 && i < 100; i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if took := h.stop(); took > time.Second {
		t.Errorf("Serve took %v to return", took)
	}
}

// refuseAndClose must not linger to drain the client when the lingering
// budget is spent. The client here sends nothing, so a drain waits out
// drainTimeout; the FIN after the answer is no evidence either way, so the
// test times refuseAndClose itself on the server side of a loopback pair.
func TestRefuseAndCloseSkipsDrainWhenBudgetIsSpent(t *testing.T) {
	timeRefusal := func(drains chan struct{}) time.Duration {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer ln.Close()
		client, err := net.Dial("tcp", ln.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer client.Close()
		server, err := ln.Accept()
		if err != nil {
			t.Fatal(err)
		}
		defer server.Close()
		p := &Proxy{drains: drains}
		start := time.Now()
		p.refuseAndClose(server, http.StatusTooManyRequests, "test")
		return time.Since(start)
	}

	full := make(chan struct{}, 1)
	full <- struct{}{}
	if took := timeRefusal(full); took > 200*time.Millisecond {
		t.Errorf("budget spent: refuseAndClose took %v", took)
	}
	if took := timeRefusal(make(chan struct{}, 1)); took < drainTimeout/2 {
		t.Errorf("budget free: refuseAndClose took %v, expected to drain for about %v", took, drainTimeout)
	}
}

func TestDefaultMaxConnsPerClient(t *testing.T) {
	up := upstreamServer(t, func(w http.ResponseWriter, r *http.Request) {})
	h := startProxy(t, &Proxy{Resolver: resolverOf("example.test", "93.184.216.34")}, up)
	for i := 0; i < defaultMaxConns; i++ {
		if _, resp := connect(t, h.addr, "example.test:443"); resp.StatusCode != 200 {
			t.Fatalf("tunnel %d: status %d", i, resp.StatusCode)
		}
	}
	if _, resp := connect(t, h.addr, "example.test:443"); resp.StatusCode != 429 {
		t.Errorf("tunnel past the default cap: status %d", resp.StatusCode)
	}
}

type tempError struct{}

func (tempError) Error() string   { return "accept: too many open files" }
func (tempError) Temporary() bool { return true }

// flakyListener fails its first accepts with a temporary error.
type flakyListener struct {
	net.Listener
	mu    sync.Mutex
	fails int
}

func (l *flakyListener) Accept() (net.Conn, error) {
	l.mu.Lock()
	if l.fails > 0 {
		l.fails--
		l.mu.Unlock()
		return nil, tempError{}
	}
	l.mu.Unlock()
	return l.Listener.Accept()
}

func TestServeSurvivesTemporaryAcceptErrors(t *testing.T) {
	up := upstreamServer(t, func(w http.ResponseWriter, r *http.Request) {})
	p := &Proxy{Resolver: resolverOf("example.test", "93.184.216.34")}
	p.Dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "tcp", up)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- p.serve(ctx, &flakyListener{Listener: ln, fails: 3}) }()
	_, resp := connect(t, ln.Addr().String(), "example.test:443")
	if resp.StatusCode != 200 {
		t.Errorf("status %d", resp.StatusCode)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("serve: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Error("serve did not stop")
	}
}

// A CONNECT to an address on one of the host's own networks is refused, by
// literal or by name, even when the address is globally routable: on a
// dual-stack LAN the host and its neighbours hold such addresses.
func TestConnectToOnLinkGlobalAddressRefused(t *testing.T) {
	local := func() ([]netip.Prefix, error) {
		return []netip.Prefix{netip.MustParsePrefix("2a01:4f8:1:2::/64")}, nil
	}
	h := startProxy(t, &Proxy{Resolver: resolverOf("router.test", "2a01:4f8:1:2::1"), LocalNetworks: local}, "127.0.0.1:1")
	for _, c := range []struct{ target, rule string }{
		{"[2a01:4f8:1:2::99]:22", "local-network:2a01:4f8:1:2::99"},
		{"router.test:443", "local-network:2a01:4f8:1:2::1"},
	} {
		_, resp := connect(t, h.addr, c.target)
		body, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != 403 || !strings.Contains(string(body), c.rule) {
			t.Errorf("%s: status %d body %q, want 403 naming %s", c.target, resp.StatusCode, body, c.rule)
		}
	}
	if d := h.dials(); len(d) != 0 {
		t.Errorf("dialed %v", d)
	}
}

// The host's networks are read for every request, so an address the host
// gains after the proxy started (a renewed lease, a new temporary IPv6
// address, an interface coming up) is refused from its first request.
func TestLocalNetworksAreReadForEveryRequest(t *testing.T) {
	up := upstreamServer(t, func(w http.ResponseWriter, r *http.Request) {})
	var reads atomic.Int32
	local := func() ([]netip.Prefix, error) {
		if reads.Add(1) == 1 {
			return nil, nil
		}
		return []netip.Prefix{netip.MustParsePrefix("2a01:4f8:1:2::/64")}, nil
	}
	h := startProxy(t, &Proxy{Resolver: resolverOf(), LocalNetworks: local}, up)
	if _, resp := connect(t, h.addr, "[2a01:4f8:1:2::99]:443"); resp.StatusCode != 200 {
		t.Fatalf("before the address was local: status %d", resp.StatusCode)
	}
	if _, resp := connect(t, h.addr, "[2a01:4f8:1:2::99]:443"); resp.StatusCode != 403 {
		t.Errorf("after the address became local: status %d, want 403", resp.StatusCode)
	}
}

// If the host's networks can't be read, the proxy can't tell a neighbour from
// the internet, so it refuses rather than let a job through to the LAN.
func TestUnreadableLocalNetworksRefuse(t *testing.T) {
	local := func() ([]netip.Prefix, error) { return nil, fmt.Errorf("netlink: permission denied") }
	h := startProxy(t, &Proxy{Resolver: resolverOf("example.test", "93.184.216.34"), LocalNetworks: local}, "127.0.0.1:1")
	_, resp := connect(t, h.addr, "example.test:443")
	if resp.StatusCode != 502 || len(h.dials()) != 0 {
		t.Errorf("status %d dials %v, want 502 and no dial", resp.StatusCode, h.dials())
	}
	if !strings.Contains(h.log.String(), `"decision":"error","rule":"local-networks-unknown"`) || strings.Contains(h.log.String(), "netlink") {
		t.Errorf("log %q", h.log.String())
	}
}

// With no LocalNetworks set the proxy uses this machine's interfaces. If it
// has a globally routable address, a CONNECT to it is refused as local.
func TestDefaultLocalNetworksRefuseThisHostsGlobalAddress(t *testing.T) {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatal(err)
	}
	var global netip.Addr
	for _, a := range addrs {
		ipn, ok := a.(*net.IPNet)
		if !ok {
			continue
		}
		ip, _ := netip.AddrFromSlice(ipn.IP)
		if ok, _ := Decide([]netip.Addr{ip.Unmap()}, nil); ok {
			global = ip.Unmap()
			break
		}
	}
	if !global.IsValid() {
		t.Skip("this machine has no globally routable interface address")
	}
	h := startProxy(t, &Proxy{Resolver: resolverOf()}, "127.0.0.1:1")
	_, resp := connect(t, h.addr, net.JoinHostPort(global.String(), "22"))
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 403 || !strings.Contains(string(body), "local-network:") || len(h.dials()) != 0 {
		t.Errorf("status %d body %q dials %v", resp.StatusCode, body, h.dials())
	}
}
