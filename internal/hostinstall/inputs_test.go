// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package hostinstall

import (
	"bytes"
	"strings"
	"testing"
)

func TestParseInstallFlags(t *testing.T) {
	tests := []struct {
		name     string
		args     []string
		want     Inputs
		wantCode int
		wantOK   bool
		wantErr  string
	}{
		{"defaults", nil, Inputs{Role: RoleRunner}, 0, true, ""},
		{"gpu auto", []string{"--gpu", "auto"}, Inputs{Role: RoleRunner, GPU: "auto"}, 0, true, ""},
		{"all runner flags",
			[]string{"--join", "--name", "n", "--host-key", "/k", "--registries", "/r", "--gpu", "off", "--auto-update", "on"},
			Inputs{Role: RoleRunner, Join: true, Name: "n", HostKey: "/k", Registries: "/r", GPU: "off", AutoUpdate: "on"}, 0, true, ""},
		{"sink", []string{"--role", "sink", "--name", "s"}, Inputs{Role: RoleSink, RoleGiven: true, Name: "s"}, 0, true, ""},
		{"auto-update off", []string{"--auto-update", "off"}, Inputs{Role: RoleRunner, AutoUpdate: "off"}, 0, true, ""},
		{"data dir", []string{"--data-dir", "/tank/allmyram"}, Inputs{Role: RoleRunner, DataDir: "/tank/allmyram"}, 0, true, ""},
		{"floor", []string{"--data-free-floor-bytes", "5368709120"}, Inputs{Role: RoleRunner, DataFreeFloorBytes: 5368709120, DataFreeFloorGiven: true}, 0, true, ""},
		{"floor reset", []string{"--data-free-floor-bytes=0"}, Inputs{Role: RoleRunner, DataFreeFloorGiven: true}, 0, true, ""},
		{"negative floor", []string{"--data-free-floor-bytes", "-1"}, Inputs{}, 2, false, "--data-free-floor-bytes"},
		{"floor not a number", []string{"--data-free-floor-bytes", "40G"}, Inputs{}, 2, false, "--data-free-floor-bytes"},
		{"empty floor", []string{"--data-free-floor-bytes="}, Inputs{}, 2, false, "--data-free-floor-bytes"},
		{"floor past int64", []string{"--data-free-floor-bytes", "9223372036854775808"}, Inputs{}, 2, false, "--data-free-floor-bytes"},
		{"empty data dir", []string{"--data-dir="}, Inputs{}, 2, false, "--data-dir"},
		{"no tailnet peer flag", []string{"--tailnet-peer", "100.1.1.1"}, Inputs{}, 2, false, "-tailnet-peer"},
		{"bad role", []string{"--role", "bogus"}, Inputs{}, 2, false, "--role"},
		{"bad gpu", []string{"--gpu", "bogus"}, Inputs{}, 2, false, "--gpu"},
		{"empty gpu", []string{"--gpu="}, Inputs{}, 2, false, "--gpu"},
		{"empty auto-update", []string{"--auto-update="}, Inputs{}, 2, false, "--auto-update"},
		{"bad auto-update", []string{"--auto-update", "maybe"}, Inputs{}, 2, false, "--auto-update"},
		{"stray operand", []string{"extra"}, Inputs{}, 2, false, "unexpected arguments"},
		{"help", []string{"-h"}, Inputs{}, 0, false, "--join"},
		{"unknown flag", []string{"--bogus", "/x"}, Inputs{}, 2, false, "-bogus"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var stderr bytes.Buffer
			got, code, ok := ParseInstallFlags(tc.args, &stderr)
			if code != tc.wantCode || ok != tc.wantOK {
				t.Fatalf("code=%d ok=%v, want code=%d ok=%v; stderr: %s", code, ok, tc.wantCode, tc.wantOK, stderr.String())
			}
			if ok && got != tc.want {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
			if !strings.Contains(stderr.String(), tc.wantErr) {
				t.Fatalf("stderr %q lacks %q", stderr.String(), tc.wantErr)
			}
		})
	}
}

func TestSinkRefusesRunnerFlags(t *testing.T) {
	for _, flagArgs := range [][]string{
		{"--host-key", "/k"},
		{"--registries", "/r"},
		{"--gpu", "off"},
		{"--data-dir", "/tank/allmyram"},
		{"--data-free-floor-bytes", "1000"},
	} {
		var stderr bytes.Buffer
		_, code, ok := ParseInstallFlags(append([]string{"--role", "sink"}, flagArgs...), &stderr)
		if code != 2 || ok {
			t.Fatalf("%v: code=%d ok=%v, want 2/false", flagArgs, code, ok)
		}
		if !strings.Contains(stderr.String(), flagArgs[0]) {
			t.Fatalf("%v: stderr %q does not name the flag", flagArgs, stderr.String())
		}
	}
}
