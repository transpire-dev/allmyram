// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

// Package otlplink carries OTLP/HTTP between a runner and the sink over a
// connection the sink dialed. The sink's Collector dials the runner and
// serves HTTP on that connection; the runner's Exporter sends its requests
// as the HTTP client on it. Both speak HTTP/2 without TLS (h2c), since
// tailcat already encrypts the connection.
package otlplink

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"sync"
	"time"
)

var (
	// ErrNotConnected means no sink connection is attached, or the attached
	// one broke.
	ErrNotConnected = errors.New("otlplink: no sink connected")
	// ErrMalformed marks a Collector Handle error for a body that does not
	// parse; the Collector answers it with 400 so the runner drops the batch.
	ErrMalformed = errors.New("otlplink: malformed OTLP body")
)

// RetryError is the sink saying "later" (429, 502, 503 or 504).
type RetryError struct {
	// After is how long to wait, from Retry-After, or 1 s without one.
	After time.Duration
}

func (e *RetryError) Error() string {
	return fmt.Sprintf("otlplink: sink busy, retry after %v", e.After)
}

// RejectedError is any other non-200 answer: the sink will never accept
// this batch.
type RejectedError struct {
	Status int
}

func (e *RejectedError) Error() string {
	return fmt.Sprintf("otlplink: sink rejected the batch: %d %s", e.Status, http.StatusText(e.Status))
}

const (
	// pingTimeout is both how long a quiet connection waits before pinging
	// and how long it waits for the answer, so a dead path is noticed
	// within 30 s.
	pingTimeout = 15 * time.Second
	// defaultRetryAfter is the wait when the sink gives no Retry-After.
	defaultRetryAfter = time.Second
)

// h2cOnly is the protocol set for both ends: HTTP/2 without TLS, nothing else.
func h2cOnly() *http.Protocols {
	var p http.Protocols
	p.SetUnencryptedHTTP2(true)
	return &p
}

// Exporter sends OTLP requests on the one sink connection attached to it.
type Exporter struct {
	mu sync.Mutex
	cc *http.ClientConn
	// attached is closed by the next Attach that leaves a connection
	// attached.
	attached chan struct{}
}

func NewExporter() *Exporter {
	return &Exporter{attached: make(chan struct{})}
}

// Attached returns a channel that is closed once a connection is attached:
// at once if one is now, otherwise at the next Attach. A sender that got
// ErrNotConnected waits on it instead of trying again on a timer.
func (e *Exporter) Attached() <-chan struct{} {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.cc != nil {
		now := make(chan struct{})
		close(now)
		return now
	}
	return e.attached
}

// Attach makes c the one connection the exporter sends on, closing the
// previous one.
func (e *Exporter) Attach(c net.Conn) {
	cc, err := newClientConn(c)
	if err != nil {
		// Writing the HTTP/2 preface failed, so the connection is already
		// dead; the sink will redial.
		c.Close()
		cc = nil
	}
	e.mu.Lock()
	old := e.cc
	e.cc = cc
	if cc != nil {
		close(e.attached)
		e.attached = make(chan struct{})
	}
	e.mu.Unlock()
	if old != nil {
		old.Close()
	}
}

// newClientConn starts an HTTP/2 client on c. A Transport only reaches a
// connection by dialing, so each connection gets its own Transport whose
// dial yields c once and fails after, so the client can never stray to
// another connection.
func newClientConn(c net.Conn) (*http.ClientConn, error) {
	var once sync.Once
	t := &http.Transport{
		Protocols: h2cOnly(),
		// WriteByteTimeout also bounds the preface NewClientConn writes,
		// so Attach cannot hang on a peer that never reads.
		HTTP2: &http.HTTP2Config{
			SendPingTimeout:  pingTimeout,
			PingTimeout:      pingTimeout,
			WriteByteTimeout: pingTimeout,
		},
		DialContext: func(context.Context, string, string) (net.Conn, error) {
			conn := net.Conn(nil)
			once.Do(func() { conn = c })
			if conn == nil {
				return nil, ErrNotConnected
			}
			return conn, nil
		},
	}
	return t.NewClientConn(context.Background(), "http", "sink:4318")
}

// Detach closes the attached connection, if any.
func (e *Exporter) Detach() {
	e.mu.Lock()
	cc := e.cc
	e.cc = nil
	e.mu.Unlock()
	if cc != nil {
		cc.Close()
	}
}

// detachIf detaches cc unless a newer connection has replaced it.
func (e *Exporter) detachIf(cc *http.ClientConn) {
	e.mu.Lock()
	current := e.cc == cc
	if current {
		e.cc = nil
	}
	e.mu.Unlock()
	if current {
		cc.Close()
	}
}

// Send POSTs body to /v1/<kind> and returns nil once the sink answers 200.
// When the connection itself has failed, Send detaches it and returns
// ErrNotConnected. A request that failed on its own while the connection
// lives on (its stream was reset) gives a *RetryError. Other answers from
// the sink give a *RetryError or a *RejectedError.
func (e *Exporter) Send(ctx context.Context, kind string, body []byte) error {
	e.mu.Lock()
	cc := e.cc
	e.mu.Unlock()
	if cc == nil {
		return ErrNotConnected
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://sink/v1/"+kind, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-protobuf")
	resp, err := cc.RoundTrip(req)
	if err != nil {
		// The caller giving up says nothing about the connection.
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		// The HTTP/2 client marks the connection closed before it fails
		// the streams on it, so Err already tells a dead connection from
		// a reset stream.
		if cc.Err() != nil {
			e.detachIf(cc)
			return fmt.Errorf("%w: %v", ErrNotConnected, err)
		}
		return &RetryError{After: defaultRetryAfter}
	}
	defer resp.Body.Close()
	// The sink's answers have empty bodies; draining one lets the stream
	// finish cleanly.
	io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	switch resp.StatusCode {
	case http.StatusOK:
		return nil
	case http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return &RetryError{After: retryAfter(resp.Header.Get("Retry-After"))}
	default:
		return &RejectedError{Status: resp.StatusCode}
	}
}

// retryAfter reads a Retry-After value, in seconds or as an HTTP date,
// falling back to 1 s when it is missing, unreadable or not in the future.
func retryAfter(v string) time.Duration {
	if s, err := strconv.Atoi(v); err == nil {
		if s > 0 {
			return time.Duration(s) * time.Second
		}
		return defaultRetryAfter
	}
	if t, err := http.ParseTime(v); err == nil {
		if d := time.Until(t); d > 0 {
			return d
		}
	}
	return defaultRetryAfter
}
