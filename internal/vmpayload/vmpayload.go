// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

// Package vmpayload assembles the directory the Mac runner hands its Lima VM
// through the share (limavm.Config.BinDir): the linux/arm64 allmyram and
// allmyram-warden that `just build-darwin` embeds in the binary, the VM's
// warden.json and a SHA256SUMS of the three. The VM image's
// allmyram-binaries.service copies them onto the VM's disk at every boot and
// checks them against SHA256SUMS before the warden and the proxy start
// (docs/reference/mac-vm-image.md). Everything else the VM runs is in its image
// (internal/vmimage).
package vmpayload

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"allmyram.org/deploy"
	"allmyram.org/internal/hostrender"
	"allmyram.org/internal/warden"
)

// payloadFiles is the embedded payload, a variable so tests can use a small
// stand-in.
var payloadFiles = mustSub(deploy.Payload, "payload/linux-arm64")

func mustSub(fsys fs.FS, dir string) fs.FS {
	sub, err := fs.Sub(fsys, dir)
	if err != nil {
		panic(err)
	}
	return sub
}

// binaries are the linux/arm64 builds the payload carries, each as <name>.gz.
var binaries = []string{"allmyram", "allmyram-warden"}

const (
	wardenConfigFile = "warden.json"
	sumsFile         = "SHA256SUMS"
)

var errNoPayload = errors.New("this allmyram was built without the Mac runner's VM payload; build it with just build-darwin")

// Fetch opens url's contents.
type Fetch func(ctx context.Context, url string) (io.ReadCloser, error)

// WardenConfig is the VM's warden config, with the owner's registries: nil for the warden's defaults, an
// empty list to allow none. The ids are the image's fixed ones
// (deploy/vmimage's sysusers): jobs run as allmyram-job, 882. The warden's
// only caller is Lima's guest agent, which is root (#18). The image runs
// allmyram's own containerd, as a Linux runner does.
func WardenConfig(registries []string) warden.ServerConfig {
	const (
		lib    = "/var/lib/allmyram"
		share  = lib + "/share"
		cgroup = "/sys/fs/cgroup/allmyram.slice/allmyram-warden.service"
		jobID  = 882
	)
	return warden.ServerConfig{
		Socket:        "/run/allmyram-warden/warden.sock",
		CRISocket:     hostrender.ContainerdSocket,
		CgroupRoot:    cgroup + "/jobs",
		SelfCgroup:    cgroup + "/warden",
		StagingRoot:   share + "/staging",
		WorkspaceRoot: lib + "/warden/workspaces",
		LogRoot:       share + "/logs",
		AllowedUID:    0,
		RunnerUID:     jobID,
		RunnerGID:     jobID,
		InRunnerVM:    true,
		Registries:    registries,
	}
}

// Assemble makes dir hold exactly the two linux/arm64 binaries (mode 0755),
// warden.json with w (0644) and their SHA256SUMS (0644). It builds the new
// contents in a temporary sibling of dir and renames it into place, so dir
// never holds a mix of old and new.
func Assemble(ctx context.Context, dir string, w warden.ServerConfig) error {
	for _, name := range binaries {
		if _, err := fs.Stat(payloadFiles, name+".gz"); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return errNoPayload
			}
			return fmt.Errorf("vmpayload: %w", err)
		}
	}
	parent, base := filepath.Split(filepath.Clean(dir))
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return fmt.Errorf("vmpayload: %w", err)
	}
	// Remove what an Assemble interrupted between its renames left behind:
	// .<base>.tmp-X and .<base>.tmp-X.old. They are matched by name, as a
	// glob would read any *, ? or [ in parent as a pattern.
	tmpPrefix := "." + base + ".tmp-"
	entries, err := os.ReadDir(parent)
	if err != nil {
		return fmt.Errorf("vmpayload: %w", err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), tmpPrefix) {
			if err := os.RemoveAll(filepath.Join(parent, e.Name())); err != nil {
				return fmt.Errorf("vmpayload: %w", err)
			}
		}
	}
	tmp, err := os.MkdirTemp(parent, tmpPrefix+"*")
	if err != nil {
		return fmt.Errorf("vmpayload: %w", err)
	}
	defer os.RemoveAll(tmp)

	for _, name := range binaries {
		if err := gunzip(name+".gz", filepath.Join(tmp, name)); err != nil {
			return fmt.Errorf("vmpayload: assemble %s: %w", dir, err)
		}
	}
	if err := AddWardenConfig(tmp, w); err != nil {
		return err
	}
	// A directory can't be renamed over another, so the old one steps aside.
	old := tmp + ".old"
	if err := os.Rename(dir, old); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("vmpayload: %w", err)
	}
	if err := os.Rename(tmp, dir); err != nil {
		return fmt.Errorf("vmpayload: %w", err)
	}
	if err := os.RemoveAll(old); err != nil {
		return fmt.Errorf("vmpayload: %w", err)
	}
	return nil
}

// AddWardenConfig writes warden.json with w into dir, which already holds
// allmyram and allmyram-warden, and then a SHA256SUMS of the three in
// sha256sum's format, the one the image's copy-binaries reads.
func AddWardenConfig(dir string, w warden.ServerConfig) error {
	config, err := marshalWardenConfig(w)
	if err != nil {
		return fmt.Errorf("vmpayload: %w", err)
	}
	if err := writeFile(filepath.Join(dir, wardenConfigFile), bytes.NewReader(config), 0o644); err != nil {
		return fmt.Errorf("vmpayload: %w", err)
	}
	var sums bytes.Buffer
	for _, name := range append(binaries, wardenConfigFile) {
		sum, err := sha256File(filepath.Join(dir, name))
		if err != nil {
			return fmt.Errorf("vmpayload: %w", err)
		}
		fmt.Fprintf(&sums, "%s  %s\n", sum, name)
	}
	if err := writeFile(filepath.Join(dir, sumsFile), &sums, 0o644); err != nil {
		return fmt.Errorf("vmpayload: %w", err)
	}
	return nil
}

// marshalWardenConfig writes w as JSON. ServerConfig leaves Registries out
// when it is empty, which the warden reads as its default list, so an empty
// list that is not nil, the owner allowing no registry, is written as [].
func marshalWardenConfig(w warden.ServerConfig) ([]byte, error) {
	b, err := json.Marshal(w)
	if err != nil {
		return nil, err
	}
	if w.Registries != nil && len(w.Registries) == 0 {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(b, &fields); err != nil {
			return nil, err
		}
		fields["registries"] = json.RawMessage("[]")
		if b, err = json.Marshal(fields); err != nil {
			return nil, err
		}
	}
	var out bytes.Buffer
	if err := json.Indent(&out, b, "", "  "); err != nil {
		return nil, err
	}
	out.WriteByte('\n')
	return out.Bytes(), nil
}

func sha256File(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func gunzip(name, target string) error {
	f, err := payloadFiles.Open(name)
	if err != nil {
		return err
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	if err := writeFile(target, zr, 0o755); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return zr.Close()
}

// writeFile creates path with mode (exactly, whatever the umask) and r's contents.
func writeFile(path string, r io.Reader, mode fs.FileMode) error {
	out, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, r); err != nil {
		out.Close()
		return err
	}
	if err := out.Chmod(mode); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}
