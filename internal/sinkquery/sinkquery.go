// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

// Package sinkquery is the contract between the laptop and its sink for the
// sink's named queries: their names, the rules for their arguments, the
// limits on their answers and the rows they answer with. No SQL crosses it:
// the laptop sends a name, run IDs and numbers, and the sink answers with
// JSON lines.
package sinkquery

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"
)

// The query names.
const (
	Runners = "runners"
	Runs    = "runs"
	Active  = "active"
	Usage   = "usage"
	Output  = "output"
)

const (
	MaxRunIDs      = 500 // in one runs query
	MaxHours       = 8760
	MaxOutputBytes = 256 << 10 // of job output in one output answer
	MaxAnswerBytes = 4 << 20   // of any answer
)

// maxStdinBytes is the most of standard input a runs query may send:
// MaxRunIDs IDs of 19 bytes a line, with room to spare.
const maxStdinBytes = MaxRunIDs*20 + 1024

// ErrUnsupported means the sink is older than its query command: it
// answered `query` with exit status 127. The laptop's client wraps it.
var ErrUnsupported = errors.New("the sink is too old to answer queries; upgrade it")

// Request is one query. The wire form is the words of Args after "query",
// with Stdin on standard input:
//
//	runners
//	active
//	runs [HOURS]                                       run IDs on stdin, one per line
//	usage HOURS
//	output RUN [STDOUT_OFFSET STDERR_OFFSET [HOURS]]
type Request struct {
	Name   string
	RunIDs []string // runs: the runs asked about; output: the one run
	// Hours is usage's window. For runs and output it is how far back the
	// sink reads, 0 meaning everything it keeps.
	Hours                      int
	StdoutOffset, StderrOffset int64 // output
}

// ValidRunID reports whether s is a run ID as job.NewRunID makes them:
// "r-" and 16 lowercase hex digits.
func ValidRunID(s string) bool {
	if len(s) != 18 || !strings.HasPrefix(s, "r-") {
		return false
	}
	for _, c := range s[2:] {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// Parse reads one query from the words after "query" and, for runs only,
// its run IDs from stdin. It is the sink's side of Args and Stdin. Every
// error it returns is one line starting "query: ".
func Parse(args []string, stdin io.Reader) (Request, error) {
	if len(args) == 0 {
		return Request{}, errors.New("query: name a query: runners, runs, active, usage or output")
	}
	r := Request{Name: args[0]}
	rest := args[1:]
	var err error
	switch r.Name {
	case Runners, Active:
		if len(rest) != 0 {
			return Request{}, fmt.Errorf("query: %s takes no arguments", r.Name)
		}
	case Runs:
		if len(rest) > 1 {
			return Request{}, errors.New("query: runs takes at most HOURS")
		}
		if len(rest) == 1 {
			if r.Hours, err = parseHours(rest[0]); err != nil {
				return Request{}, err
			}
		}
		if r.RunIDs, err = readRunIDs(stdin); err != nil {
			return Request{}, err
		}
	case Usage:
		if len(rest) != 1 {
			return Request{}, errors.New("query: usage takes HOURS")
		}
		if r.Hours, err = parseHours(rest[0]); err != nil {
			return Request{}, err
		}
	case Output:
		if len(rest) != 1 && len(rest) != 3 && len(rest) != 4 {
			return Request{}, errors.New("query: output takes RUN [STDOUT_OFFSET STDERR_OFFSET [HOURS]]")
		}
		r.RunIDs = []string{rest[0]}
		if len(rest) >= 3 {
			if r.StdoutOffset, err = parseOffset(rest[1]); err != nil {
				return Request{}, err
			}
			if r.StderrOffset, err = parseOffset(rest[2]); err != nil {
				return Request{}, err
			}
		}
		if len(rest) == 4 {
			if r.Hours, err = parseHours(rest[3]); err != nil {
				return Request{}, err
			}
		}
	}
	if err := r.Validate(); err != nil {
		return Request{}, err
	}
	return r, nil
}

func parseHours(s string) (int, error) {
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0, fmt.Errorf("query: hours %q is not a whole number", s)
	}
	if n < 1 || n > MaxHours {
		return 0, fmt.Errorf("query: hours %d is not from 1 to %d", n, MaxHours)
	}
	return n, nil
}

func parseOffset(s string) (int64, error) {
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("query: offset %q is not a whole number", s)
	}
	return n, nil
}

// readRunIDs reads run IDs, one per line, ignoring blank lines and keeping
// each ID once, in the order first seen. More than MaxRunIDs nonblank lines
// are refused, repeats included. It reads at most one byte more
// than a full list can need, so a flood is refused, not read.
func readRunIDs(stdin io.Reader) ([]string, error) {
	if stdin == nil {
		return nil, nil
	}
	b, err := io.ReadAll(io.LimitReader(stdin, maxStdinBytes+1))
	if err != nil {
		return nil, fmt.Errorf("query: reading run IDs: %s", oneLine(err))
	}
	if len(b) > maxStdinBytes {
		return nil, tooManyRunIDs()
	}
	var ids []string
	seen := map[string]bool{}
	lines := 0
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		id := strings.TrimSpace(sc.Text())
		if id == "" {
			continue
		}
		// Repeats count toward the limit, as they do in Validate.
		if lines++; lines > MaxRunIDs {
			return nil, tooManyRunIDs()
		}
		if seen[id] {
			continue
		}
		if !ValidRunID(id) {
			return nil, badRunID(id)
		}
		seen[id] = true
		ids = append(ids, id)
	}
	// The input is under maxStdinBytes, so no line is too long for the
	// scanner and Err is always nil.
	return ids, sc.Err()
}

// Validate checks every rule Parse enforces, for a Request built by hand.
func (r Request) Validate() error {
	if r.Hours < 0 || r.Hours > MaxHours {
		return fmt.Errorf("query: hours %d is not from 0 to %d", r.Hours, MaxHours)
	}
	if r.StdoutOffset < 0 || r.StderrOffset < 0 {
		return errors.New("query: an offset is negative")
	}
	hasOffsets := r.StdoutOffset != 0 || r.StderrOffset != 0
	switch r.Name {
	case Runners, Active:
		if len(r.RunIDs) != 0 || r.Hours != 0 || hasOffsets {
			return fmt.Errorf("query: %s takes no arguments", r.Name)
		}
	case Runs:
		if hasOffsets {
			return errors.New("query: runs takes no offsets")
		}
		if len(r.RunIDs) > MaxRunIDs {
			return tooManyRunIDs()
		}
		for _, id := range r.RunIDs {
			if !ValidRunID(id) {
				return badRunID(id)
			}
		}
	case Usage:
		if len(r.RunIDs) != 0 || hasOffsets {
			return errors.New("query: usage takes only HOURS")
		}
		if r.Hours < 1 {
			return fmt.Errorf("query: hours %d is not from 1 to %d", r.Hours, MaxHours)
		}
	case Output:
		if len(r.RunIDs) != 1 {
			return errors.New("query: output takes one run ID")
		}
		if !ValidRunID(r.RunIDs[0]) {
			return badRunID(r.RunIDs[0])
		}
	default:
		return fmt.Errorf("query: unknown query %q", r.Name)
	}
	return nil
}

func tooManyRunIDs() error {
	return fmt.Errorf("query: more than %d run IDs", MaxRunIDs)
}

func badRunID(id string) error {
	return fmt.Errorf("query: %.40q is not a run ID", id)
}

func oneLine(err error) string {
	return strings.ReplaceAll(err.Error(), "\n", " ")
}

// Args is the words after "query" that send r: the laptop's side of Parse.
func (r Request) Args() []string {
	args := []string{r.Name}
	switch r.Name {
	case Runs:
		if r.Hours != 0 {
			args = append(args, strconv.Itoa(r.Hours))
		}
	case Usage:
		args = append(args, strconv.Itoa(r.Hours))
	case Output:
		args = append(args, r.RunIDs...)
		if r.Hours != 0 || r.StdoutOffset != 0 || r.StderrOffset != 0 {
			args = append(args, strconv.FormatInt(r.StdoutOffset, 10), strconv.FormatInt(r.StderrOffset, 10))
		}
		if r.Hours != 0 {
			args = append(args, strconv.Itoa(r.Hours))
		}
	}
	return args
}

// Stdin is what r sends on standard input: for runs its run IDs, one per
// line; for any other query, or runs with no IDs, nil.
func (r Request) Stdin() []byte {
	if r.Name != Runs || len(r.RunIDs) == 0 {
		return nil
	}
	return []byte(strings.Join(r.RunIDs, "\n") + "\n")
}

// Decode reads an answer's rows: one JSON object a line. Fields it does not
// know are ignored, so a newer sink may add columns.
func Decode[T any](rows []byte) ([]T, error) {
	var out []T
	dec := json.NewDecoder(bytes.NewReader(rows))
	for {
		var v T
		if err := dec.Decode(&v); err == io.EOF {
			return out, nil
		} else if err != nil {
			return nil, fmt.Errorf("decoding the sink's answer: row %d: %w", len(out)+1, err)
		}
		out = append(out, v)
	}
}

// Time is a time in a row, which the sink sends as a JSON integer: the
// nanoseconds since the Unix epoch the runner recorded, all of them. It
// decodes in UTC.
type Time struct{ time.Time }

func (t Time) MarshalJSON() ([]byte, error) {
	return strconv.AppendInt(nil, t.UnixNano(), 10), nil
}

func (t *Time) UnmarshalJSON(b []byte) error {
	if string(b) == "null" {
		return nil
	}
	ns, err := strconv.ParseInt(string(b), 10, 64)
	if err != nil {
		return fmt.Errorf("a time must be whole nanoseconds since the epoch, not %s", b)
	}
	t.Time = time.Unix(0, ns).UTC()
	return nil
}

// Runner is a row of runners: one runner's latest heartbeat.
type Runner struct {
	Runner        string  `json:"runner"`
	LastHeartbeat Time    `json:"last_heartbeat"`
	AgeSeconds    float64 `json:"age_seconds"` // by the sink's clock when it answered
	UptimeSeconds float64 `json:"uptime_seconds"`
	// HoardableBytes is the memory the runner lends to jobs in all,
	// counting what running jobs hold, except on a Mac, which adds nothing
	// back for them; AvailableForJobsBytes is what is
	// left of it for new jobs. Each is null, as are the rest of the host's
	// readings, when the latest heartbeat did not read the host;
	// AvailableForJobsBytes is also null from a runner older than it.
	// MemoryPressureSome and CPUPressureSome are Linux's stall percentages;
	// MemoryPressureLevel is a Mac's level, "normal", "warn" or
	// "critical". A heartbeat carries one or the other, never both.
	HoardableBytes        *int64   `json:"hoardable_bytes"`
	AvailableForJobsBytes *int64   `json:"available_for_jobs_bytes"`
	IdleCores             *float64 `json:"idle_cores"`
	MemoryPressureSome    *float64 `json:"memory_pressure_some"`
	MemoryPressureLevel   *string  `json:"memory_pressure_level"`
	CPUPressureSome       *float64 `json:"cpu_pressure_some"`
}

// RunEnd is a row of runs: how one run ended, as its runner reported it.
type RunEnd struct {
	Runner   string `json:"runner"`
	RunID    string `json:"run_id"`
	Reason   string `json:"reason"`
	ExitCode int    `json:"exit_code"`
	// Created and Finished are null when the record lacks them or gives
	// the zero time.
	Created            *Time   `json:"created"`
	Finished           *Time   `json:"finished"`
	MemoryPeakBytes    int64   `json:"memory_peak_bytes"`
	MemoryLimitBytes   int64   `json:"memory_limit_bytes"`
	UsedGiBMinutes     float64 `json:"used_gib_minutes"` // 0 means unknown, as sink.sql says
	ReservedGiBMinutes float64 `json:"reserved_gib_minutes"`
	CoreMinutes        float64 `json:"core_minutes"`
	TmpPeakBytes       *int64  `json:"tmp_peak_bytes"` // null when no probe measured it
	OverlayPeakBytes   *int64  `json:"overlay_peak_bytes"`
	// ArtifactFiles and ArtifactBytes (the archive's size) are null when
	// no archive was kept or the runner is older than artifacts.
	ArtifactFiles *int64 `json:"artifact_files"`
	ArtifactBytes *int64 `json:"artifact_bytes"`
}

// ActiveRun is a row of active: a run its runner's latest heartbeat listed.
type ActiveRun struct {
	Runner      string  `json:"runner"`
	RunID       string  `json:"run_id"`
	Seen        Time    `json:"seen"` // the runner's latest heartbeat, which listed it
	AgeSeconds  float64 `json:"age_seconds"`
	MemoryBytes int64   `json:"memory_bytes"`
	CPUSeconds  float64 `json:"cpu_seconds"`
}

// UsageRow is a row of usage: one runner's use over the window.
type UsageRow struct {
	Runner            string   `json:"runner"`
	Jobs              int64    `json:"jobs"`
	HoardableGiBHours *float64 `json:"hoardable_gib_hours"` // null with no heartbeat in the window
	UsedGiBHours      float64  `json:"used_gib_hours"`
	ReservedGiBHours  float64  `json:"reserved_gib_hours"`
	UsedOfHoardable   *float64 `json:"used_of_hoardable"`
	IdleCoreHours     *float64 `json:"idle_core_hours"`
	UsedCoreHours     float64  `json:"used_core_hours"`
	UsedOfIdleCPU     *float64 `json:"used_of_idle_cpu"`
}

// OutputFrame is a row of output: one frame of a job's output.
type OutputFrame struct {
	Stream string `json:"stream"` // "stdout" or "stderr"
	Offset int64  `json:"offset"` // bytes of this stream before the frame
	Bytes  int64  `json:"bytes"`  // the frame's length as the job wrote it; the next offset is Offset+Bytes
	Time   Time   `json:"time"`
	Text   string `json:"text"`   // as sink.sql's job_output gives it
	Binary bool   `json:"binary"` // the frame was not UTF-8; Text is an escaped rendering
	More   bool   `json:"more"`   // the same on every row: frames remain past this answer
}
