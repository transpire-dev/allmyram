// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package hostinstall

import (
	"os"
	"strings"
	"testing"

	"allmyram.org/internal/hostrender"
)

func TestSinkNameFromUnit(t *testing.T) {
	// The unit a hand-installed sink has: --name %H, from before the unit was
	// templated.
	handInstalled, err := os.ReadFile("testdata/hand-installed-sink.service")
	if err != nil {
		t.Fatal(err)
	}
	rendered, err := hostrender.Sink(hostrender.SinkValues{Name: "telemetry"})
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name     string
		unit     string
		hostname string
		want     string
		wantErr  string
	}{
		{"hand-installed unit names the hostname", string(handInstalled), "nas", "nas", ""},
		{"rendered unit names the sink", string(rendered[0].Content), "nas", "telemetry", ""},
		{"name with equals", "[Service]\nExecStart=/usr/local/bin/allmyram sink --name=vault --dir /d\n", "nas", "vault", ""},
		{"percent escape", "[Service]\nExecStart=/x sink --name a%%b\n", "nas", "a%b", ""},
		{"no ExecStart", "[Service]\nUser=allmyram-sink\n", "nas", "", "no ExecStart="},
		{"ExecStart without a name", "[Service]\nExecStart=/x sink --dir /d\n", "nas", "", "no --name"},
		{"another specifier", "[Service]\nExecStart=/x sink --name %m\n", "nas", "", "specifier"},
		{"dangling percent", "[Service]\nExecStart=/x sink --name abc%\n", "nas", "", "specifier"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := sinkNameFromUnit([]byte(tc.unit), tc.hostname)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("error = %v, want one containing %q", err, tc.wantErr)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("got %q, %v; want %q", got, err, tc.want)
			}
		})
	}
}
