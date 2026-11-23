// Package sshsrv is the SSH server a runner exposes: certificate-authenticated
// clients run named commands, never a shell.
package sshsrv

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"unicode/utf8"

	"golang.org/x/crypto/ssh"

	"allmyram/internal/ca"
)

// Handler runs one command. A non-nil error ends the session with exit status 1
// and its text on stderr.
type Handler func(ctx context.Context, s Session) error

// Session is what a Handler sees of one exec request.
type Session interface {
	// Args are the command-line words after the command name.
	Args() []string
	Stdin() io.Reader
	Stdout() io.Writer
	Stderr() io.Writer
	// KeyID is the key ID of the client certificate that authenticated the session.
	KeyID() string
}

// Server serves SSH connections, routing exec requests to commands by name.
type Server struct {
	config   *ssh.ServerConfig
	commands map[string]Handler
}

const keyIDExtension = "allmyram-key-id"

// NewServer accepts clients holding a certificate signed by ca with principal
// "client", presents host (a certificate signer), and routes exec requests by
// the first word of the command line.
func NewServer(caKey ssh.PublicKey, host ssh.Signer, commands map[string]Handler) *Server {
	checker := &ssh.CertChecker{
		IsUserAuthority: func(auth ssh.PublicKey) bool {
			return bytes.Equal(auth.Marshal(), caKey.Marshal())
		},
	}
	cfg := &ssh.ServerConfig{
		PublicKeyCallback: func(conn ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			// Authenticate requires a certificate from the CA, valid now, whose
			// principals include the login name.
			if conn.User() != ca.ClientPrincipal {
				return nil, fmt.Errorf("user must be %q", ca.ClientPrincipal)
			}
			if _, err := checker.Authenticate(conn, key); err != nil {
				return nil, err
			}
			cert := key.(*ssh.Certificate) // Authenticate rejects plain keys
			// Critical options (source-address, force-command) restrict a
			// certificate, but this server returns its own Permissions and
			// would silently drop them. SignClient never sets any, so refuse.
			if len(cert.CriticalOptions) > 0 {
				return nil, errors.New("certificates with critical options are not accepted")
			}
			return &ssh.Permissions{Extensions: map[string]string{keyIDExtension: cert.KeyId}}, nil
		},
	}
	cfg.AddHostKey(host)
	return &Server{config: cfg, commands: commands}
}

// ServeConn runs the SSH protocol on c until it closes or ctx is cancelled.
func (s *Server) ServeConn(ctx context.Context, c net.Conn) {
	defer c.Close()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		<-ctx.Done()
		c.Close()
	}()

	sc, chans, reqs, err := ssh.NewServerConn(c, s.config)
	if err != nil {
		return
	}
	defer sc.Close()
	go ssh.DiscardRequests(reqs)

	for nc := range chans {
		if nc.ChannelType() != "session" {
			nc.Reject(ssh.UnknownChannelType, "only session channels are supported")
			continue
		}
		ch, chReqs, err := nc.Accept()
		if err != nil {
			continue
		}
		go s.serveSession(ctx, ch, chReqs, sc.Permissions.Extensions[keyIDExtension])
	}
}

func (s *Server) serveSession(ctx context.Context, ch ssh.Channel, reqs <-chan *ssh.Request, keyID string) {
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
		status := s.runCommand(ctx, ch, payload.Command, keyID)
		ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{status}))
		return
	}
}

func (s *Server) runCommand(ctx context.Context, ch ssh.Channel, commandLine, keyID string) uint32 {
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
	sess := &session{args: words[1:], ch: ch, keyID: keyID}
	if err := handler(ctx, sess); err != nil {
		fmt.Fprintln(ch.Stderr(), err)
		return 1
	}
	return 0
}

type session struct {
	args  []string
	ch    ssh.Channel
	keyID string
}

func (s *session) Args() []string    { return s.args }
func (s *session) Stdin() io.Reader  { return s.ch }
func (s *session) Stdout() io.Writer { return s.ch }
func (s *session) Stderr() io.Writer { return s.ch.Stderr() }
func (s *session) KeyID() string     { return s.keyID }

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
