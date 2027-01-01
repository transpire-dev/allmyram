// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

// Package sshsrv is the SSH server a runner exposes: clients holding a
// certificate that chains to the owner key run named commands, never a shell.
package sshsrv

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"golang.org/x/crypto/ssh"

	"allmyram.org/internal/skew"
	"allmyram.org/internal/trust"
)

// Handler runs one command. A non-nil error ends the session with its text on
// stderr and exit status 1, or the status of a *StatusError in its chain.
type Handler func(ctx context.Context, s Session) error

// StatusError is a Handler's error that chooses the session's exit status, for
// a failure the client must tell apart from others.
type StatusError struct {
	Status uint32
	Msg    string
}

func (e *StatusError) Error() string { return e.Msg }

// Session is what a Handler sees of one exec request.
type Session interface {
	// Args are the command-line words after the command name.
	Args() []string
	Stdin() io.Reader
	Stdout() io.Writer
	Stderr() io.Writer
	// KeyID is the key ID of the client certificate that authenticated the session.
	KeyID() string
	// ClientKey is the client key the session's certificate certifies.
	ClientKey() ssh.PublicKey
	// Close closes the session's channel, so a Write blocked on a client
	// that does not read returns an error once the client answers the close.
	// The session ends; the exit status that follows is not delivered.
	Close() error
}

// Store keeps what the owner signed and the runner received, so it survives
// a restart. The server calls it holding its lock, so it must not call back
// into the server.
type Store interface {
	SaveRevocations(*trust.Revocations) error
	SaveHostCert(*ssh.Certificate) error
	SaveSinkRecord(trust.SinkRecord) error
}

// Config is what a Server needs.
type Config struct {
	// Role is the member's role (a runner's or a sink's), which its host
	// certificate must carry. Required.
	Role trust.Role
	// Name is the member's name, which its host certificate must carry.
	Name string
	// Owner is the owner key every client and host certificate chains to.
	Owner ssh.PublicKey
	// HostKey is the runner's plain host key; HostCert certifies it.
	HostKey  ssh.Signer
	HostCert *ssh.Certificate
	// Revocations is the set the runner holds. The server owns it from now on.
	Revocations *trust.Revocations
	Store       Store
	// SinkRecord is the owner-signed sink record the runner holds; nil if
	// none.
	SinkRecord *trust.SinkRecord
	// OnSinkRecord is called, holding the server's lock, with each newer
	// sink record a client delivers, once it is saved. It must not block.
	// The built-in sink-record is offered only when it is set.
	OnSinkRecord func(trust.SinkRecord)
	// OnRevoked, if set, is called with the client keys each AddRevocations
	// added, after the set is saved (or failed to save) and the server's
	// lock is released. It must not call back into the server.
	OnRevoked func(keys []ssh.PublicKey)
	// Commands are the commands clients may run, besides the built-in
	// trust-sync, renew-host-cert and sink-record.
	Commands map[string]Handler
	// OneAtATime names commands of which one connection runs one at a time:
	// a second waits for the first to end, or for its own session to close.
	OneAtATime []string
	// Now is the clock; nil means time.Now.
	Now func() time.Time
	// Log receives warnings and connection closings; nil means slog.Default().
	Log *slog.Logger
	// ClockOffset is what the runner knows of its own clock, stated in the
	// banner; nil states it as unknown.
	ClockOffset func() skew.Offset
	// OnSkewedRefusal is called when a client certificate is refused in a
	// way that looks like the runner's and the laptop's clocks disagree, so
	// the runner can check its own; nil does nothing. It must not block.
	OnSkewedRefusal func()
}

// Server serves SSH connections, routing exec requests to commands by name.
type Server struct {
	role     trust.Role
	name     string
	owner    ssh.PublicKey
	store    Store
	commands map[string]Handler
	// oneAtATime is Config.OneAtATime as a set.
	oneAtATime map[string]bool
	now        func() time.Time
	log        *slog.Logger
	// clockOffset and onSkewed are Config.ClockOffset and
	// Config.OnSkewedRefusal, never nil.
	clockOffset func() skew.Offset
	onSkewed    func()

	// expiryCheckEvery is how often open connections are checked for an
	// expired certificate. Tests shorten it before serving.
	expiryCheckEvery time.Duration

	// mu guards the revocation set, the live connections, the expiry check,
	// the host certificate and the sink record. A connection is registered
	// and a revocation recorded under it, so neither can miss the other.
	mu              sync.Mutex
	revoked         *trust.Revocations
	conns           map[*liveConn]struct{}
	stopExpiryCheck chan struct{} // nil while no connection is open
	hostKey         ssh.Signer
	hostCert        *ssh.Certificate
	sinkRecord      *trust.SinkRecord
	onSinkRecord    func(trust.SinkRecord)
	onRevoked       func(keys []ssh.PublicKey)
}

// Built-in command names.
const (
	cmdTrustSync     = "trust-sync"
	cmdRenewHostCert = "renew-host-cert"
	cmdSinkRecord    = "sink-record"
)

// Keys of the Permissions.Extensions the authentication step hands to ServeConn.
const (
	keyIDExtension     = "allmyram-key-id"
	clientKeyExtension = "allmyram-client-key"
	expiresExtension   = "allmyram-expires"
)

// NewServer checks cfg's host certificate and returns a server for it. An
// expired host certificate is accepted with a warning, so that `allmyram
// renew` can still reach the runner to replace it.
func NewServer(cfg Config) (*Server, error) {
	if cfg.Role == "" || cfg.Owner == nil || cfg.HostKey == nil || cfg.HostCert == nil || cfg.Revocations == nil || cfg.Store == nil {
		return nil, errors.New("sshsrv: Config needs Role, Owner, HostKey, HostCert, Revocations and Store")
	}
	if !bytes.Equal(cfg.Revocations.Owner().Marshal(), cfg.Owner.Marshal()) {
		return nil, errors.New("sshsrv: the revocation set belongs to a different owner key than Config.Owner")
	}
	s := &Server{
		role:             cfg.Role,
		name:             cfg.Name,
		owner:            cfg.Owner,
		store:            cfg.Store,
		commands:         maps.Clone(cfg.Commands),
		oneAtATime:       map[string]bool{},
		now:              cfg.Now,
		log:              cfg.Log,
		expiryCheckEvery: expiryCheckEvery,
		revoked:          cfg.Revocations,
		conns:            map[*liveConn]struct{}{},
		hostKey:          cfg.HostKey,
		hostCert:         cfg.HostCert,
		sinkRecord:       cfg.SinkRecord,
		onSinkRecord:     cfg.OnSinkRecord,
		onRevoked:        cfg.OnRevoked,
	}
	for _, name := range cfg.OneAtATime {
		s.oneAtATime[name] = true
	}
	if s.now == nil {
		s.now = time.Now
	}
	s.clockOffset, s.onSkewed = cfg.ClockOffset, cfg.OnSkewedRefusal
	if s.clockOffset == nil {
		s.clockOffset = func() skew.Offset { return skew.Offset{} }
	}
	if s.onSkewed == nil {
		s.onSkewed = func() {}
	}
	if s.log == nil {
		s.log = slog.Default()
	}
	if s.commands == nil {
		s.commands = map[string]Handler{}
	}
	builtins := map[string]Handler{cmdTrustSync: s.cmdTrustSync, cmdRenewHostCert: s.cmdRenewHostCert}
	if s.onSinkRecord != nil {
		builtins[cmdSinkRecord] = s.cmdSinkRecord
	}
	for name, h := range builtins {
		if _, ok := s.commands[name]; ok {
			return nil, fmt.Errorf("sshsrv: %q is a built-in command", name)
		}
		s.commands[name] = h
	}

	check := trust.HostCheck{Name: cfg.Name, HostKey: cfg.HostKey.PublicKey(), Role: cfg.Role}
	now := s.now()
	if err := trust.CheckHostCert(cfg.Owner, cfg.HostCert, now, check); err != nil {
		check.IgnoreExpiry = true
		if err := trust.CheckHostCert(cfg.Owner, cfg.HostCert, now, check); err != nil {
			return nil, fmt.Errorf("sshsrv: host certificate: %w", err)
		}
		s.log.Warn("the host certificate has expired; clients will refuse this runner until `allmyram renew` replaces it",
			"valid_before", time.Unix(int64(cfg.HostCert.ValidBefore), 0))
	}
	if _, err := ssh.NewCertSigner(cfg.HostCert, cfg.HostKey); err != nil {
		return nil, fmt.Errorf("sshsrv: host certificate: %w", err)
	}
	return s, nil
}

// serverConfig builds the SSH configuration for one connection from the
// current host certificate, so a renewal applies to new connections.
func (s *Server) serverConfig() (*ssh.ServerConfig, error) {
	s.mu.Lock()
	hostSigner, err := ssh.NewCertSigner(s.hostCert, s.hostKey)
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	cfg := &ssh.ServerConfig{
		PublicKeyAuthAlgorithms: []string{ssh.KeyAlgoED25519, ssh.KeyAlgoMLDSA87P384},
		PublicKeyCallback:       s.authenticate,
		// Sent before authentication, so a client this runner refuses for
		// a certificate its clock judges invalid can say whose clock is off.
		BannerCallback: func(ssh.ConnMetadata) string { return skew.Banner(s.now(), s.clockOffset()) },
	}
	cfg.AddHostKey(hostSigner)
	return cfg, nil
}

// authenticate admits a client certificate that chains to the owner key, is
// valid now, carries an approval of its key and whose key is not revoked.
func (s *Server) authenticate(conn ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
	if conn.User() != trust.ClientPrincipal {
		return nil, fmt.Errorf("user must be %q", trust.ClientPrincipal)
	}
	cert, ok := key.(*ssh.Certificate)
	if !ok {
		return nil, errors.New("a client certificate is required")
	}
	// CheckClientCert refuses critical options (source-address,
	// force-command): this server returns its own Permissions and would
	// silently drop them.
	now := s.now()
	expires, err := trust.CheckClientCert(s.owner, cert, now, s.isRevoked)
	if err != nil {
		s.logIfSkewed(cert, now, err)
		return nil, err
	}
	return &ssh.Permissions{Extensions: map[string]string{
		keyIDExtension:     cert.KeyId,
		clientKeyExtension: string(cert.Key.Marshal()),
		expiresExtension:   strconv.FormatInt(expires.Unix(), 10),
	}}, nil
}

// skewedExpiry is how recently a refused certificate may have expired for
// the refusal to look like the runner's clock running ahead of the laptop's.
const skewedExpiry = 10 * time.Minute

// logIfSkewed logs a refusal of cert at now that looks like the laptop's and
// the runner's clocks disagree: the certificate or its day key not valid yet,
// or expired within skewedExpiry, while it passes at the start of its window. The client says so too, from the banner;
// this puts it in the runner's own log.
func (s *Server) logIfSkewed(cert *ssh.Certificate, now time.Time, refusal error) {
	validAfter, validBefore := cert.ValidAfter, cert.ValidBefore
	if day, err := trust.DayCertOf(cert); err == nil {
		validAfter, validBefore = max(validAfter, day.ValidAfter), min(validBefore, day.ValidBefore)
	}
	after, before := time.Unix(int64(validAfter), 0), time.Unix(int64(validBefore), 0)
	notYet := now.Before(after)
	justExpired := !now.Before(before) && now.Sub(before) < skewedExpiry
	if !notYet && !justExpired {
		return
	}
	// Only time is to blame if the certificate passes every other check
	// inside its window: a revoked key or another owner's certificate is
	// refused at any time.
	if !after.Before(before) {
		return
	}
	if _, err := trust.CheckClientCert(s.owner, cert, after, s.isRevoked); err != nil {
		return
	}
	s.log.Warn("refused a client certificate that looks like the laptop's clock and this runner's disagree; check both clocks",
		"runner_time", now.UTC().Format(time.RFC3339), "valid_after", after.UTC().Format(time.RFC3339),
		"valid_before", before.UTC().Format(time.RFC3339), "key_id", cert.KeyId, "reason", refusal,
		"runner_clock", s.clockOffset().String())
	s.onSkewed()
}

// ServeConn runs the SSH protocol on c until it closes, ctx is cancelled, or
// the client's certificate expires or its key is revoked.
func (s *Server) ServeConn(ctx context.Context, c net.Conn) {
	defer c.Close()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		<-ctx.Done()
		c.Close()
	}()

	cfg, err := s.serverConfig()
	if err != nil {
		s.log.Error("build the SSH server configuration", "err", err)
		return
	}
	sc, chans, reqs, err := ssh.NewServerConn(c, cfg)
	if err != nil {
		return
	}
	defer sc.Close()
	go ssh.DiscardRequests(reqs)

	ext := sc.Permissions.Extensions
	clientKey, err := ssh.ParsePublicKey([]byte(ext[clientKeyExtension]))
	if err != nil {
		s.log.Error("read the authenticated client key", "err", err)
		return
	}
	expiresUnix, err := strconv.ParseInt(ext[expiresExtension], 10, 64)
	if err != nil {
		s.log.Error("read the client certificate's expiry", "err", err)
		return
	}
	lc, err := s.register(clientKey, time.Unix(expiresUnix, 0), cancel)
	if err != nil {
		s.log.Info("closing a connection at registration", "key_id", ext[keyIDExtension], "reason", err)
		return
	}
	defer s.deregister(lc)

	for nc := range chans {
		// The wall clock is checked here too, not only by the ticker:
		// monotonic timers can stall while a Mac sleeps.
		if reason := s.closeReason(lc); reason != "" {
			nc.Reject(ssh.Prohibited, reason)
			s.log.Info("closing a connection", "key_id", ext[keyIDExtension], "reason", reason)
			return
		}
		if nc.ChannelType() != "session" {
			nc.Reject(ssh.UnknownChannelType, "only session channels are supported")
			continue
		}
		ch, chReqs, err := nc.Accept()
		if err != nil {
			continue
		}
		go s.serveSession(ctx, ch, chReqs, lc, ext[keyIDExtension], clientKey)
	}
}

func (s *Server) serveSession(ctx context.Context, ch ssh.Channel, reqs <-chan *ssh.Request, lc *liveConn, keyID string, clientKey ssh.PublicKey) {
	defer ch.Close()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	for req := range reqs {
		if req.Type != "exec" {
			req.Reply(false, nil)
			continue
		}
		var payload struct{ Command string }
		if err := ssh.Unmarshal(req.Payload, &payload); err != nil {
			req.Reply(false, nil)
			continue
		}
		// A channel opened before expiry or revocation must not run a
		// command after it.
		if reason := s.closeReason(lc); reason != "" {
			s.log.Info("refusing a command", "key_id", keyID, "reason", reason)
			req.Reply(false, nil)
			return
		}
		req.Reply(true, nil)
		// Keep draining requests while the command runs, or the mux stalls the
		// whole connection after a few of them. The channel closing (the client
		// went away) ends the loop and cancels the handler.
		go func() {
			defer cancel()
			for r := range reqs {
				r.Reply(false, nil)
			}
		}()
		status := s.runCommand(ctx, ch, payload.Command, lc, keyID, clientKey)
		ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{status}))
		return
	}
}

func (s *Server) runCommand(ctx context.Context, ch ssh.Channel, commandLine string, lc *liveConn, keyID string, clientKey ssh.PublicKey) uint32 {
	words, err := splitCommand(commandLine)
	if err != nil {
		fmt.Fprintf(ch.Stderr(), "bad command line: %v\n", err)
		return 2
	}
	var handler Handler
	if len(words) > 0 {
		handler = s.commands[words[0]]
	}
	if handler == nil {
		fmt.Fprintln(ch.Stderr(), "unknown command")
		return 127
	}
	if s.oneAtATime[words[0]] {
		select {
		case lc.oneAtATime <- struct{}{}:
			defer func() { <-lc.oneAtATime }()
		case <-ctx.Done():
			// The session closed while waiting its turn.
			fmt.Fprintln(ch.Stderr(), ctx.Err())
			return 1
		}
		// The certificate may have expired, or the key been revoked, while
		// the command waited.
		if reason := s.closeReason(lc); reason != "" {
			s.log.Info("refusing a command", "key_id", keyID, "reason", reason)
			fmt.Fprintln(ch.Stderr(), reason)
			return 1
		}
	}
	sess := &session{args: words[1:], ch: ch, keyID: keyID, clientKey: clientKey}
	if err := handler(ctx, sess); err != nil {
		fmt.Fprintln(ch.Stderr(), err)
		var chosen *StatusError
		if errors.As(err, &chosen) {
			return chosen.Status
		}
		return 1
	}
	return 0
}

type session struct {
	args  []string
	ch    ssh.Channel
	keyID string

	clientKey ssh.PublicKey
}

func (s *session) Args() []string           { return s.args }
func (s *session) Stdin() io.Reader         { return s.ch }
func (s *session) Stdout() io.Writer        { return s.ch }
func (s *session) Stderr() io.Writer        { return s.ch.Stderr() }
func (s *session) KeyID() string            { return s.keyID }
func (s *session) ClientKey() ssh.PublicKey { return s.clientKey }
func (s *session) Close() error             { return s.ch.Close() }

// splitCommand splits a command line into words the way a POSIX shell would for
// quoting only: single quotes are literal, double quotes honour \" and \\,
// and a backslash outside quotes escapes the next character. Git sends
// `git-receive-pack '/path'`.
//
// A line holding a NUL or invalid UTF-8 is rejected: ranging over runes would
// silently turn invalid bytes into U+FFFD, so handlers would see words the
// client never sent.
func splitCommand(line string) ([]string, error) {
	if !utf8.ValidString(line) || strings.ContainsRune(line, 0) {
		return nil, errors.New("command line holds a NUL or invalid UTF-8")
	}
	var (
		words   []string
		cur     strings.Builder
		inWord  bool
		runes   = []rune(line)
		endWord = func() {
			if inWord {
				words = append(words, cur.String())
				cur.Reset()
				inWord = false
			}
		}
	)
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		switch {
		case r == ' ' || r == '\t' || r == '\n':
			endWord()
		case r == '\'':
			inWord = true
			j := i + 1
			for j < len(runes) && runes[j] != '\'' {
				cur.WriteRune(runes[j])
				j++
			}
			if j == len(runes) {
				return nil, errors.New("unterminated single quote")
			}
			i = j
		case r == '"':
			inWord = true
			j := i + 1
			for j < len(runes) && runes[j] != '"' {
				if runes[j] == '\\' && j+1 < len(runes) && (runes[j+1] == '"' || runes[j+1] == '\\') {
					j++
				}
				cur.WriteRune(runes[j])
				j++
			}
			if j == len(runes) {
				return nil, errors.New("unterminated double quote")
			}
			i = j
		case r == '\\':
			if i+1 == len(runes) {
				return nil, errors.New("trailing backslash")
			}
			inWord = true
			i++
			cur.WriteRune(runes[i])
		default:
			inWord = true
			cur.WriteRune(r)
		}
	}
	endWord()
	return words, nil
}
