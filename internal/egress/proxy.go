package egress

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	requestHeadTimeout = 10 * time.Second
	dialTimeout        = 10 * time.Second
	defaultIdleTimeout = 5 * time.Minute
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
	// address; further ones get 429. Zero means no bound.
	MaxConnsPerClient int
	// IdleTimeout closes a tunnel with no traffic in either direction. Zero
	// means five minutes.
	IdleTimeout time.Duration

	mu    sync.Mutex // guards conns and the Log writes
	conns map[netip.Addr]int
}

// Serve listens on p.Listen and serves until ctx is cancelled, which returns
// nil. It refuses a wildcard Listen address without listening.
func (p *Proxy) Serve(ctx context.Context) error {
	if p.Listen.Addr().IsUnspecified() {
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
	for {
		c, err := ln.Accept()
		if err != nil {
			wg.Wait()
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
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
	client := clientAddr(c)
	if !p.acquire(client) {
		// Over the cap: still read the request head so the refusal is
		// delivered, not lost to a reset.
		p.refuseOverCap(c, client)
		return
	}
	defer p.release(client)

	r := &request{client: client}
	if p.RunIDFor != nil {
		r.runID = p.RunIDFor(client)
	}
	br := bufio.NewReader(c)
	c.SetReadDeadline(time.Now().Add(requestHeadTimeout))
	req, err := http.ReadRequest(br)
	if err != nil {
		p.logDecision(r, "deny", "bad-request")
		p.respond(c, http.StatusBadRequest, "malformed request")
		return
	}
	c.SetReadDeadline(time.Time{})

	host, port, err := target(req)
	if err != nil {
		p.logDecision(r, "deny", "bad-request")
		p.respond(c, http.StatusBadRequest, err.Error())
		return
	}
	r.host, r.port = host, port

	up, ok := p.connectUpstream(ctx, c, r)
	if !ok {
		return
	}
	defer up.Close()

	if req.Method == http.MethodConnect {
		io.WriteString(c, "HTTP/1.1 200 Connection established\r\n\r\n")
		p.tunnel(ctx, c, io.MultiReader(br, c), up)
		return
	}
	if err := forward(req, up); err != nil {
		return
	}
	p.relayResponse(ctx, c, up)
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
// logged the request.
func (p *Proxy) connectUpstream(ctx context.Context, c net.Conn, r *request) (net.Conn, bool) {
	var err error
	if ip, perr := netip.ParseAddr(r.host); perr == nil {
		r.resolved = []netip.Addr{ip}
	} else {
		r.resolved, err = p.Resolver.LookupNetIP(ctx, "ip", r.host)
	}
	if err != nil {
		p.logDecision(r, "error", "resolve-failed:"+err.Error())
		p.respond(c, http.StatusBadGateway, "resolve failed")
		return nil, false
	}
	allowed, rule := Decide(r.resolved)
	if !allowed {
		p.logDecision(r, "deny", rule)
		p.respond(c, http.StatusForbidden, rule)
		return nil, false
	}

	dctx, cancel := context.WithTimeout(ctx, dialTimeout)
	defer cancel()
	var dialErr error
	for _, a := range r.resolved {
		up, err := p.Dial(dctx, "tcp", net.JoinHostPort(a.Unmap().String(), strconv.Itoa(r.port)))
		if err == nil {
			p.logDecision(r, "allow", rule)
			return up, true
		}
		dialErr = err
	}
	p.logDecision(r, "error", "dial-failed:"+dialErr.Error())
	p.respond(c, http.StatusBadGateway, "connect failed")
	return nil, false
}

// forward sends an absolute-form request upstream in origin form, without
// the proxy's own headers, and asks the upstream to close after replying.
func forward(req *http.Request, up net.Conn) error {
	for k := range req.Header {
		if strings.HasPrefix(strings.ToLower(k), "proxy-") {
			delete(req.Header, k)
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

// relayResponse copies the upstream's reply to the client until it ends or
// goes idle. The request has been sent; nothing more flows toward the upstream.
func (p *Proxy) relayResponse(ctx context.Context, client, up net.Conn) {
	stop := context.AfterFunc(ctx, func() { client.Close(); up.Close() })
	defer stop()
	touch := func() { up.SetReadDeadline(time.Now().Add(p.idleTimeout())) }
	touch()
	copyAlive(client, up, touch)
}

func (p *Proxy) idleTimeout() time.Duration {
	if p.IdleTimeout == 0 {
		return defaultIdleTimeout
	}
	return p.IdleTimeout
}

// tunnel copies both ways until either side ends or the tunnel is idle.
// Bytes the client sent are read from pending, which holds any the request
// parser already buffered.
func (p *Proxy) tunnel(ctx context.Context, client net.Conn, pending io.Reader, up net.Conn) {
	idle := p.idleTimeout()
	stop := context.AfterFunc(ctx, func() { client.Close(); up.Close() })
	defer stop()

	touch := func() {
		d := time.Now().Add(idle)
		client.SetReadDeadline(d)
		up.SetReadDeadline(d)
	}
	touch()
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); copyAlive(up, pending, touch); closeWrite(up) }()
	go func() { defer wg.Done(); copyAlive(client, up, touch); closeWrite(client) }()
	wg.Wait()
}

// copyAlive copies src to dst, calling touch on every chunk. On a read error
// other than end of stream (including the idle deadline) it closes dst's
// connection so the opposite copy stops too.
func copyAlive(dst net.Conn, src io.Reader, touch func()) {
	buf := make([]byte, 32*1024)
	for {
		n, err := src.Read(buf)
		if n > 0 {
			touch()
			if _, werr := dst.Write(buf[:n]); werr != nil {
				dst.Close()
				return
			}
		}
		if err != nil {
			if err != io.EOF {
				dst.Close()
			}
			return
		}
	}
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
	if p.MaxConnsPerClient > 0 && p.conns[client] >= p.MaxConnsPerClient {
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

func (p *Proxy) refuseOverCap(c net.Conn, client netip.Addr) {
	r := &request{client: client}
	if p.RunIDFor != nil {
		r.runID = p.RunIDFor(client)
	}
	c.SetReadDeadline(time.Now().Add(requestHeadTimeout))
	if req, err := http.ReadRequest(bufio.NewReader(c)); err == nil {
		r.host, r.port, _ = target(req)
	}
	p.logDecision(r, "deny", "client-cap")
	p.respond(c, http.StatusTooManyRequests, "too many connections from this client")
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
	p.mu.Lock()
	defer p.mu.Unlock()
	p.Log.Write(append(line, '\n'))
}

func clientAddr(c net.Conn) netip.Addr {
	if ap, err := netip.ParseAddrPort(c.RemoteAddr().String()); err == nil {
		return ap.Addr().Unmap().WithZone("")
	}
	return netip.Addr{}
}
