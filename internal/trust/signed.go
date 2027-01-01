// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

// Package trust holds the objects the owner's key signs: approvals of client
// keys and permanent revocations of them.
package trust

import (
	"crypto/rand"
	"errors"
	"fmt"
	"sort"
	"time"

	"go4.org/mem"
	"golang.org/x/crypto/ssh"
	"tailscale.com/types/key"
)

// Domain tags prefix every signed message so a signature made for one purpose
// never verifies for another.
const (
	ApprovalTag   = "allmyram-client-key-v1\x00"
	RevocationTag = "allmyram-revoke-v1\x00"
	SinkRecordTag = "allmyram-sink-record-v1\x00"
)

const (
	MaxRevocations = 256
	// MaxRevocationBytes bounds both directions of trust-sync. A full
	// set of hybrid signatures on hybrid keys takes up to 1,916,420 bytes.
	MaxRevocationBytes = 2 << 20
	// MaxSinkRecordBytes accommodates one hybrid signature and the node key.
	MaxSinkRecordBytes = 8 << 10
)

var ErrTooManyRevocations = errors.New("trust: revocation set would exceed the limit of 256")

// ErrBadSignature is a well-formed signed item whose signature does not
// verify under the owner key, as when it was made by another owner.
var ErrBadSignature = errors.New("trust: signature does not verify under the owner key")

// CheckOwnerKeyType restricts the keys that can certify a day key and sign
// approvals, revocations and sink records.
func CheckOwnerKeyType(k ssh.PublicKey) error {
	switch k.Type() {
	case ssh.KeyAlgoECDSA384, ssh.KeyAlgoECDSA256, ssh.KeyAlgoED25519:
		return nil
	case ssh.KeyAlgoMLDSA87P384:
		// Validate the agent's opaque blob before init writes owner.pub
		// or asks for approval.
		pub, err := ssh.ParsePublicKey(k.Marshal())
		if err != nil {
			return fmt.Errorf("trust: cannot read ssh-mldsa87-p384 owner key: %w", err)
		}
		if pub.Type() != k.Type() {
			return errors.New("trust: agent key type differs from its public key")
		}
		return nil
	}
	return fmt.Errorf("trust: owner key type %s is not supported; use ssh-mldsa87-p384, ecdsa-sha2-nistp384, ecdsa-sha2-nistp256 or ssh-ed25519", k.Type())
}

// signedMessage is what the owner signs: the tag, then the owner key and the
// subject key, so a signature is bound to one owner.
func signedMessage(tag string, owner, key ssh.PublicKey) []byte {
	body := ssh.Marshal(struct{ Owner, Key []byte }{owner.Marshal(), key.Marshal()})
	return append([]byte(tag), body...)
}

func sign(tag string, owner ssh.Signer, key ssh.PublicKey) (*ssh.Signature, error) {
	if err := CheckOwnerKeyType(owner.PublicKey()); err != nil {
		return nil, err
	}
	msg := signedMessage(tag, owner.PublicKey(), key)
	sig, err := owner.Sign(rand.Reader, msg)
	if err != nil {
		return nil, fmt.Errorf("trust: sign: %w", err)
	}
	if err := owner.PublicKey().Verify(msg, sig); err != nil {
		return nil, errors.New("trust: the agent returned a signature that does not verify under owner.pub")
	}
	return sig, nil
}

func verify(tag string, owner, key ssh.PublicKey, sig *ssh.Signature) error {
	if sig == nil {
		return errors.New("trust: missing signature")
	}
	if err := owner.Verify(signedMessage(tag, owner, key), sig); err != nil {
		return fmt.Errorf("%w: %w", ErrBadSignature, err)
	}
	return nil
}

func marshalItem(key ssh.PublicKey, sig *ssh.Signature) []byte {
	return ssh.Marshal(struct{ Key, Sig []byte }{key.Marshal(), ssh.Marshal(*sig)})
}

func parseItem(b []byte) (ssh.PublicKey, *ssh.Signature, error) {
	var w struct{ Key, Sig []byte }
	if err := ssh.Unmarshal(b, &w); err != nil {
		return nil, nil, fmt.Errorf("trust: parse: %w", err)
	}
	key, err := ssh.ParsePublicKey(w.Key)
	if err != nil {
		return nil, nil, fmt.Errorf("trust: parse key: %w", err)
	}
	sig := new(ssh.Signature)
	if err := ssh.Unmarshal(w.Sig, sig); err != nil {
		return nil, nil, fmt.Errorf("trust: parse signature: %w", err)
	}
	return key, sig, nil
}

// Approval is the owner's signature over a client key.
type Approval struct {
	Key ssh.PublicKey
	Sig *ssh.Signature
}

func SignApproval(owner ssh.Signer, key ssh.PublicKey) (Approval, error) {
	sig, err := sign(ApprovalTag, owner, key)
	if err != nil {
		return Approval{}, err
	}
	return Approval{Key: key, Sig: sig}, nil
}

func (a Approval) Verify(owner ssh.PublicKey) error {
	return verify(ApprovalTag, owner, a.Key, a.Sig)
}

func (a Approval) Marshal() []byte { return marshalItem(a.Key, a.Sig) }

func ParseApproval(b []byte) (Approval, error) {
	key, sig, err := parseItem(b)
	return Approval{Key: key, Sig: sig}, err
}

// Revocation is the owner's signature permanently revoking a client key.
type Revocation struct {
	Key ssh.PublicKey
	Sig *ssh.Signature
}

func SignRevocation(owner ssh.Signer, key ssh.PublicKey) (Revocation, error) {
	sig, err := sign(RevocationTag, owner, key)
	if err != nil {
		return Revocation{}, err
	}
	return Revocation{Key: key, Sig: sig}, nil
}

func (r Revocation) Verify(owner ssh.PublicKey) error {
	return verify(RevocationTag, owner, r.Key, r.Sig)
}

func (r Revocation) Marshal() []byte { return marshalItem(r.Key, r.Sig) }

func ParseRevocation(b []byte) (Revocation, error) {
	key, sig, err := parseItem(b)
	return Revocation{Key: key, Sig: sig}, err
}

// Revocations is the set of revoked client keys under one owner. It is not
// safe for concurrent use; callers lock.
type Revocations struct {
	owner ssh.PublicKey
	items map[string]Revocation // keyed by Key.Marshal()
}

func NewRevocations(owner ssh.PublicKey) *Revocations {
	return &Revocations{owner: owner, items: map[string]Revocation{}}
}

func (r *Revocations) Owner() ssh.PublicKey { return r.owner }

func (r *Revocations) Len() int { return len(r.items) }

func (r *Revocations) Has(k ssh.PublicKey) bool {
	_, ok := r.items[string(k.Marshal())]
	return ok
}

// List returns the revocations sorted by Key.Marshal().
func (r *Revocations) List() []Revocation {
	ids := make([]string, 0, len(r.items))
	for id := range r.items {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	out := make([]Revocation, len(ids))
	for i, id := range ids {
		out[i] = r.items[id]
	}
	return out
}

// CheckClientKeyType limits laptop identities to keys we can revoke.
func CheckClientKeyType(k ssh.PublicKey) error {
	switch k.Type() {
	case ssh.KeyAlgoED25519, ssh.KeyAlgoMLDSA87P384:
		return nil
	}
	return fmt.Errorf("trust: only ssh-ed25519 and ssh-mldsa87-p384 client keys can be revoked, not %s", k.Type())
}

// Merge adds rs to the set and returns the ones that were new. Either every
// revocation verifies and the result fits the cap, or the set is unchanged.
func (r *Revocations) Merge(rs []Revocation) (added []Revocation, err error) {
	fresh := map[string]Revocation{}
	for _, rev := range rs {
		if rev.Key == nil {
			return nil, errors.New("trust: revocation has no key")
		}
		if err := CheckClientKeyType(rev.Key); err != nil {
			return nil, err
		}
		if err := rev.Verify(r.owner); err != nil {
			return nil, err
		}
		id := string(rev.Key.Marshal())
		if _, have := r.items[id]; have {
			continue
		}
		if _, dup := fresh[id]; dup {
			continue
		}
		fresh[id] = rev
		added = append(added, rev)
	}
	if len(r.items)+len(fresh) > MaxRevocations {
		return nil, ErrTooManyRevocations
	}
	for id, rev := range fresh {
		r.items[id] = rev
	}
	return added, nil
}

// Marshal encodes the set as one string holding each item length-prefixed, in
// List order.
func (r *Revocations) Marshal() []byte {
	var items []byte
	for _, rev := range r.List() {
		items = append(items, ssh.Marshal(struct{ Item []byte }{rev.Marshal()})...)
	}
	return ssh.Marshal(struct{ Items []byte }{items})
}

// ParseRevocations decodes a set and verifies every revocation under owner.
func ParseRevocations(owner ssh.PublicKey, b []byte) (*Revocations, error) {
	if err := CheckOwnerKeyType(owner); err != nil {
		return nil, err
	}
	var w struct{ Items []byte }
	if err := ssh.Unmarshal(b, &w); err != nil {
		return nil, fmt.Errorf("trust: parse revocations: %w", err)
	}
	var revs []Revocation
	for rest := w.Items; len(rest) > 0; {
		// Bound signature checks even when many records revoke the same key.
		if len(revs) == MaxRevocations {
			return nil, ErrTooManyRevocations
		}
		var it struct {
			Item []byte
			Rest []byte `ssh:"rest"`
		}
		if err := ssh.Unmarshal(rest, &it); err != nil {
			return nil, fmt.Errorf("trust: parse revocations: %w", err)
		}
		rev, err := ParseRevocation(it.Item)
		if err != nil {
			return nil, err
		}
		revs = append(revs, rev)
		rest = it.Rest
	}
	r := NewRevocations(owner)
	if _, err := r.Merge(revs); err != nil {
		return nil, err
	}
	return r, nil
}

// SinkRecord is the owner's signed statement of which tailcat node is the
// sink as of Signed. A zero NodeKey says there is no sink. The signing time
// orders records: the newest wins.
type SinkRecord struct {
	Signed  time.Time // whole-second precision
	NodeKey key.NodePublic
	Sig     *ssh.Signature
}

// nodeKeyBytes is the 32 raw key bytes, or none for the zero key.
func nodeKeyBytes(k key.NodePublic) []byte {
	if k.IsZero() {
		return nil
	}
	raw := k.Raw32()
	return raw[:]
}

func sinkRecordMessage(owner ssh.PublicKey, signed time.Time, nodeKey key.NodePublic) []byte {
	body := ssh.Marshal(struct {
		Owner   []byte
		Signed  uint64
		NodeKey []byte
	}{owner.Marshal(), uint64(signed.Unix()), nodeKeyBytes(nodeKey)})
	return append([]byte(SinkRecordTag), body...)
}

func SignSinkRecord(owner ssh.Signer, signed time.Time, nodeKey key.NodePublic) (SinkRecord, error) {
	if err := CheckOwnerKeyType(owner.PublicKey()); err != nil {
		return SinkRecord{}, err
	}
	msg := sinkRecordMessage(owner.PublicKey(), signed, nodeKey)
	sig, err := owner.Sign(rand.Reader, msg)
	if err != nil {
		return SinkRecord{}, fmt.Errorf("trust: sign: %w", err)
	}
	if err := owner.PublicKey().Verify(msg, sig); err != nil {
		return SinkRecord{}, errors.New("trust: the agent returned a signature that does not verify under owner.pub")
	}
	return SinkRecord{Signed: time.Unix(signed.Unix(), 0), NodeKey: nodeKey, Sig: sig}, nil
}

func (r SinkRecord) Verify(owner ssh.PublicKey) error {
	if r.Sig == nil {
		return errors.New("trust: missing signature")
	}
	if err := owner.Verify(sinkRecordMessage(owner, r.Signed, r.NodeKey), r.Sig); err != nil {
		return fmt.Errorf("%w: %w", ErrBadSignature, err)
	}
	return nil
}

// Marshal encodes the record. Sig must be set: it panics on a nil Sig, so only
// a record that was signed or parsed may be marshalled.
func (r SinkRecord) Marshal() []byte {
	return ssh.Marshal(struct {
		Signed  uint64
		NodeKey []byte
		Sig     []byte
	}{uint64(r.Signed.Unix()), nodeKeyBytes(r.NodeKey), ssh.Marshal(*r.Sig)})
}

func ParseSinkRecord(b []byte) (SinkRecord, error) {
	var w struct {
		Signed  uint64
		NodeKey []byte
		Sig     []byte
	}
	if err := ssh.Unmarshal(b, &w); err != nil {
		return SinkRecord{}, fmt.Errorf("trust: parse sink record: %w", err)
	}
	var nodeKey key.NodePublic
	switch len(w.NodeKey) {
	case 0:
	case 32:
		nodeKey = key.NodePublicFromRaw32(mem.B(w.NodeKey))
	default:
		return SinkRecord{}, fmt.Errorf("trust: parse sink record: node key is %d bytes, not 32", len(w.NodeKey))
	}
	sig := new(ssh.Signature)
	if err := ssh.Unmarshal(w.Sig, sig); err != nil {
		return SinkRecord{}, fmt.Errorf("trust: parse sink record signature: %w", err)
	}
	return SinkRecord{Signed: time.Unix(int64(w.Signed), 0), NodeKey: nodeKey, Sig: sig}, nil
}

// NewerThan reports whether r was signed strictly after o.
func (r SinkRecord) NewerThan(o SinkRecord) bool { return r.Signed.After(o.Signed) }
