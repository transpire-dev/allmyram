// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

// Package hostinstall holds what the Linux installer records about a host and
// the flags it takes.
package hostinstall

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"

	"github.com/google/renameio/v2"
)

// RecordPath is where install writes the record on a host.
const RecordPath = "/etc/allmyram/install.json"

// Role is what a host does for the owner.
type Role string

const (
	RoleRunner Role = "runner"
	RoleSink   Role = "sink"
)

// Record is what install was given, kept so a rerun without flags keeps it.
// A host can be a runner, a sink or both.
type Record struct {
	Runner *RunnerRecord `json:"runner,omitempty"`
	Sink   *SinkRecord   `json:"sink,omitempty"`
	// DataDir is where the runner keeps job data, when that is not
	// /var/lib/allmyram. It outlives the runner's entry: an uninstall that
	// keeps data keeps it, so a later purge still finds what to remove.
	DataDir    string `json:"data_dir,omitempty"`
	AutoUpdate bool   `json:"auto_update"`
}

// RunnerRecord is the runner's stored settings. Its registry allowlist stays
// in /etc/allmyram/registries.
type RunnerRecord struct {
	Name string `json:"name"`
	GPU  string `json:"gpu"`
	// DataFreeFloorBytes is the free-space floor install wrote into the
	// runner's config; 0 leaves the runner's default.
	DataFreeFloorBytes int64 `json:"data_free_floor_bytes,omitempty"`
}

// SinkRecord is the sink's stored settings. OwnerKey is an authorized_keys line.
type SinkRecord struct {
	Name     string `json:"name"`
	OwnerKey string `json:"owner_key,omitempty"`
}

// MergeRole returns a copy of r with the given role's entry replaced (runner
// for RoleRunner, sink for RoleSink) and the other role's entry kept.
func (r Record) MergeRole(role Role, runner *RunnerRecord, sink *SinkRecord) Record {
	switch role {
	case RoleRunner:
		r.Runner = runner
	case RoleSink:
		r.Sink = sink
	}
	return r
}

// ReadRecord reads the record at path; a missing file is an empty Record.
func ReadRecord(path string) (Record, error) {
	var r Record
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return r, nil
	}
	if err != nil {
		return r, err
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return Record{}, fmt.Errorf("%s: %w", path, err)
	}
	return r, nil
}

// WriteRecord atomically writes r to path, readable by everyone: it holds no
// secrets.
func WriteRecord(path string, r Record) error {
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	return renameio.WriteFile(path, append(b, '\n'), 0o644)
}
