// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

// Command fakeserve stands in for `allmyram serve` in HoardKit's tests. It
// speaks the serve contract (docs/reference/serve-api.md)
// on the network: the ready line, the token, Host and Origin checks, JSON
// answers and the /v1/events WebSocket with pings. What it answers comes
// from a scenario file given as --config, so the Swift tests decide every
// answer; the logic under test stays in HoardKit.
//
// Usage: fakeserve serve --config SCENARIO.json [--listen 127.0.0.1:0]
//
// The scenario is a JSON object:
//
//	routes            "METHOD /path" -> {"status": N, "body": JSON}, for any
//	                  query; "METHOD /path?QUERY" answers that query alone,
//	                  as written in the request, in place of the path's
//	                  route. Anything else is 404. A route for
//	                  "GET /v1/events" answers instead of the WebSocket.
//	                  A route's "delay_ms" holds its answer that long, at
//	                  most 5000, or until the request ends; its
//	                  "hold_file" holds it until that file exists, or
//	                  until the request ends.
//	events            event lines sent to each viewer as it connects
//	ping_interval_ms  how often to ping each viewer; 0 for never
//	ping_timeout_ms   how long a ping may wait for its pong before the
//	                  viewer is closed
//	unread            never read from a viewer, so its pings get no pong
//	                  (coder/websocket answers pings only while reading);
//	                  use with ping_interval_ms 0
//	exit_before_ready exit at once with this status, before the ready line
//	ready_line        print this line instead of the ready line
//	no_ready          print no ready line at all
//	silent            write nothing on stderr
//	starts_file       a file to which each start appends one line, and
//	                  "eof" when its input ends or "signal" on SIGINT or
//	                  SIGTERM
//	now               the moment the scenario was written for; every time in
//	                  its routes and events moves by the same amount, so
//	                  that this moment is when fakeserve starts. Without
//	                  it, times stay as written
//	version           the version the ready line gives; "fake" without it
//	release_file      once its input ends, wait for this file to exist
//	                  before exiting
//
// Control endpoints, which need the token too:
//
//	POST /fake/send          the body, one event line, goes to every viewer; a
//	                         viewer 256 behind is closed with 1013, as serve does
//	POST /fake/route?key=K&status=N[&hold=FILE]  the body becomes route K's
//	                         answer, given once FILE exists if hold is set
//	POST /fake/close?code=N  close every viewer with status N
//	POST /fake/exit?status=N exit with status N after answering, saying so
//	                         on stderr
//	GET  /fake/log           what was asked, logged as it arrives:
//	                         {"requests":[...],"viewers":N,"connections":N,"args":[...]}
//
// It exits 0 when its standard input ends, and on SIGINT or SIGTERM.
package main

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/coder/websocket"
)

// methodPattern is an HTTP method as routes name them.
var methodPattern = regexp.MustCompile(`^[A-Z]+$`)

// validRouteKey reports whether a route key is METHOD /path, the form a
// request is looked up by.
func validRouteKey(key string) bool {
	method, path, _ := strings.Cut(key, " ")
	return methodPattern.MatchString(method) && strings.HasPrefix(path, "/")
}

// waitFor returns once the file exists, or ctx ends; at once for no file.
// The tests create it to let fakeserve go on, so what they check never
// hangs on time.
func waitFor(ctx context.Context, file string) {
	for file != "" && ctx.Err() == nil {
		if _, err := os.Stat(file); err == nil {
			return
		}
		select {
		case <-ctx.Done():
		case <-time.After(5 * time.Millisecond):
		}
	}
}

type route struct {
	Status   int             `json:"status"`
	Body     json.RawMessage `json:"body"`
	HoldFile string          `json:"hold_file"`
	DelayMS  int             `json:"delay_ms"`
}

// maxDelayMS bounds a route's delay: long enough for a viewer to show it
// waits, short enough that a test never holds a machine for long.
const maxDelayMS = 5000

// check refuses a scenario a run could hang on, or that names a route no
// request can match.
func (sc scenario) check() error {
	for key, rt := range sc.Routes {
		if !validRouteKey(key) {
			return fmt.Errorf("route %q is not METHOD /path", key)
		}
		if rt.DelayMS < 0 || rt.DelayMS > maxDelayMS {
			return fmt.Errorf("route %q: delay_ms %d is not 0 to %d", key, rt.DelayMS, maxDelayMS)
		}
	}
	return nil
}

type scenario struct {
	Routes          map[string]route `json:"routes"`
	Events          []string         `json:"events"`
	PingIntervalMS  int              `json:"ping_interval_ms"`
	PingTimeoutMS   int              `json:"ping_timeout_ms"`
	Unread          bool             `json:"unread"`
	ExitBeforeReady *int             `json:"exit_before_ready"`
	ReadyLine       string           `json:"ready_line"`
	NoReady         bool             `json:"no_ready"`
	Silent          bool             `json:"silent"`
	StartsFile      string           `json:"starts_file"`
	ReleaseFile     string           `json:"release_file"`
	Now             string           `json:"now"`
	Version         string           `json:"version"`
}

// route is the answer to a request: the route of its exact query, else
// the route of its path. A path with a "?" in it, which only an escaped
// one gives, has none, since "?" in a key starts its query.
func (sc *scenario) route(method, path, rawQuery string) (route, bool) {
	if strings.Contains(path, "?") {
		return route{}, false
	}
	if rawQuery != "" {
		if rt, ok := sc.Routes[method+" "+path+"?"+rawQuery]; ok {
			return rt, true
		}
	}
	rt, ok := sc.Routes[method+" "+path]
	return rt, ok
}

// scenarioTime is a time as the API writes it, or an output frame's time in
// nanoseconds since the epoch.
var scenarioTime = regexp.MustCompile(`"\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d+)?Z"|"time"\s*:\s*\d{19}\b`)

// moveTo moves every time in the routes and events so that the scenario's
// "now" falls on now.
func (sc *scenario) moveTo(now time.Time) error {
	if sc.Now == "" {
		return nil
	}
	written, err := time.Parse(time.RFC3339Nano, sc.Now)
	if err != nil {
		return err
	}
	by := now.Sub(written)
	move := func(m string) string {
		if _, digits, ok := strings.Cut(m, `"time"`); ok {
			ns, err := strconv.ParseInt(strings.TrimLeft(digits, ": \t\r\n"), 10, 64)
			if err != nil {
				return m
			}
			return `"time":` + strconv.FormatInt(ns+int64(by), 10)
		}
		t, err := time.Parse(time.RFC3339Nano, strings.Trim(m, `"`))
		if err != nil {
			return m
		}
		return t.Add(by).UTC().Format(`"2006-01-02T15:04:05.000000000Z"`)
	}
	for key, rt := range sc.Routes {
		rt.Body = json.RawMessage(scenarioTime.ReplaceAllStringFunc(string(rt.Body), move))
		sc.Routes[key] = rt
	}
	for i, e := range sc.Events {
		sc.Events[i] = scenarioTime.ReplaceAllStringFunc(e, move)
	}
	return nil
}

type logged struct {
	Method  string `json:"method"`
	Path    string `json:"path"`
	Query   string `json:"query"`
	TokenOK bool   `json:"token_ok"`
	Status  int    `json:"status"`
}

type viewer struct {
	conn *websocket.Conn
	send chan string
}

type server struct {
	sc     scenario
	token  string
	listen string
	args   []string

	mu          sync.Mutex
	requests    []logged
	viewers     map[*viewer]bool
	connections int
}

// readyVersion is the version the ready line gives.
func (sc *scenario) readyVersion() string {
	if sc.Version == "" {
		return "fake"
	}
	return sc.Version
}

func main() {
	if len(os.Args) < 2 || os.Args[1] != "serve" {
		fmt.Fprintln(os.Stderr, "usage: fakeserve serve --config SCENARIO.json [--listen ADDR]")
		os.Exit(2)
	}
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	config := fs.String("config", "", "the scenario file")
	listen := fs.String("listen", "127.0.0.1:0", "the address to listen on")
	_ = fs.Parse(os.Args[2:])

	var sc scenario
	b, err := os.ReadFile(*config)
	if err != nil {
		fmt.Fprintln(os.Stderr, "fakeserve:", err)
		os.Exit(1)
	}
	if err := json.Unmarshal(b, &sc); err != nil {
		fmt.Fprintln(os.Stderr, "fakeserve: scenario:", err)
		os.Exit(1)
	}
	if err := sc.moveTo(time.Now()); err != nil {
		fmt.Fprintln(os.Stderr, "fakeserve: scenario: now:", err)
		os.Exit(1)
	}
	if err := sc.check(); err != nil {
		fmt.Fprintln(os.Stderr, "fakeserve: scenario:", err)
		os.Exit(1)
	}
	note := func(line string) {
		if sc.StartsFile == "" {
			return
		}
		f, err := os.OpenFile(sc.StartsFile, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err == nil {
			fmt.Fprintln(f, line)
			f.Close()
		}
	}
	note(time.Now().UTC().Format(time.RFC3339Nano))
	if sc.ExitBeforeReady != nil {
		if !sc.Silent {
			fmt.Fprintln(os.Stderr, "fakeserve: exiting before ready, as the scenario says")
		}
		os.Exit(*sc.ExitBeforeReady)
	}

	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		fmt.Fprintln(os.Stderr, "fakeserve:", err)
		os.Exit(1)
	}
	raw := make([]byte, 32)
	_, _ = rand.Read(raw)
	s := &server{
		sc: sc, token: base64.RawURLEncoding.EncodeToString(raw), listen: ln.Addr().String(),
		args: os.Args[1:], viewers: map[*viewer]bool{},
	}
	ready, _ := json.Marshal(map[string]string{"listen": s.listen, "token": s.token, "version": sc.readyVersion()})
	switch {
	case sc.NoReady:
	case sc.ReadyLine != "":
		fmt.Fprintln(os.Stdout, sc.ReadyLine)
	default:
		fmt.Fprintf(os.Stdout, "%s\n", ready)
	}
	if !sc.Silent {
		fmt.Fprintln(os.Stderr, "fakeserve: a warning on stderr, as serve gives")
	}

	go func() {
		_, _ = io.Copy(io.Discard, os.Stdin)
		note("eof")
		waitFor(context.Background(), sc.ReleaseFile)
		os.Exit(0)
	}()
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		<-sig
		note("signal")
		os.Exit(0)
	}()
	_ = http.Serve(ln, s)
}

func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	tokenOK := subtle.ConstantTimeCompare([]byte(r.Header.Get("Allmyram-Token")), []byte(s.token)) == 1
	status := s.check(r, tokenOK)
	// The route is taken as the request is logged, so a test that sees the
	// request in the log may change the route without changing this answer.
	s.mu.Lock()
	s.requests = append(s.requests, logged{r.Method, r.URL.Path, r.URL.RawQuery, tokenOK, status})
	rt, routed := s.sc.route(r.Method, r.URL.Path, r.URL.RawQuery)
	s.mu.Unlock()
	if status != 0 {
		writeError(w, status, http.StatusText(status))
		return
	}
	switch {
	case routed:
		waitFor(r.Context(), rt.HoldFile)
		select {
		case <-r.Context().Done():
			return
		case <-time.After(time.Duration(rt.DelayMS) * time.Millisecond):
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(rt.Status)
		_, _ = w.Write(rt.Body)
	case r.URL.Path == "/v1/events":
		s.events(w, r)
	case r.URL.Path == "/fake/send":
		b, _ := io.ReadAll(r.Body)
		s.each(func(v *viewer) {
			select {
			case v.send <- string(b):
			default:
				go v.conn.Close(websocket.StatusTryAgainLater, "too far behind")
			}
		})
		w.WriteHeader(204)
	case r.URL.Path == "/fake/route":
		b, _ := io.ReadAll(r.Body)
		code, err := strconv.Atoi(r.URL.Query().Get("status"))
		if err != nil || code < 100 || code > 599 || !validRouteKey(r.URL.Query().Get("key")) {
			writeError(w, 400, "a route needs a key of METHOD /path and a status from 100 to 599")
			return
		}
		s.mu.Lock()
		if s.sc.Routes == nil {
			s.sc.Routes = map[string]route{}
		}
		s.sc.Routes[r.URL.Query().Get("key")] = route{Status: code, Body: b, HoldFile: r.URL.Query().Get("hold")}
		s.mu.Unlock()
		w.WriteHeader(204)
	case r.URL.Path == "/fake/close":
		code, _ := strconv.Atoi(r.URL.Query().Get("code"))
		s.each(func(v *viewer) { go v.conn.Close(websocket.StatusCode(code), "closed by the test") })
		w.WriteHeader(204)
	case r.URL.Path == "/fake/exit":
		code, _ := strconv.Atoi(r.URL.Query().Get("status"))
		w.WriteHeader(204)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		go func() {
			time.Sleep(50 * time.Millisecond)
			if !s.sc.Silent {
				fmt.Fprintf(os.Stderr, "fakeserve: exiting with status %d, as asked\n", code)
			}
			os.Exit(code)
		}()
	case r.URL.Path == "/fake/log":
		s.mu.Lock()
		b, _ := json.Marshal(map[string]any{
			"requests": s.requests, "viewers": len(s.viewers), "connections": s.connections, "args": s.args,
		})
		s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(b)
	default:
		writeError(w, 404, "no such path")
	}
}

// check gives the contract's refusal for r, or 0.
func (s *server) check(r *http.Request, tokenOK bool) int {
	if !tokenOK {
		return 401
	}
	_, port, _ := net.SplitHostPort(s.listen)
	if r.Host != s.listen && r.Host != "localhost:"+port {
		return 403
	}
	if _, ok := r.Header["Origin"]; ok {
		return 403
	}
	return 0
}

func writeError(w http.ResponseWriter, status int, words string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	b, _ := json.Marshal(map[string]string{"error": words})
	_, _ = w.Write(b)
}

func (s *server) each(f func(*viewer)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for v := range s.viewers {
		f(v)
	}
}

func (s *server) events(w http.ResponseWriter, r *http.Request) {
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	v := &viewer{conn: conn, send: make(chan string, 256)}
	s.mu.Lock()
	s.viewers[v] = true
	s.connections++
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.viewers, v)
		s.mu.Unlock()
		conn.CloseNow()
	}()

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	if !s.sc.Unread {
		// Reading answers the viewer's pings, takes our pongs, and sees the
		// viewer leave. Its messages are ignored, as serve ignores them.
		go func() {
			defer cancel()
			for {
				if _, _, err := conn.Read(ctx); err != nil {
					return
				}
			}
		}()
	}

	for _, line := range s.sc.Events {
		if conn.Write(ctx, websocket.MessageText, []byte(line)) != nil {
			return
		}
	}
	var tick <-chan time.Time
	if s.sc.PingIntervalMS > 0 {
		t := time.NewTicker(time.Duration(s.sc.PingIntervalMS) * time.Millisecond)
		defer t.Stop()
		tick = t.C
	}
	for {
		select {
		case <-ctx.Done():
			return
		case line := <-v.send:
			if conn.Write(ctx, websocket.MessageText, []byte(line)) != nil {
				return
			}
		case <-tick:
			pctx, stop := context.WithTimeout(ctx, time.Duration(s.sc.PingTimeoutMS)*time.Millisecond)
			err := conn.Ping(pctx)
			stop()
			if err != nil {
				conn.Close(websocket.StatusPolicyViolation, "no pong")
				return
			}
		}
	}
}
