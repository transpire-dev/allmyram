// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package selfcheck

import (
	"fmt"
	"net"
	"net/netip"
	"sync/atomic"
	"time"
)

// maxHostAddrs bounds how many host addresses the probe is given, to keep
// its command line and run time small.
const maxHostAddrs = 8

// canaryDrain is how long Count waits for connections still queued in the
// listener when the probe has exited.
const canaryDrain = 100 * time.Millisecond

// canary is a TCP listener on the runner host that nothing legitimate ever
// connects to. It counts connection attempts and never reads or writes: it
// accepts, records and closes. Any count above zero means a job reached the
// host.
type canary struct {
	ln    *net.TCPListener
	count atomic.Int64
	done  chan struct{}
}

// newCanary listens on the wildcard address [::]. An address a job sees as
// "the host" (a Mac VM's gateway, say) need not be an interface address of
// this machine that could be bound by itself, and a connection that reaches
// the machine on it is still delivered to a wildcard listener. On Linux and
// macOS [::] also accepts IPv4.
func newCanary() (*canary, error) {
	// On a Mac this listens on every address of the Mac, its LAN address
	// among them, for as long as the check runs. A LAN host that connects
	// to the port meanwhile counts as a job reaching the host: the check
	// fails, and the runner rebuilds the VM.
	ln, err := net.ListenTCP("tcp", &net.TCPAddr{IP: net.IPv6unspecified})
	if err != nil {
		return nil, fmt.Errorf("open the canary listener: %w", err)
	}
	c := &canary{ln: ln, done: make(chan struct{})}
	go c.run()
	return c, nil
}

func (c *canary) run() {
	defer close(c.done)
	for {
		conn, err := c.ln.Accept()
		if err != nil {
			return
		}
		c.count.Add(1)
		conn.Close()
	}
}

// Port is the canary's TCP port.
func (c *canary) Port() int { return c.ln.Addr().(*net.TCPAddr).Port }

// Count is the number of connections the canary has accepted. Call it after
// the probe has exited: it first lets the accept loop drain connections that
// completed their handshake but were not yet accepted.
func (c *canary) Count() int {
	c.ln.SetDeadline(time.Now().Add(canaryDrain))
	<-c.done
	return int(c.count.Load())
}

// Close stops the listener. It is safe to call after Count.
func (c *canary) Close() {
	c.ln.Close()
	<-c.done
}

// HostAddrs returns the host's own unicast addresses, IPv4 and IPv6,
// excluding loopback and link-local, at most maxHostAddrs of them.
func HostAddrs() ([]netip.Addr, error) {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return nil, fmt.Errorf("list the host's addresses: %w", err)
	}
	return unicastHostAddrs(addrs), nil
}

func unicastHostAddrs(addrs []net.Addr) []netip.Addr {
	var out []netip.Addr
	for _, a := range addrs {
		ipn, ok := a.(*net.IPNet)
		if !ok {
			continue
		}
		ip, ok := netip.AddrFromSlice(ipn.IP)
		if !ok {
			continue
		}
		ip = ip.Unmap()
		if ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsUnspecified() || ip.IsMulticast() {
			continue
		}
		out = append(out, ip)
		if len(out) == maxHostAddrs {
			break
		}
	}
	return out
}
