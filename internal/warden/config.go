// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package warden

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"
)

// ServerConfig is the warden's own configuration. Nothing in it ever comes
// from a request: the warden holds containerd's socket, so the runner may only
// name a run and describe a job. It builds on every platform: the Mac runner
// writes its VM's warden.json from one.
type ServerConfig struct {
	Socket        string `json:"socket"`         // where the runner connects
	CRISocket     string `json:"cri_socket"`     // containerd's CRI socket
	JobSlice      string `json:"job_slice"`      // systemd slice each job's own slice goes under, e.g. allmyram-jobs.slice
	StagingRoot   string `json:"staging_root"`   // the runner stages <StagingRoot>/<runID> here
	WorkspaceRoot string `json:"workspace_root"` // warden-owned; a running job's workspace lives here (in the runner's VM, a copy on the VM's own disk)
	LogRoot       string `json:"log_root"`       // CRI logs go to <LogRoot>/<runID>/
	AllowedUID    uint32 `json:"allowed_uid"`    // the only uid that may connect (the runner's)
	RunnerUID     int64  `json:"runner_uid"`     // the job's main container runs as this uid...
	RunnerGID     int64  `json:"runner_gid"`     // ...and gid, so its files belong to the runner
	// InRunnerVM says the warden runs inside a Mac runner's Lima VM. There
	// the only caller is Lima's guest agent, which runs as root and forwards
	// the socket the runner reaches on the Mac, where the socket is the Mac
	// user's alone. It is the only case in which AllowedUID may be 0. There
	// a run's workspace is copied from the share onto the VM's own disk and
	// removed at Stop (workspace_vm.go); on Linux it is renamed in and back.
	InRunnerVM bool `json:"in_runner_vm,omitempty"`
	// CreateTimeout bounds one Create, image pulls included. Zero means
	// DefaultCreateTimeout. Written as a Go duration string ("10m").
	CreateTimeout Duration `json:"create_timeout,omitempty"`
	// Registries lists the registries (host or host:port) images may come
	// from: the owner's policy, never a request's. Absent means
	// the default list (docker.io, ghcr.io, gcr.io, quay.io, registry.k8s.io,
	// us-docker.pkg.dev);
	// an empty list allows none.
	Registries []string `json:"registries,omitempty"`
	// GPU is the host's GPU as the install step checked it; nil means the
	// runner has none and refuses GPU jobs.
	GPU *GPUConfig `json:"gpu,omitempty"`
	// Probe is the probe program for the warden's own architecture, the
	// bytes the warden mounts in jobs' containers (see ProbeMount). It is
	// built into the warden, never read from the config; nil means this
	// build has none and runs report no figures for what a job left behind.
	Probe []byte `json:"-"`
	// Logger receives a line per request outcome; nil means slog.Default().
	Logger *slog.Logger `json:"-"`
	// Ready, if set, is called once, as soon as the socket accepts
	// connections (allmyram-warden tells systemd then).
	Ready func() `json:"-"`
}

// GPUConfig is the host's GPU as the install step checked it (beta).
type GPUConfig struct {
	// RuntimeHandler is the CRI handler that runs runsc with nvproxy, and
	// the driver pin when the host's driver is newer than gVisor knows.
	RuntimeHandler string `json:"runtime_handler"`
	// CDIDevice is the CDI name the GPU is attached by, e.g. "nvidia.com/gpu=all".
	CDIDevice string `json:"cdi_device"`
	// Driver is the NVIDIA driver version the setup was checked against,
	// e.g. "620.70.06". GPU jobs are refused while the host runs another.
	Driver string `json:"driver"`
}

// ParseConfig reads the warden's JSON config. Unknown fields are refused, and
// so is "registries": null: encoding/json reads null as absent, which would
// quietly give an owner who meant to restrict registries the default list.
func ParseConfig(b []byte) (ServerConfig, error) {
	var cfg ServerConfig
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return ServerConfig{}, err
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(b, &raw); err != nil {
		return ServerConfig{}, err
	}
	// Keys are compared as encoding/json matches them: case-insensitively.
	for k, v := range raw {
		if strings.EqualFold(k, "registries") && string(v) == "null" {
			return ServerConfig{}, errors.New(`warden: "registries" is null; omit it for the default list or use [] to allow none`)
		}
	}
	return cfg, nil
}

// Duration is a time.Duration written in JSON as a Go duration string.
type Duration time.Duration

// UnmarshalJSON reads a duration string such as "10m".
func (d *Duration) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return fmt.Errorf("duration: %w", err)
	}
	v, err := time.ParseDuration(s)
	if err != nil {
		return err
	}
	*d = Duration(v)
	return nil
}

// MarshalJSON writes the duration as a string.
func (d Duration) MarshalJSON() ([]byte, error) { return json.Marshal(time.Duration(d).String()) }

// DefaultCreateTimeout bounds a Create when the config sets no CreateTimeout.
const DefaultCreateTimeout = 10 * time.Minute
