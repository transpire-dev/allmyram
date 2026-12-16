// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package serve

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"
)

// TokenHeader carries every request's token.
const TokenHeader = "Allmyram-Token"

// shutdownGrace is how long Serve gives requests in flight once its ctx
// ends; their own ctx has ended by then, so only a call that does not heed
// it is still running.
const shutdownGrace = time.Second

// Server answers the contract of docs/reference/serve-api.md from a
// Backend.
type Server struct {
	b       Backend
	version string
	token   string
	events  *eventHub
	// hosts are the Host values a request may name: the listening address
	// by number, and as localhost with its port. Serve sets them before it
	// takes a request.
	hosts []string
}

// New is a Server over b, with a new token. version is this binary's, for
// the ready line. warn takes the warnings of the events' watch and serve's
// own, one a line.
func New(b Backend, version string, warn io.Writer) *Server {
	return &Server{b: b, version: version, token: newToken(), events: newEventHub(b, warn)}
}

// ErrNotLoopback is Listen refusing an address that is not loopback.
var ErrNotLoopback = errors.New("not loopback: serve answers this machine alone")

// newToken is 32 random bytes, base64url without padding.
func newToken() string {
	var raw [32]byte
	rand.Read(raw[:]) // never fails, by crypto/rand's own contract
	return base64.RawURLEncoding.EncodeToString(raw[:])
}

// Listen listens on addr, which must be loopback: an IP address that is,
// or localhost. Any other address is refused before anything listens.
func Listen(addr string) (net.Listener, error) {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, fmt.Errorf("listen address %q: %w", addr, err)
	}
	if ip := net.ParseIP(host); !strings.EqualFold(host, "localhost") && (ip == nil || !ip.IsLoopback()) {
		return nil, fmt.Errorf("listen address %q is %w", addr, ErrNotLoopback)
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	// localhost resolves through the system, which could name anything.
	if tcp, ok := ln.Addr().(*net.TCPAddr); !ok || !tcp.IP.IsLoopback() {
		ln.Close()
		return nil, fmt.Errorf("listen address %q resolved to %v, which is %w", addr, ln.Addr(), ErrNotLoopback)
	}
	return ln, nil
}

// Serve answers requests on ln, which Listen made, and writes the ready
// line on ready once it is taking them. When ctx ends it stops taking
// connections and ends every request's ctx, gives requests in flight a
// second while the events stop beside them, and returns nil. Any other end
// is an error.
func (s *Server) Serve(ctx context.Context, ln net.Listener, ready io.Writer) error {
	addr, ok := ln.Addr().(*net.TCPAddr)
	if !ok {
		ln.Close()
		return fmt.Errorf("serve listens on TCP, not %v", ln.Addr())
	}
	s.hosts = []string{addr.String(), net.JoinHostPort("localhost", strconv.Itoa(addr.Port))}
	// Every request's ctx ends with ctx, so a backend call in flight
	// returns at once when serve stops.
	base, endRequests := context.WithCancel(context.Background())
	defer endRequests()
	go func() {
		select {
		case <-ctx.Done():
			endRequests()
		case <-base.Done():
		}
	}()
	// No answer of net/http's own to OPTIONS *: it goes through the checks.
	srv := &http.Server{Handler: s.handler(), DisableGeneralOptionsHandler: true,
		BaseContext: func(net.Listener) context.Context { return base }}
	served := make(chan error, 1)
	go func() { served <- srv.Serve(ln) }()

	// The socket has been listening since Listen; connections made from
	// here on are taken once Serve runs. A reader slow to take the ready
	// line does not keep ctx's end from stopping serve.
	wrote := make(chan error, 1)
	go func() {
		line, err := json.Marshal(Ready{Listen: addr.String(), Token: s.token, Version: s.version})
		if err == nil {
			_, err = ready.Write(append(line, '\n'))
		}
		wrote <- err
	}()

	for {
		select {
		case err := <-wrote:
			if err == nil {
				wrote = nil // written; wait on the rest
				continue
			}
			srv.Close()
			s.events.stop()
			<-served
			return fmt.Errorf("writing the ready line: %w", err)
		case err := <-served:
			s.events.stop()
			return err
		case <-ctx.Done():
			return s.shutdown(srv, served)
		}
	}
}

// shutdown stops srv taking connections, gives requests in flight a
// second while the events stop beside them, drops what is left and returns
// nil, or the error srv.Serve, served, ended with other than its closing.
func (s *Server) shutdown(srv *http.Server, served <-chan error) error {
	eventsStopped := make(chan struct{})
	go func() {
		defer close(eventsStopped)
		s.events.stop()
	}()
	grace, cancel := context.WithTimeout(context.Background(), shutdownGrace)
	defer cancel()
	if err := srv.Shutdown(grace); err != nil {
		// Out of time: drop what is left.
		srv.Close()
	}
	<-eventsStopped
	if err := <-served; !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// handler is every path, behind the checks every request passes.
func (s *Server) handler() http.Handler {
	mux := http.NewServeMux()
	// Each path takes one method; the pattern without it answers 405 to
	// the rest, and "/" answers 404 to any other path.
	for _, r := range []struct {
		method, path string
		h            http.HandlerFunc
	}{
		{http.MethodGet, "/v1/hoard", s.handleHoard},
		{http.MethodGet, "/v1/runs", s.handleRuns},
		{http.MethodGet, "/v1/runs/{id}", s.handleRun},
		{http.MethodGet, "/v1/runs/{id}/output", s.handleOutput},
		{http.MethodPost, "/v1/runs/{id}/cancel", s.handleCancel},
		{http.MethodGet, "/v1/events", s.handleEventsRequest},
	} {
		mux.HandleFunc(r.method+" "+r.path, r.h)
		allow := r.method
		if r.method == http.MethodGet && r.path != "/v1/events" {
			allow = "GET, HEAD" // a GET pattern takes HEAD too; events refuses it
		}
		mux.HandleFunc(r.path, func(w http.ResponseWriter, req *http.Request) {
			w.Header().Set("Allow", allow)
			writeError(w, http.StatusMethodNotAllowed, fmt.Sprintf("%s takes %s, not %s", req.URL.EscapedPath(), allow, req.Method))
		})
	}
	notFound := func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, fmt.Sprintf("no such path: %s", r.URL.Path))
	}
	mux.HandleFunc("/", notFound)
	return s.checked(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// ServeMux would answer a path it cleans, such as /v1//hoard, with
		// a redirect in HTML, and "*" with a 400 in text.
		if !isCleanPath(r.URL.EscapedPath()) {
			notFound(w, r)
			return
		}
		mux.ServeHTTP(w, r)
	}))
}

// isCleanPath says whether p, a request's path as sent (escaped), is one
// ServeMux takes as it is, without redirecting: absolute, with no empty,
// "." or ".." element, a final "/" aside. An escaped "/" is part of its
// element, as ServeMux reads it.
func isCleanPath(p string) bool {
	if !strings.HasPrefix(p, "/") {
		return false
	}
	clean := path.Clean(p)
	if strings.HasSuffix(p, "/") && clean != "/" {
		clean += "/"
	}
	return clean == p
}

// checked answers a request that lacks the token, names another Host or
// carries an Origin, and passes the rest to next.
func (s *Server) checked(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The compare takes the same time wherever the tokens differ.
		if subtle.ConstantTimeCompare([]byte(r.Header.Get(TokenHeader)), []byte(s.token)) != 1 {
			writeError(w, http.StatusUnauthorized, "no "+TokenHeader+" header, or not this serve's token")
			return
		}
		if !s.hostAllowed(r.Host) {
			writeError(w, http.StatusForbidden, fmt.Sprintf("Host %q is not the address serve listens on", r.Host))
			return
		}
		if _, ok := r.Header["Origin"]; ok {
			writeError(w, http.StatusForbidden, "a request with an Origin header is refused: no browser page is a client")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// hostAllowed says whether host, a request's Host, is the listening
// address: by number, or as localhost (in any case) with its port.
func (s *Server) hostAllowed(host string) bool {
	for _, h := range s.hosts {
		if strings.EqualFold(host, h) {
			return true
		}
	}
	return false
}

// handleEventsRequest is GET /v1/events once its method and parameters
// are checked: it takes GET alone, though its pattern takes HEAD too, and
// no parameter.
func (s *Server) handleEventsRequest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		writeError(w, http.StatusMethodNotAllowed, fmt.Sprintf("/v1/events takes GET, not %s", r.Method))
		return
	}
	if _, ok := params(w, r); ok {
		s.handleEvents(w, r)
	}
}
