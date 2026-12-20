// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

//go:build linux

package jobslice

import (
	"context"
	"errors"
	"fmt"

	"github.com/coreos/go-systemd/v22/dbus"
	godbus "github.com/godbus/dbus/v5"

	"allmyram.org/job"
)

const noSuchUnit = "org.freedesktop.systemd1.NoSuchUnit"

// Slices starts and stops job slices under one parent slice.
type Slices struct {
	conn   *dbus.Conn
	parent string
}

// Open connects to systemd over the system bus. parent is the slice the job
// slices live under, such as allmyram-jobs.slice.
func Open(ctx context.Context, parent string) (*Slices, error) {
	if err := ValidParent(parent); err != nil {
		return nil, err
	}
	conn, err := dbus.NewSystemConnectionContext(ctx)
	if err != nil {
		return nil, fmt.Errorf("jobslice: connect to systemd: %w", err)
	}
	return &Slices{conn: conn, parent: parent}, nil
}

// Name is the systemd name of the run's slice.
func (s *Slices) Name(runID string) string { return Name(s.parent, runID) }

// Dir is the run's slice's cgroup directory.
func (s *Slices) Dir(runID string) string { return Dir(s.parent, runID) }

// Close drops the connection to systemd.
func (s *Slices) Close() error {
	s.conn.Close()
	return nil
}

// Start makes the run's slice with l's limits and returns once systemd has.
func (s *Slices) Start(ctx context.Context, runID string, l job.Limits) error {
	if err := checkRunID(runID); err != nil {
		return err
	}
	props, err := Properties(runID, l)
	if err != nil {
		return err
	}
	name := s.Name(runID)
	ch := make(chan string, 1)
	if _, err := s.conn.StartTransientUnitContext(ctx, name, "fail", props, ch); err != nil {
		return fmt.Errorf("jobslice: start %s: %w", name, err)
	}
	return awaitJob(ctx, "start", name, ch)
}

// Stop removes the run's slice. A slice that is already gone is not an error.
func (s *Slices) Stop(ctx context.Context, runID string) error {
	if err := checkRunID(runID); err != nil {
		return err
	}
	name := s.Name(runID)
	ch := make(chan string, 1)
	if _, err := s.conn.StopUnitContext(ctx, name, "replace", ch); err != nil {
		var dbusErr godbus.Error
		if errors.As(err, &dbusErr) && dbusErr.Name == noSuchUnit {
			return nil
		}
		return fmt.Errorf("jobslice: stop %s: %w", name, err)
	}
	return awaitJob(ctx, "stop", name, ch)
}

// awaitJob waits for systemd's verdict on a queued job. Only "done" is success.
func awaitJob(ctx context.Context, verb, name string, ch <-chan string) error {
	select {
	case result := <-ch:
		if result != "done" {
			return fmt.Errorf("jobslice: %s %s: systemd job result %q", verb, name, result)
		}
		return nil
	case <-ctx.Done():
		return fmt.Errorf("jobslice: %s %s: %w", verb, name, ctx.Err())
	}
}
