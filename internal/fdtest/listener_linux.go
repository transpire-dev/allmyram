// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package fdtest

import "golang.org/x/sys/unix"

// isListener says whether the socket fd is listening.
func isListener(fd int) bool {
	v, err := unix.GetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_ACCEPTCONN)
	return err == nil && v != 0
}
