// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package join

import (
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"

	"allmyram.org/internal/runner"
	"allmyram.org/internal/trust"
	"allmyram.org/internal/version"

	"golang.org/x/crypto/ssh"
)

const bundleTag = "allmyram-trust-bundle-v1\x00"

// TrustBundle is what a member's trust.json is written from (a runner's
// root-owned one, or the one a sink writes itself), bound to the member's
// role, name and host key (as an authorized-key line).
type TrustBundle struct {
	Role    trust.Role       `json:"role"`
	Name    string           `json:"name"`
	HostKey string           `json:"host_key"`
	Trust   runner.TrustFile `json:"trust"`
}

// signedBundle is the bundle's form on the wire: the JSON body and the invite
// signing key's signature over bundleTag and Body.
type signedBundle struct {
	Body []byte `json:"body"`
	Sig  []byte `json:"sig"`
}

// SignBundle signs b with the invite signing key after checking every field.
func SignBundle(priv ed25519.PrivateKey, b TrustBundle) ([]byte, error) {
	if len(priv) != ed25519.PrivateKeySize {
		return nil, errors.New("join: the invite signing key is not an ed25519 private key")
	}
	if err := checkBundle(b); err != nil {
		return nil, err
	}
	body, err := json.Marshal(b)
	if err != nil {
		return nil, err
	}
	return json.Marshal(signedBundle{Body: body, Sig: ed25519.Sign(priv, append([]byte(bundleTag), body...))})
}

// VerifyBundle checks that data was signed by inv's signing key, names this
// member's role, name and host key, and holds valid trust settings for that
// role, and returns them.
func VerifyBundle(inv Invite, data []byte, name string, hostKey ssh.PublicKey, role trust.Role) (runner.TrustFile, error) {
	if len(inv.SignKey) != ed25519.PublicKeySize {
		return runner.TrustFile{}, errors.New("join: the invite has no valid signing key")
	}
	var sb signedBundle
	if err := decodeStrict(data, &sb); err != nil {
		return runner.TrustFile{}, fmt.Errorf("join: %w", version.CantRead("the trust bundle", err))
	}
	if !ed25519.Verify(inv.SignKey, append([]byte(bundleTag), sb.Body...), sb.Sig) {
		return runner.TrustFile{}, errors.New("join: the trust bundle was not signed by this invite's key")
	}
	var b TrustBundle
	if err := decodeStrict(sb.Body, &b); err != nil {
		return runner.TrustFile{}, fmt.Errorf("join: %w", version.CantRead("the trust bundle", err))
	}
	if err := checkBundle(b); err != nil {
		return runner.TrustFile{}, err
	}
	if b.Role != role {
		return runner.TrustFile{}, fmt.Errorf("join: the trust bundle is for a %s, not a %s", b.Role, role)
	}
	if b.Name != name {
		return runner.TrustFile{}, fmt.Errorf("join: the trust bundle is for %s %q, not %q", b.Role, b.Name, name)
	}
	hk, _ := parsePlainKey(b.HostKey) // checkBundle parsed it
	if !keysEqual(hk, hostKey) {
		return runner.TrustFile{}, errors.New("join: the trust bundle is for another host key")
	}
	return b.Trust, nil
}

func checkBundle(b TrustBundle) error {
	if !runnerNameRE.MatchString(b.Name) {
		return fmt.Errorf("join: trust bundle: %q is not a valid runner name", b.Name)
	}
	if _, err := parsePlainKey(b.HostKey); err != nil {
		return fmt.Errorf("join: trust bundle: host key: %w", err)
	}
	var err error
	if b.Role != trust.RoleRunner && b.Role != trust.RoleSink {
		err = fmt.Errorf("role %q is not a runner's or a sink's", b.Role)
	} else {
		err = b.Trust.Validate()
	}
	if err != nil {
		return fmt.Errorf("join: %w", version.CantRead("the trust bundle", err))
	}
	return nil
}
