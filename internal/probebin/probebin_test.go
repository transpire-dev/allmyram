// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package probebin

import (
	"bytes"
	"debug/elf"
	"runtime"
	"testing"
)

// A probe built for another architecture would fail in every job, so a
// build that carries one must carry this architecture's, as a static Linux
// executable (jobs' images need no libc for it).
func TestBinaryIsAStaticExecutableForThisArchitecture(t *testing.T) {
	b := Binary()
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
