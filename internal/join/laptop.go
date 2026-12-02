// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package join

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"time"

	"allmyram.org/internal/runner"
	"allmyram.org/internal/skew"
	"allmyram.org/internal/transport"
	"allmyram.org/internal/trust"

	"github.com/tailscale/tailcat"
	"golang.org/x/crypto/ssh"
	"tailscale.com/types/key"
)

// Pending is a member, a runner or a sink, waiting for the owner's decision.
type Pending struct {
	// Role is the member's role, which is the invite's.
	Role    trust.Role
	Name    string
	HostKey ssh.PublicKey
	Address tailcat.Addr
	// ClientNodeKey is a sink's lasting tailcat client key, which runners
	// will admit (the key it dialed the invite with was a throwaway); zero
	// for a runner.
	ClientNodeKey key.NodePublic
	// Fingerprint is the code the runner's screen should also show.
	Fingerprint string
	// Replacement means the laptop already knows a member by this name with
	// another host key or address.
	Replacement bool
}

// LaptopHello is what the laptop tells the joining member about itself, and
// the role its invite is for.
type LaptopHello struct {
	// Role is the role the invite is for, RoleRunner or RoleSink; empty
	// means RoleRunner. A member of another role is refused. It is not sent:
	// the member states its own role in its hello.
	Role        trust.Role
	Owner       ssh.PublicKey
	ClientKey   ssh.PublicKey // the laptop's active client key
	Revocations *trust.Revocations
	NodeKey     key.NodePublic // the laptop's tailcat client key, which the member will admit
	// TailnetPeer is for a runner's egress self-check. A sink invite has
	// none.
	TailnetPeer netip.Addr
}

// LaptopHooks are the laptop's decisions and writes, called in this order.
type LaptopHooks struct {
	// Now is the laptop's clock, against which the runner's is judged; nil
	// means time.Now.
	Now func() time.Time
	// LaptopOffset reports how far the laptop's clock is from true time, so
	// a refusal over the clocks can say which is wrong. It is asked only
	// then. nil means unknown.
	LaptopOffset func() skew.Offset
	// IsReplacement reports whether the laptop already knows a runner by
	// this name with another host key or address.
	IsReplacement func(name string, hostKey ssh.PublicKey, addr tailcat.Addr) bool
	// Approve asks the owner, who compares the fingerprint. No exchange
	// deadline runs while it waits.
	Approve func(context.Context, Pending) (bool, error)
	// Finish signs the host certificate and returns the revocations to send,
	// which should include runnerRevs: the runner's own, already verified
	// under the laptop's owner key (none if the runner trusts another owner).
	Finish func(ctx context.Context, p Pending, runnerRevs []trust.Revocation) (hostCert *ssh.Certificate, revs *trust.Revocations, err error)
	// Commit records the runner once it has saved everything.
	Commit func(Pending) error
}

// runnerHello is a checked step-2 message.
type runnerHello struct {
	nonce         [32]byte
	role          trust.Role
	name          string
	hostKey       ssh.PublicKey
	address       tailcat.Addr
	nodeKey       key.NodePublic
	clientNodeKey key.NodePublic // a sink's; zero for a runner
	owner         ssh.PublicKey  // nil on a first join
	revocations   []byte
	time          time.Time // the runner's clock when it sent the hello
}

// RunLaptop runs the laptop's side of a join over conn, which the invite
// listener accepted from the tailnet address peer. signKey is the invite's
// signing key. It returns the runner it approved and recorded, or ErrRefused
// if the owner refused. When it stops on its own error at or after the
// owner's decision, it first tells the runner (ErrLaptopFailed there). If the
// runner is recorded but the final acknowledgement cannot be sent, it returns
// the Pending with ErrAckLost. If ctx ends, conn is closed.
func RunLaptop(ctx context.Context, conn net.Conn, peer netip.Addr, inv Invite, signKey ed25519.PrivateKey, hello LaptopHello, h LaptopHooks) (Pending, error) {
	role, err := memberRole(hello.Role)
	if err != nil {
		return Pending{}, err
	}
	hello.Role = role
	if err := checkLaptopArgs(inv, signKey, hello, h); err != nil {
		return Pending{}, err
	}
	var tailnetPeer string
	if hello.TailnetPeer.IsValid() {
		tailnetPeer = hello.TailnetPeer.String()
	}
	body, err := json.Marshal(laptopHelloBody{
		Owner:         authorizedLine(hello.Owner),
		ClientKey:     authorizedLine(hello.ClientKey),
		Revocations:   hello.Revocations.Marshal(),
		NodeKey:       hello.NodeKey.String(),
		TailnetPeer:   tailnetPeer,
		InviteSignKey: inv.SignKey,
	})
	if err != nil {
		return Pending{}, err
	}
	var nonce [32]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return Pending{}, err
	}

	s := newSession(ctx, conn)
	defer s.close()

	if _, err := s.send("send commitment", commitMsg{Commitment: commitment(nonce, body)}, exchangeTimeout); err != nil {
		return Pending{}, err
	}
	var msg runnerHelloMsg
	if _, err := s.recv("read the runner's hello", &msg, exchangeTimeout); err != nil {
		return Pending{}, err
	}
	rh, err := checkRunnerHello(msg, peer)
	if err != nil {
		return Pending{}, err
	}
	// Each role's host certificate and trust settings differ, so a member
	// answering an invite for another role is refused before anything else.
	if rh.role != hello.Role {
		mismatch := roleMismatchError{answered: rh.role, invited: hello.Role}
		if _, err := s.send("send refusal", revealMsg{Refused: refusedRole}, exchangeTimeout); err != nil {
			return Pending{}, fmt.Errorf("%w (%v)", mismatch, err)
		}
		return Pending{}, mismatch
	}
	// Every certificate the join makes is judged by both clocks, so clocks
	// too far apart are refused before the owner is asked.
	now := h.Now
	if now == nil {
		now = time.Now
	}
	if gap := skew.Gap(rh.time, now()); skew.Beyond(gap, trust.Skew) {
		var laptopOff skew.Offset
		if h.LaptopOffset != nil {
			laptopOff = h.LaptopOffset()
		}
		skewErr := newClockSkewError(gap, laptopOff)
		if _, err := s.send("send refusal", revealMsg{Refused: refusedClockSkew}, exchangeTimeout); err != nil {
			return Pending{}, fmt.Errorf("%w (%v)", skewErr, err)
		}
		return Pending{}, skewErr
	}

	var runnerRevs []trust.Revocation
	if rh.owner != nil && keysEqual(rh.owner, hello.Owner) {
		set, err := trust.ParseRevocations(hello.Owner, rh.revocations)
		if err != nil {
			return Pending{}, fmt.Errorf("join: the runner's revocations: %w", err)
		}
		if set.Has(hello.ClientKey) {
			if _, err := s.send("send refusal", revealMsg{Refused: refusedClientKeyRevoked}, exchangeTimeout); err != nil {
				return Pending{}, fmt.Errorf("%w (%v)", ErrClientKeyRevoked, err)
			}
			return Pending{}, ErrClientKeyRevoked
		}
		runnerRevs = set.List()
	}

	if _, err := s.send("send reveal", revealMsg{Nonce: nonce[:], Body: body}, exchangeTimeout); err != nil {
		return Pending{}, err
	}

	p := Pending{
		Role:          rh.role,
		Name:          rh.name,
		HostKey:       rh.hostKey,
		Address:       rh.address,
		ClientNodeKey: rh.clientNodeKey,
		Fingerprint:   Fingerprint(inv, rh.nodeKey, nonce, rh.nonce, msg.Body, body),
		Replacement:   h.IsReplacement(rh.name, rh.hostKey, rh.address),
	}
	// fail tells the runner the laptop stopped, so it does not wait on a
	// connection that will only close. A failure to send changes nothing:
	// err is what the laptop's driver needs to show.
	fail := func(err error) (Pending, error) {
		s.send("send refusal", finishMsg{Refused: refusedLaptopFailed}, exchangeTimeout)
		return p, err
	}
	ok, err := h.Approve(ctx, p)
	if err != nil {
		return fail(err)
	}
	if !ok {
		if _, err := s.send("send refusal", finishMsg{Refused: refusedByOwner}, exchangeTimeout); err != nil {
			return p, fmt.Errorf("%w (%v)", ErrRefused, err)
		}
		return p, ErrRefused
	}

	cert, revs, err := h.Finish(ctx, p, runnerRevs)
	if err != nil {
		return fail(err)
	}
	if cert == nil || revs == nil || !keysEqual(revs.Owner(), hello.Owner) {
		return fail(errors.New("join: Finish returned no certificate or revocations under another owner"))
	}
	tb := TrustBundle{
		Role:    rh.role,
		Name:    rh.name,
		HostKey: authorizedLine(rh.hostKey),
		Trust: runner.TrustFile{
			OwnerPublicKey: authorizedLine(hello.Owner),
			Allowed:        []string{hello.NodeKey.String()},
		},
	}
	if rh.role == trust.RoleRunner {
		tb.Trust.EgressCheckTailnetPeer = hello.TailnetPeer.String()
	}
	bundle, err := SignBundle(signKey, tb)
	if err != nil {
		return fail(err)
	}
	fin := finishMsg{HostCert: authorizedLine(cert), Revocations: revs.Marshal(), Bundle: bundle}
	if _, err := s.send("send the host certificate", fin, exchangeTimeout); err != nil {
		return p, err
	}
	var done doneMsg
	if _, err := s.recv("wait for the runner to save", &done, exchangeTimeout); err != nil {
		return p, err
	}
	if !done.Done {
		return p, errors.New("join: the runner did not say it was done")
	}
	if err := h.Commit(p); err != nil {
		return p, err
	}
	if _, err := s.send("send acknowledgement", ackMsg{Ack: true}, exchangeTimeout); err != nil {
		return p, fmt.Errorf("%w: %v", ErrAckLost, err)
	}
	return p, nil
}

func checkLaptopArgs(inv Invite, signKey ed25519.PrivateKey, hello LaptopHello, h LaptopHooks) error {
	if h.IsReplacement == nil || h.Approve == nil || h.Finish == nil || h.Commit == nil {
		return errors.New("join: every laptop hook is required")
	}
	if len(signKey) != ed25519.PrivateKeySize || !signKey.Public().(ed25519.PublicKey).Equal(inv.SignKey) {
		return errors.New("join: the signing key is not the invite's")
	}
	if hello.Owner == nil || hello.ClientKey == nil || hello.Revocations == nil {
		return errors.New("join: the laptop hello needs the owner, client key and revocations")
	}
	if err := trust.CheckOwnerKeyType(hello.Owner); err != nil {
		return err
	}
	if !keysEqual(hello.Revocations.Owner(), hello.Owner) {
		return errors.New("join: the laptop's revocations are under another owner key")
	}
	if hello.NodeKey.IsZero() {
		return errors.New("join: the laptop hello needs a node key")
	}
	if hello.Role == trust.RoleRunner && !hello.TailnetPeer.IsValid() {
		return errors.New("join: the laptop hello for a runner needs a tailnet peer")
	}
	return nil
}

// checkRunnerHello verifies the hello's signature by the host key it carries,
// that it dialed with the node key it names, and every field's form.
func checkRunnerHello(msg runnerHelloMsg, peer netip.Addr) (runnerHello, error) {
	var b runnerHelloBody
	if err := decodeStrict(msg.Body, &b); err != nil {
		return runnerHello{}, fmt.Errorf("join: the runner's hello: %w", err)
	}
	hostKey, err := parsePlainKey(b.HostKey)
	if err != nil {
		return runnerHello{}, fmt.Errorf("join: the runner's host key: %w", err)
	}
	var sig ssh.Signature
	if err := ssh.Unmarshal(msg.Sig, &sig); err != nil {
		return runnerHello{}, fmt.Errorf("join: the runner's hello signature: %w", err)
	}
	if err := hostKey.Verify(runnerHelloSigned(msg.Body), &sig); err != nil {
		return runnerHello{}, fmt.Errorf("join: the runner's hello signature does not match its host key: %w", err)
	}
	nodeKey, err := parseNodeKey(b.NodeKey)
	if err != nil {
		return runnerHello{}, fmt.Errorf("join: the runner's node key: %w", err)
	}
	if transport.NodeAddr(nodeKey) != peer {
		return runnerHello{}, errors.New("join: the runner's node key is not the one it connected with")
	}
	if !runnerNameRE.MatchString(b.Name) {
		return runnerHello{}, fmt.Errorf("join: %q is not a valid runner name", b.Name)
	}
	// The address carries the runner's pre-shared key, so errors omit it.
	if _, err := tailcat.ParseAddr(tailcat.Addr(b.Address)); err != nil {
		return runnerHello{}, errors.New("join: the runner's address is not a tailcat address")
	}
	n, err := nonce32(b.Nonce)
	if err != nil {
		return runnerHello{}, fmt.Errorf("join: the runner's hello: %w", err)
	}
	if b.Time <= 0 {
		return runnerHello{}, errors.New("join: the runner's hello does not state its time")
	}
	rh := runnerHello{nonce: n, name: b.Name, hostKey: hostKey, address: tailcat.Addr(b.Address), nodeKey: nodeKey, time: time.Unix(b.Time, 0)}
	switch trust.Role(b.Role) {
	case trust.RoleRunner:
		if b.ClientNodeKey != "" {
			return runnerHello{}, errors.New("join: the runner's hello has a client node key, which only a sink has")
		}
	case trust.RoleSink:
		if rh.clientNodeKey, err = parseNodeKey(b.ClientNodeKey); err != nil {
			return runnerHello{}, fmt.Errorf("join: the sink's client node key: %w", err)
		}
	default:
		return runnerHello{}, fmt.Errorf("join: the hello states role %q, not a runner's or a sink's", b.Role)
	}
	rh.role = trust.Role(b.Role)
	if b.Owner != "" {
		if rh.owner, err = parsePlainKey(b.Owner); err != nil {
			return runnerHello{}, fmt.Errorf("join: the runner's owner key: %w", err)
		}
		rh.revocations = b.Revocations
	} else if len(b.Revocations) != 0 {
		return runnerHello{}, errors.New("join: the runner sent revocations without an owner key")
	}
	return rh, nil
}
