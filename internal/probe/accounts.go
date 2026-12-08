// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

//go:build linux || darwin

package probe

import (
	"errors"
	"fmt"
	"io"
	"os"
	"syscall"
)

// MaxAccountFileBytes bounds each of the image's passwd and group files that
// the accounts command reports. A longer file is an error, not a shorter
// file: a passwd missing its tail would hide entries.
const MaxAccountFileBytes = 1 << 20

// Accounts is the accounts command's output: the contents of the container's
// /etc/passwd and /etc/group, nil for a file the container does not have.
// Bytes are base64 in JSON, so nothing in a file can look like framing to the
// reader.
type Accounts struct {
	Passwd []byte `json:"passwd"`
	Group  []byte `json:"group"`
}

// ReadAccounts reads the container's own /etc/passwd and /etc/group, with
// the container's view of symlinks in their paths. A file that is there but
// cannot be used is an error.
func ReadAccounts() (Accounts, error) {
	passwd, err := readAccountFile("/etc/passwd")
	if err != nil {
		return Accounts{}, err
	}
	group, err := readAccountFile("/etc/group")
	if err != nil {
		return Accounts{}, err
	}
	return Accounts{Passwd: passwd, Group: group}, nil
}

// readAccountFile returns the contents of the regular file at path, nil if
// there is no such file, and an error for anything else. The image's content
// is hostile: the file is opened without blocking, so a fifo planted there
// cannot hang the reader, and a file that is not a regular one is refused
// after the open, on the descriptor itself.
func readAccountFile(path string) ([]byte, error) {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if errors.Is(err, syscall.ENOENT) || errors.Is(err, syscall.ENOTDIR) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	f := os.NewFile(uintptr(fd), path)
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("stat %s: %w", path, err)
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file (mode %v)", path, fi.Mode().Type())
	}
	b, err := io.ReadAll(io.LimitReader(f, MaxAccountFileBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	if len(b) > MaxAccountFileBytes {
		return nil, fmt.Errorf("%s is over %d bytes", path, MaxAccountFileBytes)
	}
	if b == nil {
		b = []byte{}
	}
	return b, nil
}
