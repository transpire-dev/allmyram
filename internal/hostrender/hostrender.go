// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

// Package hostrender fills in the templates in deploy/linux and returns the
// files a runner host, a sink host or the Mac VM image gets. It writes
// nothing: the installer and the image build write the files, so the host and
// the VM run the same text.
package hostrender

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"text/template"

	"allmyram.org/deploy"
)

// ContainerdSocket is the CRI socket of allmyram's own containerd, which
// warden.json names.
const ContainerdSocket = "/run/allmyram/containerd/containerd.sock"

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
	BinDir     string // the unpacked components: /var/lib/allmyram/bin/<id>
	WardenGID  int    // containerd's socket group
	RunnerUID  int
	RunnerGID  int
	Name       string
	Registries []string // nil leaves warden.json's list out (the warden's default); empty allows none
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

// values is everything the templates read.
type values struct {
	BinDir         string
	WardenGID      int
	RunnerUID      int
	RunnerGID      int
	Share          string
	Name           string
	NameJSON       string // Name as a JSON string
	CRISocket      string
	RegistriesJSON string // the JSON list, or "" for none given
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
		Name: v.Name, CRISocket: ContainerdSocket,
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
	return render([]spec{
		{"/etc/allmyram/containerd/config.toml", "containerd.toml", 0o644, ""},
		{"/etc/allmyram/containerd/runsc.toml", "allmyram-runsc.toml", 0o644, ""},
		{"/etc/allmyram/cni/05-allmyram-egress.conflist", "05-allmyram-egress.conflist", 0o644, ""},
		{"/etc/allmyram/egress.nft", "egress.nft", 0o644, ""},
		{"/etc/allmyram/warden.json", "warden.json", 0o644, ""},
		{"/etc/allmyram/runner.json", "runner.json", 0o640, "allmyram-runner"},
		{units + "allmyram.slice", "allmyram.slice", 0o644, ""},
		{units + "allmyram-containerd.service", "allmyram-containerd.service", 0o644, ""},
		{units + "allmyram-egress.service", "allmyram-egress.service", 0o644, ""},
		{units + "allmyram-warden.service", "allmyram-warden.service", 0o644, ""},
		{units + "allmyram-runner.service", "allmyram-runner.service", 0o644, ""},
	}, in)
}

// Sink returns the files of a sink host: its unit, with the name it joined
// under.
func Sink(v SinkValues) ([]File, error) {
	return render([]spec{
		{"/etc/systemd/system/allmyram-sink.service", "allmyram-sink.service", 0o644, ""},
	}, values{Name: v.Name})
}

// MacImage returns the files the Mac VM image carries, with paths relative to
// the image's root.
func MacImage(v ImageValues) ([]File, error) {
	const units = "usr/lib/systemd/system/"
	return render([]spec{
		{"etc/allmyram/containerd/config.toml", "containerd.toml", 0o644, ""},
		{"etc/allmyram/containerd/runsc.toml", "allmyram-runsc.toml", 0o644, ""},
		{"etc/allmyram/cni/05-allmyram-egress.conflist", "05-allmyram-egress.conflist", 0o644, ""},
		{"etc/allmyram/egress.nft", "egress.nft", 0o644, ""},
		{units + "allmyram.slice", "allmyram.slice", 0o644, ""},
		{units + "allmyram-containerd.service", "allmyram-containerd.service", 0o644, ""},
		{units + "allmyram-egress.service", "allmyram-egress.service", 0o644, ""},
		{units + "allmyram-warden.service", "allmyram-warden.service", 0o644, ""},
		{units + "allmyram-proxy.service", "allmyram-proxy.service", 0o644, ""},
	}, values{BinDir: v.BinDir, WardenGID: v.WardenGID, Share: vmShare, CRISocket: ContainerdSocket})
}
