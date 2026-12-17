// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

// Package tartvm runs disposable macOS guests on Apple silicon.
package tartvm

import (
	"errors"
	"net"
	"os"
	"os/exec"
	"sync/atomic"
	"syscall"

	"golang.org/x/sys/unix"
)

// Tart defaults to a shared network. Instead give the guest a NIC whose
// only peer discards Ethernet frames. Guest commands use virtio sockets.
type offlineNetwork struct {
	guest  *os.File
	sink   net.Conn
	frames atomic.Uint64
	done   chan struct{}
}

func newOfflineNetwork() (*offlineNetwork, error) {
	// Darwin lacks SOCK_CLOEXEC. Keep a concurrent job from inheriting
	// either endpoint between socketpair and fcntl.
	syscall.ForkLock.RLock()
	pair, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_DGRAM, 0)
	if err == nil {
		unix.CloseOnExec(pair[0])
		unix.CloseOnExec(pair[1])
	}
	syscall.ForkLock.RUnlock()
	if err != nil {
		return nil, err
	}
	guest := os.NewFile(uintptr(pair[0]), "guest NIC")
	peer := os.NewFile(uintptr(pair[1]), "offline NIC peer")
	defer peer.Close()
	sink, err := net.FileConn(peer)
	if err != nil {
		guest.Close()
		return nil, err
	}
	nic := &offlineNetwork{guest: guest, sink: sink, done: make(chan struct{})}
	go nic.discard()
	return nic, nil
}

func (nic *offlineNetwork) discard() {
	defer close(nic.done)
	defer nic.sink.Close()
	var frame [65536]byte
	for {
		if _, err := nic.sink.Read(frame[:]); err != nil {
			return
		}
		nic.frames.Add(1)
	}
}

func (nic *offlineNetwork) attach(cmd *exec.Cmd) error {
	if len(cmd.ExtraFiles) != 0 {
		return errors.New("Tart network needs descriptor 3")
	}
	cmd.ExtraFiles = []*os.File{nic.guest}
	cmd.Args = append(cmd.Args, "--net-fd=3")
	return nil
}

func (nic *offlineNetwork) close() {
	nic.guest.Close()
	nic.sink.Close()
	<-nic.done
}
