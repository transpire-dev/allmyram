// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package egress

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	requestHeadTimeout    = 10 * time.Second
	dialTimeout           = 10 * time.Second
	defaultResolveTimeout = 10 * time.Second
	defaultIdleTimeout    = 5 * time.Minute
	defaultMaxConns       = 64
	maxLingeringRefusals  = 128
	acceptBackoffMin      = 5 * time.Millisecond
	acceptBackoffMax      = time.Second
	maxHeadBytes          = 64 << 10 // as net/http's default MaxHeaderBytes
	drainTimeout          = time.Second
	maxDrainBytes         = 64 << 10
)

// Resolver looks up a host's addresses. *net.Resolver satisfies it.
type Resolver interface {
	LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
}

// Proxy is an HTTP proxy that handles CONNECT and absolute-form http://
// requests. For each request it resolves the target once, refuses unless
// Decide allows every resolved address, and dials only an address it checked.
// It writes one JSON line per request to Log and keeps no other history.
type Proxy struct {
	// Listen is the address to listen on. A wildcard address is refused: it
	// would make the proxy an open proxy for the whole LAN.
	Listen   netip.AddrPort
	Resolver Resolver
	// Dial connects to addr, always an "ip:port" the policy has checked.
	Dial func(ctx context.Context, network, addr string) (net.Conn, error)
	// Log receives the decision lines. Nil discards them.
	Log io.Writer
	// RunIDFor names the run a client address belongs to for the log. Nil
	// logs an empty run_id.
	RunIDFor func(client netip.Addr) string
	// MaxConnsPerClient bounds concurrent connections from one client
	// address; further ones get 429. Zero means 64.
	MaxConnsPerClient int
	// IdleTimeout closes a tunnel with no traffic in either direction. Zero
	// means five minutes. It bounds idleness only: a peer that sends a byte
	// before each deadline keeps a tunnel open indefinitely. The runner ends a
	// job's tunnels by stopping the job, so the proxy has no lifetime cap.
	IdleTimeout time.Duration
	// ResolveTimeout bounds the lookup of a hostname. Zero means ten seconds.
	ResolveTimeout time.Duration
	// LocalNetworks returns the networks on the host's own interfaces, which
	// Decide refuses: the host and its LAN neighbours can hold globally
	// routable addresses, an ISP's IPv6 prefix or a VPS's public subnet. It
	// is called for every request, so addresses the host gains or loses
	// count at once. Nil means the interfaces of this machine.
	LocalNetworks func() ([]netip.Prefix, error)

	mu    sync.Mutex // guards conns
	conns map[netip.Addr]int
	// logMu serialises Log writes. It is separate from mu so a slow log sink
	// cannot stall admission of new connections.
	logMu sync.Mutex
	// drains bounds the refusals that linger to drain the client's request.
	// Refusals beyond it are answered and closed at once, so a client still
	// sending may get a reset in place of the response. A job that keeps the
	// slots full degrades other refusals that way; it gains no access.
	drains chan struct{}
}

// Serve listens on p.Listen and serves until ctx is cancelled, which returns
// nil. It refuses a wildcard Listen address without listening.
func (p *Proxy) Serve(ctx context.Context) error {
	if p.Listen.Addr().Unmap().IsUnspecified() {
		return fmt.Errorf("egress: refusing to listen on %s: that would open the proxy to the whole network", p.Listen)
	}
	ln, err := net.Listen("tcp", p.Listen.String())
	if err != nil {
		return err
	}
	return p.serve(ctx, ln)
}

func (p *Proxy) serve(ctx context.Context, ln net.Listener) error {
	var wg sync.WaitGroup
	stop := context.AfterFunc(ctx, func() { ln.Close() })
	defer stop()
	if p.drains == nil {
		p.drains = make(chan struct{}, maxLingeringRefusals)
	}
	var backoff time.Duration
	for {
		c, err := ln.Accept()
		if err != nil {
			// Running out of file descriptors or a connection aborted before
			// accept must not take the proxy down for every job: back off and
			// retry, as net/http does.
			var te interface{ Temporary() bool }
			if ctx.Err() == nil && errors.As(err, &te) && te.Temporary() {
				if backoff == 0 {
					backoff = acceptBackoffMin
				} else if backoff *= 2; backoff > acceptBackoffMax {
					backoff = acceptBackoffMax
				}
				select {
				case <-time.After(backoff):
					continue
				case <-ctx.Done():
				}
			}
			wg.Wait()
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		backoff = 0
		wg.Add(1)
		go func() {
			defer wg.Done()
			p.handle(ctx, c)
		}()
	}
}

// request is what one client request asks for, and what the log records.
type request struct {
	client   netip.Addr
	runID    string
	host     string
	port     int
	resolved []netip.Addr
}

func (p *Proxy) handle(ctx context.Context, c net.Conn) {
	defer c.Close()
	// Shutdown closes the client at any phase, so Serve cannot hang on a
	// connection that is waiting for a head, a body or a reply.
	defer context.AfterFunc(ctx, func() { c.Close() })()
	client := clientAddr(c)
	if !p.acquire(client) {
		p.refuseOverCap(c, client)
		return
	}
	defer p.release(client)

	r := &request{client: client}
	if p.RunIDFor != nil {
		r.runID = p.RunIDFor(client)
	}
	g := &idleGuard{client: c, idle: p.idleTimeout()}
	cc := &activityConn{Conn: c, g: g}
	// The head is read through a size limit that is lifted once it is parsed,
	// so body and tunnel bytes are unbounded but a head cannot be.
	head := &io.LimitedReader{R: cc, N: maxHeadBytes}
	br := bufio.NewReader(head)
	c.SetReadDeadline(time.Now().Add(requestHeadTimeout))
	req, err := http.ReadRequest(br)
	if err != nil {
		if head.N <= 0 {
			p.logDecision(r, "deny", "head-too-large")
			p.refuseAndClose(c, http.StatusRequestHeaderFieldsTooLarge, "request head too large")
			return
		}
		p.logDecision(r, "deny", "bad-request")
		p.refuseAndClose(c, http.StatusBadRequest, "malformed request")
		return
	}
	head.N = math.MaxInt64
	c.SetReadDeadline(time.Time{})

	host, port, err := target(req)
	if err != nil {
		p.logDecision(r, "deny", "bad-request")
		p.refuseAndClose(c, http.StatusBadRequest, err.Error())
		return
	}
	r.host, r.port = host, port

	up, ok := p.connectUpstream(ctx, c, r)
	if !ok {
		return
	}
	defer up.Close()
	defer context.AfterFunc(ctx, func() { up.Close() })()
	g.up = up
	uc := &activityConn{Conn: up, g: g}
	g.touch()

	if req.Method == http.MethodConnect {
		io.WriteString(cc, "HTTP/1.1 200 Connection established\r\n\r\n")
		// br holds any bytes the client sent after the head.
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); g.pipe(uc, br) }()
		go func() { defer wg.Done(); g.pipe(cc, uc) }()
		wg.Wait()
		return
	}
	if err := forward(req, uc); err != nil {
		return
	}
	g.pipe(cc, uc)
}

// idleGuard gives a client/upstream pair one idle deadline that traffic in
// either direction pushes back, on reads and writes alike, so a stalled peer
// cannot hold a connection (or a per-client slot) open.
type idleGuard struct {
	client, up net.Conn // up is nil until the upstream is dialled
	idle       time.Duration
}

func (g *idleGuard) touch() {
	if g.up == nil {
		return
	}
	d := time.Now().Add(g.idle)
	g.client.SetDeadline(d)
	g.up.SetDeadline(d)
}

// pipe copies src to dst. At end of stream it half-closes dst; on any other
// error, including the idle deadline, it closes both connections.
func (g *idleGuard) pipe(dst *activityConn, src io.Reader) {
	if _, err := io.Copy(dst, src); err != nil {
		g.client.Close()
		g.up.Close()
		return
	}
	closeWrite(dst.Conn)
}

// activityConn counts every transfer as activity.
type activityConn struct {
	net.Conn
	g *idleGuard
}

func (a *activityConn) Read(b []byte) (int, error) {
	n, err := a.Conn.Read(b)
	if n > 0 {
		a.g.touch()
	}
	return n, err
}

func (a *activityConn) Write(b []byte) (int, error) {
	n, err := a.Conn.Write(b)
	if n > 0 {
		a.g.touch()
	}
	return n, err
}

// target extracts the host and port a request asks for. Only CONNECT and
// absolute-form http:// requests are proxied.
func target(req *http.Request) (host string, port int, err error) {
	var hostport, defaultPort string
	switch {
	case req.Method == http.MethodConnect:
		hostport = req.RequestURI
	case req.URL.Scheme == "http" && req.URL.Host != "":
		hostport, defaultPort = req.URL.Host, "80"
	default:
		return "", 0, errors.New("only CONNECT and absolute http:// requests are supported")
	}
	h, p, err := net.SplitHostPort(hostport)
	if err != nil {
		if defaultPort == "" {
			return "", 0, errors.New("CONNECT target needs host:port")
		}
		h, p = strings.Trim(hostport, "[]"), defaultPort
	}
	n, err := strconv.Atoi(p)
	if err != nil || n < 1 || n > 65535 || h == "" {
		return "", 0, errors.New("bad host or port")
	}
	return h, n, nil
}

// connectUpstream resolves r.host once, applies the policy and dials a
// checked address. On any failure it has already answered the client and
// logged the request. The log carries fixed rule tokens, never error text,
// which can name the resolver's own address.
func (p *Proxy) connectUpstream(ctx context.Context, c net.Conn, r *request) (net.Conn, bool) {
	var addrs []netip.Addr
	var err error
	if ip, perr := netip.ParseAddr(r.host); perr == nil {
		addrs = []netip.Addr{ip}
	} else {
		lctx, cancel := context.WithTimeout(ctx, p.resolveTimeout())
		defer cancel()
		addrs, err = p.Resolver.LookupNetIP(lctx, "ip", r.host)
	}
	// One normalised list serves the decision, the log and the dial.
	for _, a := range addrs {
		r.resolved = append(r.resolved, a.Unmap().WithZone(""))
	}
	if err != nil {
		p.logDecision(r, "error", "resolve-failed")
		p.refuseAndClose(c, http.StatusBadGateway, "resolve failed")
		return nil, false
	}
	local, err := p.localNetworks()
	if err != nil {
		// Without them a neighbour can't be told from the internet.
		p.logDecision(r, "error", "local-networks-unknown")
		p.refuseAndClose(c, http.StatusBadGateway, "cannot read the host's networks")
		return nil, false
	}
	allowed, rule := Decide(r.resolved, local)
	if !allowed {
		p.logDecision(r, "deny", rule)
		p.refuseAndClose(c, http.StatusForbidden, rule)
		return nil, false
	}

	dctx, cancel := context.WithTimeout(ctx, dialTimeout)
	defer cancel()
	for _, a := range r.resolved {
		up, err := p.Dial(dctx, "tcp", net.JoinHostPort(a.String(), strconv.Itoa(r.port)))
		if err == nil {
			p.logDecision(r, "allow", rule)
			return up, true
		}
	}
	p.logDecision(r, "error", "dial-failed")
	p.refuseAndClose(c, http.StatusBadGateway, "connect failed")
	return nil, false
}

// forward sends an absolute-form request upstream in origin form, without
// the proxy's own headers, and asks the upstream to close after replying.
func forward(req *http.Request, up io.Writer) error {
	for k := range req.Header {
		if strings.HasPrefix(strings.ToLower(k), "proxy-") {
			delete(req.Header, k)
		}
	}
	// Headers the client names in Connection are hop-by-hop: for the proxy,
	// not the origin.
	for _, v := range req.Header.Values("Connection") {
		for _, name := range strings.Split(v, ",") {
			if name = strings.TrimSpace(name); name != "" {
				req.Header.Del(name)
			}
		}
	}
	req.Header.Del("Connection")
	req.Header.Del("Keep-Alive")
	if _, ok := req.Header["User-Agent"]; !ok {
		req.Header["User-Agent"] = []string{""} // stops net/http inventing one
	}
	req.Close = true
	req.RequestURI = ""
	return req.Write(up)
}

func (p *Proxy) localNetworks() ([]netip.Prefix, error) {
	if p.LocalNetworks == nil {
		return hostNetworks()
	}
	return p.LocalNetworks()
}

func (p *Proxy) resolveTimeout() time.Duration {
	if p.ResolveTimeout == 0 {
		return defaultResolveTimeout
	}
	return p.ResolveTimeout
}

func (p *Proxy) idleTimeout() time.Duration {
	if p.IdleTimeout == 0 {
		return defaultIdleTimeout
	}
	return p.IdleTimeout
}

func closeWrite(c net.Conn) {
	if cw, ok := c.(interface{ CloseWrite() error }); ok {
		cw.CloseWrite()
		return
	}
	c.Close()
}

// acquire counts a connection against the client's cap and reports whether
// it fits.
func (p *Proxy) acquire(client netip.Addr) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.conns == nil {
		p.conns = map[netip.Addr]int{}
	}
	limit := p.MaxConnsPerClient
	if limit <= 0 {
		limit = defaultMaxConns
	}
	if p.conns[client] >= limit {
		return false
	}
	p.conns[client]++
	return true
}

func (p *Proxy) release(client netip.Addr) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.conns[client]--; p.conns[client] <= 0 {
		delete(p.conns, client)
	}
}

// refuseOverCap answers 429 without parsing the request, so a flood of
// over-cap connections costs a goroutine for at most drainTimeout each.
func (p *Proxy) refuseOverCap(c net.Conn, client netip.Addr) {
	r := &request{client: client}
	if p.RunIDFor != nil {
		r.runID = p.RunIDFor(client)
	}
	p.logDecision(r, "deny", "client-cap")
	p.refuseAndClose(c, http.StatusTooManyRequests, "too many connections from this client")
}

// refuseAndClose answers, then reads and discards a bounded amount of what
// the client is still sending, so closing does not reset the connection
// before the client has read the answer. Only maxLingeringRefusals may do
// that at once; the rest are closed straight after the answer.
func (p *Proxy) refuseAndClose(c net.Conn, status int, reason string) {
	p.respond(c, status, reason)
	closeWrite(c)
	select {
	case p.drains <- struct{}{}:
		defer func() { <-p.drains }()
	default:
		return // too many lingering already; the caller closes
	}
	c.SetReadDeadline(time.Now().Add(drainTimeout))
	io.CopyN(io.Discard, c, maxDrainBytes)
}

func (p *Proxy) respond(c net.Conn, status int, reason string) {
	body := "allmyram egress proxy refused: " + reason + "\n"
	if status == http.StatusBadGateway {
		body = "allmyram egress proxy failed: " + reason + "\n"
	}
	fmt.Fprintf(c, "HTTP/1.1 %d %s\r\nContent-Type: text/plain\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s",
		status, http.StatusText(status), len(body), body)
}

func (p *Proxy) logDecision(r *request, decision, rule string) {
	if p.Log == nil {
		return
	}
	resolved := make([]string, 0, len(r.resolved))
	for _, a := range r.resolved {
		resolved = append(resolved, a.String())
	}
	line, err := json.Marshal(struct {
		Time     string   `json:"time"`
		RunID    string   `json:"run_id"`
		Client   string   `json:"client"`
		Host     string   `json:"host"`
		Port     int      `json:"port"`
		Resolved []string `json:"resolved"`
		Decision string   `json:"decision"`
		Rule     string   `json:"rule"`
	}{time.Now().Format(time.RFC3339), r.runID, r.client.String(), r.host, r.port, resolved, decision, rule})
	if err != nil {
		return
	}
	p.logMu.Lock()
	defer p.logMu.Unlock()
	p.Log.Write(append(line, '\n'))
}

func clientAddr(c net.Conn) netip.Addr {
	if ap, err := netip.ParseAddrPort(c.RemoteAddr().String()); err == nil {
		return ap.Addr().Unmap().WithZone("")
	}
	return netip.Addr{}
}
