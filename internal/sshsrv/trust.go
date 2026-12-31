// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package sshsrv

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"golang.org/x/crypto/ssh"

	"allmyram.org/internal/trust"
)

// expiryCheckEvery is how often open connections are checked against the wall
// clock for an expired client certificate.
const expiryCheckEvery = 30 * time.Second

const maxHostCertBytes = 64 << 10

// liveConn is an authenticated connection the server may have to close.
type liveConn struct {
	key     ssh.PublicKey
	expires time.Time
	cancel  context.CancelFunc
	closing bool
	// oneAtATime holds a token while one of Config.OneAtATime's commands
	// runs on the connection.
	oneAtATime chan struct{}
}

const (
	reasonRevoked = "the client key is revoked"
	reasonExpired = "the client certificate has expired"
)

func (s *Server) isRevoked(k ssh.PublicKey) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.revoked.Has(k)
}

// register records an authenticated connection, after rechecking under the
// lock that records revocations: a revocation that landed during the
// handshake is not missed. cancel closes the connection.
func (s *Server) register(key ssh.PublicKey, expires time.Time, cancel context.CancelFunc) (*liveConn, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.revoked.Has(key) {
		return nil, errors.New(reasonRevoked)
	}
	if !s.now().Before(expires) {
		return nil, errors.New(reasonExpired)
	}
	lc := &liveConn{key: key, expires: expires, cancel: cancel, oneAtATime: make(chan struct{}, 1)}
	s.conns[lc] = struct{}{}
	if s.stopExpiryCheck == nil {
		s.stopExpiryCheck = make(chan struct{})
		go s.checkExpiry(s.expiryCheckEvery, s.stopExpiryCheck)
	}
	return lc, nil
}

// deregister forgets a connection that has ended, stopping the expiry check
// when none is left.
func (s *Server) deregister(lc *liveConn) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.conns, lc)
	if len(s.conns) == 0 && s.stopExpiryCheck != nil {
		close(s.stopExpiryCheck)
		s.stopExpiryCheck = nil
	}
}

// closeReason says why lc must close, or "" if it may stay open.
func (s *Server) closeReason(lc *liveConn) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closeReasonLocked(lc)
}

func (s *Server) closeReasonLocked(lc *liveConn) string {
	if s.revoked.Has(lc.key) {
		return reasonRevoked
	}
	if !s.now().Before(lc.expires) {
		return reasonExpired
	}
	return ""
}

// closeLocked closes lc once, logging why. s.mu is held.
func (s *Server) closeLocked(lc *liveConn, reason string) {
	if lc.closing {
		return
	}
	lc.closing = true
	s.log.Info("closing a connection", "client_key", ssh.FingerprintSHA256(lc.key), "reason", reason)
	lc.cancel()
}

// checkExpiry closes connections whose certificate has expired, every
// interval until stop is closed.
func (s *Server) checkExpiry(every time.Duration, stop <-chan struct{}) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
		}
		s.mu.Lock()
		for lc := range s.conns {
			if reason := s.closeReasonLocked(lc); reason != "" {
				s.closeLocked(lc, reason)
			}
		}
		s.mu.Unlock()
	}
}

// AddRevocations merges owner-signed revocations into the runner's set, saves
// the set if it grew, and closes open connections of the keys it adds. Either
// every revocation verifies under the owner key or nothing changes.
func (s *Server) AddRevocations(rs []trust.Revocation) (added int, err error) {
	var fresh []trust.Revocation
	added, fresh, err = s.addRevocationsLocked(rs)
	if s.onRevoked != nil && len(fresh) > 0 {
		keys := make([]ssh.PublicKey, len(fresh))
		for i, rev := range fresh {
			keys[i] = rev.Key
		}
		s.onRevoked(keys)
	}
	return added, err
}

// addRevocationsLocked merges rs under the server's lock and returns the
// revocations that were new.
func (s *Server) addRevocationsLocked(rs []trust.Revocation) (added int, fresh []trust.Revocation, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fresh, err = s.revoked.Merge(rs)
	if err != nil {
		return 0, nil, err
	}
	if len(fresh) == 0 {
		return 0, nil, nil
	}
	// Close before saving: the revocation holds in memory even if the save
	// fails.
	keys := map[string]bool{}
	for _, rev := range fresh {
		keys[string(rev.Key.Marshal())] = true
	}
	for lc := range s.conns {
		if keys[string(lc.key.Marshal())] {
			s.closeLocked(lc, reasonRevoked)
		}
	}
	if err := s.store.SaveRevocations(s.revoked); err != nil {
		return len(fresh), fresh, fmt.Errorf("sshsrv: save revocations: %w", err)
	}
	return len(fresh), fresh, nil
}

// RenewHostCert replaces the host certificate presented to new connections.
// The new one must pass every check a client makes, come from a day key
// valid now, certify the same host key and end later than the current one,
// so a stolen day key cannot swap in one that expires at once.
func (s *Server) RenewHostCert(cert *ssh.Certificate) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	if err := trust.CheckHostCert(s.owner, cert, now, trust.HostCheck{Name: s.name, HostKey: s.hostKey.PublicKey(), Role: s.role}); err != nil {
		return err
	}
	day, err := trust.DayCertOf(cert)
	if err != nil {
		return err
	}
	if err := trust.CheckDayCert(s.owner, day, now); err != nil {
		return fmt.Errorf("sshsrv: a renewed host certificate needs a day key valid now: %w", err)
	}
	if cert.ValidBefore <= s.hostCert.ValidBefore {
		return errors.New("sshsrv: the new host certificate does not end later than the current one")
	}
	if err := s.store.SaveHostCert(cert); err != nil {
		return fmt.Errorf("sshsrv: save the host certificate: %w", err)
	}
	s.hostCert = cert
	return nil
}

// cmdTrustSync reads the client's revocation set, adds what the runner lacks,
// and replies with the runner's whole set, so the client can add what it
// lacks.
func (s *Server) cmdTrustSync(ctx context.Context, sess Session) error {
	b, err := readMessage(sess.Stdin(), trust.MaxRevocationBytes)
	if err != nil {
		return err
	}
	theirs, err := trust.ParseRevocations(s.owner, b)
	if err != nil {
		return err
	}
	if _, err := s.AddRevocations(theirs.List()); err != nil {
		return err
	}
	s.mu.Lock()
	reply := s.revoked.Marshal()
	s.mu.Unlock()
	_, err = sess.Stdout().Write(reply)
	return err
}

// cmdRenewHostCert reads a host certificate as one authorized-key line and
// renews with it.
func (s *Server) cmdRenewHostCert(ctx context.Context, sess Session) error {
	b, err := readMessage(sess.Stdin(), maxHostCertBytes)
	if err != nil {
		return err
	}
	pub, _, _, _, err := ssh.ParseAuthorizedKey(b)
	if err != nil {
		return fmt.Errorf("parse the host certificate: %w", err)
	}
	cert, ok := pub.(*ssh.Certificate)
	if !ok {
		return errors.New("expected a host certificate, got a plain key")
	}
	return s.RenewHostCert(cert)
}

// acceptSinkRecord saves and holds rec if it verifies under the owner key and
// is newer than the record held, and passes it to OnSinkRecord. An older or
// equal record changes nothing.
func (s *Server) acceptSinkRecord(rec trust.SinkRecord) error {
	if err := rec.Verify(s.owner); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sinkRecord != nil && !rec.NewerThan(*s.sinkRecord) {
		return nil
	}
	if err := s.store.SaveSinkRecord(rec); err != nil {
		return fmt.Errorf("sshsrv: save the sink record: %w", err)
	}
	s.sinkRecord = &rec
	s.onSinkRecord(rec)
	return nil
}

// cmdSinkRecord reads the client's sink record, if it sent one, keeps it if
// it is newer than the runner's, and replies with the record the runner
// holds (nothing if none), so the client can keep that if it is newer than
// its own. The sink record has a command of its own because trust-sync's
// message admits nothing after the revocation set.
func (s *Server) cmdSinkRecord(ctx context.Context, sess Session) error {
	b, err := readMessage(sess.Stdin(), trust.MaxSinkRecordBytes)
	if err != nil {
		return err
	}
	if len(b) > 0 {
		rec, err := trust.ParseSinkRecord(b)
		if err != nil {
			return err
		}
		if err := s.acceptSinkRecord(rec); err != nil {
			return err
		}
	}
	s.mu.Lock()
	held := s.sinkRecord
	s.mu.Unlock()
	if held == nil {
		return nil
	}
	_, err = sess.Stdout().Write(held.Marshal())
	return err
}

// readMessage reads all of r, refusing more than maxMessage bytes.
func readMessage(r io.Reader, maxMessage int) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, int64(maxMessage)+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxMessage {
		return nil, fmt.Errorf("message is larger than %d bytes", maxMessage)
	}
	return b, nil
}
