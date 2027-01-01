// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package join

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base32"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"regexp"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
	"tailscale.com/types/key"

	"allmyram.org/internal/skew"
	"allmyram.org/internal/trust"
	"allmyram.org/internal/version"
)

// MaxMessage is the largest join message either side reads. Every frame is a
// 4-byte big-endian length followed by that many bytes of JSON.
// A full hybrid revocation set takes about 2.44 MiB after base64 encoding,
// alongside the signed trust bundle and host certificate.
const MaxMessage = 3 << 20

// Domain tags keep each hash and signature to its one purpose.
const (
	fingerprintTag = "allmyram-join-sas-v1\x00"
	commitTag      = "allmyram-join-commit-v1\x00"
	runnerHelloTag = "allmyram-join-runner-v1\x00"
)

// exchangeTimeout bounds each step of the exchange except the owner's
// decision; ackTimeout bounds the runner's wait for the laptop to record the
// runner. Variables so tests can shorten them.
var (
	exchangeTimeout = 30 * time.Second
	ackTimeout      = 30 * time.Second
)

var runnerNameRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// ValidRunnerName reports whether name can be a runner's name: a DNS label
// of lowercase letters, digits and hyphens.
func ValidRunnerName(name string) bool { return runnerNameRE.MatchString(name) }

var (
	// ErrRefused means the owner refused the join. Nothing was written.
	ErrRefused = errors.New("join: the owner refused the join; nothing was written")
	// ErrClientKeyRevoked is the laptop's error when the runner holds a
	// revocation of the laptop's active client key. Nothing was written.
	// The caller that knows which laptop this is adds the way forward.
	ErrClientKeyRevoked = errors.New("join: the runner holds a revocation of this laptop's client key; nothing was written")
	// ErrLaptopKeyRevoked is the runner's error for the same case.
	ErrLaptopKeyRevoked = errors.New("join: the laptop's client key is revoked on this runner; " +
		"run `allmyram rotate-client-key` on the laptop, then join again; nothing was written")
	// ErrLaptopFailed is the runner's error when the laptop stopped the join
	// on an error of its own, after or instead of the owner's approval. The
	// laptop's screen says why. Nothing was written.
	ErrLaptopFailed = errors.New("join: the laptop stopped the join on an error (the laptop says why); nothing was written")
	// ErrAckLost is the laptop's error when it recorded the runner but could
	// not send the final acknowledgement. The join is complete on both sides
	// (the runner saved before the laptop recorded it), though the runner may
	// report that it did not hear back. RunLaptop still returns the Pending.
	ErrAckLost = errors.New("join: the runner is recorded, but the final acknowledgement did not reach it")
	// ErrClockSkew is the laptop's error when the runner's clock is further
	// from the laptop's than certificates allow. The error RunLaptop returns
	// matches it and says by how much. Nothing was written.
	ErrClockSkew = fmt.Errorf("join: the runner's clock and this laptop's are more than %v apart; nothing was written", trust.Skew)
	// ErrLaptopRefusedClock is the runner's error for the same case.
	ErrLaptopRefusedClock = fmt.Errorf("join: the laptop refused because this runner's clock and the laptop's are more than %v apart "+
		"(the laptop says by how much); set the clock right on whichever machine is wrong, then join again; nothing was written", trust.Skew)
	// ErrRoleMismatch is the laptop's error when the member that answered
	// the invite is of another role than the invite is for. The error
	// RunLaptop returns matches it and names both roles. Nothing was written.
	ErrRoleMismatch = errors.New("join: the member that answered is of another role than the invite is for; nothing was written")
	// ErrLaptopRefusedRole is the member's error for the same case.
	ErrLaptopRefusedRole = errors.New("join: the laptop refused because the invite is for another role: a runner joins with an invite from " +
		"`allmyram invite`, a sink with one from `allmyram invite --sink`; nothing was written")
)

// Reasons a laptop gives in a refusal message, so the runner can say why the
// join stopped.
const (
	refusedByOwner          = "owner"
	refusedClientKeyRevoked = "client-key-revoked"
	refusedLaptopFailed     = "laptop-failed"
	refusedClockSkew        = "clock-skew"
	refusedRole             = "role"
)

// refusal is the runner's error for a refusal reason. An unknown reason
// reads as the owner's refusal.
func refusal(reason string) error {
	switch reason {
	case refusedClientKeyRevoked:
		return ErrLaptopKeyRevoked
	case refusedLaptopFailed:
		return ErrLaptopFailed
	case refusedClockSkew:
		return ErrLaptopRefusedClock
	case refusedRole:
		return ErrLaptopRefusedRole
	default:
		return ErrRefused
	}
}

// Step 1, laptop to runner.
type commitMsg struct {
	Commitment []byte `json:"commitment"`
}

// Step 2, runner to laptop. Sig is the ssh wire form of the host key's
// signature over runnerHelloTag and Body.
//
// The bodies of steps 2 and 3 are signed or committed to byte for byte, so
// they travel as embedded JSON (json.RawMessage keeps the exact bytes on
// decode) to avoid base64-encoding the revocations twice.
type runnerHelloMsg struct {
	Body json.RawMessage `json:"body"`
	Sig  []byte          `json:"sig"`
}

// runnerHelloBody is the joining member's hello, a runner's or a sink's. It
// holds keys as authorized-key text. Owner and Revocations are present when
// the member already trusts an owner. ClientNodeKey is a sink's lasting
// tailcat client key, which runners will admit; a runner has none.
type runnerHelloBody struct {
	Nonce         []byte `json:"nonce"`
	Role          string `json:"role"`
	Name          string `json:"name"`
	HostKey       string `json:"host_key"`
	Address       string `json:"address"`
	NodeKey       string `json:"node_key"`
	ClientNodeKey string `json:"client_node_key,omitempty"`
	Owner         string `json:"owner,omitempty"`
	Revocations   []byte `json:"revocations,omitempty"`
	// Time is the runner's clock in Unix seconds, for the laptop to compare
	// with its own before any certificate is signed.
	Time int64 `json:"time"`
}

// clockSkewError is ErrClockSkew explained: what skew.Explain says of the
// gap, and whose clock to set right.
type clockSkewError struct{ what, fixOn string }

func newClockSkewError(gap time.Duration, laptopOff skew.Offset) clockSkewError {
	what, fixOn := skew.Explain("the runner", gap, skew.Offset{}, laptopOff)
	return clockSkewError{what, fixOn}
}

func (e clockSkewError) Error() string {
	return fmt.Sprintf("join: %s, more than the %v certificates allow; set the clock right on %s, then join again; nothing was written",
		e.what, trust.Skew, e.fixOn)
}

func (e clockSkewError) Is(target error) bool { return target == ErrClockSkew }

// roleMismatchError is ErrRoleMismatch naming the roles.
type roleMismatchError struct{ answered, invited trust.Role }

func (e roleMismatchError) Error() string {
	return fmt.Sprintf("join: a %s answered an invite for a %s; nothing was written", e.answered, e.invited)
}

func (e roleMismatchError) Is(target error) bool { return target == ErrRoleMismatch }

// memberRole is role, or RoleRunner when it is empty, after checking it is
// a role that joins by invite.
func memberRole(role trust.Role) (trust.Role, error) {
	switch role {
	case "":
		return trust.RoleRunner, nil
	case trust.RoleRunner, trust.RoleSink:
		return role, nil
	default:
		return "", fmt.Errorf("join: %q is not a role that joins by invite", role)
	}
}

// Step 3, laptop to runner: the reveal, or a refusal reason alone.
type revealMsg struct {
	Refused string          `json:"refused,omitempty"`
	Nonce   []byte          `json:"nonce,omitempty"`
	Body    json.RawMessage `json:"body,omitempty"`
}

type laptopHelloBody struct {
	Owner         string `json:"owner"`
	ClientKey     string `json:"client_key"`
	Revocations   []byte `json:"revocations"`
	NodeKey       string `json:"node_key"`
	InviteSignKey []byte `json:"invite_sign_key"`
}

// Step 5, laptop to runner: the finish, or a refusal reason alone.
type finishMsg struct {
	Refused     string `json:"refused,omitempty"`
	HostCert    string `json:"host_cert,omitempty"`
	Revocations []byte `json:"revocations,omitempty"`
	Bundle      []byte `json:"bundle,omitempty"`
}

// Step 6, runner to laptop, then laptop to runner.
type doneMsg struct {
	Done bool `json:"done"`
}

type ackMsg struct {
	Ack bool `json:"ack"`
}

func writeFrame(w io.Writer, b []byte) error {
	if len(b) > MaxMessage {
		return fmt.Errorf("join: message of %d bytes exceeds the %d-byte limit", len(b), MaxMessage)
	}
	buf := make([]byte, 4+len(b))
	binary.BigEndian.PutUint32(buf, uint32(len(b)))
	copy(buf[4:], b)
	_, err := w.Write(buf)
	return err
}

// readFrame reads one frame, refusing one over MaxMessage before reading its
// body.
func readFrame(r io.Reader) ([]byte, error) {
	var hdr [4]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return nil, err
	}
	n := binary.BigEndian.Uint32(hdr[:])
	if n > MaxMessage {
		return nil, fmt.Errorf("join: message of %d bytes exceeds the %d-byte limit", n, MaxMessage)
	}
	b := make([]byte, n)
	if _, err := io.ReadFull(r, b); err != nil {
		return nil, err
	}
	return b, nil
}

// decodeStrict decodes one JSON value with no unknown fields or trailing data.
func decodeStrict(b []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return errors.New("trailing data")
	}
	return nil
}

// session sends and reads JSON frames, each under its own deadline. While it
// is open, ctx ending closes the connection.
type session struct {
	ctx  context.Context
	conn net.Conn
	stop func() bool
}

func newSession(ctx context.Context, conn net.Conn) *session {
	return &session{ctx: ctx, conn: conn, stop: context.AfterFunc(ctx, func() { conn.Close() })}
}

func (s *session) close() { s.stop() }

// wrap prefers ctx's error, since a closed connection is how it shows.
func (s *session) wrap(step string, err error) error {
	if cerr := s.ctx.Err(); cerr != nil {
		return fmt.Errorf("join: %s: %w", step, cerr)
	}
	return fmt.Errorf("join: %s: %w", step, err)
}

// send writes v as one frame within timeout and returns the bytes it sent.
func (s *session) send(step string, v any, timeout time.Duration) ([]byte, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, s.wrap(step, err)
	}
	if err := s.conn.SetWriteDeadline(time.Now().Add(timeout)); err != nil {
		return nil, s.wrap(step, err)
	}
	if err := writeFrame(s.conn, b); err != nil {
		return nil, s.wrap(step, err)
	}
	return b, nil
}

// recv reads one frame into v within timeout, or until ctx ends when timeout
// is zero, and returns the bytes it read.
func (s *session) recv(step string, v any, timeout time.Duration) ([]byte, error) {
	var deadline time.Time
	if timeout > 0 {
		deadline = time.Now().Add(timeout)
	}
	if err := s.conn.SetReadDeadline(deadline); err != nil {
		return nil, s.wrap(step, err)
	}
	b, err := readFrame(s.conn)
	if err != nil {
		return nil, s.wrap(step, err)
	}
	if err := decodeStrict(b, v); err != nil {
		return nil, s.wrap(step, version.CantRead("the message", err))
	}
	return b, nil
}

// Fingerprint is the short code both screens show. It hashes, under its
// domain tag and each part length-prefixed, the whole invite, the runner's
// throwaway node key, both nonces, and the runner's and the laptop's hello
// bodies, each after a label naming its direction. It keeps 40 bits, shown
// as XXXX-XXXX in base32.
func Fingerprint(inv Invite, runnerNode key.NodePublic, laptopNonce, runnerNonce [32]byte, runnerMsg, laptopMsg []byte) string {
	h := sha256.New()
	h.Write([]byte(fingerprintTag))
	part := func(b []byte) {
		var n [4]byte
		binary.BigEndian.PutUint32(n[:], uint32(len(b)))
		h.Write(n[:])
		h.Write(b)
	}
	node := runnerNode.Raw32()
	part(inv.marshal())
	part(node[:])
	part(laptopNonce[:])
	part(runnerNonce[:])
	part([]byte("runner->laptop"))
	part(runnerMsg)
	part([]byte("laptop->runner"))
	part(laptopMsg)
	s := base32.StdEncoding.EncodeToString(h.Sum(nil)[:5])
	return s[:4] + "-" + s[4:]
}

// commitment binds the laptop to its nonce and hello body before it sees the
// runner's.
func commitment(nonce [32]byte, body []byte) []byte {
	h := sha256.New()
	h.Write([]byte(commitTag))
	h.Write(nonce[:])
	h.Write(body)
	return h.Sum(nil)
}

func runnerHelloSigned(body []byte) []byte {
	return append([]byte(runnerHelloTag), body...)
}

func authorizedLine(k ssh.PublicKey) string {
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(k)))
}

// parsePlainKey parses one authorized-key line holding a plain key, never a
// certificate.
func parsePlainKey(s string) (ssh.PublicKey, error) {
	k, _, _, rest, err := ssh.ParseAuthorizedKey([]byte(s))
	if err != nil {
		return nil, err
	}
	if len(bytes.TrimSpace(rest)) != 0 {
		return nil, errors.New("more than one key")
	}
	if _, ok := k.(*ssh.Certificate); ok {
		return nil, errors.New("a certificate where a plain key belongs")
	}
	return k, nil
}

func parseNodeKey(s string) (key.NodePublic, error) {
	var k key.NodePublic
	if err := k.UnmarshalText([]byte(s)); err != nil {
		return key.NodePublic{}, err
	}
	if k.IsZero() {
		return key.NodePublic{}, errors.New("zero node key")
	}
	return k, nil
}

func nonce32(b []byte) ([32]byte, error) {
	var n [32]byte
	if len(b) != len(n) {
		return n, fmt.Errorf("nonce of %d bytes, want %d", len(b), len(n))
	}
	copy(n[:], b)
	return n, nil
}

func keysEqual(a, b ssh.PublicKey) bool {
	return a != nil && b != nil && bytes.Equal(a.Marshal(), b.Marshal())
}
