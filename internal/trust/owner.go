// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package trust

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

// ErrOwnerKeyMissing means the ssh-agent does not hold the owner key. The
// owner key never leaves the agent, so a lost key cannot be recovered; the
// caller that knows which laptop this is adds the way forward.
var ErrOwnerKeyMissing = errors.New("trust: the ssh-agent does not hold the owner key")

// Owner is the owner key, reached through an ssh-agent. The private key stays
// in the agent (in Secretive, in the Secure Enclave).
type Owner struct {
	Pub ssh.PublicKey

	signer ssh.Signer
	closer io.Closer
}

func newOwner(pub ssh.PublicKey, signer ssh.Signer, closer io.Closer) *Owner {
	return &Owner{Pub: pub, signer: signer, closer: closer}
}

func dialAgent(ctx context.Context, socket string) (agent.ExtendedAgent, net.Conn, error) {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", socket)
	if err != nil {
		return nil, nil, fmt.Errorf("trust: reach the ssh-agent: %w", err)
	}
	return agent.NewClient(conn), conn, nil
}

// ConnectOwner connects to the ssh-agent at socket and finds the key pub in
// it, without signing. It returns ErrOwnerKeyMissing if the agent lacks it.
// Close the Owner when done.
func ConnectOwner(socket string, pub ssh.PublicKey) (*Owner, error) {
	return ConnectOwnerWithin(socket, pub, 0)
}

// ConnectOwnerWithin is ConnectOwner for an agent that may never answer:
// when listWait is positive, listing the agent's keys fails with an error
// wrapping os.ErrDeadlineExceeded after that long. The wait ends with the
// listing; signing through the Owner waits as long as the agent takes, so the
// owner can answer a prompt at leisure.
func ConnectOwnerWithin(socket string, pub ssh.PublicKey, listWait time.Duration) (*Owner, error) {
	if err := CheckOwnerKeyType(pub); err != nil {
		return nil, err
	}
	client, conn, err := dialAgent(context.Background(), socket)
	if err != nil {
		return nil, err
	}
	began := time.Now()
	if listWait > 0 {
		conn.SetDeadline(began.Add(listWait))
	}
	signers, err := client.Signers()
	if listWait > 0 {
		conn.SetDeadline(time.Time{})
		// The agent client flattens the connection's timeout into text.
		if err != nil && time.Since(began) >= listWait {
			err = fmt.Errorf("no answer in %v: %w", listWait, os.ErrDeadlineExceeded)
		}
	}
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("trust: list the ssh-agent's keys: %w", err)
	}
	for _, s := range signers {
		if bytes.Equal(s.PublicKey().Marshal(), pub.Marshal()) {
			return newOwner(pub, s, conn), nil
		}
	}
	conn.Close()
	return nil, ErrOwnerKeyMissing
}

// Signer returns a signer that signs through the agent and checks every
// signature against the owner's public key before returning it.
func (o *Owner) Signer() ssh.Signer { return verifiedSigner{o} }

// Close closes the connection to the agent.
func (o *Owner) Close() error {
	if o.closer == nil {
		return nil
	}
	return o.closer.Close()
}

type verifiedSigner struct{ o *Owner }

func (v verifiedSigner) PublicKey() ssh.PublicKey { return v.o.Pub }

func (v verifiedSigner) Sign(_ io.Reader, data []byte) (*ssh.Signature, error) {
	sig, err := v.o.signer.Sign(rand.Reader, data)
	if err != nil {
		return nil, fmt.Errorf("trust: the ssh-agent would not sign: %w", err)
	}
	if err := v.o.Pub.Verify(data, sig); err != nil {
		return nil, errors.New("trust: the ssh-agent returned a signature that does not verify under the owner key")
	}
	return sig, nil
}

// AgentKeys lists the public keys in the ssh-agent at socket. It never signs.
// It gives up when ctx ends, with an error that wraps ctx.Err().
func AgentKeys(ctx context.Context, socket string) ([]ssh.PublicKey, error) {
	client, conn, err := dialAgent(ctx, socket)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	if deadline, ok := ctx.Deadline(); ok {
		conn.SetDeadline(deadline)
	}
	// A cancel without a deadline ends the wait too.
	stop := context.AfterFunc(ctx, func() { conn.SetDeadline(time.Now()) })
	defer stop()
	keys, err := client.List()
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			err = ctxErr
		} else if deadline, ok := ctx.Deadline(); ok && !time.Now().Before(deadline) {
			// The connection's deadline can pass a moment before the
			// context's own timer marks it done.
			err = context.DeadlineExceeded
		}
		return nil, fmt.Errorf("trust: list the ssh-agent's keys: %w", err)
	}
	pubs := make([]ssh.PublicKey, 0, len(keys))
	for _, k := range keys {
		pubs = append(pubs, k)
	}
	return pubs, nil
}

// AgentHasKey reports whether the ssh-agent at socket holds pub. It lists
// keys and never signs, so it does not prompt for Touch ID.
func AgentHasKey(ctx context.Context, socket string, pub ssh.PublicKey) (bool, error) {
	keys, err := AgentKeys(ctx, socket)
	if err != nil {
		return false, err
	}
	for _, k := range keys {
		if bytes.Equal(k.Marshal(), pub.Marshal()) {
			return true, nil
		}
	}
	return false, nil
}
