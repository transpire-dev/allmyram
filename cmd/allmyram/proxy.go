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
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	if !requireFlags(fs, stderr, requiredFlag{"listen", *listen}, requiredFlag{"pods", *pods}) {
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
	proxy := &egress.Proxy{
		Listen:   addr,
		Resolver: net.DefaultResolver,
		Dial:     (&net.Dialer{}).DialContext,
		Log:      stdout,
		RunIDFor: func(ip netip.Addr) string { return podRunID(*pods, ip) },
	}
	if err := proxy.Serve(ctx); err != nil {
		fmt.Fprintf(stderr, "allmyram proxy: %v\n", err)
		return 1
	}
	return 0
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
