// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"

	"allmyram.org/internal/components"
	"allmyram.org/internal/hostpayload"
)

// payloadPart says how one component's download becomes files of the host
// payload. members maps a path inside the upstream tgz to the payload path; a
// nil members means the download is itself the single file named `file`.
type payloadPart struct {
	component string
	members   map[string]string
	file      string
}

// payloadParts is everything the host payload holds. cni/loopback is included
// because CNI's loopback plugin may be needed to bring up a pod's lo, and a
// few KB is cheap insurance until the experiments settle whether it is.
var payloadParts = []payloadPart{
	{component: "containerd", members: map[string]string{
		"bin/containerd":              "containerd",
		"bin/containerd-shim-runc-v2": "containerd-shim-runc-v2",
	}},
	{component: "runc", file: "runc"},
	{component: "cni-plugins", members: map[string]string{
		"bridge":     "cni/bridge",
		"host-local": "cni/host-local",
		"loopback":   "cni/loopback",
	}},
}

func runPayload(args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("payload", flag.ContinueOnError)
	fs.SetOutput(stderr)
	arch := fs.String("arch", "", "amd64 or arm64")
	out := fs.String("out", "", "file to write the archive to")
	cache := fs.String("cache", "dist/cache", "directory for downloads")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *arch == "" || *out == "" || fs.NArg() != 0 {
		fmt.Fprintf(stderr, "components: payload needs --arch and --out\n\n%s", usage)
		return 2
	}
	f, err := components.Load()
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	files := map[string][]byte{}
	for _, part := range payloadParts {
		got, err := fetchPart(f, part, *arch, *cache)
		if err != nil {
			fmt.Fprintf(stderr, "components: %s: %v\n", part.component, err)
			return 1
		}
		for name, b := range got {
			files[name] = b
		}
	}
	if err := writeArchive(*out, files); err != nil {
		fmt.Fprintf(stderr, "components: %v\n", err)
		return 1
	}
	return 0
}

// writeArchive writes through a temp file so a failed build leaves no
// half-written archive for the next build to embed.
func writeArchive(out string, files map[string][]byte) error {
	if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(out), ".payload-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := hostpayload.Pack(tmp, files); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmp.Name(), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), out)
}

func fetchPart(f components.File, part payloadPart, arch, cache string) (map[string][]byte, error) {
	c, ok := f.Components[part.component]
	if !ok {
		return nil, fmt.Errorf("not in the components file")
	}
	a, ok := c.Artifacts[arch]
	if !ok {
		return nil, fmt.Errorf("no %s artifact", arch)
	}
	data, err := download(a, cache)
	if err != nil {
		return nil, err
	}
	if part.members == nil {
		return map[string][]byte{part.file: data}, nil
	}
	return extractTgz(data, part.members)
}

// download returns the artifact's bytes, from cache when a cached copy still
// matches the pin and from the network otherwise. Bytes that do not match the
// pin are an error and are not cached.
func download(a components.Artifact, cache string) ([]byte, error) {
	if err := os.MkdirAll(cache, 0o755); err != nil {
		return nil, err
	}
	p := filepath.Join(cache, path.Base(a.URL))
	if b, err := os.ReadFile(p); err == nil && verifyChecksum(b, a.Checksum) == nil {
		return b, nil
	}
	resp, err := http.Get(a.URL)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s: %s", a.URL, resp.Status)
	}
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("GET %s: %w", a.URL, err)
	}
	if err := verifyChecksum(b, a.Checksum); err != nil {
		return nil, fmt.Errorf("%s: %w", a.URL, err)
	}
	if err := os.WriteFile(p+".part", b, 0o644); err != nil {
		return nil, err
	}
	return b, os.Rename(p+".part", p)
}

// verifyChecksum checks data against "sha256:<hex>" or "sha512:<hex>".
func verifyChecksum(data []byte, checksum string) error {
	algo, want, _ := strings.Cut(checksum, ":")
	var got string
	switch algo {
	case "sha256":
		s := sha256.Sum256(data)
		got = hex.EncodeToString(s[:])
	case "sha512":
		s := sha512.Sum512(data)
		got = hex.EncodeToString(s[:])
	default:
		return fmt.Errorf("unsupported checksum %q", checksum)
	}
	if got != want {
		return fmt.Errorf("checksum mismatch: got %s:%s, pinned %s", algo, got, checksum)
	}
	return nil
}

// extractTgz returns the regular files of a tgz listed in members (archive
// path to result key). A leading "./" on archive paths does not matter. A
// listed member the archive lacks is an error.
func extractTgz(data []byte, members map[string]string) (map[string][]byte, error) {
	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	out := map[string][]byte{}
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		dest, want := members[path.Clean(h.Name)]
		if !want || h.Typeflag != tar.TypeReg {
			continue
		}
		if out[dest], err = io.ReadAll(tr); err != nil {
			return nil, err
		}
	}
	for src, dest := range members {
		if _, ok := out[dest]; !ok {
			return nil, fmt.Errorf("archive has no %s", src)
		}
	}
	return out, nil
}
