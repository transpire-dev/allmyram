// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package serve

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

// errorWords is the error of an ErrorBody answer; it fails the test when
// body is not one.
func errorWords(t *testing.T, body string) string {
	t.Helper()
	var e ErrorBody
	dec := json.NewDecoder(strings.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&e); err != nil || e.Error == "" {
		t.Fatalf("body %q is no error answer: %v", body, err)
	}
	return e.Error
}

func TestReadyLine(t *testing.T) {
	sv := serveFor(t, &fakeBackend{})
	if sv.ready.Version != "v-test" {
		t.Errorf("version %q; want v-test", sv.ready.Version)
	}
	host, _, err := net.SplitHostPort(sv.ready.Listen)
	if err != nil || host != "127.0.0.1" {
		t.Errorf("listen %q; want 127.0.0.1:PORT", sv.ready.Listen)
	}
	raw, err := base64.RawURLEncoding.DecodeString(sv.ready.Token)
	if err != nil || len(raw) != 32 {
		t.Errorf("token %q: %d bytes, %v; want 32 bytes, base64url without padding", sv.ready.Token, len(raw), err)
	}
	if other := serveFor(t, &fakeBackend{}); other.ready.Token == sv.ready.Token {
		t.Error("two servers have the same token")
	}
}

func TestListenRefusesAnAddressThatIsNotLoopback(t *testing.T) {
	for _, addr := range []string{"127.0.0.1:0", "[::1]:0", "localhost:0", "LocalHost:0", "127.0.0.2:0"} {
		ln, err := Listen(addr)
		if err != nil {
			if addr == "[::1]:0" && strings.Contains(err.Error(), "assign requested address") {
				continue // no IPv6 loopback on this machine
			}
			if addr == "127.0.0.2:0" && strings.Contains(err.Error(), "assign requested address") {
				continue // macOS gives lo0 127.0.0.1 alone
			}
			t.Errorf("Listen(%q) = %v", addr, err)
			continue
		}
		if ip := ln.Addr().(*net.TCPAddr).IP; !ip.IsLoopback() {
			t.Errorf("Listen(%q) listens on %v", addr, ln.Addr())
		}
		ln.Close()
	}
	for _, addr := range []string{":0", "0.0.0.0:0", "[::]:0", "192.0.2.1:0", "example.org:0"} {
		if ln, err := Listen(addr); err == nil {
			ln.Close()
			t.Errorf("Listen(%q) listens on %v; want refused", addr, ln.Addr())
		} else if !errors.Is(err, ErrNotLoopback) {
			t.Errorf("Listen(%q) = %v; want ErrNotLoopback", addr, err)
		}
	}
	// An address that cannot be read is refused, but is not called a
	// non-loopback one.
	for _, addr := range []string{"127.0.0.1", ""} {
		if ln, err := Listen(addr); err == nil {
			ln.Close()
			t.Errorf("Listen(%q) listens on %v; want refused", addr, ln.Addr())
		} else if errors.Is(err, ErrNotLoopback) {
			t.Errorf("Listen(%q) = %v; want an error other than ErrNotLoopback", addr, err)
		}
	}
}

// Every request carries the token, names the listening address in Host,
// and has no Origin; each check has its own status.
func TestEveryRequestIsChecked(t *testing.T) {
	sv := serveFor(t, &fakeBackend{})
	_, port, _ := net.SplitHostPort(sv.ready.Listen)
	for _, c := range []struct {
		name string
		edit func(*http.Request)
		want int
	}{
		{"with the token", nil, http.StatusOK},
		{"without the token", func(r *http.Request) { r.Header.Del("Allmyram-Token") }, http.StatusUnauthorized},
		{"with an empty token", func(r *http.Request) { r.Header.Set("Allmyram-Token", "") }, http.StatusUnauthorized},
		{"with another token", func(r *http.Request) { r.Header.Set("Allmyram-Token", strings.Repeat("A", len(sv.ready.Token))) }, http.StatusUnauthorized},
		{"with the token's start", func(r *http.Request) { r.Header.Set("Allmyram-Token", sv.ready.Token[:10]) }, http.StatusUnauthorized},
		{"as localhost", func(r *http.Request) { r.Host = "localhost:" + port }, http.StatusOK},
		{"as LOCALHOST", func(r *http.Request) { r.Host = "LOCALHOST:" + port }, http.StatusOK},
		{"to another port", func(r *http.Request) { r.Host = "127.0.0.1:1" }, http.StatusForbidden},
		{"to no port", func(r *http.Request) { r.Host = "127.0.0.1" }, http.StatusForbidden},
		{"to another host", func(r *http.Request) { r.Host = "collector.example:" + port }, http.StatusForbidden},
		{"with an Origin", func(r *http.Request) { r.Header.Set("Origin", "http://"+sv.ready.Listen) }, http.StatusForbidden},
		{"with an empty Origin", func(r *http.Request) { r.Header["Origin"] = []string{""} }, http.StatusForbidden},
		{"without the token, to another host", func(r *http.Request) {
			r.Header.Del("Allmyram-Token")
			r.Host = "collector.example:" + port
		}, http.StatusUnauthorized},
	} {
		for _, path := range []string{"/v1/hoard", "/v1/events"} {
			want := c.want
			if path == "/v1/events" && want == http.StatusOK {
				continue // what events answers is events.go's to test
			}
			status, header, body := sv.do(http.MethodGet, path, c.edit)
			if status != want {
				t.Errorf("%s %s: %d %s; want %d", path, c.name, status, body, want)
				continue
			}
			if ct := header.Get("Content-Type"); ct != "application/json" {
				t.Errorf("%s %s: Content-Type %q; want application/json", path, c.name, ct)
			}
			if status != http.StatusOK {
				errorWords(t, body)
			}
		}
	}
	// Checked before anything else, a path that is not there included.
	if status, _, _ := sv.do(http.MethodGet, "/nowhere", func(r *http.Request) { r.Header.Del("Allmyram-Token") }); status != http.StatusUnauthorized {
		t.Errorf("an unknown path without the token: %d; want 401", status)
	}
}

func TestPathsAndMethods(t *testing.T) {
	sv := serveFor(t, &fakeBackend{})
	for _, c := range []struct {
		method, path string
		want         int
		allow        string
	}{
		{http.MethodGet, "/", http.StatusNotFound, ""},
		{http.MethodGet, "/v1", http.StatusNotFound, ""},
		{http.MethodGet, "/v1/hoard/", http.StatusNotFound, ""},
		{http.MethodGet, "/v1/runs/", http.StatusNotFound, ""},
		{http.MethodGet, "/v1/runs/k1/", http.StatusNotFound, ""},
		{http.MethodGet, "/v1/runs/k1/stdout", http.StatusNotFound, ""},
		{http.MethodGet, "/v2/hoard", http.StatusNotFound, ""},
		{http.MethodPost, "/v1/hoard", http.StatusMethodNotAllowed, "GET, HEAD"},
		{http.MethodDelete, "/v1/runs", http.StatusMethodNotAllowed, "GET, HEAD"},
		{http.MethodPut, "/v1/runs/k1", http.StatusMethodNotAllowed, "GET, HEAD"},
		{http.MethodPost, "/v1/runs/k1/output", http.StatusMethodNotAllowed, "GET, HEAD"},
		{http.MethodGet, "/v1/runs/k1/cancel", http.StatusMethodNotAllowed, "POST"},
		{http.MethodPost, "/v1/events", http.StatusMethodNotAllowed, "GET, HEAD"},
	} {
		status, header, body := sv.do(c.method, c.path, nil)
		if status != c.want {
			t.Errorf("%s %s: %d %s; want %d", c.method, c.path, status, body, c.want)
			continue
		}
		if ct := header.Get("Content-Type"); ct != "application/json" {
			t.Errorf("%s %s: Content-Type %q; want application/json", c.method, c.path, ct)
		}
		errorWords(t, body)
		if got := header.Get("Allow"); got != c.allow {
			t.Errorf("%s %s: Allow %q; want %q", c.method, c.path, got, c.allow)
		}
	}
}

// When its ctx ends, Serve stops taking connections, gives a request in
// flight 2 seconds to finish, and returns nil.
func TestServeFinishesARequestInFlight(t *testing.T) {
	f := &fakeBackend{block: make(chan struct{})}
	sv := serveFor(t, f)
	answered := make(chan error, 1)
	go func() {
		status, _, body, err := sv.send(http.MethodGet, "/v1/runs/k1/output", nil)
		if err == nil && status != http.StatusOK {
			err = fmt.Errorf("%d %s; want 200", status, body)
		}
		answered <- err
	}()
	waitForCall(t, f, "Output")
	stopped := make(chan error, 1)
	go func() { stopped <- sv.stop(5 * time.Second) }()
	// Once Serve has stopped listening, a new connection is refused.
	deadline := time.Now().Add(2 * time.Second)
	for {
		c, err := net.Dial("tcp", sv.ready.Listen)
		if err != nil {
			break
		}
		c.Close()
		if time.Now().After(deadline) {
			t.Fatal("still taking connections 2s after its ctx ended")
		}
		time.Sleep(10 * time.Millisecond)
	}
	close(f.block)
	if err := <-answered; err != nil {
		t.Errorf("the request in flight: %v", err)
	}
	if err := <-stopped; err != nil {
		t.Errorf("Serve = %v; want nil", err)
	}
}

func TestServeGivesUpOnARequestAfterTwoSeconds(t *testing.T) {
	f := &fakeBackend{block: make(chan struct{})} // never closed
	sv := serveFor(t, f)
	answered := make(chan error, 1)
	go func() {
		_, _, _, err := sv.send(http.MethodGet, "/v1/runs/k1/output", nil)
		answered <- err
	}()
	waitForCall(t, f, "Output")
	start := time.Now()
	if err := sv.stop(5 * time.Second); err != nil {
		t.Fatalf("Serve = %v; want nil", err)
	}
	if took := time.Since(start); took < 2*time.Second || took > 3*time.Second {
		t.Errorf("Serve returned %v after its ctx ended; want about 2s", took)
	}
	// The connection is dropped, unanswered.
	select {
	case err := <-answered:
		if err == nil {
			t.Error("the request was answered; want its connection dropped")
		}
	case <-time.After(5 * time.Second):
		t.Error("the request was neither answered nor dropped")
	}
}

// A ready line nobody reads does not keep Serve from stopping when its
// ctx ends.
func TestServeStopsWhileTheReadyLineWaits(t *testing.T) {
	ln, err := Listen("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	pr, pw := io.Pipe()
	defer pr.Close()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- New(&fakeBackend{}, "v-test", warnings(t)).Serve(ctx, ln, pw) }()
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("Serve = %v; want nil", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not return within 5s of its ctx ending")
	}
}

// A ready line that cannot be written is Serve's error, and it stops.
func TestServeFailsWhenTheReadyLineCannotBeWritten(t *testing.T) {
	ln, err := Listen("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	err = New(&fakeBackend{}, "v-test", warnings(t)).Serve(context.Background(), ln, failingWriter{})
	if err == nil || !strings.Contains(err.Error(), "ready line") || !strings.Contains(err.Error(), "disk full") {
		t.Errorf("Serve = %v; want the ready line's error", err)
	}
	if c, err := net.Dial("tcp", ln.Addr().String()); err == nil {
		c.Close()
		t.Error("still listening after Serve returned")
	}
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("disk full") }

// A path ServeMux would clean and redirect to, or a request for "*", is a
// JSON 404 like any other path that is not there; "OPTIONS *" is checked
// as every request is.
func TestUncleanPathsAndAsterisk(t *testing.T) {
	sv := serveFor(t, &fakeBackend{})
	for _, p := range []string{"/v1//hoard", "/v1/./hoard", "/v1/runs/k1/../../hoard", "//v1/hoard"} {
		status, header, body := sv.do(http.MethodGet, p, nil)
		if status != http.StatusNotFound || header.Get("Content-Type") != "application/json" {
			t.Errorf("GET %s: %d %s; want a JSON 404", p, status, body)
			continue
		}
		errorWords(t, body)
	}
	// An escaped "/" belongs to its element, as ServeMux reads it.
	for _, p := range []string{"/v1/runs/k1%2F/cancel", "/v1/runs/a%2Fb/cancel"} {
		if status, header, body := sv.do(http.MethodGet, p, nil); status != http.StatusMethodNotAllowed || header.Get("Allow") != "POST" {
			t.Errorf("GET %s: %d %s; want 405 allowing POST", p, status, body)
		}
	}
	for _, c := range []struct {
		token string
		want  int
	}{{"", http.StatusUnauthorized}, {sv.ready.Token, http.StatusNotFound}} {
		conn, err := net.Dial("tcp", sv.ready.Listen)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(conn, "OPTIONS * HTTP/1.1\r\nHost: %s\r\nAllmyram-Token: %s\r\nConnection: close\r\n\r\n", sv.ready.Listen, c.token)
		resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		conn.Close()
		if resp.StatusCode != c.want || resp.Header.Get("Content-Type") != "application/json" {
			t.Errorf("OPTIONS * with token %q: %d %s; want %d", c.token, resp.StatusCode, body, c.want)
			continue
		}
		errorWords(t, string(body))
	}
}

// waitForCall waits for the fake's first call to method.
func waitForCall(t *testing.T, f *fakeBackend, method string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		for _, c := range f.called() {
			if c.method == method {
				return
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("no call to %s within 5s", method)
}
