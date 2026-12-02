// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package join

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"time"

	"allmyram.org/internal/trust"

	"github.com/tailscale/tailcat"
	"golang.org/x/crypto/ssh"
	"tailscale.com/types/key"
)

// RunnerParams is what the joining member, a runner or a sink, says about
// itself.
type RunnerParams struct {
	// Role is the member's role, RoleRunner or RoleSink; empty means
	// RoleRunner. The laptop refuses a member whose role is not the
	// invite's.
	Role    trust.Role
	Name    string
	HostKey ssh.Signer
	// Address is the member's own tailcat address, where the laptop will
	// reach it after the join.
	Address tailcat.Addr
	// NodeKey is the throwaway key the member dialed the invite with.
	NodeKey key.NodePublic
	// ClientNodeKey is a sink's lasting tailcat client key, which it dials
	// runners with; zero for a runner.
	ClientNodeKey key.NodePublic
	// Owner and Revocations are what the runner trusts already; both nil on
	// a first join.
	Owner       ssh.PublicKey
	Revocations *trust.Revocations
	// ShowFingerprint shows the code for the owner to compare. It is called
	// only after the laptop's reveal checks out.
	ShowFingerprint func(string)
	// Now is the runner's clock, stated in its hello; nil means time.Now.
	Now func() time.Time
}

// RunnerResult is what the runner saves: the owner-signed items for its state
// directory, and the trust bundle to hand on, unchanged, to the root-owned
// step that writes trust.json.
type RunnerResult struct {
	Owner       ssh.PublicKey
	HostCert    *ssh.Certificate
	Revocations *trust.Revocations
	Bundle      []byte
}

// laptopHello is a checked reveal body.
type laptopHello struct {
	owner     ssh.PublicKey
	clientKey ssh.PublicKey
	revs      *trust.Revocations
	nodeKey   key.NodePublic
	peer      netip.Addr
	signKey   ed25519.PublicKey
}

// RunRunner runs the runner's side of a join over conn, a connection to the
// invite inv. It calls save with everything checked and, once save succeeds,
// tells the laptop and waits for its acknowledgement. If the acknowledgement
// does not come, it returns the saved result with an error. It returns
// ErrRefused if the owner refused, ErrLaptopKeyRevoked or ErrLaptopFailed if
// the laptop stopped the join. If ctx ends, conn is closed.
func RunRunner(ctx context.Context, conn net.Conn, inv Invite, p RunnerParams, save func(RunnerResult) error) (RunnerResult, error) {
	role, err := memberRole(p.Role)
	if err != nil {
		return RunnerResult{}, err
	}
	p.Role = role
	if err := checkRunnerArgs(inv, p, save); err != nil {
		return RunnerResult{}, err
	}
	s := newSession(ctx, conn)
	defer s.close()

	var cm commitMsg
	if _, err := s.recv("read the laptop's commitment", &cm, exchangeTimeout); err != nil {
		return RunnerResult{}, err
	}
	if len(cm.Commitment) != 32 {
		return RunnerResult{}, errors.New("join: the laptop's commitment is malformed")
	}

	var nonce [32]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return RunnerResult{}, err
	}
	now := p.Now
	if now == nil {
		now = time.Now
	}
	hb := runnerHelloBody{
		Time:    now().Unix(),
		Nonce:   nonce[:],
		Role:    string(p.Role),
		Name:    p.Name,
		HostKey: authorizedLine(p.HostKey.PublicKey()),
		Address: string(p.Address),
		NodeKey: p.NodeKey.String(),
	}
	if p.Role == trust.RoleSink {
		hb.ClientNodeKey = p.ClientNodeKey.String()
	}
	if p.Owner != nil {
		hb.Owner = authorizedLine(p.Owner)
		hb.Revocations = p.Revocations.Marshal()
	}
	body, err := json.Marshal(hb)
	if err != nil {
		return RunnerResult{}, err
	}
	sig, err := p.HostKey.Sign(rand.Reader, runnerHelloSigned(body))
	if err != nil {
		return RunnerResult{}, fmt.Errorf("join: sign the hello with the host key: %w", err)
	}
	if _, err := s.send("send hello", runnerHelloMsg{Body: body, Sig: ssh.Marshal(sig)}, exchangeTimeout); err != nil {
		return RunnerResult{}, err
	}

	var rev revealMsg
	if _, err := s.recv("read the laptop's reveal", &rev, exchangeTimeout); err != nil {
		return RunnerResult{}, err
	}
	if rev.Refused != "" {
		return RunnerResult{}, refusal(rev.Refused)
	}
	laptopNonce, err := nonce32(rev.Nonce)
	if err != nil {
		return RunnerResult{}, fmt.Errorf("join: the laptop's reveal: %w", err)
	}
	if subtle.ConstantTimeCompare(commitment(laptopNonce, rev.Body), cm.Commitment) != 1 {
		return RunnerResult{}, errors.New("join: the laptop's reveal does not match its commitment; " +
			"the exchange was changed in transit")
	}
	lh, err := checkLaptopHello(rev.Body)
	if err != nil {
		return RunnerResult{}, err
	}
	if !lh.signKey.Equal(inv.SignKey) {
		return RunnerResult{}, errors.New("join: the laptop's signing key is not the invite's; " +
			"the invite was changed in transit")
	}
	if p.Role == trust.RoleRunner && !lh.peer.IsValid() {
		return RunnerResult{}, errors.New("join: the laptop's hello has no tailnet address for the egress self-check")
	}
	p.ShowFingerprint(Fingerprint(inv, p.NodeKey, laptopNonce, nonce, body, rev.Body))

	var fin finishMsg
	if _, err := s.recv("wait for the owner's decision", &fin, 0); err != nil {
		return RunnerResult{}, err
	}
	if fin.Refused != "" {
		return RunnerResult{}, refusal(fin.Refused)
	}
	res, err := checkFinish(inv, p, lh, fin, now())
	if err != nil {
		return RunnerResult{}, err
	}
	if err := save(res); err != nil {
		return RunnerResult{}, err
	}
	if _, err := s.send("tell the laptop it is done", doneMsg{Done: true}, exchangeTimeout); err != nil {
		return res, err
	}
	var ack ackMsg
	if _, err := s.recv("wait for the laptop's acknowledgement", &ack, ackTimeout); err != nil {
		return res, err
	}
	if !ack.Ack {
		return res, errors.New("join: the laptop did not acknowledge the join")
	}
	return res, nil
}

func checkRunnerArgs(inv Invite, p RunnerParams, save func(RunnerResult) error) error {
	if len(inv.SignKey) != ed25519.PublicKeySize {
		return errors.New("join: the invite has no valid signing key")
	}
	if !runnerNameRE.MatchString(p.Name) {
		return fmt.Errorf("join: %q is not a valid runner name", p.Name)
	}
	if p.HostKey == nil || p.NodeKey.IsZero() || p.Address == "" || p.ShowFingerprint == nil || save == nil {
		return errors.New("join: the runner needs a host key, node key, address, ShowFingerprint and save")
	}
	if (p.Role == trust.RoleSink) == p.ClientNodeKey.IsZero() {
		return errors.New("join: a sink needs a client node key, and a runner has none")
	}
	if (p.Owner == nil) != (p.Revocations == nil) {
		return errors.New("join: the runner's owner and revocations go together")
	}
	if p.Owner != nil && !keysEqual(p.Revocations.Owner(), p.Owner) {
		return errors.New("join: the runner's revocations are under another owner key")
	}
	return nil
}

// checkLaptopHello parses and checks every value in the reveal body.
func checkLaptopHello(body []byte) (laptopHello, error) {
	var b laptopHelloBody
	if err := decodeStrict(body, &b); err != nil {
		return laptopHello{}, fmt.Errorf("join: the laptop's hello: %w", err)
	}
	var lh laptopHello
	var err error
	if lh.owner, err = parsePlainKey(b.Owner); err != nil {
		return laptopHello{}, fmt.Errorf("join: the laptop's owner key: %w", err)
	}
	if err := trust.CheckOwnerKeyType(lh.owner); err != nil {
		return laptopHello{}, fmt.Errorf("join: the laptop's owner key: %w", err)
	}
	if lh.clientKey, err = parsePlainKey(b.ClientKey); err != nil {
		return laptopHello{}, fmt.Errorf("join: the laptop's client key: %w", err)
	}
	if lh.revs, err = trust.ParseRevocations(lh.owner, b.Revocations); err != nil {
		return laptopHello{}, fmt.Errorf("join: the laptop's revocations: %w", err)
	}
	if lh.nodeKey, err = parseNodeKey(b.NodeKey); err != nil {
		return laptopHello{}, fmt.Errorf("join: the laptop's node key: %w", err)
	}
	// A sink invite sends none: a sink runs no egress self-check.
	if b.TailnetPeer != "" {
		if lh.peer, err = netip.ParseAddr(b.TailnetPeer); err != nil {
			return laptopHello{}, fmt.Errorf("join: the laptop's tailnet address: %w", err)
		}
	}
	if len(b.InviteSignKey) != ed25519.PublicKeySize {
		return laptopHello{}, errors.New("join: the laptop's signing key is malformed")
	}
	lh.signKey = ed25519.PublicKey(b.InviteSignKey)
	return lh, nil
}

// checkFinish checks everything the laptop sent on approval against what it
// revealed, so root writes only values the fingerprint covered, and builds
// what the runner saves. Under the same owner the runner keeps its own
// revocations too; under a new one they are dropped, since they only applied
// to the old key.
func checkFinish(inv Invite, p RunnerParams, lh laptopHello, fin finishMsg, now time.Time) (RunnerResult, error) {
	owner := lh.owner
	hostKey := p.HostKey.PublicKey()
	k, _, _, _, err := ssh.ParseAuthorizedKey([]byte(fin.HostCert))
	if err != nil {
		return RunnerResult{}, fmt.Errorf("join: the host certificate: %w", err)
	}
	cert, ok := k.(*ssh.Certificate)
	if !ok {
		return RunnerResult{}, errors.New("join: the laptop sent a plain key where the host certificate belongs")
	}
	if err := trust.CheckHostCert(owner, cert, now, trust.HostCheck{Name: p.Name, HostKey: hostKey, Role: p.Role}); err != nil {
		return RunnerResult{}, fmt.Errorf("join: the host certificate: %w", err)
	}
	day, err := trust.DayCertOf(cert)
	if err != nil {
		return RunnerResult{}, fmt.Errorf("join: the host certificate: %w", err)
	}
	if err := trust.CheckDayCert(owner, day, now); err != nil {
		return RunnerResult{}, fmt.Errorf("join: the host certificate's day key: %w", err)
	}
	revs, err := trust.ParseRevocations(owner, fin.Revocations)
	if err != nil {
		return RunnerResult{}, fmt.Errorf("join: the laptop's revocations: %w", err)
	}
	tf, err := VerifyBundle(inv, fin.Bundle, p.Name, hostKey, p.Role)
	if err != nil {
		return RunnerResult{}, err
	}
	bundleOwner, err := parsePlainKey(tf.OwnerPublicKey)
	if err != nil {
		return RunnerResult{}, fmt.Errorf("join: the trust bundle's owner key: %w", err)
	}
	if !keysEqual(bundleOwner, owner) {
		return RunnerResult{}, errors.New("join: the trust bundle names another owner key")
	}
	if len(tf.Allowed) != 1 || tf.Allowed[0] != lh.nodeKey.String() {
		return RunnerResult{}, errors.New("join: the trust bundle's allowed list is not the laptop's node key")
	}
	// A sink's bundle has no tailnet peer; VerifyBundle checked that.
	if p.Role == trust.RoleRunner {
		if peer, err := netip.ParseAddr(tf.EgressCheckTailnetPeer); err != nil || peer != lh.peer {
			return RunnerResult{}, errors.New("join: the trust bundle's tailnet peer is not the laptop's")
		}
	}
	if p.Owner != nil && keysEqual(p.Owner, owner) {
		if _, err := revs.Merge(p.Revocations.List()); err != nil {
			return RunnerResult{}, fmt.Errorf("join: add the runner's revocations: %w", err)
		}
	}
	return RunnerResult{Owner: owner, HostCert: cert, Revocations: revs, Bundle: fin.Bundle}, nil
}
