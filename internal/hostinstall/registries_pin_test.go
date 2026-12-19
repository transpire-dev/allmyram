// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package hostinstall

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// registryCases are the inputs both registry allowlist parsers are pinned
// on: the Mac runner's (cmd/allmyram parseRegistries) and Linux install's
// (internal/hostinstall readRegistries). Each want is the hosts joined by
// spaces, or ERR for a refusal.
var registryCases = []struct{ name, text, mac, linux string }{
	{"two hosts", "docker.io\nghcr.io:443\n", "docker.io ghcr.io:443", "docker.io ghcr.io:443"},
	{"empty", "", "", ""},
	{"comment only", "# only a comment\n\n", "", ""},
	{"spaces, comment and CRLF", "  docker.io  # images\r\n", "docker.io", "docker.io"},
	{"space inside", "docker. io\n", "docker.io", "ERR"},
	{"leading hyphen", "-docker.io\n", "-docker.io", "ERR"},
	{"leading dot", ".docker.io\n", ".docker.io", "ERR"},
	{"trailing dot", "docker.io.\n", "docker.io.", "ERR"},
	{"six-digit port", "docker.io:123456\n", "docker.io:123456", "ERR"},
	{"five-digit port", "docker.io:99999\n", "docker.io:99999", "docker.io:99999"},
	{"empty port", "docker.io:\n", "ERR", "ERR"},
	{"URL", "https://evil/\n", "ERR", "ERR"},
	{"path", "docker.io/library\n", "ERR", "ERR"},
	{"bracketed IPv6", "[::1]:5000\n", "ERR", "ERR"},
	{"underscore", "docker_io\n", "ERR", "ERR"},
	{"upper case kept", "Docker.IO\n", "Docker.IO", "Docker.IO"},
	{"one letter", "a\n", "a", "a"},
	{"localhost", "localhost:5000\n", "localhost:5000", "localhost:5000"},
	{"line over 64 KiB", strings.Repeat("a", 70000) + "\n", "ERR", strings.Repeat("a", 70000)},
}

func joinOrErr(regs []string, err error) string {
	if err != nil {
		return "ERR"
	}
	return strings.Join(regs, " ")
}

func TestReadRegistriesPinned(t *testing.T) {
	path := filepath.Join(t.TempDir(), "registries")
	for _, c := range registryCases {
		if err := os.WriteFile(path, []byte(c.text), 0o644); err != nil {
			t.Fatal(err)
		}
		if got := joinOrErr(readRegistries(path)); got != c.linux {
			t.Errorf("%s: got %.40q, want %.40q", c.name, got, c.linux)
		}
	}
}
