// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package version

import (
	"errors"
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

func TestSummary(t *testing.T) {
	info := &debug.BuildInfo{
		GoVersion: "go1.27.1",
		Main:      debug.Module{Version: "v0.1.0"},
		Settings:  []debug.BuildSetting{{Key: "vcs.revision", Value: "abcdef1234567890"}, {Key: "vcs.modified", Value: "true"}},
	}
	if got, want := summary(info, true), "v0.1.0 (commit abcdef1234567890 (modified), go1.27.1)"; got != want {
		t.Errorf("summary = %q, want %q", got, want)
	}
	info.Settings = nil
	if got, want := summary(info, true), "v0.1.0 (go1.27.1)"; got != want {
		t.Errorf("summary with no commit = %q, want %q", got, want)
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

func TestCantRead(t *testing.T) {
	cause := errors.New(`json: unknown field "pads"`)
	err := CantRead("the request", cause)
	want := "allmyram " + Version() + ` can't read the request: json: unknown field "pads"`
	if err.Error() != want {
		t.Errorf("CantRead = %q, want %q", err.Error(), want)
	}
	if !errors.Is(err, cause) {
		t.Errorf("CantRead does not wrap its cause")
	}
}

func TestAddLocal(t *testing.T) {
	got := AddLocal(`smaug: allmyram v0.1.0 can't read the request: json: unknown field "pads"`)
	suffix := "; this laptop runs allmyram " + Version() + ", so upgrade whichever is older"
	if !strings.HasSuffix(got, suffix) {
		t.Errorf("AddLocal = %q, want it to end with %q", got, suffix)
	}
}

func TestAddLocalWithoutMarker(t *testing.T) {
	const msg = "smaug: run r_123 not found"
	if got := AddLocal(msg); got != msg {
		t.Errorf("AddLocal(%q) = %q, want it unchanged", msg, got)
	}
}

func TestLine(t *testing.T) {
	info := &debug.BuildInfo{Main: debug.Module{Version: "v0.1.0"}}
	if got, want := line("allmyram", info, true), "allmyram v0.1.0"; got != want {
		t.Errorf("line = %q, want %q", got, want)
	}
	if got, want := line("allmyram-warden", nil, false), "allmyram-warden unknown"; got != want {
		t.Errorf("no-build-info line = %q, want %q", got, want)
	}
	if got, want := Line("allmyram"), "allmyram "+Version(); got != want {
		t.Errorf("Line = %q, want %q", got, want)
	}
}
