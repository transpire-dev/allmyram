// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestForwardUsage(t *testing.T) {
	const id = "r-0123456789abcdef"
	for name, tc := range map[string]struct {
		args []string
		want string
	}{
		"no operands":       {[]string{"--runner", "smaug"}, "usage: allmyram forward"},
		"no port":           {[]string{"--runner", "smaug", id}, "usage: allmyram forward"},
		"too many operands": {[]string{"--runner", "smaug", id, "8000", "9000"}, "usage: allmyram forward"},
		"no runner":         {[]string{id, "8000"}, "--runner is required"},
		"port not a number": {[]string{"--runner", "smaug", id, "http"}, `"http" is not a port number`},
		"port zero":         {[]string{"--runner", "smaug", id, "0"}, `"0" is not a port number`},
		"port too high":     {[]string{"--runner", "smaug", id, "65536"}, `"65536" is not a port number`},
		"local too high":    {[]string{"--runner", "smaug", "--local", "65536", id, "8000"}, "--local 65536 is not a port number"},
		"local negative":    {[]string{"--runner", "smaug", "--local", "-1", id, "8000"}, "--local -1 is not a port number"},
		"unknown flag":      {[]string{"--idle", "5m", id, "8000"}, "-idle"},
	} {
		code, out, errs := runCmd(t, append([]string{"forward"}, tc.args...)...)
		if code != 2 || out != "" || !strings.Contains(errs, tc.want) {
			t.Errorf("%s: code=%d stdout=%q stderr=%q, want 2 and %q", name, code, out, errs, tc.want)
		}
	}
}

func TestForwardHelp(t *testing.T) {
	code, _, errs := runCmd(t, "forward", "-h")
	if code != 0 {
		t.Errorf("-h exit %d", code)
	}
	for _, want := range []string{"usage: allmyram forward [flags] RUN PORT", "Use to open", "-config", "-runner", "-local PORT", "0.0.0.0", "122"} {
		if !strings.Contains(errs, want) {
			t.Errorf("-h: %q lacks %q", errs, want)
		}
	}
	if _, _, errs := runCmd(t); !strings.Contains(errs, "\n  forward  ") {
		t.Errorf("the command list %q lacks forward", errs)
	}
}

func TestForwardReportsMissingConfig(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "allmyram")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(dir, "client.json")
	code, out, errs := runCmd(t, "forward", "--config", missing, "--runner", "smaug", "r-0123456789abcdef", "8000")
	if code != 1 || out != "" || !strings.HasPrefix(errs, "allmyram forward: ") || !strings.Contains(errs, missing) {
		t.Errorf("code=%d stdout=%q stderr=%q, want 1 naming the config", code, out, errs)
	}
}
