// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package runner

import (
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"os"
	"regexp"

	"github.com/google/renameio/v2"
	"golang.org/x/crypto/ssh"

	"allmyram.org/internal/sshsrv"
	"allmyram.org/internal/trust"
)

var nodeKeyPattern = regexp.MustCompile(`^nodekey:[0-9a-f]{64}$`)

// TrustFile is the runner's trust root, the root-owned /etc/allmyram/trust.json
// that `allmyram install-step write-trust` writes. The runner cannot change it.
type TrustFile struct {
	// OwnerPublicKey is the owner key, as an authorized-key line.
	OwnerPublicKey string `json:"owner_public_key"`
	// Allowed lists the tailcat node keys ("nodekey:" and 64 hex digits) of the
	// clients that may connect.
	Allowed []string `json:"allowed"`
	// EgressCheckTailnetPeer is a tailnet address the egress self-check
	// proves a job cannot reach. A sink, which runs no jobs, has none.
	EgressCheckTailnetPeer string `json:"egress_check_tailnet_peer,omitempty"`
}

// Validate checks every field of a runner's trust file, so a bad one stops
// the runner at start.
func (t TrustFile) Validate() error {
	if err := t.validateMember(); err != nil {
		return err
	}
	if _, err := netip.ParseAddr(t.EgressCheckTailnetPeer); err != nil {
		return fmt.Errorf("egress_check_tailnet_peer: %w", err)
	}
	return nil
}

// ValidateSink checks every field of a sink's trust file. A sink runs no
// jobs, so it has no egress self-check and no tailnet peer for one.
func (t TrustFile) ValidateSink() error {
	if err := t.validateMember(); err != nil {
		return err
	}
	if t.EgressCheckTailnetPeer != "" {
		return errors.New("egress_check_tailnet_peer must be empty for a sink, which runs no jobs")
	}
	return nil
}

// validateMember checks the fields every member's trust file has.
func (t TrustFile) validateMember() error {
	if _, err := t.owner(); err != nil {
		return err
	}
	if len(t.Allowed) == 0 {
		return errors.New("allowed must list at least one client node key")
	}
	for _, k := range t.Allowed {
		if !nodeKeyPattern.MatchString(k) {
			return fmt.Errorf("allowed: %q is not a node key (nodekey: and 64 hex digits)", k)
		}
	}
	return nil
}

// owner parses OwnerPublicKey and checks its type.
func (t TrustFile) owner() (ssh.PublicKey, error) {
	if t.OwnerPublicKey == "" {
		return nil, errors.New("owner_public_key is required")
	}
	k, _, _, _, err := ssh.ParseAuthorizedKey([]byte(t.OwnerPublicKey))
	if err != nil {
		return nil, fmt.Errorf("owner_public_key: %w", err)
	}
	if err := trust.CheckOwnerKeyType(k); err != nil {
		return nil, fmt.Errorf("owner_public_key: %w", err)
	}
	return k, nil
}

// HostCertFile is the runner's host certificate, which the owner signed.
func (c Config) HostCertFile() string { return c.StateDir + "/host-cert.pub" }

// RevocationsFile is the owner-signed revocation set the runner holds.
func (c Config) RevocationsFile() string { return c.StateDir + "/revocations" }

// SinkRecordFile is the owner-signed sink record the runner holds.
func (c Config) SinkRecordFile() string { return c.StateDir + "/sink-record" }

// FileStore keeps what the owner signed and the runner received in the state
// directory. Each write is atomic and the files are 0600.
type FileStore struct{ Config Config }

var _ sshsrv.Store = FileStore{}

func (s FileStore) SaveRevocations(r *trust.Revocations) error {
	return renameio.WriteFile(s.Config.RevocationsFile(), r.Marshal(), 0o600)
}

func (s FileStore) SaveHostCert(cert *ssh.Certificate) error {
	return renameio.WriteFile(s.Config.HostCertFile(), ssh.MarshalAuthorizedKey(cert), 0o600)
}

func (s FileStore) SaveSinkRecord(r trust.SinkRecord) error {
	return renameio.WriteFile(s.Config.SinkRecordFile(), r.Marshal(), 0o600)
}

// LoadSinkRecord reads the sink record from the state directory and verifies
// it under cfg.Owner. It returns nil when the runner holds none, and also,
// with a warning to log, for a record it can't read, parse or verify: a
// runner never refuses to start over telemetry, and the laptop sends a good
// record the next time it connects.
func LoadSinkRecord(cfg Config, log *slog.Logger) *trust.SinkRecord {
	path := cfg.SinkRecordFile()
	setAside := func(err error) *trust.SinkRecord {
		log.Warn("telemetry: set aside the sink record; running without a sink until the laptop sends one", "file", path, "err", err)
		return nil
	}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return setAside(err)
	}
	rec, err := trust.ParseSinkRecord(b)
	if err != nil {
		return setAside(err)
	}
	if err := rec.Verify(cfg.Owner); err != nil {
		return setAside(err)
	}
	return &rec
}

// LoadTrustState reads the host certificate and the revocation set from the
// state directory. A missing revocations file is an empty set; a missing host
// certificate means the runner never joined. cfg.Owner must be set: the
// revocations are checked against it.
func LoadTrustState(cfg Config) (hostCert *ssh.Certificate, revs *trust.Revocations, err error) {
	certText, err := os.ReadFile(cfg.HostCertFile())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil, fmt.Errorf("this runner has not joined: run install.sh --join, or allmyram install --join on a Mac (no %s)", cfg.HostCertFile())
	}
	if err != nil {
		return nil, nil, err
	}
	pub, _, _, _, err := ssh.ParseAuthorizedKey(certText)
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", cfg.HostCertFile(), err)
	}
	hostCert, ok := pub.(*ssh.Certificate)
	if !ok || hostCert.CertType != ssh.HostCert {
		return nil, nil, fmt.Errorf("%s is not an SSH host certificate", cfg.HostCertFile())
	}
	b, err := os.ReadFile(cfg.RevocationsFile())
	if errors.Is(err, os.ErrNotExist) {
		return hostCert, trust.NewRevocations(cfg.Owner), nil
	}
	if err != nil {
		return nil, nil, err
	}
	revs, err = trust.ParseRevocations(cfg.Owner, b)
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", cfg.RevocationsFile(), err)
	}
	return hostCert, revs, nil
}
