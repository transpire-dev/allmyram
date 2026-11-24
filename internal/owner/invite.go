package owner

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/tailscale/tailcat"
	"golang.org/x/crypto/ssh"
	"tailscale.com/types/key"

	"allmyram/internal/join"
	"allmyram/internal/laptopdir"
	"allmyram/internal/transport"
	"allmyram/internal/trust"
)

// InviteWait is how long an invite waits for a runner to connect.
const InviteWait = 15 * time.Minute

// inviteDrainTimeout bounds the wait for the join's last bytes to reach the
// runner before the invite listener closes.
const inviteDrainTimeout = 5 * time.Second

// InviteOptions say how to invite a runner.
type InviteOptions struct {
	// TailnetPeer is the laptop's tailnet IP, which the runner's egress
	// self-check proves a job cannot reach. The zero value means
	// DetectTailnetIP.
	TailnetPeer netip.Addr
	// Approve shows the owner the pending runner, with the fingerprint both
	// screens show, and returns the owner's decision. Required.
	Approve func(context.Context, join.Pending) (bool, error)
	// Wait is how long to wait for the runner to connect; zero means
	// InviteWait.
	Wait time.Duration
	// Log receives tailcat's log lines; nil discards them.
	Log io.Writer
	// AtTerminal says the owner is at a terminal, so a day key with under
	// EarlyRenewal left is renewed as the join finishes.
	AtTerminal bool
}

// inviteListener is what Wait needs of transport.InviteListener.
type inviteListener interface {
	Accept(context.Context) (net.Conn, error)
	Drain(context.Context) error
	Close() error
}

// Inviting is an open invite, waiting for one runner.
type Inviting struct {
	// Invite is what the owner gives the runner. It is a secret until the
	// invite closes.
	Invite join.Invite
	// TailnetPeer is the tailnet IP the runner will be given, detected or as
	// passed.
	TailnetPeer netip.Addr

	laptop     *Laptop
	approve    func(context.Context, join.Pending) (bool, error)
	atTerminal bool
	wait       time.Duration
	signKey    ed25519.PrivateKey
	ln         inviteListener
}

// StartInvite opens a single-use invite listener on a fresh tailcat identity,
// with a fresh invite signing key, and returns the invite to give the runner.
// Call Wait next; it closes the listener.
func (l *Laptop) StartInvite(ctx context.Context, opts InviteOptions) (*Inviting, error) {
	i, err := l.prepareInvite(ctx, opts)
	if err != nil {
		return nil, err
	}
	ln, err := transport.ListenInvite(ctx, opts.Log)
	if err != nil {
		return nil, err
	}
	i.listen(ln, ln.Addr)
	return i, nil
}

// prepareInvite does everything StartInvite does before it listens, so a
// laptop that cannot finish a join fails before an invite is shown.
func (l *Laptop) prepareInvite(ctx context.Context, opts InviteOptions) (*Inviting, error) {
	if opts.Approve == nil {
		return nil, errors.New("owner: an invite needs an Approve callback")
	}
	peer := opts.TailnetPeer
	if !peer.IsValid() {
		var err error
		if peer, err = DetectTailnetIP(ctx); err != nil {
			return nil, err
		}
	}
	// What the join's hello needs, checked now.
	if _, err := l.laptopHello(peer); err != nil {
		return nil, err
	}
	wait := opts.Wait
	if wait == 0 {
		wait = InviteWait
	}
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	return &Inviting{
		Invite:      join.Invite{SignKey: pub},
		TailnetPeer: peer,
		laptop:      l,
		approve:     opts.Approve,
		atTerminal:  opts.AtTerminal,
		wait:        wait,
		signKey:     priv,
	}, nil
}

func (i *Inviting) listen(ln inviteListener, addr tailcat.Addr) {
	i.ln = ln
	i.Invite.Addr = addr
}

// Wait waits for the runner to connect, for at most InviteOptions.Wait, and
// runs the join with it, asking InviteOptions.Approve. It returns the runner
// once the runner has saved everything and client.json names it, or
// join.ErrRefused if the owner refused. If the runner's final acknowledgement
// is lost after client.json names it, Wait returns the runner together with an
// error wrapping join.ErrAckLost: the runner is recorded on the laptop, but
// may not have heard back, so the caller can tell the owner both. Wait closes
// the invite, whatever happens; call it once.
func (i *Inviting) Wait(ctx context.Context) (join.Pending, error) {
	defer i.ln.Close()
	acceptCtx, cancel := context.WithTimeout(ctx, i.wait)
	conn, err := i.ln.Accept(acceptCtx)
	cancel()
	if err != nil {
		if ctx.Err() != nil {
			return join.Pending{}, ctx.Err()
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return join.Pending{}, fmt.Errorf("no runner joined within %s; the invite is closed, so run invite again for a new one", i.wait)
		}
		return join.Pending{}, err
	}

	p, err := i.join(ctx, conn)
	conn.Close()
	drainCtx, cancel := context.WithTimeout(context.Background(), inviteDrainTimeout)
	i.ln.Drain(drainCtx) // best effort: the outcome is already settled
	cancel()
	if errors.Is(err, join.ErrAckLost) {
		return p, fmt.Errorf("runner %q is recorded on the laptop; the runner may not have heard back, so check that its join finished: %w", p.Name, err)
	}
	return p, err
}

func (i *Inviting) join(ctx context.Context, conn net.Conn) (join.Pending, error) {
	ap, err := netip.ParseAddrPort(conn.RemoteAddr().String())
	if err != nil {
		return join.Pending{}, fmt.Errorf("owner: the runner's connection has no IP address: %w", err)
	}
	hello, err := i.laptop.laptopHello(i.TailnetPeer)
	if err != nil {
		return join.Pending{}, err
	}
	hooks, release := i.laptop.joinHooks(i.approve, i.atTerminal)
	defer release()
	return join.RunLaptop(ctx, conn, ap.Addr().Unmap(), i.Invite, i.signKey, hello, hooks)
}

// laptopHello is what the laptop tells a joining runner about itself.
func (l *Laptop) laptopHello(tailnetPeer netip.Addr) (join.LaptopHello, error) {
	cfg, err := l.Dir.ReadConfig()
	if err != nil {
		return join.LaptopHello{}, err
	}
	ownerPub, err := l.Dir.OwnerPub()
	if err != nil {
		return join.LaptopHello{}, err
	}
	client, err := l.clientKey(cfg)
	if err != nil {
		return join.LaptopHello{}, err
	}
	revs, err := l.Dir.Revocations()
	if err != nil {
		return join.LaptopHello{}, err
	}
	node, err := l.tailcatNodeKey(cfg)
	if err != nil {
		return join.LaptopHello{}, err
	}
	return join.LaptopHello{
		Owner:       ownerPub,
		ClientKey:   client.PublicKey(),
		Revocations: revs,
		NodeKey:     node,
		TailnetPeer: tailnetPeer,
	}, nil
}

// tailcatNodeKey is the node key of the laptop's tailcat identity, which the
// runner will admit. It makes the identity if there is none yet, as
// `allmyram client-key` does.
func (l *Laptop) tailcatNodeKey(cfg laptopdir.Config) (key.NodePublic, error) {
	return transport.ClientPublicKey(laptopdir.DefaultsBeside(l.Dir.ConfigPath)(cfg.TailcatKey, laptopdir.TailcatKeyFile))
}

// joinHooks are the laptop's decisions and writes for one join. Finish takes
// the revocation lock and leaves it held, so a revoke made from then on waits
// until client.json names the runner and then reaches it like any other
// runner; the hooks have no abort callback, so the caller must call release
// once join.RunLaptop has returned, whatever it returned.
func (l *Laptop) joinHooks(approve func(context.Context, join.Pending) (bool, error), atTerminal bool) (hooks join.LaptopHooks, release func()) {
	var mu sync.Mutex
	var unlock func()
	release = func() {
		mu.Lock()
		defer mu.Unlock()
		if unlock != nil {
			unlock()
			unlock = nil
		}
	}
	hooks = join.LaptopHooks{
		Now:          l.Now,
		LaptopOffset: l.ClockOffset,
		IsReplacement: func(name string, hostKey ssh.PublicKey, addr tailcat.Addr) bool {
			cfg, err := l.Dir.ReadConfig()
			if err != nil {
				// Commit will fail on the same file; until then, have the
				// owner look closer rather than less.
				return true
			}
			e, ok := cfg.Runners[name]
			return ok && (e.HostKey != authorizedLine(hostKey) || e.Address != string(addr))
		},
		Approve: approve,
		Finish: func(ctx context.Context, p join.Pending, runnerRevs []trust.Revocation) (*ssh.Certificate, *trust.Revocations, error) {
			h, err := l.Dir.LockRevocations()
			if err != nil {
				return nil, nil, err
			}
			mu.Lock()
			unlock = h.Unlock
			mu.Unlock()

			// Reread under the lock, so a revoke made while the owner was
			// approving is sent.
			revs, err := h.Read()
			if err != nil {
				return nil, nil, err
			}
			added, err := revs.Merge(runnerRevs)
			if err != nil {
				return nil, nil, fmt.Errorf("the runner's revocations: %w", err)
			}
			if len(added) > 0 {
				if err := h.Write(revs); err != nil {
					return nil, nil, err
				}
			}
			// The owner is at the screen approving, so a day key with
			// little left may be renewed now, with its prompt.
			if err := l.EnsureClientCert(ctx, atTerminal); err != nil {
				return nil, nil, err
			}
			day, err := l.CurrentDayKey()
			if err != nil {
				return nil, nil, err
			}
			cert, err := day.SignHost(p.HostKey, p.Name, trust.RoleRunner, l.Now())
			if err != nil {
				return nil, nil, err
			}
			return cert, revs, nil
		},
		Commit: func(p join.Pending) error {
			return l.Dir.UpdateConfig(func(cfg *laptopdir.Config) error {
				if cfg.Runners == nil {
					cfg.Runners = map[string]laptopdir.RunnerEntry{}
				}
				cfg.Runners[p.Name] = laptopdir.RunnerEntry{Address: string(p.Address), HostKey: authorizedLine(p.HostKey)}
				return nil
			})
		},
	}
	return hooks, release
}

func authorizedLine(k ssh.PublicKey) string {
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(k)))
}
