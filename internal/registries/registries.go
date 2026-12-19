// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

// Package registries reads the owner's registry allowlist, the file that
// Linux install's --registries and the Mac runner's state directory hold.
package registries

import (
	"fmt"
	"regexp"
	"strings"
)

// host is a registry host[:port]: ASCII letters, digits, dots and hyphens,
// starting and ending with a letter or digit, and a port of at most five
// digits.
var host = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?(:[0-9]{1,5})?$`)

// Parse reads an allowlist: one host[:port] per line, after its # comment
// and the spaces around it are gone; blank lines are skipped. The list is
// never nil: one that names no registry allows none. An error names the line
// by number and never quotes it, since the file may be read as root.
//
// It sets no limit on a line's length: Linux install reads a list it saved
// before, and a parser stricter than the one that saved it would stop an
// upgrade half done.
func Parse(text []byte) ([]string, error) {
	regs := []string{}
	for i, line := range strings.Split(string(text), "\n") {
		line, _, _ = strings.Cut(line, "#")
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if !host.MatchString(line) {
			return nil, fmt.Errorf("line %d is not host[:port]; fix or remove it", i+1)
		}
		regs = append(regs, line)
	}
	return regs, nil
}
