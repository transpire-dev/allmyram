// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

// Package sink stores the telemetry runners send: OTLP batches converted to
// OTLP JSON and appended as lines to hourly files.
package sink

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

// ErrMalformed marks a body that is not a valid OTLP message of its kind.
var ErrMalformed = errors.New("sink: malformed OTLP body")

const (
	defaultRetention = 30 * 24 * time.Hour
	runnerAttribute  = "allmyram.runner"
	hourLayout       = "20060102T15"
	fileSuffix       = ".jsonl"
	dirMode          = 0o750
	fileMode         = 0o640
)

// openToGroup sets the store's directory to dirMode and its telemetry files
// to fileMode, leaving any other file alone. MkdirAll's mode is subject to the
// umask and doesn't touch an existing directory, hence the explicit chmods.
func openToGroup(dir string) error {
	if err := os.Chmod(dir, dirMode); err != nil {
		return err
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range ents {
		if _, ok := fileHour(e.Name()); !ok || !e.Type().IsRegular() {
			continue
		}
		if err := os.Chmod(filepath.Join(dir, e.Name()), fileMode); err != nil {
			return err
		}
	}
	return nil
}

// StoreOptions configures OpenStore.
type StoreOptions struct {
	Dir       string
	Retention time.Duration    // zero means 30 days
	MaxBytes  int64            // zero means no size budget
	Now       func() time.Time // zero means time.Now
}

// Store appends OTLP JSON lines to hourly files in one directory.
type Store struct {
	dir       string
	retention time.Duration
	maxBytes  int64
	now       func() time.Time

	mu sync.Mutex // serialises appends against pruning
}

// OpenStore creates the directory if needed and returns a Store over it. The
// directory is 0750 and its files 0640, so the owner can read the telemetry
// as a member of the sink's group; it fixes up a directory and files a store
// from before that left closed to the group.
func OpenStore(o StoreOptions) (*Store, error) {
	if o.Dir == "" {
		return nil, errors.New("sink: store directory not set")
	}
	if err := os.MkdirAll(o.Dir, dirMode); err != nil {
		return nil, err
	}
	if err := openToGroup(o.Dir); err != nil {
		return nil, err
	}
	s := &Store{dir: o.Dir, retention: o.Retention, maxBytes: o.MaxBytes, now: o.Now}
	if s.retention == 0 {
		s.retention = defaultRetention
	}
	if s.now == nil {
		s.now = time.Now
	}
	return s, nil
}

// Append stamps every resource in body with the runner's name and writes the
// batch as one line to the current hour's file for kind ("logs" or
// "metrics"). A body that does not parse wraps ErrMalformed; any other error is
// a write failure.
func (s *Store) Append(runner, kind string, body []byte) error {
	var msg proto.Message
	var resources []*resourcepb.Resource
	switch kind {
	case "logs":
		d := &logspb.LogsData{}
		if err := proto.Unmarshal(body, d); err != nil {
			return fmt.Errorf("%w: %v", ErrMalformed, err)
		}
		for _, r := range d.ResourceLogs {
			if r.Resource == nil {
				r.Resource = &resourcepb.Resource{}
			}
			resources = append(resources, r.Resource)
		}
		msg = d
	case "metrics":
		d := &metricspb.MetricsData{}
		if err := proto.Unmarshal(body, d); err != nil {
			return fmt.Errorf("%w: %v", ErrMalformed, err)
		}
		for _, r := range d.ResourceMetrics {
			if r.Resource == nil {
				r.Resource = &resourcepb.Resource{}
			}
			resources = append(resources, r.Resource)
		}
		msg = d
	default:
		return fmt.Errorf("sink: unknown kind %q", kind)
	}
	for _, r := range resources {
		setRunner(r, runner)
	}

	// protojson output has deliberately unstable whitespace; compact it so
	// each batch is one line.
	raw, err := protojson.MarshalOptions{UseEnumNumbers: true}.Marshal(msg)
	if err != nil {
		return err
	}
	var line bytes.Buffer
	if err := json.Compact(&line, raw); err != nil {
		return err
	}
	line.WriteByte('\n')

	s.mu.Lock()
	defer s.mu.Unlock()
	name := fmt.Sprintf("%s-%s%s", kind, s.now().UTC().Format(hourLayout), fileSuffix)
	f, err := os.OpenFile(filepath.Join(s.dir, name), os.O_WRONLY|os.O_APPEND|os.O_CREATE, fileMode)
	if err != nil {
		return err
	}
	if _, err := f.Write(line.Bytes()); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// setRunner makes allmyram.runner the runner's name, replacing whatever the
// runner claimed.
func setRunner(r *resourcepb.Resource, runner string) {
	attrs := r.Attributes[:0]
	for _, kv := range r.Attributes {
		if kv.Key != runnerAttribute {
			attrs = append(attrs, kv)
		}
	}
	r.Attributes = append(attrs, &commonpb.KeyValue{
		Key:   runnerAttribute,
		Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: runner}},
	})
}

type storedFile struct {
	name string
	hour time.Time
	size int64
}

// Prune deletes files whose hour is older than the retention period, then the
// oldest files until the directory fits MaxBytes.
func (s *Store) Prune() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	ents, err := os.ReadDir(s.dir)
	if err != nil {
		return err
	}
	var kept []storedFile
	var total int64
	var errs []error
	remove := func(f storedFile) {
		if err := os.Remove(filepath.Join(s.dir, f.name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	cutoff := s.now().Add(-s.retention)
	for _, e := range ents {
		hour, ok := fileHour(e.Name())
		if !ok {
			continue
		}
		info, err := e.Info()
		if err != nil {
			errs = append(errs, err)
			continue
		}
		f := storedFile{name: e.Name(), hour: hour, size: info.Size()}
		if hour.Before(cutoff) {
			remove(f)
			continue
		}
		kept = append(kept, f)
		total += f.size
	}
	if s.maxBytes > 0 {
		sort.Slice(kept, func(i, j int) bool {
			if !kept[i].hour.Equal(kept[j].hour) {
				return kept[i].hour.Before(kept[j].hour)
			}
			return kept[i].name < kept[j].name
		})
		for _, f := range kept {
			if total <= s.maxBytes {
				break
			}
			remove(f)
			total -= f.size
		}
	}
	return errors.Join(errs...)
}

// fileHour parses the hour out of a "<kind>-<YYYYMMDDTHH>.jsonl" name.
func fileHour(name string) (time.Time, bool) {
	rest, ok := strings.CutSuffix(name, fileSuffix)
	if !ok {
		return time.Time{}, false
	}
	_, stamp, ok := strings.Cut(rest, "-")
	if !ok {
		return time.Time{}, false
	}
	t, err := time.Parse(hourLayout, stamp)
	return t, err == nil
}
