// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package otlplink

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
)

const (
	defaultMaxBody = 4 << 20
	firstRedial    = time.Second
	maxRedial      = 60 * time.Second
	// maxStreams caps concurrent requests per runner connection. MaxBody
	// bounds one request; this bounds how many bodies one runner can have
	// the sink holding at once.
	maxStreams = 4
	// receiveWindow is the connection's flow-control window. net/http
	// documents a valid value as less than 4 MiB.
	receiveWindow = 4<<20 - 1
)

// Collector is the sink's side of one runner's link: it dials the runner
// and serves OTLP/HTTP on the connection it dialed.
type Collector struct {
	// Runner names the runner; everything received is handed to Handle
	// under this name, whatever the runner itself claims.
	Runner string
	// Dial connects to the runner's telemetry port.
	Dial func(ctx context.Context) (net.Conn, error)
	// Handle stores one batch of kind "logs" or "metrics". The sink
	// confirms the batch only once Handle returns nil. An error that is
	// ErrMalformed rejects the batch for good; any other asks the runner
	// to retry. Handle is called once per request, and requests on the
	// connection run concurrently (up to maxStreams at once), so it must be
	// safe for concurrent use.
	Handle func(runner, kind string, body []byte) error
	// MaxBody is the largest request body accepted, 4 MiB if zero.
	MaxBody int64
	// Log is slog.Default() if nil.
	Log *slog.Logger

	// pause waits d or until ctx is done, reporting whether ctx is still
	// live; nil is a timer. Tests replace it to see the backoff.
	pause func(ctx context.Context, d time.Duration) bool
}

// Run dials the runner, serves h2c on the connection until it breaks, and
// redials until ctx is done. A failed dial, and a connection that closes
// before serving any request, back off from 1 s doubling to 60 s; a
// connection that served a request redials after 1 s.
//
// A runner closes the connection at once when its sink record names
// another sink: tailcat can't take back a key the runner once allowed, so
// the dial itself succeeds. The collector warns about that once, and again
// only after a connection has served a request.
func (c *Collector) Run(ctx context.Context) {
	log := c.logger()
	pause := c.pause
	if pause == nil {
		pause = sleep
	}
	wait := firstRedial
	warnedClosed := false
	for {
		conn, err := c.Dial(ctx)
		failed := err != nil
		switch {
		case err == nil:
			if c.serve(ctx, conn) {
				wait = firstRedial
				warnedClosed = false
				break
			}
			failed = true
			if ctx.Err() == nil && !warnedClosed {
				log.Warn("otlplink: runner closed the telemetry connection at once; its telemetry may be off, it may not have its sink record yet, or its sink record may not name this sink", "runner", c.Runner, "retry", wait)
				warnedClosed = true
			}
		case ctx.Err() == nil:
			log.Warn("otlplink: dial runner failed", "runner", c.Runner, "err", err, "retry", wait)
		}
		if !pause(ctx, wait) {
			return
		}
		if failed {
			wait = min(2*wait, maxRedial)
		}
	}
}

// sleep waits d or until ctx is done, reporting whether ctx is still live.
func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// serve answers requests on conn until conn breaks or ctx is done, and
// reports whether any request reached the handler.
func (c *Collector) serve(ctx context.Context, conn net.Conn) (served bool) {
	var requests atomic.Bool
	// srv.Close drops the connection without waiting for handlers, so serve
	// counts them and waits: once Run returns, nothing calls Handle. A
	// request that arrives after serve stopped taking them gets a 503, which
	// the exporter retries.
	var (
		mu       sync.Mutex
		stopped  bool
		handling sync.WaitGroup
	)
	defer func() {
		mu.Lock()
		stopped = true
		mu.Unlock()
		handling.Wait()
	}()
	handler := c.handler()
	ln := &oneConnListener{conn: conn, closed: make(chan struct{})}
	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			if stopped {
				mu.Unlock()
				http.Error(w, "sink is shutting down", http.StatusServiceUnavailable)
				return
			}
			handling.Add(1)
			mu.Unlock()
			defer handling.Done()
			requests.Store(true)
			handler.ServeHTTP(w, r)
		}),
		Protocols: h2cOnly(),
		HTTP2: &http.HTTP2Config{
			MaxConcurrentStreams:          maxStreams,
			MaxReceiveBufferPerConnection: receiveWindow,
			SendPingTimeout:               pingTimeout,
			PingTimeout:                   pingTimeout,
		},
		// The listener has no further connections to give, so Serve
		// would wait forever once this one ends; closing the listener
		// when the connection closes ends Serve.
		ConnState: func(_ net.Conn, state http.ConnState) {
			if state == http.StateClosed {
				ln.Close()
			}
		},
		ErrorLog: slog.NewLogLogger(c.logger().With("runner", c.Runner).Handler(), slog.LevelWarn),
	}
	stop := context.AfterFunc(ctx, func() { srv.Close() })
	defer stop()
	srv.Serve(ln)
	// Serve returns when the listener closes; Close also drops the
	// connection if it is somehow still open.
	srv.Close()
	// A server closed before it accepted never took the connection.
	if c := ln.take(); c != nil {
		c.Close()
	}
	return requests.Load()
}

func (c *Collector) logger() *slog.Logger {
	if c.Log != nil {
		return c.Log
	}
	return slog.Default()
}

func (c *Collector) handler() http.Handler {
	maxBody := c.MaxBody
	if maxBody <= 0 {
		maxBody = defaultMaxBody
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var kind string
		switch r.URL.Path {
		case "/v1/logs":
			kind = "logs"
		case "/v1/metrics":
			kind = "metrics"
		}
		if kind == "" || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		if mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mt != "application/x-protobuf" {
			http.Error(w, "Content-Type must be application/x-protobuf", http.StatusUnsupportedMediaType)
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
		if err != nil {
			if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
				http.Error(w, "body too large", http.StatusRequestEntityTooLarge)
				return
			}
			http.Error(w, "reading body: "+err.Error(), http.StatusBadRequest)
			return
		}
		if err := c.handle(kind, body); err != nil {
			if _, ok := errors.AsType[*handlePanic](err); ok {
				c.logger().Error("otlplink: storing a batch panicked", "runner", c.Runner, "kind", kind, "panic", err)
				http.Error(w, "sink failed on this batch", http.StatusInternalServerError)
				return
			}
			if errors.Is(err, ErrMalformed) {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			c.logger().Warn("otlplink: storing a batch failed", "runner", c.Runner, "kind", kind, "err", err)
			http.Error(w, "sink cannot store the batch now", http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
}

// handle calls Handle, turning a panic into a *handlePanic. Left alone, a
// panic would make net/http reset the stream, which the exporter takes as
// "retry"; a batch that panics every time would then be retried forever,
// blocking the runner's ordered queue. Answering 500 makes the runner
// drop it instead.
func (c *Collector) handle(kind string, body []byte) (err error) {
	defer func() {
		if v := recover(); v != nil {
			err = &handlePanic{value: v}
		}
	}()
	return c.Handle(c.Runner, kind, body)
}

type handlePanic struct {
	value any
}

func (p *handlePanic) Error() string {
	return fmt.Sprint(p.value)
}

// oneConnListener yields one connection, then blocks until it is closed.
type oneConnListener struct {
	mu        sync.Mutex
	conn      net.Conn
	closed    chan struct{}
	closeOnce sync.Once
}

// take returns the connection if it has not been accepted yet.
func (l *oneConnListener) take() net.Conn {
	l.mu.Lock()
	defer l.mu.Unlock()
	c := l.conn
	l.conn = nil
	return c
}

func (l *oneConnListener) Accept() (net.Conn, error) {
	if c := l.take(); c != nil {
		return c, nil
	}
	<-l.closed
	return nil, net.ErrClosed
}

func (l *oneConnListener) Close() error {
	l.closeOnce.Do(func() { close(l.closed) })
	return nil
}

func (l *oneConnListener) Addr() net.Addr {
	return dialedAddr{}
}

// dialedAddr stands in for the listener's address: there is none, since
// the sink dialed the connection.
type dialedAddr struct{}

func (dialedAddr) Network() string { return "otlplink" }
func (dialedAddr) String() string  { return "dialed" }
