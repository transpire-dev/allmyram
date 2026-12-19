// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

//go:build linux

package main

import (
	"bytes"
	"strings"
	"testing"

	"allmyram.org/internal/version"
)

func TestRunVersion(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run([]string{"--version"}, strings.NewReader(""), &stdout, &stderr)
	if want := version.Describe("allmyram-warden"); code != 0 || stdout.String() != want || stderr.Len() != 0 {
		t.Errorf("--version = %d, stdout %q, stderr %q; want 0, %q, empty", code, stdout.String(), stderr.String(), want)
	}
	for _, args := range [][]string{{"--version", "extra"}, {"version"}} {
		stdout.Reset()
		stderr.Reset()
		code = run(args, strings.NewReader(""), &stdout, &stderr)
		if code != 2 || stdout.Len() != 0 || !strings.Contains(stderr.String(), "usage") {
			t.Errorf("%v = %d, stdout %q, stderr %q; want 2 with usage", args, code, stdout.String(), stderr.String())
		}
	}
}
