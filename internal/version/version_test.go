// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package version

import (
	"runtime"
	"runtime/debug"
	"strings"
	"testing"
)

func TestFromBuildInfo(t *testing.T) {
	for _, tc := range []struct {
		name string
		info *debug.BuildInfo
		ok   bool
		want string
	}{
		{"tag", &debug.BuildInfo{Main: debug.Module{Version: "v0.1.0"}}, true, "v0.1.0"},
		{"pseudo", &debug.BuildInfo{Main: debug.Module{Version: "v0.0.0-20261204120000-abcdef123456"}}, true, "v0.0.0-20261204120000-abcdef123456"},
		{"dirty", &debug.BuildInfo{Main: debug.Module{Version: "v0.1.1-0.20261204120000-abcdef123456+dirty"}}, true, "v0.1.1-0.20261204120000-abcdef123456+dirty"},
		{"devel", &debug.BuildInfo{Main: debug.Module{Version: "(devel)"}}, true, "(devel)"},
		{"empty", &debug.BuildInfo{}, true, "(devel)"},
		{"no build info", nil, false, "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := fromBuildInfo(tc.info, tc.ok); got != tc.want {
				t.Errorf("fromBuildInfo = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestDescribeLines(t *testing.T) {
	info := &debug.BuildInfo{
		GoVersion: "go1.27.1",
		Main:      debug.Module{Version: "v0.1.0"},
		Settings: []debug.BuildSetting{
			{Key: "vcs.revision", Value: "abcdef1234567890"},
			{Key: "vcs.modified", Value: "true"},
		},
	}
	want := "allmyram v0.1.0\ncommit abcdef1234567890 (modified)\ngo1.27.1\n"
	if got := describe("allmyram", info, true); got != want {
		t.Errorf("describe = %q, want %q", got, want)
	}

	info.Settings = []debug.BuildSetting{{Key: "vcs.revision", Value: "abcdef1234567890"}, {Key: "vcs.modified", Value: "false"}}
	want = "allmyram v0.1.0\ncommit abcdef1234567890\ngo1.27.1\n"
	if got := describe("allmyram", info, true); got != want {
		t.Errorf("clean describe = %q, want %q", got, want)
	}

	info.Settings = nil
	want = "allmyram v0.1.0\ngo1.27.1\n"
	if got := describe("allmyram", info, true); got != want {
		t.Errorf("no-vcs describe = %q, want %q", got, want)
	}

	want = "allmyram unknown\n" + runtime.Version() + "\n"
	if got := describe("allmyram", nil, false); got != want {
		t.Errorf("no-build-info describe = %q, want %q", got, want)
	}
}

func TestDescribe(t *testing.T) {
	v := Version()
	if v == "" {
		t.Fatal("Version() is empty")
	}
	got := Describe("allmyram")
	if !strings.HasPrefix(got, "allmyram "+v+"\n") {
		t.Errorf("Describe = %q, want it to start with %q", got, "allmyram "+v)
	}
	if !strings.Contains(got, runtime.Version()) {
		t.Errorf("Describe = %q, want it to contain %q", got, runtime.Version())
	}
}
