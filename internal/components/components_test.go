// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package components

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"strings"
	"testing"

	"allmyram.org/deploy"
)

func TestEmbeddedFileParses(t *testing.T) {
	f, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"containerd", "runc", "cni-plugins", "gvisor"} {
		c, ok := f.Components[name]
		if !ok {
			t.Fatalf("component %q missing", name)
		}
		if c.Version == "" {
			t.Errorf("%s has no version", name)
		}
		for _, arch := range []string{"amd64", "arm64"} {
			if _, ok := c.Artifacts[arch]; !ok {
				t.Errorf("%s has no %s artifact", name, arch)
			}
		}
	}
	if _, ok := f.Images["mac"]; !ok {
		t.Error("image mac missing")
	}
}

func TestGVisorPinMatchesExperiments(t *testing.T) {
	f, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	g := f.Components["gvisor"]
	if g.Version != "release-20261116.0" {
		t.Errorf("gvisor version = %q", g.Version)
	}
	const want = "sha512:4f95f25e09e856dd868e05a1ea5ee394bbe0ad0843ece141d161ac592385ee61eb654575c3b71fc6eab974eaa51028ed1a736f4821b4d462c3470b1e6616d5f3"
	if got := g.Artifacts["arm64"].Checksum; got != want {
		t.Errorf("gvisor arm64 checksum = %q, want %q", got, want)
	}
	const wantURL = "https://storage.googleapis.com/gvisor/releases/release/20261116.0/aarch64/gvisor.tar.zstd"
	if got := g.Artifacts["arm64"].URL; got != wantURL {
		t.Errorf("gvisor arm64 url = %q, want %q", got, wantURL)
	}
}

func TestMacImagePins(t *testing.T) {
	f, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	m := f.Images["mac"]
	if m.Arch != "arm64" || m.Revision != 3 || m.GardenLinuxTag != "2150.15.0" ||
		m.GardenLinuxCommit != "fb5e4ef57273e647d3b9ae358aba80d97dc52150" {
		t.Errorf("mac image = %+v", m)
	}
	if len(m.Components) != 4 {
		t.Errorf("mac components = %v, want all four", m.Components)
	}
}

const goodFile = `
[components.tool]
version = "1.0"
[components.tool.artifacts.amd64]
url = "https://example.invalid/tool-amd64"
checksum = "sha256:` + "0000000000000000000000000000000000000000000000000000000000000000" + `"
[components.tool.artifacts.arm64]
url = "https://example.invalid/tool-arm64"
checksum = "sha256:` + "1111111111111111111111111111111111111111111111111111111111111111" + `"
`

func TestParseAccepts(t *testing.T) {
	f, err := Parse([]byte(goodFile + `
[images.img]
arch = "arm64"
revision = 1
garden_linux_tag = "t"
garden_linux_commit = "c"
builder = "b"
build_vm_url = "u"
build_vm_sha512 = "s"
components = ["tool"]
`))
	if err != nil {
		t.Fatal(err)
	}
	if f.Components["tool"].Artifacts["arm64"].URL != "https://example.invalid/tool-arm64" {
		t.Errorf("parsed %+v", f)
	}
}

func TestParseRefuses(t *testing.T) {
	sha := strings.Repeat("0", 64)
	tests := []struct {
		name, toml, want string
	}{
		{"missing arch", `
[components.tool]
version = "1"
[components.tool.artifacts.amd64]
url = "u"
checksum = "sha256:` + sha + `"
`, "arm64"},
		{"md5 checksum", strings.Replace(goodFile, "sha256:0000", "md5:0000", 1), "md5"},
		{"short hex", strings.Replace(goodFile, "sha256:0000", "sha256:00", 1), "hex"},
		{"non-hex digits", strings.Replace(goodFile, "sha256:0000", "sha256:zzzz", 1), "hex"},
		{"unknown component in image", goodFile + `
[images.img]
arch = "arm64"
components = ["nope"]
`, "nope"},
		{"image arch not in component", goodFile + `
[images.img]
arch = "riscv64"
components = ["tool"]
`, "riscv64"},
		{"unknown key", strings.Replace(goodFile, `version = "1.0"`, "version = \"1.0\"\nverson = \"x\"", 1), "verson"},
		{"no version", strings.Replace(goodFile, `version = "1.0"`, "", 1), "version"},
		{"no url", strings.Replace(goodFile, `url = "https://example.invalid/tool-amd64"`, "", 1), "url"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Parse([]byte(tt.toml))
			if err == nil {
				t.Fatal("Parse accepted it")
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error %q does not mention %q", err, tt.want)
			}
		})
	}
}

func TestIDIsStable(t *testing.T) {
	id := ID()
	if !regexp.MustCompile(`^[0-9a-f]{12}$`).MatchString(id) {
		t.Fatalf("ID() = %q", id)
	}
	sum := sha256.Sum256(deploy.Components)
	if want := hex.EncodeToString(sum[:])[:12]; id != want {
		t.Errorf("ID() = %q, want %q", id, want)
	}
}
