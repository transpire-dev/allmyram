// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package trust

import (
	"crypto"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"fmt"
	"time"

	"golang.org/x/crypto/ssh"
)

// DayKey is a key the owner has certified for a day. It signs
// client and host certificates without the owner key being asked again.
type DayKey struct {
	Signer ssh.Signer
	Cert   *ssh.Certificate
}

func generateDayKey(owner ssh.PublicKey) (crypto.PrivateKey, error) {
	if owner.Type() == ssh.KeyAlgoMLDSA87P384 {
		return ssh.GenerateCompositeKey(ssh.KeyAlgoMLDSA87P384)
	}
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	return priv, err
}

// NewDayKey makes a day key and has owner certify it, checking the result
// with CheckDayCert. The second result is the day key's private key as PEM.
func NewDayKey(owner ssh.Signer, now time.Time) (DayKey, []byte, error) {
	if err := CheckOwnerKeyType(owner.PublicKey()); err != nil {
		return DayKey{}, nil, err
	}
	priv, err := generateDayKey(owner.PublicKey())
	if err != nil {
		return DayKey{}, nil, err
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		return DayKey{}, nil, err
	}
	cert := &ssh.Certificate{
		Key:             signer.PublicKey(),
		CertType:        ssh.UserCert,
		KeyId:           "allmyram day key",
		ValidPrincipals: []string{DayKeyPrincipal},
		ValidAfter:      uint64(now.Add(-Skew).Unix()),
		ValidBefore:     uint64(now.Add(DayKeyLifetime).Unix()),
	}
	if err := cert.SignCert(rand.Reader, owner); err != nil {
		return DayKey{}, nil, fmt.Errorf("trust: certify the day key: %w", err)
	}
	if err := CheckDayCert(owner.PublicKey(), cert, now); err != nil {
		return DayKey{}, nil, err
	}
	block, err := ssh.MarshalPrivateKey(priv, "allmyram day key")
	if err != nil {
		return DayKey{}, nil, err
	}
	return DayKey{Signer: signer, Cert: cert}, pem.EncodeToMemory(block), nil
}

// LoadDayKey reads a day key saved as the private key PEM and the
// certificate's authorized-key text. It does not judge the certificate: use
// CheckDayCert with the owner key.
func LoadDayKey(keyPEM, certText []byte) (DayKey, error) {
	signer, err := ssh.ParsePrivateKey(keyPEM)
	if err != nil {
		return DayKey{}, fmt.Errorf("trust: parse day key: %w", err)
	}
	pub, _, _, _, err := ssh.ParseAuthorizedKey(certText)
	if err != nil {
		return DayKey{}, fmt.Errorf("trust: parse day-key certificate: %w", err)
	}
	cert, ok := pub.(*ssh.Certificate)
	if !ok {
		return DayKey{}, errors.New("trust: day-key certificate file holds a plain key")
	}
	if string(cert.Key.Marshal()) != string(signer.PublicKey().Marshal()) {
		return DayKey{}, errors.New("trust: day-key certificate is for another key")
	}
	return DayKey{Signer: signer, Cert: cert}, nil
}

// SignClient certifies a client key until the day key's own certificate ends,
// carrying the owner's approval of that key and the day key's certificate.
func (d DayKey) SignClient(pub ssh.PublicKey, approval Approval, now time.Time) (*ssh.Certificate, error) {
	cert := &ssh.Certificate{
		Key:             pub,
		CertType:        ssh.UserCert,
		KeyId:           ssh.FingerprintSHA256(pub),
		ValidPrincipals: []string{ClientPrincipal},
		ValidAfter:      uint64(now.Add(-Skew).Unix()),
		ValidBefore:     d.Cert.ValidBefore,
		Permissions: ssh.Permissions{Extensions: map[string]string{
			ExtDayCert:  string(d.Cert.Marshal()),
			ExtApproval: string(approval.Marshal()),
		}},
	}
	if err := cert.SignCert(rand.Reader, d.Signer); err != nil {
		return nil, fmt.Errorf("trust: sign client certificate: %w", err)
	}
	return cert, nil
}

// Role is what a member does for the owner, stated in its host certificate's
// ExtRole extension and checked exactly, so one kind of member never passes
// as another.
type Role string

// RoleRunner is a member that runs jobs.
const RoleRunner Role = "runner"

// RoleSink is the member that receives the runners' metrics.
const RoleSink Role = "sink"

// SignHost certifies a member's host key under name, in role, for
// HostLifetime.
func (d DayKey) SignHost(pub ssh.PublicKey, name string, role Role, now time.Time) (*ssh.Certificate, error) {
	if role == "" {
		return nil, errors.New("trust: a host certificate needs a role")
	}
	cert := &ssh.Certificate{
		Key:             pub,
		CertType:        ssh.HostCert,
		KeyId:           name,
		ValidPrincipals: []string{name},
		ValidAfter:      uint64(now.Add(-Skew).Unix()),
		ValidBefore:     uint64(now.Add(HostLifetime).Unix()),
		Permissions: ssh.Permissions{Extensions: map[string]string{
			ExtDayCert: string(d.Cert.Marshal()),
			ExtRole:    string(role),
		}},
	}
	if err := cert.SignCert(rand.Reader, d.Signer); err != nil {
		return nil, fmt.Errorf("trust: sign host certificate: %w", err)
	}
	return cert, nil
}
