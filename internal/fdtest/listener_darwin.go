// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package fdtest

import "golang.org/x/sys/unix"

// tcpsListen is TCPS_LISTEN, the state of a listening TCP socket in XNU's
// bsd/netinet/tcp_fsm.h, which x/sys/unix does not export.
const tcpsListen = 1

// isListener says whether the socket fd is a listening TCP socket. macOS
// refuses SO_ACCEPTCONN with ENOPROTOOPT, so this asks for the socket's
// TCP state instead.
func isListener(fd int) bool {
	info, err := unix.GetsockoptTCPConnectionInfo(fd, unix.IPPROTO_TCP, unix.TCP_CONNECTION_INFO)
	return err == nil && info.State == tcpsListen
}
