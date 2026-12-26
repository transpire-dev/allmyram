// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package owner

import (
	"bytes"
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
	// OwnerFingerprint picks the owner key in the agent (SHA256:...). Empty
	// means the one key Hoard's agent offers.
	OwnerFingerprint string
	// HoardSocket is where Hoard's ssh-agent listens. Empty means there is
	// none to use (not a Mac, or a test).
	HoardSocket string
	// StartHoard launches Hoard when nothing answers at HoardSocket; nil
	// means the package's StartHoard. Tests set it so nothing is launched.
	StartHoard HoardStarter
	// HoardWait is how long to wait for Hoard's agent after launching it;
	// zero means HoardStartWait.
	HoardWait time.Duration
	// HoardListWait is how long Hoard may take to list its keys; zero means
	// hoardListTimeout. Tests shorten it.
	HoardListWait time.Duration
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

// reachHoard makes sure Hoard's agent answers when socket is Hoard's.
func (o InitOptions) reachHoard(ctx context.Context, socket string) error {
	return (&Laptop{HoardSocket: o.HoardSocket, StartHoard: o.StartHoard, HoardWait: o.HoardWait}).reachHoard(ctx, socket)
}

// Init sets the laptop up from an owner key held in an ssh-agent. The agent is
// asked for exactly two signatures, an approval of the new client key and the
// first day key, and both are made before any file is changed, so a refused
// prompt leaves the laptop as it was. client.json is written last.
func Init(ctx context.Context, opts InitOptions) (InitResult, error) {
	// storedSocket is what client.json records as owner_agent_socket: the
	// socket as given, not the $SSH_AUTH_SOCK fallback.
	socket, storedSocket := opts.AgentSocket, opts.AgentSocket
	var ownerPub ssh.PublicKey
	var err error
	_, cfgErr := laptopdir.ReadConfig(opts.ConfigPath)
	setUp := !errors.Is(cfgErr, fs.ErrNotExist)
	if opts.OwnerFingerprint == "" {
		// No key is named, so the key is Hoard's. A named agent holds
		// other keys, so it needs the key named too.
		if opts.AgentSocket != "" {
			return InitResult{}, errors.New("--agent-socket needs --owner-key to say which key in that agent is the owner key")
		}
		if opts.HoardSocket == "" {
			return InitResult{}, errors.New("no owner key named: pass --owner-key")
		}
		if err := opts.reachHoard(ctx, opts.HoardSocket); err != nil {
			if errors.Is(err, ErrHoardNotRunning) {
				// A Mac with no Hoard installed lands here too.
				err = fmt.Errorf("%w; %s", err, hoardWayForward(setUp))
			}
			return InitResult{}, err
		}
		listing, cancel := context.WithTimeout(ctx, hoardListTimeout)
		ownerPub, err = HoardKey(listing, opts.HoardSocket, setUp)
		cancel()
		if err != nil {
			return InitResult{}, err
		}
		socket, storedSocket = opts.HoardSocket, opts.HoardSocket
	} else {
		if socket == "" {
			socket = os.Getenv("SSH_AUTH_SOCK")
		}
		if socket == "" {
			return InitResult{}, errors.New("no ssh-agent for the owner key: pass its socket or set SSH_AUTH_SOCK")
		}
		// The agent named may be Hoard's, which then must be running.
		if err := opts.reachHoard(ctx, socket); err != nil {
			return InitResult{}, err
		}
		lookup := ctx
		hoards := isHoardSocket(opts.HoardSocket, socket)
		if hoards {
			// Hoard answers within moments or is stuck.
			var cancel context.CancelFunc
			lookup, cancel = context.WithTimeout(ctx, (&Laptop{HoardListWait: opts.HoardListWait}).hoardListWait())
			defer cancel()
		}
		if ownerPub, err = findAgentKey(lookup, socket, opts.OwnerFingerprint); err != nil {
			if hoards && errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
				err = hoardDidNotAnswer(socket, err)
			}
			return InitResult{}, hoardRefused(opts.HoardSocket, socket, err)
		}
	}
	if err := trust.CheckOwnerKeyType(ownerPub); err != nil {
		return InitResult{}, err
	}

	dir, err := ensureDir(opts.ConfigPath)
	if err != nil {
		return InitResult{}, err
	}
	l := &Laptop{Dir: dir, Now: time.Now, HoardSocket: opts.HoardSocket, StartHoard: opts.StartHoard, HoardWait: opts.HoardWait}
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

	old, err := dir.ReadConfig()
	configExists := err == nil
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return InitResult{}, err
	}
	ownerPubPath := dir.File(laptopdir.OwnerPubFile)
	// The owner key the laptop holds is the one client.json names, which may
	// be elsewhere; Init writes the default file. It is read only for the
	// checks that need it: replacing the owner with a key that is named
	// does not.
	heldPubPath := laptopdir.DefaultsBeside(opts.ConfigPath)(old.OwnerPublicKey, laptopdir.OwnerPubFile)
	var heldPub []byte
	hasOwnerPub := false
	// Every init leaves the owner's approval of the client key; a stopped
	// first setup has no client.json yet.
	_, approvalErr := os.Stat(dir.File(laptopdir.ApprovalFile))
	if approvalErr != nil && !errors.Is(approvalErr, fs.ErrNotExist) {
		// Only an absent approval says the laptop was never set up.
		return InitResult{}, approvalErr
	}
	wasSetUp := configExists && approvalErr == nil
	if !opts.NewOwner || opts.OwnerFingerprint == "" {
		heldPub, err = os.ReadFile(heldPubPath)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return InitResult{}, err
		}
		hasOwnerPub = err == nil
	}
	// An owner.pub without a client.json is a first setup that stopped
	// before the end; it may be finished, but only with the key it holds. A
	// client.json that names an owner key whose file is gone, or a laptop that
	// was set up and lost its owner.pub, still has an owner: it is not reset
	// without --new-owner.
	if !opts.NewOwner && (hasOwnerPub || old.OwnerPublicKey != "" || wasSetUp) {
		if !hasOwnerPub {
			return InitResult{}, fmt.Errorf("the owner key file %s is missing; this laptop already has an owner; use --new-owner to replace it, which drops all runners", heldPubPath)
		}
		held, _, _, _, parseErr := ssh.ParseAuthorizedKey(heldPub)
		if !configExists && (parseErr != nil || !bytes.Equal(held.Marshal(), ownerPub.Marshal())) {
			// No runner has joined yet, so the way out drops nothing; it is
			// spelled in full, as Hoard's setup screen shows it as it is.
			again := []string{"--new-owner"}
			if opts.OwnerFingerprint != "" {
				again = append(again, "--owner-key", opts.OwnerFingerprint)
			}
			if opts.AgentSocket != "" {
				again = append(again, "--agent-socket", opts.AgentSocket)
			}
			return InitResult{}, fmt.Errorf("%s is from a first setup that did not finish, with another owner key; to set this laptop up with %s instead, run `%s`", heldPubPath, ssh.FingerprintSHA256(ownerPub), laptopdir.Command(opts.ConfigPath, "init", again...))
		}
		if configExists || parseErr != nil || !bytes.Equal(held.Marshal(), ownerPub.Marshal()) {
			return InitResult{}, fmt.Errorf("%s exists: this laptop already has an owner; use --new-owner to replace it, which drops all runners", heldPubPath)
		}
	}
	// Replacing the owner with the key it already has would only drop the
	// runners. When the key was not named, that is likely a slip; naming the
	// key, as a stopped replacement needs, goes ahead.
	if opts.NewOwner && opts.OwnerFingerprint == "" && hasOwnerPub {
		if held, _, _, _, err := ssh.ParseAuthorizedKey(heldPub); err == nil && bytes.Equal(held.Marshal(), ownerPub.Marshal()) {
			return InitResult{}, fmt.Errorf("%s is already this laptop's owner key; --new-owner would only drop its runners. To replace the owner key with Hoard's new one, finish the replacement in Hoard's Settings first, or name the key with --owner-key to go ahead", ssh.FingerprintSHA256(ownerPub))
		}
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
	o, err := l.connectOwner(ctx, socket, ownerPub)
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
	day, dayPEM, err := l.newDayKey(ctx, socket, ownerPub, now)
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
			OwnerAgentSocket: storedSocket,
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

// ErrNoHoardKey is HoardKey's error when Hoard's agent offers no key, or more
// than one.
var ErrNoHoardKey = errors.New("no single owner key from Hoard")

// hoardListTimeout bounds the wait for Hoard to list its keys.
const hoardListTimeout = 5 * time.Second

// HoardKey returns the one key the Hoard agent at socket offers; setUp says
// the laptop is already set up, which changes what its errors advise. It wraps
// ErrNoHoardKey when the agent offers none or two, and the dial error when
// nobody answers.
func HoardKey(ctx context.Context, socket string, setUp bool) (ssh.PublicKey, error) {
	keys, err := trust.AgentKeys(ctx, socket)
	if errors.Is(err, trust.ErrAgentRefusedList) {
		return nil, ErrHoardCanNotUseKey
	}
	if err != nil {
		return nil, fmt.Errorf("the ssh-agent Hoard serves at %s did not answer: %w; %s", socket, err, hoardWayForward(setUp))
	}
	switch len(keys) {
	case 1:
		return keys[0], nil
	case 0:
		return nil, fmt.Errorf("%w: Hoard has none; %s", ErrNoHoardKey, hoardWayForward(setUp))
	default:
		return nil, fmt.Errorf("%w: Hoard is replacing its owner key; finish that in Hoard's Settings first", ErrNoHoardKey)
	}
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
	// The owner key is often in another agent than $SSH_AUTH_SOCK's.
	const hint = "if the owner key is in another ssh-agent, pass that agent's socket with --agent-socket"
	if len(offered) == 0 {
		return nil, fmt.Errorf("the ssh-agent at %s holds no keys; %s", socket, hint)
	}
	// One line, as Hoard shows only the last line a command writes.
	return nil, fmt.Errorf("the ssh-agent at %s has no key %s; %s. It offers %s", socket, fingerprint, hint, strings.Join(offered, ", "))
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
