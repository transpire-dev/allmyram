// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

// Package join is the protocol that joins a runner to the owner's laptop by
// invite. Both sides take a connection and return results, so a CLI or a UI
// can drive them; the package never reads a terminal or prints.
//
// The laptop commits to its message first, the runner then sends its own
// signed by its host key, and the laptop reveals. Both compute a short
// fingerprint over the whole exchange for the owner to compare. On approval
// the laptop sends the host certificate, its revocations, and the runner's
// trust settings in a bundle signed with the invite's key.
package join

import (
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"strings"
	"unicode"

	"github.com/tailscale/tailcat"
	"golang.org/x/crypto/ssh"
)

const invitePrefix = "allmyram-invite-v1:"

// Invite is what the laptop gives the runner out of band: the address of its
// single-use listener and the public half of its invite signing key. The
// address is a bearer secret, so an Invite is never logged.
type Invite struct {
	Addr    tailcat.Addr
	SignKey ed25519.PublicKey
}

type inviteWire struct {
	Addr    string
	SignKey []byte
}

func (i Invite) marshal() []byte {
	return ssh.Marshal(inviteWire{Addr: string(i.Addr), SignKey: i.SignKey})
}

// String encodes the invite for the owner to copy to the runner.
func (i Invite) String() string {
	return invitePrefix + base64.RawURLEncoding.EncodeToString(i.marshal())
}

var errDamagedInvite = errors.New("join: the invite is damaged; copy it again in full")

// ParseInvite decodes an invite, ignoring any whitespace a paste added. Its
// errors never repeat the invite.
func ParseInvite(s string) (Invite, error) {
	s = strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return -1
		}
		return r
	}, s)
	body, ok := strings.CutPrefix(s, invitePrefix)
	if !ok {
		return Invite{}, errors.New("join: not an allmyram invite (it starts with " + invitePrefix + ")")
	}
	raw, err := base64.RawURLEncoding.DecodeString(body)
	if err != nil {
		return Invite{}, errDamagedInvite
	}
	var w inviteWire
	if err := ssh.Unmarshal(raw, &w); err != nil {
		return Invite{}, errDamagedInvite
	}
	if len(w.SignKey) != ed25519.PublicKeySize {
		return Invite{}, errDamagedInvite
	}
	if _, err := tailcat.ParseAddr(tailcat.Addr(w.Addr)); err != nil {
		return Invite{}, errDamagedInvite
	}
	return Invite{Addr: tailcat.Addr(w.Addr), SignKey: ed25519.PublicKey(w.SignKey)}, nil
}
