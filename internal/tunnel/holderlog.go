// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package tunnel

import (
	"os"
	"sync"
	"time"
)

// logCap is the most the holder's log holds. A line that would take it past
// this first moves it to log.1, replacing the one there, and starts it again,
// so the two never hold more than twice this. A tunnel the Mac app keeps up
// all day would otherwise log without bound.
const logCap = 4 << 20

// logStamp starts every line of the holder's log: UTC, to the nanosecond,
// fixed width.
const logStamp = "2006-01-02T15:04:05.000000000Z"

// holderLog is the holder's log file, mode 0600. It stamps each line with
// the time and keeps the file under logCap.
type holderLog struct {
	mu   sync.Mutex
	path string
	f    *os.File
	size int64
}

// openLog creates the holder's log at path, truncating what the last holder
// wrote and removing its backup.
func openLog(path string) (*holderLog, error) {
	if err := os.Remove(path + ".1"); err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return nil, err
	}
	return &holderLog{path: path, f: f}, nil
}

// Write writes p, which is one line (a log.Logger writes each line in one
// call), behind the time.
func (l *holderLog) Write(p []byte) (int, error) {
	line := make([]byte, 0, len(logStamp)+1+len(p))
	line = time.Now().UTC().AppendFormat(line, logStamp)
	line = append(line, ' ')
	line = append(line, p...)

	l.mu.Lock()
	defer l.mu.Unlock()
	if l.size > 0 && l.size+int64(len(line)) > logCap {
		// If the move fails the line still goes to the current file, and
		// the next line tries again.
		l.rotate()
	}
	n, err := l.f.Write(line)
	l.size += int64(n)
	if err != nil {
		return 0, err
	}
	return len(p), nil
}

// rotate moves the log to log.1 and starts a new one, with l.mu held.
func (l *holderLog) rotate() {
	if err := os.Rename(l.path, l.path+".1"); err != nil {
		return
	}
	f, err := os.OpenFile(l.path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		// Put the log back where the errors that name it point, and let
		// the next line try again.
		os.Rename(l.path+".1", l.path)
		return
	}
	l.f.Close()
	l.f, l.size = f, 0
}

func (l *holderLog) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.f.Close()
}
