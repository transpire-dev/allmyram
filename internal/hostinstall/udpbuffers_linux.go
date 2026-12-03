// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

//go:build linux

package hostinstall

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"allmyram.org/internal/hostrender"
)

// procSysDir is where the kernel's sysctls are read and written. install
// writes them there itself: the sysctl command is not on every host's PATH.
const procSysDir = "/proc/sys"

// limitPath is the file under procDir that holds the sysctl key.
func limitPath(procDir, key string) string {
	return filepath.Join(procDir, strings.ReplaceAll(key, ".", "/"))
}

// readUDPBufferFacts reads the live limits under procDir and which of them
// the drop-in at dropIn sets; a missing drop-in sets none.
func readUDPBufferFacts(procDir, dropIn string) (UDPBufferFacts, error) {
	f := UDPBufferFacts{Live: map[string]int64{}}
	for _, k := range udpBufferLimits {
		v, err := readLimit(procDir, k)
		if err != nil {
			return f, err
		}
		f.Live[k] = v
	}
	b, err := os.ReadFile(dropIn)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return f, err
	}
	f.InDropIn = parseUDPBufferDropIn(b)
	return f, nil
}

func readLimit(procDir, key string) (int64, error) {
	b, err := os.ReadFile(limitPath(procDir, key))
	if err != nil {
		return 0, err
	}
	v, err := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", limitPath(procDir, key), err)
	}
	return v, nil
}

// applyUDPBuffers raises the limits p names, live under procDir, and writes
// the drop-in at dropIn that keeps them after a reboot, or removes it when p
// sets none. It prints one line when it raises a limit.
func applyUDPBuffers(p UDPBufferPlan, procDir, dropIn string, selinux bool, stdout io.Writer) error {
	var raised []string
	for _, k := range p.Raise {
		// Install runs other steps after reading the facts; a limit
		// something else raised past the target since then stays as it is.
		v, err := readLimit(procDir, k)
		if err != nil {
			return err
		}
		if v >= udpBufferTarget {
			continue
		}
		if err := os.WriteFile(limitPath(procDir, k), []byte(strconv.Itoa(udpBufferTarget)+"\n"), 0o644); err != nil {
			return fmt.Errorf("raising %s: %w", k, err)
		}
		raised = append(raised, k)
	}
	if len(p.Set) == 0 {
		if err := os.Remove(dropIn); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	} else {
		if err := os.MkdirAll(filepath.Dir(dropIn), 0o755); err != nil {
			return err
		}
		written, err := writeRendered([]hostrender.File{{Path: dropIn, Mode: 0o644, Content: udpBufferDropInContent(p.Set)}})
		if err != nil {
			return err
		}
		if selinux && len(written) > 0 {
			if err := run("restorecon", written...); err != nil {
				return err
			}
		}
	}
	if len(raised) > 0 {
		fmt.Fprintf(stdout, "raised %s to %d for tailcat's UDP buffers\n", strings.Join(raised, " and "), udpBufferTarget)
	}
	return nil
}
