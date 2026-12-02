// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

// Package components reads deploy/components.toml, the one file that pins
// every third-party binary allmyram installs and the Mac VM image's base.
package components

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/BurntSushi/toml"

	"allmyram.org/deploy"
)

// File is the parsed components file.
type File struct {
	Components map[string]Component `toml:"components"`
	Images     map[string]Image     `toml:"images"`
}

// Component is one third-party release. Artifacts is keyed by Go arch
// (amd64, arm64).
type Component struct {
	Version   string              `toml:"version"`
	Artifacts map[string]Artifact `toml:"artifacts"`
}

// Artifact is one downloadable file. Checksum is "sha256:<hex>" or
// "sha512:<hex>".
type Artifact struct {
	URL      string `toml:"url"`
	Checksum string `toml:"checksum"`
}

// Image pins a VM image's build inputs.
type Image struct {
	Arch              string   `toml:"arch"`
	Revision          int      `toml:"revision"`
	GardenLinuxTag    string   `toml:"garden_linux_tag"`
	GardenLinuxCommit string   `toml:"garden_linux_commit"`
	Builder           string   `toml:"builder"`
	BuildVMURL        string   `toml:"build_vm_url"`
	BuildVMSHA512     string   `toml:"build_vm_sha512"`
	Components        []string `toml:"components"`
}

// requiredArchs are the architectures every component must carry, so a host
// of either kind can install it.
var requiredArchs = []string{"amd64", "arm64"}

// checksumDigits maps a checksum algorithm to its hex length.
var checksumDigits = map[string]int{"sha256": 64, "sha512": 128}

var hexRE = regexp.MustCompile(`^[0-9a-f]+$`)

// Load parses the embedded components file.
func Load() (File, error) {
	return Parse(deploy.Components)
}

// ID names this components file: the first 12 hex digits of its sha256. The
// unpacked binaries live in a directory of this name, so a changed pin is
// never mixed with files from the old one.
func ID() string {
	sum := sha256.Sum256(deploy.Components)
	return hex.EncodeToString(sum[:])[:12]
}

// Parse decodes and validates a components file. It refuses unknown keys so a
// misspelled field cannot silently drop a pin.
func Parse(b []byte) (File, error) {
	var f File
	md, err := toml.Decode(string(b), &f)
	if err != nil {
		return File{}, fmt.Errorf("components: %w", err)
	}
	if un := md.Undecoded(); len(un) > 0 {
		keys := make([]string, len(un))
		for i, k := range un {
			keys[i] = k.String()
		}
		return File{}, fmt.Errorf("components: unknown keys: %s", strings.Join(keys, ", "))
	}
	if err := f.validate(); err != nil {
		return File{}, err
	}
	return f, nil
}

func (f File) validate() error {
	for _, name := range sortedKeys(f.Components) {
		c := f.Components[name]
		if c.Version == "" {
			return fmt.Errorf("components: %s has no version", name)
		}
		for _, arch := range requiredArchs {
			if _, ok := c.Artifacts[arch]; !ok {
				return fmt.Errorf("components: %s has no %s artifact", name, arch)
			}
		}
		for _, arch := range sortedKeys(c.Artifacts) {
			a := c.Artifacts[arch]
			if a.URL == "" {
				return fmt.Errorf("components: %s %s has no url", name, arch)
			}
			if err := checkChecksum(a.Checksum); err != nil {
				return fmt.Errorf("components: %s %s: %w", name, arch, err)
			}
		}
	}
	for _, name := range sortedKeys(f.Images) {
		img := f.Images[name]
		for _, cn := range img.Components {
			c, ok := f.Components[cn]
			if !ok {
				return fmt.Errorf("components: image %s names unknown component %q", name, cn)
			}
			if _, ok := c.Artifacts[img.Arch]; !ok {
				return fmt.Errorf("components: image %s is %s but component %s has no %s artifact", name, img.Arch, cn, img.Arch)
			}
		}
	}
	return nil
}

func checkChecksum(s string) error {
	algo, digest, ok := strings.Cut(s, ":")
	if !ok {
		return fmt.Errorf("checksum %q is not <algorithm>:<hex>", s)
	}
	n, ok := checksumDigits[algo]
	if !ok {
		return fmt.Errorf("checksum algorithm %q is not sha256 or sha512", algo)
	}
	if len(digest) != n || !hexRE.MatchString(digest) {
		return fmt.Errorf("%s checksum must be %d lowercase hex digits", algo, n)
	}
	return nil
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
