// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

// Package registries reads the owner's registry allowlist, the file that
// Linux install's --registries and the Mac runner's state directory hold.
package registries

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// host is a registry host[:port]: letters, digits, dots and hyphens, starting
// and ending with a letter or digit, and a port of at most five digits.
var host = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?(:[0-9]{1,5})?$`)

// Parse reads an allowlist: one host[:port] per line, after its # comment
// and the spaces around it are gone; blank lines are skipped. The list is
// never nil: one that names no registry allows none. An error names the line
// by number and never quotes it, since the file may be read as root.
func Parse(text []byte) ([]string, error) {
	regs := []string{}
	sc := bufio.NewScanner(bytes.NewReader(text))
	n := 0
	for sc.Scan() {
		n++
		line, _, _ := strings.Cut(sc.Text(), "#")
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if !host.MatchString(line) {
			return nil, fmt.Errorf("line %d is not host[:port]; fix or remove it", n)
		}
		regs = append(regs, line)
	}
	if err := sc.Err(); errors.Is(err, bufio.ErrTooLong) {
		return nil, fmt.Errorf("line %d is too long; fix or remove it", n+1)
	} else if err != nil {
		return nil, err
	}
	return regs, nil
}
