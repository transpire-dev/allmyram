// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package egress

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"slices"
	"strings"

	"github.com/google/renameio/v2"
)

// A networks file hands one machine's networks to a proxy that runs on
// another: the Mac runner writes the Mac's, and the proxy in its VM refuses
// them as its own. It holds one prefix per line, as netip.Prefix prints it;
// lines that are blank or start with # are not networks.

// maxNetworksFileBytes bounds what ReadNetworksFile reads. A machine with a
// thousand addresses needs under 64 KiB.
const maxNetworksFileBytes = 64 << 10

const networksFileHeader = "# This machine's networks, which allmyram's egress proxy refuses as its host's.\n# Written by the allmyram runner; do not edit.\n"

// formatNetworks is the content of a networks file listing nets.
func formatNetworks(nets []netip.Prefix) []byte {
	var b bytes.Buffer
	b.WriteString(networksFileHeader)
	for _, p := range nets {
		b.WriteString(p.String())
		b.WriteByte('\n')
	}
	return b.Bytes()
}

// WriteNetworksFile replaces path with a networks file listing nets. A
// reader sees the old file or the new one, never part of either.
func WriteNetworksFile(path string, nets []netip.Prefix) error {
	return renameio.WriteFile(path, formatNetworks(nets), 0o600)
}

// SyncNetworksFile makes path list nets, writing it only when it does not
// already hold exactly that list in WriteNetworksFile's form, and reports
// whether it wrote. A file removed or changed by anyone else is put back.
func SyncNetworksFile(path string, nets []netip.Prefix) (bool, error) {
	want := formatNetworks(nets)
	if got, err := os.ReadFile(path); err == nil && bytes.Equal(got, want) {
		return false, nil
	}
	if err := renameio.WriteFile(path, want, 0o600); err != nil {
		return false, err
	}
	return true, nil
}

// ReadNetworksFile reads the networks file at path. A file that is missing,
// over 64 KiB or holds a line that is not a prefix is an error.
func ReadNetworksFile(path string) ([]netip.Prefix, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxNetworksFileBytes+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxNetworksFileBytes {
		return nil, fmt.Errorf("%s: over %d bytes", path, maxNetworksFileBytes)
	}
	var nets []netip.Prefix
	for i, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		p, err := netip.ParsePrefix(line)
		if err != nil {
			return nil, fmt.Errorf("%s: line %d: %w", path, i+1, err)
		}
		nets = append(nets, p)
	}
	return nets, nil
}

// WithNetworksFile returns a Proxy.LocalNetworks that refuses own's networks
// and those in the networks file at path, both read for every request. When
// either can't be read it returns the error, and the proxy refuses the
// request.
func WithNetworksFile(own func() ([]netip.Prefix, error), path string) func() ([]netip.Prefix, error) {
	return func() ([]netip.Prefix, error) {
		mine, err1 := own()
		theirs, err2 := ReadNetworksFile(path)
		if err := errors.Join(err1, err2); err != nil {
			return nil, err
		}
		return slices.Concat(mine, theirs), nil
	}
}
