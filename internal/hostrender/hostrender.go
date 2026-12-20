// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

// Package hostrender fills in the templates in deploy/linux and returns the
// files a runner host, a sink host or the Mac VM image gets. It writes
// nothing: the installer and the image build write the files, so the host and
// the VM run the same text.
package hostrender

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"text/template"

	"allmyram.org/deploy"
	"allmyram.org/internal/warden"
)

// ContainerdSocket is the CRI socket of allmyram's own containerd, which
// warden.json names.
const ContainerdSocket = "/run/allmyram/containerd/containerd.sock"

// SliceYieldDropIn makes a runner host's allmyram.slice, and so every job,
// yield the CPU and the disk to the host's own processes.
const SliceYieldDropIn = "/etc/systemd/system/allmyram.slice.d/50-yield-to-host.conf"

// DefaultDataDir is where job data lives unless an install names another
// place; it is also where allmyram keeps everything that is not job data.
const DefaultDataDir = "/var/lib/allmyram"

// The drop-ins that add a data directory other than DefaultDataDir to the
// warden's and the runner's units.
const (
	WardenDataDirDropIn = "/etc/systemd/system/allmyram-warden.service.d/50-data-dir.conf"
	RunnerDataDirDropIn = "/etc/systemd/system/allmyram-runner.service.d/50-data-dir.conf"
)

// ContainerdProxyDropIn makes a runner host's containerd pull images through
// the egress proxy; MacContainerdProxyDropIn does the same in the Mac VM
// image, beside the image's own units.
const (
	ContainerdProxyDropIn    = "/etc/systemd/system/allmyram-containerd.service.d/50-egress-proxy.conf"
	MacContainerdProxyDropIn = "usr/lib/systemd/system/allmyram-containerd.service.d/50-egress-proxy.conf"
)

// RunnerPATH is the runner unit's PATH: systemd's fixed PATH for system
// services (systemd.exec(5), $PATH), set in the unit so that allmyram-warden
// install checks git on the PATH the runner will have.
const RunnerPATH = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin"

// vmShare is where the Mac VM image's proxy finds the share: the directory the
// Mac runner shares into the VM.
const vmShare = "/var/lib/allmyram/share"

// File is one rendered file. Its owner is root; Group, when set, is the
// group that owns it. Path is absolute for a host and relative to the image's
// root for the Mac image.
type File struct {
	Path    string
	Mode    fs.FileMode
	Group   string
	Content []byte
}

// RunnerValues are what a runner host's files depend on.
type RunnerValues struct {
	BinDir    string // the unpacked components: /var/lib/allmyram/bin/<id>
	DataDir   string // where staging, workspaces, logs, pads and the overlay files live; "" for DefaultDataDir
	WardenGID int    // containerd's socket group
	RunnerUID int
	RunnerGID int
	Name      string
	// DataFreeFloorBytes is the free-space floor for runner.json; 0 leaves
	// the key out, so the runner's default applies.
	DataFreeFloorBytes int64
	Registries         []string // nil leaves warden.json's list out (the warden's default); empty allows none
}

// SinkValues are what a sink host's unit depends on.
type SinkValues struct {
	Name string
}

// ImageValues are what the Mac VM image's files depend on.
type ImageValues struct {
	BinDir     string // where the image keeps the components
	WardenGID  int
	Registries []string // not used by any file the image carries: the Mac runner writes the VM's warden.json
}

// Images holds the values each VM image in the components file is rendered
// with, by the image's name there. The Mac image keeps the components in
// /usr/libexec/allmyram/components, on its read-only /usr, and 880 is
// allmyram-warden's fixed gid in the image's sysusers.d.
var Images = map[string]ImageValues{
	"mac": {BinDir: "/usr/libexec/allmyram/components", WardenGID: 880},
}

// values is everything the templates read.
type values struct {
	BinDir         string
	DataDir        string // where job data lives
	FloorLine      string // runner.json's data_free_floor_bytes line, or ""
	WardenGID      int
	RunnerUID      int
	RunnerGID      int
	Share          string
	Name           string
	NameJSON       string // Name as a JSON string
	CRISocket      string
	RegistriesJSON string // the JSON list, or "" for none given
	RunnerPATH     string
	ProxyURL       string // the egress proxy containerd pulls through
}

// spec is one output file and the template it comes from.
type spec struct {
	path, template string
	mode           fs.FileMode
	group          string
}

func render(specs []spec, v values) ([]File, error) {
	var files []File
	for _, s := range specs {
		src, err := fs.ReadFile(deploy.Linux, "linux/"+s.template)
		if err != nil {
			return nil, fmt.Errorf("hostrender: %w", err)
		}
		t, err := template.New(s.template).Option("missingkey=error").Parse(string(src))
		if err != nil {
			return nil, fmt.Errorf("hostrender: %w", err)
		}
		var b bytes.Buffer
		if err := t.Execute(&b, v); err != nil {
			return nil, fmt.Errorf("hostrender: %s: %w", s.template, err)
		}
		files = append(files, File{Path: s.path, Mode: s.mode, Group: s.group, Content: b.Bytes()})
	}
	return files, nil
}

func jsonString(s string) (string, error) {
	b, err := json.Marshal(s)
	return string(b), err
}

// Runner returns the files of a runner host.
func Runner(v RunnerValues) ([]File, error) {
	in := values{
		BinDir: v.BinDir, WardenGID: v.WardenGID, RunnerUID: v.RunnerUID, RunnerGID: v.RunnerGID,
		Name: v.Name, CRISocket: ContainerdSocket, RunnerPATH: RunnerPATH,
		DataDir:  cmp.Or(v.DataDir, DefaultDataDir),
		ProxyURL: warden.ProxyURL,
	}
	if v.DataFreeFloorBytes > 0 {
		in.FloorLine = fmt.Sprintf("  \"data_free_floor_bytes\": %d,\n", v.DataFreeFloorBytes)
	}
	var err error
	if in.NameJSON, err = jsonString(v.Name); err != nil {
		return nil, fmt.Errorf("hostrender: %w", err)
	}
	if v.Registries != nil {
		b, err := json.Marshal(v.Registries)
		if err != nil {
			return nil, fmt.Errorf("hostrender: %w", err)
		}
		in.RegistriesJSON = string(b)
	}
	const units = "/etc/systemd/system/"
	specs := []spec{
		{"/etc/allmyram/containerd/config.toml", "containerd.toml", 0o644, ""},
		{"/etc/allmyram/containerd/runsc.toml", "allmyram-runsc-host.toml", 0o644, ""},
		{"/etc/allmyram/cni/05-allmyram-egress.conflist", "05-allmyram-egress.conflist", 0o644, ""},
		{"/etc/allmyram/egress.nft", "egress.nft", 0o644, ""},
		{"/etc/allmyram/warden.json", "warden.json", 0o644, ""},
		{"/etc/allmyram/runner.json", "runner.json", 0o640, "allmyram-runner"},
		{"/etc/polkit-1/rules.d/50-allmyram.rules", "50-allmyram.rules", 0o644, ""},
		{"/etc/tmpfiles.d/allmyram-cni.conf", "allmyram-cni.conf", 0o644, ""},
		{units + "allmyram.slice", "allmyram.slice", 0o644, ""},
		{SliceYieldDropIn, "allmyram-slice-yield.conf", 0o644, ""},
		{units + "allmyram-jobs.slice", "allmyram-jobs.slice", 0o644, ""},
		{units + "allmyram-containerd.service", "allmyram-containerd.service", 0o644, ""},
		{ContainerdProxyDropIn, "allmyram-containerd-egress-proxy.conf", 0o644, ""},
		{units + "allmyram-egress.service", "allmyram-egress.service", 0o644, ""},
		{units + "allmyram-warden.service", "allmyram-warden.service", 0o644, ""},
		{units + "allmyram-runner.service", "allmyram-runner.service", 0o644, ""},
	}
	// The units name /var/lib/allmyram; with the data directory elsewhere a
	// drop-in adds it, and a host that keeps the default has no drop-in.
	if in.DataDir != DefaultDataDir {
		specs = append(specs,
			spec{WardenDataDirDropIn, "allmyram-warden-data-dir.conf", 0o644, ""},
			spec{RunnerDataDirDropIn, "allmyram-runner-data-dir.conf", 0o644, ""})
	}
	return render(specs, in)
}

// Sink returns the files of a sink host: its unit, with the name it joined
// under.
func Sink(v SinkValues) ([]File, error) {
	return render([]spec{
		{"/etc/systemd/system/allmyram-sink.service", "allmyram-sink.service", 0o644, ""},
	}, values{Name: v.Name})
}

// MacImage returns the files the Mac VM image carries, with paths relative to
// the image's root. Its containerd pulls through the proxy in the VM, as a
// runner host's does. Any change to what it returns changes the image, which
// internal/vmimage pins.
func MacImage(v ImageValues) ([]File, error) {
	const units = "usr/lib/systemd/system/"
	return render([]spec{
		{"etc/allmyram/containerd/config.toml", "containerd.toml", 0o644, ""},
		{"etc/allmyram/containerd/runsc.toml", "allmyram-runsc.toml", 0o644, ""},
		{"etc/allmyram/cni/05-allmyram-egress.conflist", "05-allmyram-egress.conflist", 0o644, ""},
		{"etc/allmyram/egress.nft", "egress.nft", 0o644, ""},
		{"etc/polkit-1/rules.d/50-allmyram.rules", "50-allmyram.rules", 0o644, ""},
		{units + "allmyram.slice", "allmyram.slice", 0o644, ""},
		{units + "allmyram-jobs.slice", "allmyram-jobs.slice", 0o644, ""},
		{units + "allmyram-containerd.service", "allmyram-containerd.service", 0o644, ""},
		{MacContainerdProxyDropIn, "allmyram-containerd-egress-proxy.conf", 0o644, ""},
		{units + "allmyram-egress.service", "allmyram-egress.service", 0o644, ""},
		{units + "allmyram-warden.service", "allmyram-warden.service", 0o644, ""},
		{units + "allmyram-proxy.service", "allmyram-proxy.service", 0o644, ""},
	}, values{
		BinDir: v.BinDir, WardenGID: v.WardenGID, Share: vmShare, CRISocket: ContainerdSocket, DataDir: DefaultDataDir,
		ProxyURL: warden.ProxyURL,
	})
}

// Digest returns the sha256, in hex, of files in path order: each file's
// path, mode in octal, group and content, each followed by a NUL. A change to
// any of them, permissions alone included, changes it.
func Digest(files []File) string {
	sorted := slices.SortedFunc(slices.Values(files), func(a, b File) int { return strings.Compare(a.Path, b.Path) })
	h := sha256.New()
	for _, f := range sorted {
		fmt.Fprintf(h, "%s\x00%o\x00%s\x00", f.Path, f.Mode, f.Group)
		h.Write(f.Content)
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}
