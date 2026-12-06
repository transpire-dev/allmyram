// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package otlplink

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// lockedBuffer collects a Collector's log output from several goroutines.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

// take returns what was logged so far and clears it.
func (b *lockedBuffer) take() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.buf.String()
	b.buf.Reset()
	return s
}

// runnerListener listens on loopback like a runner's telemetry port and
// hands every accepted connection to conns.
func runnerListener(t *testing.T) (net.Listener, <-chan net.Conn) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	conns := make(chan net.Conn, 8)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			conns <- c
		}
	}()
	t.Cleanup(func() {
		ln.Close()
		<-done
		close(conns)
		for c := range conns {
			c.Close()
		}
	})
	return ln, conns
}

// startCollector runs a Collector that dials addr until the test ends. Its
// log output must be empty at the end of the test unless the test took it.
func startCollector(t *testing.T, addr, runner string, handle func(runner, kind string, body []byte) error) *lockedBuffer {
	t.Helper()
	logs := &lockedBuffer{}
	c := &Collector{
		Runner: runner,
		Dial: func(ctx context.Context) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "tcp", addr)
		},
		Handle:  handle,
		MaxBody: 1 << 10,
		Log:     slog.New(slog.NewTextHandler(logs, nil)),
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		c.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("Collector.Run did not return after its context ended")
		}
		if got := logs.take(); got != "" {
			t.Errorf("unexpected collector logs:\n%s", got)
		}
	})
	return logs
}

// linkEnv is a runner-side Exporter linked to a Collector for runner "smaug".
type linkEnv struct {
	exp  *Exporter
	logs *lockedBuffer
	// conn is the runner's end of the first connection.
	conn net.Conn
	// attached yields each connection right after it is attached.
	attached <-chan net.Conn
}

func newLink(t *testing.T, handle func(runner, kind string, body []byte) error) *linkEnv {
	t.Helper()
	ln, conns := runnerListener(t)
	exp := NewExporter()
	t.Cleanup(exp.Detach)
	attached := make(chan net.Conn, 8)
	go func() {
		for c := range conns {
			exp.Attach(c)
			attached <- c
		}
	}()
	logs := startCollector(t, ln.Addr().String(), "smaug", handle)
	conn := waitAttached(t, attached)
	return &linkEnv{exp: exp, logs: logs, conn: conn, attached: attached}
}

// link returns an Exporter already connected to a Collector that passes
// what it receives to handle.
func link(t *testing.T, handle func(runner, kind string, body []byte) error) *Exporter {
	return newLink(t, handle).exp
}

func waitAttached(t *testing.T, attached <-chan net.Conn) net.Conn {
	t.Helper()
	select {
	case c := <-attached:
		return c
	case <-time.After(5 * time.Second):
		t.Fatal("the collector never connected")
		return nil
	}
}

func accept(_, _ string, _ []byte) error { return nil }

func TestSendConfirmed(t *testing.T) {
	got := make(chan string, 1)
	exp := link(t, func(runner, kind string, body []byte) error {
		got <- runner + "/" + kind + "/" + string(body)
		return nil
	})
	if err := exp.Send(t.Context(), "metrics", []byte("x")); err != nil {
		t.Fatal(err)
	}
	if g := <-got; g != "smaug/metrics/x" {
		t.Fatalf("collector got %q", g)
	}
}

func TestSendBeforeConnect(t *testing.T) {
	exp := NewExporter()
	if err := exp.Send(t.Context(), "logs", []byte("x")); !errors.Is(err, ErrNotConnected) {
		t.Fatalf("Send = %v, want ErrNotConnected", err)
	}
}

func TestDetach(t *testing.T) {
	env := newLink(t, accept)
	env.exp.Detach()
	if err := env.exp.Send(t.Context(), "logs", []byte("x")); !errors.Is(err, ErrNotConnected) {
		t.Fatalf("Send after Detach = %v, want ErrNotConnected", err)
	}
	// The collector sees its connection close and redials. The connection
	// closed before serving a request, so the collector warns as it would
	// about a runner that turned it away.
	waitAttached(t, env.attached)
	if err := env.exp.Send(t.Context(), "logs", []byte("x")); err != nil {
		t.Fatalf("Send after redial: %v", err)
	}
	if got := env.logs.take(); !strings.Contains(got, "closed the telemetry connection at once") || strings.Count(got, "\n") != 1 {
		t.Errorf("collector logs = %q, want one warning about the connection closed at once", got)
	}
}

func TestTooLarge(t *testing.T) {
	exp := link(t, func(_, _ string, body []byte) error {
		if len(body) > 1<<10 {
			t.Error("Handle called for an oversized body")
		}
		return nil
	})
	err := exp.Send(t.Context(), "logs", bytes.Repeat([]byte("x"), 1<<10+1))
	var rej *RejectedError
	if !errors.As(err, &rej) || rej.Status != http.StatusRequestEntityTooLarge {
		t.Fatalf("Send = %v, want RejectedError 413", err)
	}
	// A body of exactly MaxBody is accepted.
	if err := exp.Send(t.Context(), "logs", bytes.Repeat([]byte("x"), 1<<10)); err != nil {
		t.Fatalf("Send at MaxBody: %v", err)
	}
}

func TestHandleBusyRetries(t *testing.T) {
	env := newLink(t, func(_, _ string, _ []byte) error { return errors.New("write spool: disk full") })
	err := env.exp.Send(t.Context(), "logs", []byte("x"))
	var retry *RetryError
	if !errors.As(err, &retry) || retry.After != time.Second {
		t.Fatalf("Send = %v, want RetryError after 1s", err)
	}
	if logs := env.logs.take(); !strings.Contains(logs, "write spool: disk full") || !strings.Contains(logs, "runner=smaug") {
		t.Fatalf("collector logs = %q, want the Handle error and runner", logs)
	}
}

func TestMalformedRejected(t *testing.T) {
	exp := link(t, func(_, _ string, _ []byte) error { return errors.Join(errors.New("bad varint"), ErrMalformed) })
	err := exp.Send(t.Context(), "metrics", []byte("x"))
	var rej *RejectedError
	if !errors.As(err, &rej) || rej.Status != http.StatusBadRequest {
		t.Fatalf("Send = %v, want RejectedError 400", err)
	}
}

func TestUnknownKindRejected(t *testing.T) {
	exp := link(t, func(_, _ string, _ []byte) error {
		t.Error("Handle called for an unknown kind")
		return nil
	})
	err := exp.Send(t.Context(), "traces", []byte("x"))
	var rej *RejectedError
	if !errors.As(err, &rej) || rej.Status != http.StatusNotFound {
		t.Fatalf("Send = %v, want RejectedError 404", err)
	}
}

func TestSendTimesOut(t *testing.T) {
	release := make(chan struct{})
	exp := link(t, func(_, _ string, body []byte) error {
		if string(body) == "slow" {
			<-release
		}
		return nil
	})
	defer close(release)
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if err := exp.Send(ctx, "logs", []byte("slow")); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Send = %v, want context.DeadlineExceeded", err)
	}
	// A request the caller gave up on leaves the connection attached.
	if err := exp.Send(t.Context(), "logs", []byte("fast")); err != nil {
		t.Fatalf("Send after a timed-out Send: %v", err)
	}
}

func TestHandlePanicRejected(t *testing.T) {
	env := newLink(t, func(_, _ string, body []byte) error {
		if string(body) == "poison" {
			panic("decoder bug")
		}
		return nil
	})
	err := env.exp.Send(t.Context(), "logs", []byte("poison"))
	var rej *RejectedError
	if !errors.As(err, &rej) || rej.Status != http.StatusInternalServerError {
		t.Fatalf("Send of a batch Handle panics on = %v, want RejectedError 500", err)
	}
	logs := env.logs.take()
	if strings.Count(logs, "level=ERROR") != 1 || !strings.Contains(logs, "decoder bug") || !strings.Contains(logs, "runner=smaug") {
		t.Fatalf("collector logs = %q, want one error with the panic and runner", logs)
	}
	if err := env.exp.Send(t.Context(), "logs", []byte("x")); err != nil {
		t.Fatalf("Send after a panicking batch: %v", err)
	}
	select {
	case <-env.attached:
		t.Fatal("the collector redialed; a panicking batch must keep the connection")
	default:
	}
}

// TestStreamResetKeepsConnection uses a bare h2c server, since the
// Collector's handler never resets a stream on its own.
func TestStreamResetKeepsConnection(t *testing.T) {
	exp := rawSink(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if string(body) == "abort" {
			panic(http.ErrAbortHandler) // the server resets this stream only
		}
	})
	err := exp.Send(t.Context(), "logs", []byte("abort"))
	var retry *RetryError
	if !errors.As(err, &retry) || retry.After != time.Second {
		t.Fatalf("Send on a reset stream = %v, want RetryError after 1s", err)
	}
	if err := exp.Send(t.Context(), "logs", []byte("x")); err != nil {
		t.Fatalf("Send after a reset stream: %v", err)
	}
}

func TestConcurrentStreamsCapped(t *testing.T) {
	entered := make(chan struct{}, maxStreams+1)
	release := make(chan struct{})
	exp := link(t, func(_, _ string, body []byte) error {
		entered <- struct{}{}
		if string(body) == "hold" {
			<-release
		}
		return nil
	})
	// The server's SETTINGS frame, which carries the limit, comes before
	// any response on the connection, so once one Send has finished the
	// client knows the limit and waits instead of having the server
	// refuse the fifth stream.
	if err := exp.Send(t.Context(), "logs", []byte("settings")); err != nil {
		t.Fatal(err)
	}
	<-entered
	held := make(chan error, maxStreams)
	for range maxStreams {
		go func() { held <- exp.Send(t.Context(), "logs", []byte("hold")) }()
	}
	for range maxStreams {
		<-entered
	}

	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	if err := exp.Send(ctx, "logs", []byte("fifth")); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("fifth concurrent Send = %v, want it to wait until its deadline", err)
	}
	select {
	case <-entered:
		t.Fatal("the collector read a fifth concurrent request")
	default:
	}

	close(release)
	for range maxStreams {
		if err := <-held; err != nil {
			t.Fatalf("held Send: %v", err)
		}
	}
	if err := exp.Send(t.Context(), "logs", []byte("x")); err != nil {
		t.Fatalf("Send once streams are free: %v", err)
	}
}

func TestReconnectAfterBreak(t *testing.T) {
	got := make(chan string, 1)
	env := newLink(t, func(runner, kind string, body []byte) error { got <- string(body); return nil })
	if err := env.exp.Send(t.Context(), "logs", []byte("before")); err != nil {
		t.Fatal(err)
	}
	<-got

	env.conn.Close() // the runner's end breaks, as a dying tailcat path would

	if err := env.exp.Send(t.Context(), "logs", []byte("lost")); !errors.Is(err, ErrNotConnected) {
		t.Fatalf("Send on a broken connection = %v, want ErrNotConnected", err)
	}
	waitAttached(t, env.attached)
	if err := env.exp.Send(t.Context(), "logs", []byte("after")); err != nil {
		t.Fatalf("Send after redial: %v", err)
	}
	if g := <-got; g != "after" {
		t.Fatalf("collector got %q", g)
	}
}

func TestAttachReplaces(t *testing.T) {
	ln, conns := runnerListener(t)
	exp := NewExporter()
	t.Cleanup(exp.Detach)
	got := make(chan string, 2)
	handle := func(runner, _ string, _ []byte) error { got <- runner; return nil }

	startCollector(t, ln.Addr().String(), "first", handle)
	first := waitAttached(t, conns)
	exp.Attach(first)
	if err := exp.Send(t.Context(), "logs", []byte("x")); err != nil {
		t.Fatal(err)
	}
	if g := <-got; g != "first" {
		t.Fatalf("first Send reached %q", g)
	}

	startCollector(t, ln.Addr().String(), "second", handle)
	second := waitAttached(t, conns)
	exp.Attach(second)
	if _, err := first.Read(make([]byte, 1)); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("read on the replaced connection = %v, want net.ErrClosed", err)
	}
	if err := exp.Send(t.Context(), "logs", []byte("x")); err != nil {
		t.Fatal(err)
	}
	if g := <-got; g != "second" {
		t.Fatalf("Send after the second Attach reached %q", g)
	}
}

// prefaceRecorder keeps the first bytes the Exporter writes on its connection.
type prefaceRecorder struct {
	net.Conn
	mu      sync.Mutex
	written []byte
}

func (r *prefaceRecorder) Write(p []byte) (int, error) {
	r.mu.Lock()
	if len(r.written) < 64 {
		r.written = append(r.written, p...)
	}
	r.mu.Unlock()
	return r.Conn.Write(p)
}

func TestHTTP2(t *testing.T) {
	ln, conns := runnerListener(t)
	exp := NewExporter()
	t.Cleanup(exp.Detach)
	startCollector(t, ln.Addr().String(), "smaug", accept)
	rec := &prefaceRecorder{Conn: waitAttached(t, conns)}
	exp.Attach(rec)
	if err := exp.Send(t.Context(), "logs", []byte("x")); err != nil {
		t.Fatal(err)
	}
	const preface = "PRI * HTTP/2.0\r\n\r\nSM\r\n\r\n"
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if !bytes.HasPrefix(rec.written, []byte(preface)) {
		t.Fatalf("exporter began with %q, want the HTTP/2 client preface", rec.written)
	}
}

func TestCollectorRedialsAfterDialFailure(t *testing.T) {
	ln, conns := runnerListener(t)
	logs := &lockedBuffer{}
	var mu sync.Mutex
	dials := 0
	c := &Collector{
		Runner: "smaug",
		Dial: func(ctx context.Context) (net.Conn, error) {
			mu.Lock()
			dials++
			n := dials
			mu.Unlock()
			if n == 1 {
				return nil, errors.New("no route to smaug")
			}
			var d net.Dialer
			return d.DialContext(ctx, "tcp", ln.Addr().String())
		},
		Handle: accept,
		Log:    slog.New(slog.NewTextHandler(logs, nil)),
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		c.Run(ctx)
	}()
	waitAttached(t, conns)
	cancel()
	<-done
	if got := logs.take(); !strings.Contains(got, "no route to smaug") || !strings.Contains(got, "retry=1s") {
		t.Fatalf("collector logs = %q, want the dial error and a 1s retry", got)
	}
}

func TestCollectorHandler(t *testing.T) {
	logs := &lockedBuffer{}
	var handled []string
	c := &Collector{
		Runner: "smaug",
		Handle: func(_, kind string, body []byte) error {
			handled = append(handled, kind+"/"+string(body))
			return nil
		},
		Log: slog.New(slog.NewTextHandler(logs, nil)),
	}
	h := c.handler()
	cases := []struct {
		name, method, path, contentType string
		body                            string
		want                            int
	}{
		{"logs", http.MethodPost, "/v1/logs", "application/x-protobuf", "a", http.StatusOK},
		{"metrics", http.MethodPost, "/v1/metrics", "application/x-protobuf", "b", http.StatusOK},
		{"traces", http.MethodPost, "/v1/traces", "application/x-protobuf", "c", http.StatusNotFound},
		{"get", http.MethodGet, "/v1/logs", "application/x-protobuf", "", http.StatusNotFound},
		{"json", http.MethodPost, "/v1/logs", "application/json", "{}", http.StatusUnsupportedMediaType},
		{"no content type", http.MethodPost, "/v1/logs", "", "d", http.StatusUnsupportedMediaType},
		{"over default MaxBody", http.MethodPost, "/v1/logs", "application/x-protobuf", strings.Repeat("x", 4<<20+1), http.StatusRequestEntityTooLarge},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			if tc.contentType != "" {
				req.Header.Set("Content-Type", tc.contentType)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Fatalf("status = %d, want %d", rec.Code, tc.want)
			}
			if tc.want == http.StatusOK && rec.Body.Len() != 0 {
				t.Fatalf("200 body = %q, want empty", rec.Body.String())
			}
		})
	}
	if got := strings.Join(handled, ","); got != "logs/a,metrics/b" {
		t.Fatalf("Handle saw %q", got)
	}
	if got := logs.take(); got != "" {
		t.Fatalf("unexpected logs:\n%s", got)
	}
}

func TestRetryAfter(t *testing.T) {
	for _, tc := range []struct {
		header string
		want   time.Duration
	}{
		{"", time.Second},
		{"7", 7 * time.Second},
		{"0", time.Second},
		{"-3", time.Second},
		{"soon", time.Second},
	} {
		if got := retryAfter(tc.header); got != tc.want {
			t.Errorf("retryAfter(%q) = %v, want %v", tc.header, got, tc.want)
		}
	}
	date := time.Now().Add(30 * time.Second).UTC().Format(http.TimeFormat)
	if got := retryAfter(date); got < 25*time.Second || got > 30*time.Second {
		t.Errorf("retryAfter(%q) = %v, want about 30s", date, got)
	}
}

// rawSink returns an Exporter attached to a bare h2c server running
// handler, for answers the Collector never gives.
func rawSink(t *testing.T, handler http.HandlerFunc) *Exporter {
	t.Helper()
	// The server must be serving before Attach, because a pipe has no
	// buffer for the client's HTTP/2 preface.
	srvConn, cliConn := net.Pipe()
	srv := &http.Server{Protocols: h2cOnly(), Handler: handler}
	served := make(chan struct{})
	go func() {
		defer close(served)
		srv.Serve(&oneConnListener{conn: srvConn, closed: make(chan struct{})})
	}()
	exp := NewExporter()
	exp.Attach(cliConn)
	t.Cleanup(func() {
		exp.Detach()
		srv.Close()
		<-served
	})
	return exp
}

func TestRetryStatuses(t *testing.T) {
	for _, status := range []int{429, 502, 503, 504} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			exp := rawSink(t, func(w http.ResponseWriter, r *http.Request) {
				io.Copy(io.Discard, r.Body)
				w.Header().Set("Retry-After", "5")
				w.WriteHeader(status)
			})
			err := exp.Send(t.Context(), "logs", []byte("x"))
			var retry *RetryError
			if !errors.As(err, &retry) || retry.After != 5*time.Second {
				t.Errorf("Send = %v, want RetryError after 5s", err)
			}
		})
	}
}

// A runner whose sink record names another sink accepts the collector's
// connection and closes it at once. The collector backs off from 1 s
// doubling to 60 s on such connections and warns once, until a connection
// serves a request, which resets both.
func TestCollectorBacksOffFromConnectionsClosedAtOnce(t *testing.T) {
	ln, conns := runnerListener(t)
	const closeAtOnce, serveOne = false, true
	script := []bool{
		closeAtOnce, closeAtOnce, closeAtOnce, closeAtOnce, closeAtOnce, closeAtOnce, closeAtOnce, closeAtOnce,
		serveOne, closeAtOnce, closeAtOnce,
	}
	go func() {
		for _, serve := range script {
			c, ok := <-conns
			if !ok {
				return
			}
			if !serve {
				c.Close()
				continue
			}
			exp := NewExporter()
			exp.Attach(c)
			if err := exp.Send(context.Background(), "logs", []byte("x")); err != nil {
				t.Errorf("Send on the served connection: %v", err)
			}
			exp.Detach()
		}
	}()
	logs := &lockedBuffer{}
	var mu sync.Mutex
	var waits []time.Duration
	dials := 0
	scriptDone := make(chan struct{})
	c := &Collector{
		Runner: "smaug",
		Dial: func(ctx context.Context) (net.Conn, error) {
			mu.Lock()
			dials++
			n := dials
			mu.Unlock()
			if n > len(script) {
				close(scriptDone)
				<-ctx.Done()
				return nil, ctx.Err()
			}
			var d net.Dialer
			return d.DialContext(ctx, "tcp", ln.Addr().String())
		},
		Handle: accept,
		Log:    slog.New(slog.NewTextHandler(logs, nil)),
		pause: func(ctx context.Context, d time.Duration) bool {
			mu.Lock()
			waits = append(waits, d)
			mu.Unlock()
			return ctx.Err() == nil
		},
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		c.Run(ctx)
	}()
	select {
	case <-scriptDone:
	case <-time.After(10 * time.Second):
		t.Fatal("the collector did not dial through the script")
	}
	cancel()
	<-done
	s := time.Second
	want := []time.Duration{1 * s, 2 * s, 4 * s, 8 * s, 16 * s, 32 * s, 60 * s, 60 * s, 1 * s, 1 * s, 2 * s}
	mu.Lock()
	got := waits[:min(len(waits), len(want))]
	mu.Unlock()
	if !slices.Equal(got, want) {
		t.Errorf("waits between dials = %v, want %v", got, want)
	}
	out := logs.take()
	const warning = "runner closed the telemetry connection at once; its telemetry may be off, it may not have its sink record yet, or its sink record may not name this sink"
	if n := strings.Count(out, warning); n != 2 || strings.Count(out, "\n") != 2 || !strings.Contains(out, "runner=smaug") {
		t.Errorf("collector logs = %q, want the warning twice for smaug: once at first, once after the served connection", out)
	}
}

func closed(c <-chan struct{}) bool {
	select {
	case <-c:
		return true
	default:
		return false
	}
}

// Attached fires when a connection is attached, and at once while one is.
func TestAttached(t *testing.T) {
	ln, conns := runnerListener(t)
	exp := NewExporter()
	t.Cleanup(exp.Detach)
	waiting := exp.Attached()
	if closed(waiting) {
		t.Fatal("Attached fired with no connection")
	}
	startCollector(t, ln.Addr().String(), "smaug", accept)
	exp.Attach(waitAttached(t, conns))
	select {
	case <-waiting:
	case <-time.After(5 * time.Second):
		t.Fatal("Attached did not fire on Attach")
	}
	if !closed(exp.Attached()) {
		t.Error("Attached does not fire at once while a connection is attached")
	}
	if err := exp.Send(t.Context(), "logs", []byte("x")); err != nil {
		t.Fatal(err)
	}

	exp.Detach()
	waiting = exp.Attached()
	if closed(waiting) {
		t.Fatal("Attached fired after Detach")
	}
	// The collector sees its connection close and redials.
	exp.Attach(waitAttached(t, conns))
	select {
	case <-waiting:
	case <-time.After(5 * time.Second):
		t.Fatal("Attached did not fire on the second Attach")
	}
}

// Run returns only after every handler it started has returned, so a caller
// that closes the handler's store once Run returns never races a write.
func TestRunWaitsForHandlers(t *testing.T) {
	ln, conns := runnerListener(t)
	exp := NewExporter()
	t.Cleanup(exp.Detach)
	attached := make(chan net.Conn, 8)
	go func() {
		for c := range conns {
			exp.Attach(c)
			attached <- c
		}
	}()
	entered := make(chan struct{})
	release := make(chan struct{})
	c := &Collector{
		Runner: "smaug",
		Dial: func(ctx context.Context) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "tcp", ln.Addr().String())
		},
		Handle: func(_, _ string, _ []byte) error {
			close(entered)
			<-release
			return nil
		},
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		c.Run(ctx)
	}()
	waitAttached(t, attached)
	go exp.Send(t.Context(), "metrics", []byte("x"))
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the handler was never called")
	}
	cancel()
	select {
	case <-done:
		close(release)
		t.Fatal("Run returned while a handler was still running")
	case <-time.After(200 * time.Millisecond):
	}
	close(release)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after its handler did")
	}
}
