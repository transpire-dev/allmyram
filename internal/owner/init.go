// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package owner

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"

	"allmyram.org/internal/filelock"
	"allmyram.org/internal/laptopdir"
	"allmyram.org/internal/transport"
	"allmyram.org/internal/trust"
)

// InitOptions says how to set up the laptop.
type InitOptions struct {
	// ConfigPath is client.json; the laptop's other files go beside it.
	ConfigPath string
	// AgentSocket is the ssh-agent that holds the owner key. Empty means
	// $SSH_AUTH_SOCK.
	AgentSocket string
	// OwnerFingerprint picks the owner key in the agent (SHA256:...).
	OwnerFingerprint string
	// NewOwner replaces an existing owner: the runners and revocations of the
	// old owner are dropped and the client key is replaced.
	NewOwner bool
}

// InitResult reports what Init set up.
type InitResult struct {
	OwnerFingerprint     string
	ClientKeyFingerprint string
	// DroppedRunners and DroppedSinks are the runners and sinks removed
	// from client.json: they were trusted under an earlier setup and must
	// rejoin.
	DroppedRunners []string
	DroppedSinks   []string
}

// Init sets the laptop up from an owner key held in an ssh-agent. The agent is
// asked for exactly two signatures, an approval of the new client key and the
// first day key, and both are made before any file is changed, so a refused
// prompt leaves the laptop as it was. client.json is written last.
func Init(ctx context.Context, opts InitOptions) (InitResult, error) {
	socket := opts.AgentSocket // stored as given; the fallback is not
	if socket == "" {
		socket = os.Getenv("SSH_AUTH_SOCK")
	}
	if socket == "" {
		return InitResult{}, errors.New("no ssh-agent for the owner key: pass its socket or set SSH_AUTH_SOCK")
	}
	ownerPub, err := findAgentKey(ctx, socket, opts.OwnerFingerprint)
	if err != nil {
		return InitResult{}, err
	}
	if err := trust.CheckOwnerKeyType(ownerPub); err != nil {
		return InitResult{}, err
	}

	dir, err := ensureDir(opts.ConfigPath)
	if err != nil {
		return InitResult{}, err
	}
	l := &Laptop{Dir: dir, Now: time.Now}
	// The revocations lock first, in the laptop's lock order (see laptopdir).
	revs, err := dir.LockRevocationsForReset()
	if err != nil {
		return InitResult{}, err
	}
	defer revs.Unlock()
	unlock, err := filelock.Lock(dir.File(laptopdir.DayKeyLock))
	if err != nil {
		return InitResult{}, err
	}
	defer unlock()

	ownerPubPath := dir.File(laptopdir.OwnerPubFile)
	if _, err := os.Stat(ownerPubPath); err == nil && !opts.NewOwner {
		return InitResult{}, fmt.Errorf("%s exists: this laptop already has an owner; use --new-owner to replace it, which drops all runners", ownerPubPath)
	} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return InitResult{}, err
	}
	old, err := dir.ReadConfig()
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return InitResult{}, err
	}

	tailcatPath := laptopdir.DefaultsBeside(opts.ConfigPath)(old.TailcatKey, laptopdir.TailcatKeyFile)
	if _, err := transport.ClientPublicKey(tailcatPath); err != nil {
		return InitResult{}, err
	}

	clientPub, clientPEM, err := newClientKey()
	if err != nil {
		return InitResult{}, err
	}
	if err := ctx.Err(); err != nil {
		return InitResult{}, err
	}
	o, err := connectOwner(opts.ConfigPath, socket, ownerPub)
	if err != nil {
		return InitResult{}, err
	}
	approval, err := trust.SignApproval(o.Signer(), clientPub)
	o.Close()
	if err != nil {
		return InitResult{}, err
	}
	if err := ctx.Err(); err != nil {
		return InitResult{}, err
	}
	now := time.Now()
	day, dayPEM, err := newDayKey(opts.ConfigPath, socket, ownerPub, now)
	if err != nil {
		return InitResult{}, err
	}
	clientCert, err := day.SignClient(clientPub, approval, now)
	if err != nil {
		return InitResult{}, err
	}

	// Both signatures are in hand; now change the laptop.
	if err := laptopdir.WriteSecret(ownerPubPath, ssh.MarshalAuthorizedKey(ownerPub)); err != nil {
		return InitResult{}, err
	}
	if err := laptopdir.WriteSecret(dir.File(laptopdir.ClientKeyFile), clientPEM); err != nil {
		return InitResult{}, err
	}
	if err := laptopdir.WriteSecret(dir.File(laptopdir.ApprovalFile), approval.Marshal()); err != nil {
		return InitResult{}, err
	}
	if err := l.saveDayKey(day, dayPEM); err != nil {
		return InitResult{}, err
	}
	if err := laptopdir.WriteSecret(dir.File(laptopdir.ClientCertFile), ssh.MarshalAuthorizedKey(clientCert)); err != nil {
		return InitResult{}, err
	}

	res := InitResult{
		OwnerFingerprint:     ssh.FingerprintSHA256(ownerPub),
		ClientKeyFingerprint: ssh.FingerprintSHA256(clientPub),
	}
	// Runners and sinks trusted under an earlier setup must rejoin under
	// this owner.
	res.DroppedRunners = slices.Sorted(maps.Keys(old.Runners))
	res.DroppedSinks = slices.Sorted(maps.Keys(old.Sinks))
	// A sink record from an earlier setup would not verify under this owner;
	// a sink that rejoins gets a new one.
	if err := dir.RemoveSinkRecord(); err != nil {
		return InitResult{}, err
	}
	if opts.NewOwner {
		// The old owner's revocations cannot be verified under the new one.
		if err := revs.Remove(); err != nil {
			return InitResult{}, err
		}
	}
	err = dir.UpdateConfig(func(c *laptopdir.Config) error {
		// The files above are at their default names; keep the tailcat
		// path, which Init did not move, and the laptop's NTP choice,
		// which has nothing to do with the owner.
		*c = laptopdir.Config{
			Runners:          map[string]laptopdir.RunnerEntry{},
			OwnerAgentSocket: opts.AgentSocket,
			TailcatKey:       old.TailcatKey,
			NTPServer:        old.NTPServer,
		}
		return nil
	})
	if err != nil {
		return InitResult{}, err
	}
	return res, nil
}

// findAgentKey returns the key in the agent with the given fingerprint. The
// error for a miss lists what the agent offers.
func findAgentKey(ctx context.Context, socket, fingerprint string) (ssh.PublicKey, error) {
	keys, err := trust.AgentKeys(ctx, socket)
	if err != nil {
		return nil, err
	}
	var offered []string
	for _, k := range keys {
		fp := ssh.FingerprintSHA256(k)
		if fp == fingerprint {
			return k, nil
		}
		offered = append(offered, fmt.Sprintf("%s (%s)", fp, k.Type()))
	}
	// The owner key is often in another agent than $SSH_AUTH_SOCK's, such
	// as Secretive's.
	const hint = "if the owner key is in another ssh-agent, such as Secretive's, pass that agent's socket with --agent-socket"
	if len(offered) == 0 {
		return nil, fmt.Errorf("the ssh-agent at %s holds no keys; %s", socket, hint)
	}
	return nil, fmt.Errorf("the ssh-agent at %s has no key %s; %s. It offers:\n  %s", socket, fingerprint, hint, strings.Join(offered, "\n  "))
}

// ensureDir opens the laptop directory for configPath, creating it 0700.
func ensureDir(configPath string) (laptopdir.Dir, error) {
	d, err := laptopdir.Open(configPath)
	if errors.Is(err, fs.ErrNotExist) {
		if err := os.MkdirAll(filepath.Dir(configPath), 0o700); err != nil {
			return laptopdir.Dir{}, err
		}
		d, err = laptopdir.Open(configPath)
	}
	return d, err
}

func newClientKey() (ssh.PublicKey, []byte, error) {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		return nil, nil, err
	}
	block, err := ssh.MarshalPrivateKey(priv, "allmyram client")
	if err != nil {
		return nil, nil, err
	}
	return signer.PublicKey(), pem.EncodeToMemory(block), nil
}
