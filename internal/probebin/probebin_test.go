// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package probebin

import (
	"bytes"
	"debug/elf"
	"runtime"
	"runtime/debug"
	"testing"
)

// A probe built for another architecture would fail in every job, so a
// build that carries one must carry this architecture's, as a static Linux
// executable (jobs' images need no libc for it).
func stamped(rev, modified string) *debug.BuildInfo {
	bi := &debug.BuildInfo{}
	if rev != "" {
		bi.Settings = []debug.BuildSetting{{Key: "vcs.revision", Value: rev}, {Key: "vcs.modified", Value: modified}}
	}
	return bi
}

// A probe left in the tree by an earlier build must not be carried by a
// warden built from other source.
func TestSameBuild(t *testing.T) {
	for name, tc := range map[string]struct {
		warden, probe *debug.BuildInfo
		ok            bool
	}{
		"same commit":               {stamped("abc", "false"), stamped("abc", "false"), true},
		"older probe":               {stamped("abc", "false"), stamped("def", "false"), false},
		"clean probe, dirty warden": {stamped("abc", "true"), stamped("abc", "false"), false},
		"both dirty at one commit":  {stamped("abc", "true"), stamped("abc", "true"), true},
		"a warden with no stamp":    {stamped("", ""), stamped("abc", "false"), true},
		"a probe with no stamp":     {stamped("abc", "false"), stamped("", ""), false},
		"neither stamped (no VCS)":  {stamped("", ""), stamped("", ""), true},
	} {
		if err := sameBuild(tc.warden, tc.probe); (err == nil) != tc.ok {
			t.Errorf("%s: sameBuild = %v, want ok=%v", name, err, tc.ok)
		}
	}
}

func TestBinaryIsAStaticExecutableForThisArchitecture(t *testing.T) {
	b, err := Binary()
	if err != nil {
		t.Fatal(err)
	}
	if b == nil {
		t.Skip("built without a probe (just build-linux builds it first)")
	}
	f, err := elf.NewFile(bytes.NewReader(b))
	if err != nil {
		t.Fatalf("the embedded probe is not an ELF file: %v", err)
	}
	want := map[string]elf.Machine{"amd64": elf.EM_X86_64, "arm64": elf.EM_AARCH64}[runtime.GOARCH]
	if f.Machine != want {
		t.Errorf("probe is built for %v, want %v", f.Machine, want)
	}
	for _, p := range f.Progs {
		if p.Type == elf.PT_INTERP {
			t.Errorf("probe asks for a dynamic loader; it must be static")
		}
	}
}
