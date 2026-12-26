// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package sinkquery

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// FollowCommand is the sink's command that streams what it hears, as
// FollowLines, one JSON object a line. It takes no arguments and is
// admitted as query is.
const FollowCommand = "follow"

const (
	MaxFollowers       = 8       // at once, across the sink; the next is refused with ErrTooManyFollowers
	FollowQueueLines   = 64      // each follower's queue; a follower whose queue is full is dropped
	MaxFollowLineBytes = 1 << 20 // the longest line the laptop reads
	// QuietAfter is how long the sink waits, by its own clock, after the
	// latest heartbeat from a runner before it sends runner_quiet: two
	// heartbeat intervals.
	QuietAfter = 60 * time.Second
)

// The types of FollowLine.
const (
	FollowSnapshot    = "snapshot"
	FollowHeartbeat   = "heartbeat"
	FollowRunEnd      = "run_end"
	FollowRunnerQuiet = "runner_quiet"
)

var (
	// ErrFollowUnsupported means the sink is older than its follow command:
	// it answered with exit status 127. The laptop's client wraps it.
	ErrFollowUnsupported = errors.New("the sink is too old to follow; upgrade it")
	// ErrTooManyFollowers is the sink's refusal of a follower past
	// MaxFollowers.
	ErrTooManyFollowers = errors.New("follow: the sink already serves 8 followers, the most it takes")
	// ErrFellBehind is why the sink ended a follower whose queue filled.
	ErrFellBehind = errors.New("follow: this follower fell behind and was dropped; reconnect for a new snapshot")
)

// FollowLine is one line the sink sends on follow. Type says which of the
// other fields it carries; a reader ignores a type it does not know.
type FollowLine struct {
	Type        string       `json:"type"`
	Time        *Time        `json:"time,omitempty"`         // snapshot and runner_quiet: the sink's clock as it sent it; absent from a runner_quiet of an older sink
	SinkStarted *Time        `json:"sink_started,omitempty"` // snapshot: when the sink started listening
	Runners     []Heartbeat  `json:"runners,omitempty"`      // snapshot: each runner's latest heartbeat; absent when none
	Heartbeat   *Heartbeat   `json:"heartbeat,omitempty"`
	RunEnd      *RunEnd      `json:"run_end,omitempty"`
	Quiet       *RunnerQuiet `json:"runner_quiet,omitempty"`
}

// Heartbeat is one runner's heartbeat as the sink heard it.
type Heartbeat struct {
	Runner   string `json:"runner"`
	Time     Time   `json:"time"`     // the heartbeat's own, by the runner's clock
	Received Time   `json:"received"` // the sink's clock when the batch arrived
	// UptimeSeconds and the host's readings are as in a Runner row; each
	// reading is null when the heartbeat had no host reading.
	UptimeSeconds         float64        `json:"uptime_seconds"`
	HoardableBytes        *int64         `json:"hoardable_bytes"`
	AvailableForJobsBytes *int64         `json:"available_for_jobs_bytes"`
	IdleCores             *float64       `json:"idle_cores"`
	MemoryPressureSome    *float64       `json:"memory_pressure_some"`
	MemoryPressureLevel   *string        `json:"memory_pressure_level"`
	CPUPressureSome       *float64       `json:"cpu_pressure_some"`
	ActiveRuns            []HeartbeatRun `json:"active_runs"` // [] when none
}

// HeartbeatRun is a run a heartbeat lists as running.
type HeartbeatRun struct {
	RunID       string  `json:"run_id"`
	MemoryBytes int64   `json:"memory_bytes"`
	CPUSeconds  float64 `json:"cpu_seconds"`
}

// RunnerQuiet says the sink has heard no heartbeat from Runner for
// QuietAfter.
type RunnerQuiet struct {
	Runner        string `json:"runner"`
	LastHeartbeat Time   `json:"last_heartbeat"` // the latest heartbeat's own time
}

// DecodeFollowLine reads one follow line. A type it does not know is no
// error: the line comes back with only Type, for the caller to skip. Its
// other fields are not read, since a later type may give a name a known
// type uses a shape of its own.
func DecodeFollowLine(b []byte) (FollowLine, error) {
	var head struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(b, &head); err != nil {
		return FollowLine{}, fmt.Errorf("decoding a follow line: %w", err)
	}
	switch head.Type {
	case FollowSnapshot, FollowHeartbeat, FollowRunEnd, FollowRunnerQuiet:
	default:
		return FollowLine{Type: head.Type}, nil
	}
	var l FollowLine
	if err := json.Unmarshal(b, &l); err != nil {
		return FollowLine{}, fmt.Errorf("decoding a %s line: %w", head.Type, err)
	}
	return l, nil
}
