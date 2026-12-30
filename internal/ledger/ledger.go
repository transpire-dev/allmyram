// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

// Package ledger is the laptop's record of every job it submits: one JSON line
// per submit, start and end, appended to a file for the ISO week of the line's
// time.
package ledger

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"
	"unicode/utf8"

	"allmyram.org/internal/laptopdir"
	"allmyram.org/job"
)

// The kinds of line.
const (
	KindSubmit  = "submit"
	KindStarted = "started"
	KindEnded   = "ended"
)

// ReasonRefused is the End.Reason of a submit the runner refused: no run
// exists, so its ended line has the key and no run ID.
const ReasonRefused = "Refused"

// MaxLineBytes caps one line, newline included. A write this small to a file
// opened with O_APPEND lands whole, so concurrent processes need no lock.
const MaxLineBytes = 16 << 10

// MaxDetailBytes caps End.Detail. The ledger says why a run failed; service
// logs are not its business.
const MaxDetailBytes = 1 << 10

// ErrCompress is wrapped by Append when the line was written but the
// compression pass that follows the start of a week returned an error. Once
// the pass is under way, a week that fails does not stop the others.
var ErrCompress = errors.New("compress finished weeks")

// ErrLineTooLong is returned by Append for a line that stays over MaxLineBytes
// with its command removed; nothing is written.
var ErrLineTooLong = errors.New("ledger line too long")

// Line is one ledger entry.
type Line struct {
	Kind   string    `json:"kind"`
	Time   time.Time `json:"time"`
	Key    string    `json:"key,omitempty"`    // the submit's idempotency key
	RunID  string    `json:"run_id,omitempty"` // started and ended
	Runner string    `json:"runner,omitempty"`
	Submit *Submit   `json:"submit,omitempty"`
	End    *End      `json:"end,omitempty"`
}

// Submit is what the laptop sent: the job without its environment values, and
// where it came from.
type Submit struct {
	// Target is job.TargetMacOS for a command in a macOS VM, which has no
	// image and no container limits; empty for a Linux container, and in
	// lines written before targets were recorded.
	Target           string     `json:"target,omitempty"`
	RepoPath         string     `json:"repo_path"` // the working tree's top level
	RepoKey          string     `json:"repo_key"`  // snapshot.RepoKey
	Origin           string     `json:"origin,omitempty"`
	Branch           string     `json:"branch,omitempty"`
	Snapshot         string     `json:"snapshot"`
	Service          string     `json:"service,omitempty"`       // the Compose service the job ran in
	ComposeFiles     []string   `json:"compose_files,omitempty"` // from the repo's top level
	Image            string     `json:"image"`
	Entrypoint       *[]string  `json:"entrypoint,omitempty"`
	Command          []string   `json:"command"`
	CommandTruncated bool       `json:"command_truncated,omitempty"`
	Services         []Service  `json:"services,omitempty"`
	Limits           job.Limits `json:"limits"`
	TimeLimitSeconds int64      `json:"time_limit_seconds,omitempty"`
	GPU              bool       `json:"gpu,omitempty"`
	Serve            *Serve     `json:"serve,omitempty"` // nil unless the run serves
	ClientVersion    string     `json:"client_version"`
}

// Serve is the TCP ports a run declared it serves, and how long it may go
// with nothing using a forward.
type Serve struct {
	Ports []int  `json:"ports"`
	Idle  string `json:"idle"` // a Go duration string, exactly as declared
}

// Service is a sidecar of a submitted job.
type Service struct {
	Name  string `json:"name"`
	Image string `json:"image"`
}

// End is how a run finished.
type End struct {
	State    string `json:"state"`
	Reason   string `json:"reason"`
	ExitCode int    `json:"exit_code"`
	Detail   string `json:"detail,omitempty"`
	// DetailTruncated is set when Detail was cut to MaxDetailBytes.
	DetailTruncated bool   `json:"detail_truncated,omitempty"`
	Usage           *Usage `json:"usage,omitempty"`
	// Artifacts is what became of the run's artifacts, as the runner
	// reported them to this laptop when the run ended; only the client's
	// ending has it.
	Artifacts *Artifacts `json:"artifacts,omitempty"`
	// From is who recorded the ending: FromClient or FromSink.
	From string `json:"from"`
	// Sink holds what only the sink's record has. Set when From is FromSink.
	Sink *SinkEnd `json:"sink,omitempty"`
}

// Artifacts is what became of a run's artifacts when it ended. An archive
// deleted since (fetched, expired) still shows here as it was then.
type Artifacts struct {
	Files   int       `json:"files"`
	Bytes   int64     `json:"bytes"` // the encrypted archive's size
	Skipped int       `json:"skipped,omitempty"`
	Expires time.Time `json:"expires,omitzero"`
	NotKept string    `json:"not_kept,omitempty"` // why none were kept
}

// Who recorded an ending.
const (
	FromClient = "client" // this laptop saw the run end
	FromSink   = "sink"   // the sink's run-end record, cached by `allmyram runs`
)

// SinkEnd is the part of the sink's run-end record that Usage has no place
// for. A time the record lacked is zero, and left out of the line.
type SinkEnd struct {
	Created            time.Time `json:"created,omitzero"`
	Finished           time.Time `json:"finished,omitzero"`
	MemoryLimitBytes   int64     `json:"memory_limit_bytes"`
	UsedGiBMinutes     float64   `json:"used_gib_minutes"`
	ReservedGiBMinutes float64   `json:"reserved_gib_minutes"`
	CoreMinutes        float64   `json:"core_minutes"`
}

// Usage is what a run used, as the runner reported it at the end, in the
// same JSON as the runner's end-of-run line.
type Usage struct {
	MemoryPeakBytes int64      `json:"memory_peak_bytes"` // /tmp included
	CPUSeconds      float64    `json:"cpu_seconds"`
	Discarded       *Discarded `json:"discarded,omitempty"` // absent when unmeasured
}

// Discarded is the most a run held in /tmp and wrote to its root
// filesystem, lost when it ended.
type Discarded struct {
	TmpPeakBytes     int64      `json:"tmp_peak_bytes"`
	OverlayPeakBytes int64      `json:"overlay_peak_bytes"`
	Largest          []DirUsage `json:"largest,omitempty"` // biggest first
	// LargestTruncated says Largest may miss a larger directory.
	LargestTruncated bool `json:"largest_truncated,omitempty"`
}

// DirUsage is a directory and what a run wrote in it.
type DirUsage struct {
	Path   string `json:"path"`
	Bytes  int64  `json:"bytes"`
	Memory bool   `json:"memory,omitempty"` // in /tmp, which is memory
}

// Ledger appends lines to the files in the laptop directory's ledger/.
type Ledger struct {
	dir string
	now func() time.Time
}

// Open returns the ledger kept in d. It creates nothing until the first Append.
func Open(d laptopdir.Dir) *Ledger {
	return &Ledger{dir: d.File("ledger"), now: time.Now}
}

// SubmitOf is the job's fields as the ledger records them, with no environment
// values. The caller fills the repo fields.
func SubmitOf(j job.Job) *Submit {
	s := &Submit{
		Target:           j.Target,
		Image:            j.Image,
		Entrypoint:       j.Entrypoint,
		Command:          j.Command,
		Limits:           j.Limits,
		TimeLimitSeconds: int64(j.TimeLimit / time.Second),
		GPU:              j.GPU,
	}
	for _, sv := range j.Services {
		s.Services = append(s.Services, Service{Name: sv.Name, Image: sv.Image})
	}
	return s
}

// weekFile is the name of the file that holds the ISO week of t in UTC.
func weekFile(t time.Time) string {
	y, w := t.UTC().ISOWeek()
	return fmt.Sprintf("%04d-W%02d.jsonl", y, w)
}

// Append writes line to the file for its week, setting its time to now when
// zero, and writing it in UTC. A line over MaxLineBytes loses the end of its
// command.
func (l *Ledger) Append(line Line) error {
	if line.Time.IsZero() {
		line.Time = l.now()
	}
	line.Time = line.Time.UTC()
	b, err := marshalCapped(line)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(l.dir, 0o700); err != nil {
		return err
	}
	path := filepath.Join(l.dir, weekFile(line.Time))
	// Creating the current week's file is the sign that a week has begun.
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE|os.O_EXCL, 0o600)
	began := err == nil && weekFile(line.Time) == weekFile(l.now())
	if errors.Is(err, fs.ErrExist) {
		f, err = os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o600)
	}
	if err != nil {
		return err
	}
	_, werr := f.Write(append(b, '\n'))
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil || !began {
		return werr
	}
	if err := l.CompressFinished(); err != nil {
		return fmt.Errorf("%w: %w", ErrCompress, err)
	}
	return nil
}

// marshalCapped is the line as JSON, short enough that with its newline it
// fits MaxLineBytes.
func marshalCapped(line Line) ([]byte, error) {
	if line.End != nil && len(line.End.Detail) > MaxDetailBytes {
		// Work on a copy: the caller's End is not ours to shorten.
		e := *line.End
		e.Detail = cutToBytes(e.Detail, MaxDetailBytes)
		e.DetailTruncated = true
		line.End = &e
	}
	b, err := json.Marshal(line)
	if err != nil || len(b) < MaxLineBytes {
		return b, err
	}
	if line.Submit == nil {
		return nil, fmt.Errorf("%w: %d bytes with no command to cut", ErrLineTooLong, len(b))
	}
	// Work on a copy: the caller's Submit is not ours to shorten.
	s := *line.Submit
	line.Submit = &s
	cmd := s.Command
	s.Command = []string{}
	s.CommandTruncated = true
	if b, err = json.Marshal(line); err != nil {
		return nil, err
	}
	room := MaxLineBytes - 1 - len(b) // bytes left for the arguments
	kept := []string{}
	for i, a := range cmd {
		ab, err := json.Marshal(a)
		if err != nil {
			return nil, err
		}
		need := len(ab)
		if i > 0 {
			need++ // comma
		}
		if need > room {
			if i == 0 && room >= 2 {
				kept = append(kept, cutToFit(a, room))
			}
			break
		}
		room -= need
		kept = append(kept, a)
	}
	s.Command = kept
	b, err = json.Marshal(line)
	if err == nil && len(b) >= MaxLineBytes {
		return nil, fmt.Errorf("%w: %d bytes without the command", ErrLineTooLong, len(b))
	}
	return b, err
}

// cutToFit shortens a to a valid UTF-8 prefix whose JSON form is at most room
// bytes.
func cutToFit(a string, room int) string {
	n := min(len(a), max(room-2, 0)) // the quotes take two
	for {
		for n > 0 && n < len(a) && !utf8.RuneStart(a[n]) {
			n--
		}
		ab, _ := json.Marshal(a[:n])
		if len(ab) <= room || n == 0 {
			return a[:n]
		}
		n /= 2
	}
}

// cutToBytes shortens a to a valid UTF-8 prefix of at most n bytes.
func cutToBytes(a string, n int) string {
	if len(a) <= n {
		return a
	}
	for n > 0 && !utf8.RuneStart(a[n]) {
		n--
	}
	return a[:n]
}
