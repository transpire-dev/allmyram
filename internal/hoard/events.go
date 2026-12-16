// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package hoard

// The types of Event.
const (
	EventSnapshot     = "snapshot"     // Health: the whole picture, first on every connection to the sink
	EventRunner       = "runner"       // Runner: one runner, replacing the one of that name
	EventRun          = "run"          // Run: one run, replacing or adding the one of that key, or of that run_id when it has no key
	EventDisconnected = "disconnected" // Error: why the stream to the sink is lost; Sink: the same as a SinkStatus
	EventConnected    = "connected"    // the stream is back; a snapshot follows
)

// Event is one line `allmyram watch` prints. Each carries a whole object in
// the shape `hoard --json` or `runs --json` gives it, never a change to one,
// so a viewer replaces what it holds by key.
type Event struct {
	Type   string        `json:"type"`
	Time   Time          `json:"time"` // the laptop's clock when it printed the event
	Health *Health       `json:"health,omitempty"`
	Runner *RunnerHealth `json:"runner,omitempty"`
	Run    *Run          `json:"run,omitempty"`
	Error  string        `json:"error,omitempty"`
	Sink   *SinkStatus   `json:"sink,omitempty"` // disconnected: as Health's sink would be for the same failure
}
