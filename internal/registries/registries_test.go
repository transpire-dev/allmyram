// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package registries

import (
	"strings"
	"testing"
)

func TestParse(t *testing.T) {
	for _, c := range []struct{ name, text, want string }{
		{"two hosts", "docker.io\nghcr.io:443\n", "docker.io ghcr.io:443"},
		{"no final newline", "docker.io\nghcr.io", "docker.io ghcr.io"},
		{"spaces, comment and CRLF", "  docker.io  # images\r\n", "docker.io"},
		{"CRLF", "docker.io\r\nghcr.io\r\n", "docker.io ghcr.io"},
		{"upper case kept", "Docker.IO\n", "Docker.IO"},
		{"one letter", "a\n", "a"},
		{"localhost", "localhost:5000\n", "localhost:5000"},
		{"five-digit port", "docker.io:99999\n", "docker.io:99999"},
		{"line over 64 KiB", strings.Repeat("a", 70000) + "\n", strings.Repeat("a", 70000)},
	} {
		got, err := Parse([]byte(c.text))
		if err != nil || strings.Join(got, " ") != c.want {
			t.Errorf("%s: %.60q, %v; want %.60q", c.name, got, err, c.want)
		}
	}
}

// A list that names no registry allows none, so it is empty, never nil
// (which callers read as "use the defaults").
func TestParseNoneIsEmpty(t *testing.T) {
	for _, text := range []string{"", "\n", "# only a comment\n\n"} {
		got, err := Parse([]byte(text))
		if got == nil || len(got) != 0 || err != nil {
			t.Errorf("%q: %#v, %v; want an empty list", text, got, err)
		}
	}
}

func TestParseRefuses(t *testing.T) {
	for _, c := range []struct{ name, text, want string }{
		{"space inside", "docker. io\n", "line 1 is not host[:port]"},
		{"leading hyphen", "-docker.io\n", "line 1 is not host[:port]"},
		{"leading dot", ".docker.io\n", "line 1 is not host[:port]"},
		{"trailing dot", "docker.io.\n", "line 1 is not host[:port]"},
		{"trailing hyphen", "docker.io-\n", "line 1 is not host[:port]"},
		{"six-digit port", "docker.io:123456\n", "line 1 is not host[:port]"},
		{"empty port", "docker.io:\n", "line 1 is not host[:port]"},
		{"URL", "ghcr.io\nhttps://evil/\n", "line 2 is not host[:port]"},
		{"path", "docker.io/library\n", "line 1 is not host[:port]"},
		{"bracketed IPv6", "[::1]:5000\n", "line 1 is not host[:port]"},
		{"underscore", "docker_io\n", "line 1 is not host[:port]"},
		{"not ASCII", "ghcr.io\ncafé.example\n", "line 2 is not host[:port]"},
	} {
		got, err := Parse([]byte(c.text))
		if err == nil || err.Error() != c.want+"; fix or remove it" {
			t.Errorf("%s: %q, %v; want the error %q", c.name, got, err, c.want)
		}
	}
}

// The file may be one the owner named by mistake, read as root, so an error
// never quotes it.
func TestParseErrorOmitsTheLine(t *testing.T) {
	_, err := Parse([]byte("registry.example.com\nsecret stuff\n"))
	if err == nil || strings.Contains(err.Error(), "secret") {
		t.Errorf("err %v, want a refusal that leaves the line out", err)
	}
}
