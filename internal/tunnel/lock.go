// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package tunnel

import (
	"errors"
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

// A holder owns its directory by holding an fcntl write lock on the file
// "lock" for its whole life. The kernel drops the lock with the process, so a
// crash leaves nothing to clean up, and F_GETLK names the process that holds
// it, which a pid written into a file could not do (it goes stale).
//
// fcntl locks belong to the process, not the descriptor: closing ANY
// descriptor of the file in the holding process releases the lock. The process
// that holds it therefore never opens the file again, and asking who holds it
// (lockOwner) is for processes that do not.

type fileLock struct{ f *os.File }

// openLock opens (creating, 0600) the lock file at path without locking it.
func openLock(path string) (*fileLock, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open lock file: %w", err)
	}
	return &fileLock{f: f}, nil
}

// tryLock takes the lock if nobody holds it, and reports whether it did.
func (l *fileLock) tryLock() (bool, error) {
	lk := unix.Flock_t{Type: unix.F_WRLCK, Whence: 0, Start: 0, Len: 0}
	for {
		err := unix.FcntlFlock(l.f.Fd(), unix.F_SETLK, &lk)
		switch {
		case err == nil:
			return true, nil
		case errors.Is(err, unix.EINTR):
		case errors.Is(err, unix.EAGAIN), errors.Is(err, unix.EACCES): // another process holds it
			return false, nil
		default:
			return false, fmt.Errorf("lock %s: %w", l.f.Name(), err)
		}
	}
}

// close drops the lock (if held) and the file.
func (l *fileLock) close() error { return l.f.Close() }

// lockOwner returns the pid of the process that holds the lock on path, or 0
// when nobody does. It must not be called by a process that holds the lock.
func lockOwner(path string) (int, error) {
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, nil
		}
		return 0, err
	}
	defer f.Close()
	lk := unix.Flock_t{Type: unix.F_WRLCK, Whence: 0, Start: 0, Len: 0}
	for {
		err := unix.FcntlFlock(f.Fd(), unix.F_GETLK, &lk)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			return 0, fmt.Errorf("ask who holds %s: %w", path, err)
		}
		break
	}
	if lk.Type == unix.F_UNLCK {
		return 0, nil
	}
	return int(lk.Pid), nil
}
