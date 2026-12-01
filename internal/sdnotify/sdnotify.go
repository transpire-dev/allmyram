// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

// Package sdnotify tells systemd that a Type=notify service is ready.
package sdnotify

import (
	"fmt"
	"net"
	"os"
)

// Ready sends READY=1 to the datagram socket systemd names in NOTIFY_SOCKET.
// It does nothing when NOTIFY_SOCKET is unset, as it is outside systemd. A
// name starting with '@' is in Linux's abstract namespace, which Go's net
// package maps itself.
func Ready() error {
	path := os.Getenv("NOTIFY_SOCKET")
	if path == "" {
		return nil
	}
	conn, err := net.DialUnix("unixgram", nil, &net.UnixAddr{Name: path, Net: "unixgram"})
	if err != nil {
		return fmt.Errorf("sdnotify: %w", err)
	}
	defer conn.Close()
	if _, err := conn.Write([]byte("READY=1")); err != nil {
		return fmt.Errorf("sdnotify: %w", err)
	}
	return nil
}
