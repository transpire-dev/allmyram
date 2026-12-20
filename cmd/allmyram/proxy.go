// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"allmyram.org/internal/egress"
)

// maxPodFileBytes bounds what podRunID reads: a run ID is short, and the
// file sits on a share the VM does not control.
const maxPodFileBytes = 256

func runProxy(args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("proxy", "to serve the egress proxy by itself, as the Mac runner's VM does (systemd starts it as allmyram-proxy). It logs each decision to stdout, naming the run whose pod made the request, until SIGINT or SIGTERM.", stderr)
	listen := fs.String("listen", "", "address to listen on, such as 10.78.0.1:3128 (a wildcard address is refused)")
	pods := fs.String("pods", "", "directory holding one file per pod IP, whose content is the run's ID")
	hostNets := fs.String("host-networks", "", "file listing the networks of the machine the VM runs on, one prefix per line, refused as the proxy's own; read for every request, which is refused while it can't be")
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	if !requireFlags(fs, stderr, requiredFlag{"listen", *listen}, requiredFlag{"pods", *pods}, requiredFlag{"host-networks", *hostNets}) {
		return 2
	}
	addr, err := netip.ParseAddrPort(*listen)
	if err != nil {
		fmt.Fprintf(stderr, "allmyram proxy: --listen: %v\n", err)
		return 2
	}
	if addr.Addr().Unmap().IsUnspecified() {
		fmt.Fprintf(stderr, "allmyram proxy: --listen %s is a wildcard address, which would open the proxy to the whole network; name the bridge's address\n", addr)
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := newVMProxy(addr, *pods, *hostNets, stdout).Serve(ctx); err != nil {
		fmt.Fprintf(stderr, "allmyram proxy: %v\n", err)
		return 1
	}
	return 0
}

// hostNetworksFile is where in the share the Mac runner lists the Mac's
// networks for the VM's proxy (internal/egress's networks file).
const hostNetworksFile = "host-networks"

// newVMProxy is the Mac VM's egress proxy: it names runs by the files in
// pods, and refuses the networks listed in hostNets, the Mac's, as well as
// the VM's own. It runs in the VM and cannot see the Mac's interfaces.
func newVMProxy(addr netip.AddrPort, pods, hostNets string, log io.Writer) *egress.Proxy {
	return &egress.Proxy{
		Listen:        addr,
		Resolver:      net.DefaultResolver,
		Dial:          (&net.Dialer{}).DialContext,
		Log:           log,
		RunIDFor:      func(ip netip.Addr) string { return podRunID(pods, ip) },
		LocalNetworks: egress.WithNetworksFile(egress.HostNetworks, hostNets),
	}
}

// podRunID is the run whose pod has address ip: the content of dir/<ip>,
// which the runner writes when it learns the pod's address. It is "" when
// there is no such file. dir is opened as a root, so a symlink in it cannot
// lead the proxy to read a file elsewhere.
func podRunID(dir string, ip netip.Addr) string {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return ""
	}
	defer root.Close()
	f, err := root.Open(ip.Unmap().String())
	if err != nil {
		return ""
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxPodFileBytes))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}
