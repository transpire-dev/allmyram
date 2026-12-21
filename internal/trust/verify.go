// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package trust

import (
	"bytes"
	"errors"
	"fmt"
	"time"

	"golang.org/x/crypto/ssh"
)

// Names and limits of the certificate chain: the owner key certifies a day
// key, and the day key signs client and host certificates, each carrying the
// day key's certificate in the ExtDayCert extension. OpenSSH certificates
// cannot chain, so allmyram checks the chain itself here, on both sides.
const (
	ClientPrincipal = "client"
	DayKeyPrincipal = "allmyram-day-key"
	ExtDayCert      = "day-key-cert@allmyram"
	ExtApproval     = "client-key-approval@allmyram"
	ExtRole         = "role@allmyram"

	// Skew is how far behind a verifier's clock may be. Signers backdate
	// ValidAfter by Skew; verifiers allow twice Skew on top of each lifetime.
	Skew           = 5 * time.Minute
	DayKeyLifetime = 24 * time.Hour
	HostLifetime   = 30 * 24 * time.Hour
)

// The owner may approve a signature without seeing what it signs (some
// agents never say, and some never ask), so a rogue process could get a
// long-lived day key signed. Verifiers cap spans themselves.
const (
	maxDaySpan  = DayKeyLifetime + 2*Skew
	maxHostSpan = HostLifetime + 2*Skew
)

// DayCertOf returns the day-key certificate embedded in cert. It is not
// checked; use CheckDayCert.
func DayCertOf(cert *ssh.Certificate) (*ssh.Certificate, error) {
	raw, ok := cert.Extensions[ExtDayCert]
	if !ok {
		return nil, errors.New("trust: certificate carries no day-key certificate")
	}
	k, err := ssh.ParsePublicKey([]byte(raw))
	if err != nil {
		return nil, fmt.Errorf("trust: parse day-key certificate: %w", err)
	}
	day, ok := k.(*ssh.Certificate)
	if !ok {
		return nil, errors.New("trust: day-key extension holds a plain key, not a certificate")
	}
	return day, nil
}

// CheckDayCert checks that day is a day-key certificate signed by owner and
// valid at now.
func CheckDayCert(owner ssh.PublicKey, day *ssh.Certificate, now time.Time) error {
	return checkDayCert(owner, day, now, false)
}

// checkDayCert checks a day-key certificate, leaving out whether it has
// expired when ignoreExpiry is set: a host certificate outlives its day key.
func checkDayCert(owner ssh.PublicKey, day *ssh.Certificate, now time.Time, ignoreExpiry bool) error {
	if err := checkSignedCert(owner, day, ssh.UserCert, DayKeyPrincipal); err != nil {
		return fmt.Errorf("trust: day-key certificate: %w", err)
	}
	if len(day.ValidPrincipals) != 1 {
		return fmt.Errorf("trust: day-key certificate must carry only the principal %q, not %q", DayKeyPrincipal, day.ValidPrincipals)
	}
	if err := checkTimes(day, now, maxDaySpan, ignoreExpiry); err != nil {
		return fmt.Errorf("trust: day-key certificate: %w", err)
	}
	return nil
}

// CheckClientCert checks a client certificate as a runner does: signed by a
// day key the owner certified, both valid at now, carrying an owner-signed
// approval of the key it certifies, and that key not revoked. revoked may be
// nil. It returns when the certificate stops being valid, the earlier of its
// own and its day key's ValidBefore.
func CheckClientCert(owner ssh.PublicKey, cert *ssh.Certificate, now time.Time, revoked func(ssh.PublicKey) bool) (expires time.Time, err error) {
	day, err := DayCertOf(cert)
	if err != nil {
		return time.Time{}, err
	}
	if err := checkDayCert(owner, day, now, false); err != nil {
		return time.Time{}, err
	}
	if err := checkSignedCert(day.Key, cert, ssh.UserCert, ClientPrincipal); err != nil {
		return time.Time{}, fmt.Errorf("trust: client certificate: %w", err)
	}
	// A day-key certificate's span is capped, so a client certificate needs
	// no cap of its own beyond ending with its day key.
	if err := checkTimes(cert, now, 0, false); err != nil {
		return time.Time{}, fmt.Errorf("trust: client certificate: %w", err)
	}
	if cert.ValidBefore > day.ValidBefore {
		return time.Time{}, errors.New("trust: client certificate outlives its day key")
	}

	raw, ok := cert.Extensions[ExtApproval]
	if !ok {
		return time.Time{}, errors.New("trust: client certificate carries no approval of its key")
	}
	approval, err := ParseApproval([]byte(raw))
	if err != nil {
		return time.Time{}, err
	}
	if !bytes.Equal(approval.Key.Marshal(), cert.Key.Marshal()) {
		return time.Time{}, errors.New("trust: client certificate's approval is for another key")
	}
	if err := approval.Verify(owner); err != nil {
		return time.Time{}, fmt.Errorf("trust: client key approval: %w", err)
	}
	if revoked != nil && revoked(cert.Key) {
		return time.Time{}, errors.New("trust: client key is revoked")
	}

	return time.Unix(int64(min(cert.ValidBefore, day.ValidBefore)), 0), nil
}

// HostCheck says what a host certificate must certify: the member's name, the
// host key pinned for it, and its role, which must match the certificate's
// ExtRole exactly and may not be empty. IgnoreExpiry accepts a certificate that has
// expired (still requiring every other rule), so a runner with an expired
// certificate can be reached to renew it.
type HostCheck struct {
	Name         string
	HostKey      ssh.PublicKey
	Role         Role
	IgnoreExpiry bool
}

// CheckHostCert checks a host certificate as the client does: signed by a day
// key the owner certified, naming hc.Name, certifying hc.HostKey, stating
// hc.Role, valid at now and ending no later than HostLifetime after its day key. The day key itself
// may have expired.
func CheckHostCert(owner ssh.PublicKey, cert *ssh.Certificate, now time.Time, hc HostCheck) error {
	day, err := DayCertOf(cert)
	if err != nil {
		return err
	}
	if err := checkDayCert(owner, day, now, true); err != nil {
		return err
	}
	if err := checkSignedCert(day.Key, cert, ssh.HostCert, hc.Name); err != nil {
		return fmt.Errorf("trust: host certificate: %w", err)
	}
	if hc.HostKey == nil || !bytes.Equal(cert.Key.Marshal(), hc.HostKey.Marshal()) {
		return errors.New("trust: host certificate certifies a key other than the pinned host key")
	}
	if hc.Role == "" {
		return errors.New("trust: host check names no role")
	}
	if role, ok := cert.Extensions[ExtRole]; !ok {
		return errors.New("trust: host certificate states no role")
	} else if Role(role) != hc.Role {
		return fmt.Errorf("trust: host certificate's role is %q, not %q", role, hc.Role)
	}
	if err := checkTimes(cert, now, maxHostSpan, hc.IgnoreExpiry); err != nil {
		return fmt.Errorf("trust: host certificate: %w", err)
	}
	// checkDayCert has ruled out an infinite ValidBefore and capped the day
	// key's span, so this sum cannot wrap.
	if cert.ValidBefore > day.ValidBefore+uint64(HostLifetime/time.Second) {
		return fmt.Errorf("trust: host certificate ends more than %v after its day key", HostLifetime)
	}
	return nil
}

// checkSignedCert checks that cert was signed by signer, is of certType,
// lists principal, and has no critical options. It decides nothing about
// time: checkTimes does that.
func checkSignedCert(signer ssh.PublicKey, cert *ssh.Certificate, certType uint32, principal string) error {
	if !bytes.Equal(cert.SignatureKey.Marshal(), signer.Marshal()) {
		return errors.New("signed by an unexpected key")
	}
	if cert.CertType != certType {
		return fmt.Errorf("certificate type %d, want %d", cert.CertType, certType)
	}
	// CheckCert also checks time, which checkTimes does with the rules
	// allmyram needs, so its clock is pinned to ValidAfter: the start of
	// the certificate's own validity, at which only the signature,
	// principal and critical options can fail. (A certificate whose
	// ValidAfter is not before ValidBefore fails here too.)
	checker := &ssh.CertChecker{Clock: func() time.Time { return time.Unix(int64(cert.ValidAfter), 0) }}
	if err := checker.CheckCert(principal, cert); err != nil {
		return err
	}
	// CheckCert refuses critical options it was not told to support; this
	// restates the rule so it does not rest on that default.
	if len(cert.CriticalOptions) > 0 {
		return errors.New("critical options are not accepted")
	}
	return nil
}

// checkTimes applies the time rules: a finite ValidBefore after ValidAfter,
// ValidAfter not after now, a span of at most maxSpan (0 for no cap), and,
// unless ignoreExpiry, ValidBefore still ahead of now. The signer backdates
// ValidAfter by Skew, so a verifier adds no tolerance of its own.
func checkTimes(cert *ssh.Certificate, now time.Time, maxSpan time.Duration, ignoreExpiry bool) error {
	if cert.ValidBefore == ssh.CertTimeInfinity {
		return errors.New("certificate never expires")
	}
	if cert.ValidAfter >= cert.ValidBefore {
		return errors.New("ValidAfter is not before ValidBefore")
	}
	nowUnix := uint64(max(now.Unix(), 0))
	if cert.ValidAfter > nowUnix {
		return errors.New("certificate is not valid yet")
	}
	if maxSpan > 0 && cert.ValidBefore-cert.ValidAfter > uint64(maxSpan/time.Second) {
		return fmt.Errorf("certificate spans more than %v", maxSpan)
	}
	if !ignoreExpiry && nowUnix >= cert.ValidBefore {
		return errors.New("certificate has expired")
	}
	return nil
}
