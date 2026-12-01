// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package transport

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/tailscale/tailcat"
	"tailscale.com/types/key"
	"tailscale.com/wgengine/filter"
)

// JoinPort is the TCP port the invite listener serves inside its tunnel.
const JoinPort uint16 = 4747

// NodeAddr returns the address tailcat gives a node key inside its tunnel: the
// range fd7a:115c:a1e0::/48 followed by the first 10 bytes of the key. A
// server sees this as the remote address of a client that dialed with k.
// It reproduces tailcat v0.7.0's unexported tcAddrForKey.
func NodeAddr(k key.NodePublic) netip.Addr {
	var a [16]byte
	a[0], a[1], a[2], a[3], a[4], a[5] = 0xfd, 0x7a, 0x11, 0x5c, 0xa1, 0xe0
	raw := k.Raw32()
	copy(a[6:], raw[:10])
	return netip.AddrFrom16(a)
}

// InviteListener is a tailcat server with a fresh identity, open to any client
// that knows Addr and serving only JoinPort. It hands out the first connection
// and closes any later one. It writes nothing to disk.
type InviteListener struct {
	// Addr is the invite's tailcat address. It is a bearer secret.
	Addr tailcat.Addr

	srv   *tailcat.Server
	first atomic.Bool
	conns chan net.Conn
}

// ListenInvite starts an invite listener on a new random identity. tailcat's
// log lines are discarded when logOut is nil; otherwise the ones
// filterTailcatLog keeps, with the address shortened, go to it.
func ListenInvite(ctx context.Context, logOut io.Writer) (*InviteListener, error) {
	if err := refuseDebugAddr(); err != nil {
		return nil, err
	}
	region, err := pickRegion(ctx)
	if err != nil {
		return nil, err
	}
	l := &InviteListener{conns: make(chan net.Conn, 1)}
	var secret atomic.Value
	l.srv = &tailcat.Server{
		Key:          key.NewNode(),
		PresharedKey: tailcat.NewPresharedKey(),
		Region:       region,
		// AllowedClients stays nil: the invite's address is the credential.
		ServedTCPPorts: []filter.PortRange{{First: JoinPort, Last: JoinPort}},
		Logf:           inviteLogf(&secret, logOut),
		OnTCP: func(port uint16) func(net.Conn) {
			if port != JoinPort {
				return nil
			}
			return func(c net.Conn) {
				if l.first.CompareAndSwap(false, true) {
					l.conns <- c
					return
				}
				c.Close()
			}
		},
	}
	if err := l.srv.Start(); err != nil {
		return nil, fmt.Errorf("start invite listener: %w", err)
	}
	l.Addr = l.srv.TailcatAddr()
	secret.Store(string(l.Addr))
	return l, nil
}

// inviteLogf is clientLogf for a server whose address is known only after it
// starts: the address is read from secret on each line.
func inviteLogf(secret *atomic.Value, w io.Writer) func(format string, args ...any) {
	if w == nil {
		return func(string, ...any) {}
	}
	var mu sync.Mutex
	return func(format string, args ...any) {
		a, _ := secret.Load().(string)
		msg, ok := filterTailcatLog(fmt.Sprintf(format, args...), a)
		if !ok {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		fmt.Fprintln(w, strings.TrimRight(msg, "\n"))
	}
}

// Accept returns the one connection the listener hands out, waiting for it
// until ctx ends.
func (l *InviteListener) Accept(ctx context.Context) (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// Drain waits until the listener's connections have fully closed, so a final
// write reaches the peer before Close. See tailcat.Server.DrainTCP.
func (l *InviteListener) Drain(ctx context.Context) error { return l.srv.DrainTCP(ctx) }

// Close shuts the listener down.
func (l *InviteListener) Close() error { return l.srv.Close() }

// InviteConn is a connection to an invite listener made with a throwaway key.
// Closing it also shuts down the tunnel.
type InviteConn struct {
	net.Conn
	client *tailcat.Client
}

// DialInvite connects to the invite listener at addr with a new random key and
// returns the connection with that key's public half, which the listener sees
// as NodeAddr(key). tailcat's log lines are handled as Dial does.
func DialInvite(ctx context.Context, addr tailcat.Addr, logOut io.Writer) (*InviteConn, key.NodePublic, error) {
	if err := refuseDebugAddr(); err != nil {
		return nil, key.NodePublic{}, err
	}
	k := key.NewNode()
	client := tailcat.NewClient(addr)
	client.Key = k
	client.Logf = clientLogf(addr, logOut)
	conn, err := client.DialTCPPort(ctx, JoinPort)
	if err != nil {
		client.Close()
		return nil, key.NodePublic{}, fmt.Errorf("dial invite: %w", err)
	}
	return &InviteConn{Conn: conn, client: client}, k.Public(), nil
}

// Drain closes the stream, then waits until the client's TCP segments have
// all been sent and acknowledged, so that the last bytes and the close reach
// the peer even if the process exits straight after. Call Close afterwards,
// which shuts the tunnel (tailcat cannot drain once it is shut). See
// tailcat.Client.DrainTCP.
func (c *InviteConn) Drain(ctx context.Context) error {
	c.Conn.Close()
	return c.client.DrainTCP(ctx)
}

// Close closes the connection and its tailcat client.
func (c *InviteConn) Close() error {
	err := c.Conn.Close()
	c.client.Close()
	return err
}

// ServerAddress returns the address Listen reports for the server identity in
// keyFile, creating the identity if absent, without serving anything: it
// starts a server with no served ports and an allow list of one throwaway key,
// reads the address and closes it. A runner uses it to tell the laptop where it
// will be before it starts serving.
func ServerAddress(ctx context.Context, keyFile string) (tailcat.Addr, error) {
	if err := refuseDebugAddr(); err != nil {
		return "", err
	}
	saved, err := loadOrCreateServerKey(ctx, keyFile)
	if err != nil {
		return "", err
	}
	srv := &tailcat.Server{
		Key:            saved.Private,
		PresharedKey:   saved.PresharedKey,
		Region:         saved.Region,
		AllowedClients: []key.NodePublic{key.NewNode().Public()},
		ServedTCPPorts: []filter.PortRange{},
		Logf:           func(string, ...any) {},
	}
	if err := srv.Start(); err != nil {
		return "", fmt.Errorf("start tailcat server: %w", err)
	}
	defer srv.Close()
	addr := srv.TailcatAddr()
	if addr == "" {
		return "", errors.New("tailcat server reported no address")
	}
	return addr, nil
}
