// Package ca is the owner's SSH certificate authority: it signs the short-lived
// client certificates and the host certificates that runners present.
package ca

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"fmt"
	"time"

	"golang.org/x/crypto/ssh"
)

const (
	// ClientPrincipal is the one principal a client certificate carries; it is
	// also the SSH user name clients log in as.
	ClientPrincipal = "client"

	clientLifetime = 24 * time.Hour
	hostLifetime   = 30 * 24 * time.Hour
	// backdate tolerates clock skew between the owner and the runner.
	backdate = 5 * time.Minute
)

// NewCA generates a CA key and returns its signer and OpenSSH private key PEM.
func NewCA() (ssh.Signer, []byte, error) {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, nil, fmt.Errorf("generate CA key: %w", err)
	}
	block, err := ssh.MarshalPrivateKey(priv, "allmyram CA")
	if err != nil {
		return nil, nil, fmt.Errorf("marshal CA key: %w", err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		return nil, nil, fmt.Errorf("make CA signer: %w", err)
	}
	return signer, pem.EncodeToMemory(block), nil
}

// SignClient certifies pub as a client for 24 hours from now.
func SignClient(ca ssh.Signer, pub ssh.PublicKey, keyID string, now time.Time) (*ssh.Certificate, error) {
	return sign(ca, pub, ssh.UserCert, keyID, ClientPrincipal, now, clientLifetime)
}

// SignHost certifies pub as the host key of runnerName for 30 days from now.
func SignHost(ca ssh.Signer, pub ssh.PublicKey, runnerName string, now time.Time) (*ssh.Certificate, error) {
	return sign(ca, pub, ssh.HostCert, runnerName, runnerName, now, hostLifetime)
}

func sign(ca ssh.Signer, pub ssh.PublicKey, certType uint32, keyID, principal string, now time.Time, lifetime time.Duration) (*ssh.Certificate, error) {
	cert := &ssh.Certificate{
		Key:             pub,
		CertType:        certType,
		KeyId:           keyID,
		ValidPrincipals: []string{principal},
		ValidAfter:      uint64(now.Add(-backdate).Unix()),
		ValidBefore:     uint64(now.Add(lifetime).Unix()),
	}
	if err := cert.SignCert(rand.Reader, ca); err != nil {
		return nil, fmt.Errorf("sign certificate: %w", err)
	}
	return cert, nil
}
