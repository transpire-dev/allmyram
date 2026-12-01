// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

// Package filelock serializes processes (and goroutines holding separate
// opens) that change the same file, with an advisory lock on a side file.
package filelock

import (
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

// Lock blocks until it holds an exclusive lock on the file at path, creating
// it (0600) if needed. Call unlock to release it. The lock goes with the
// process, so a crash never leaves one behind.
func Lock(path string) (unlock func(), err error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open lock file: %w", err)
	}
	for {
		err = unix.Flock(int(f.Fd()), unix.LOCK_EX)
		if err != unix.EINTR {
			break
		}
	}
	if err != nil {
		f.Close()
		return nil, fmt.Errorf("lock %s: %w", path, err)
	}
	return func() { f.Close() }, nil // closing releases the flock
}
