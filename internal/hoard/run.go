// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package hoard

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"allmyram.org/internal/runner"
	"allmyram.org/internal/sinkquery"
)

// The errors of Output and Cancel for a run they cannot act on.
var (
	// ErrNoSuchRun: the ledger has no run with that key or run ID.
	ErrNoSuchRun = errors.New("no such run in this laptop's ledger")
	// ErrNeverStarted: the ledger's run has no run ID, as its runner never
	// answered its submit or refused it, so no runner knows it by one.
	ErrNeverStarted = errors.New("the run has no run ID: its runner never answered its submit or refused it")
	// ErrStillStopping: the runner refused a cancel because it is still
	// stopping the run's sandbox. The error's words are the runner's.
	ErrStillStopping = errors.New("the runner is still stopping the run's sandbox")
	// ErrLaptopFiles: the laptop's own files, its ledger or the config that
	// names its sink, could not be read well enough to answer. The error's
	// words say which.
	ErrLaptopFiles = errors.New("the laptop's own files could not be read")
)

// laptopFiles is err, a fault in the laptop's own files, which is also
// ErrLaptopFiles.
type laptopFiles struct{ err error }

func (e laptopFiles) Error() string   { return e.err.Error() }
func (e laptopFiles) Unwrap() []error { return []error{ErrLaptopFiles, e.err} }

// Run is the run whose key or run ID is id, from the whole ledger, joined
// with the sink as Runs joins it, and the sink's status, which says how
// asking the sink went. Its error is ErrNoSuchRun when the whole ledger was
// read and has no such run, and ErrLaptopFiles, saying what was not read,
// when the run was not found in a ledger not read whole, or when the files
// naming the sink cannot be read; the sink is then not asked. No sink, or a
// sink that does not answer, is in the SinkStatus. A run the sink knows and the ledger does not, from elsewhere,
// is not found.
func (h *Hoard) Run(ctx context.Context, id string) (Run, SinkStatus, error) {
	q := h.newRunsQuery(RunsFilter{})
	q.read(time.Time{})
	r, ok := runWithID(q.selectRuns(), id)
	if !ok {
		switch l := q.list.Ledger; {
		case l.Error != "":
			return Run{}, SinkStatus{}, laptopFiles{fmt.Errorf("run %q: the ledger cannot be read: %s", id, l.Error)}
		case l.SkippedLines > 0 || len(l.UnreadFiles) > 0:
			return Run{}, SinkStatus{}, laptopFiles{notWhole(id, l.SkippedLines, l.UnreadFiles)}
		}
		return Run{}, SinkStatus{}, fmt.Errorf("run %q: %w", id, ErrNoSuchRun)
	}
	if err := h.sinkFiles(); err != nil {
		return Run{}, SinkStatus{}, err
	}
	runs := q.askSink(ctx, []Run{r})
	r, _ = runWithID(runs, id)
	fillFigures(&r, q.now)
	q.history([]Run{r}).fill(&r)
	return r, q.list.Sink, nil
}

// sinkFiles is ErrLaptopFiles when the laptop's files naming its sink
// cannot be read, and nil when they can or the laptop has no sink.
func (h *Hoard) sinkFiles() error {
	if _, err := h.currentSink(); err != nil && !errors.Is(err, ErrNoSink) {
		return laptopFiles{fmt.Errorf("finding the laptop's sink: %w", err)}
	}
	return nil
}

// notWhole says that the ledger, read with skipped lines skipped and the
// files unread unread, gives no run ID for id.
func notWhole(id string, skipped int, unread []string) error {
	return fmt.Errorf("run %q: no run ID for it in the ledger, which could not be read whole (%d lines skipped, unread: %s)",
		id, skipped, strings.Join(unread, ", "))
}

// runWithID is the run of runs whose key or run ID is id.
func runWithID(runs []Run, id string) (Run, bool) {
	for _, r := range runs {
		if id != "" && (r.Key == id || r.RunID == id) {
			return r, true
		}
	}
	return Run{}, false
}

// ledgerRunID is the ledger's run whose key or run ID is id, which has a
// run ID: ErrNoSuchRun when there is none, ErrNeverStarted when it has no
// run ID, and the ledger's error when it cannot be read at all. When part
// of the ledger could not be read, a run not found, or one with no run ID
// and no ending, may have its run ID in that part: the error then says what
// was not read, with neither sentinel. An ending with no run ID, as of a
// refused submit, settles it whatever was not read. Both ledger faults are
// ErrLaptopFiles. The ledger is read again only when it has changed; see
// ledgerIndex.
func (h *Hoard) ledgerRunID(id string) (indexedRun, error) {
	r, found, skipped, unread, err := h.ledgerLookup(id)
	if err != nil {
		return indexedRun{}, laptopFiles{fmt.Errorf("run %q: the ledger cannot be read: %w", id, err)}
	}
	unsure := func(err error) error {
		if skipped == 0 && len(unread) == 0 {
			return err
		}
		return laptopFiles{notWhole(id, skipped, unread)}
	}
	switch {
	case !found:
		return indexedRun{}, unsure(fmt.Errorf("run %q: %w", id, ErrNoSuchRun))
	case r.runID == "" && r.ended:
		return indexedRun{}, fmt.Errorf("run %s: %w", id, ErrNeverStarted)
	case r.runID == "":
		return indexedRun{}, unsure(fmt.Errorf("run %s: %w", id, ErrNeverStarted))
	}
	return r, nil
}

// Output is a run's output as the sink keeps it.
type Output struct {
	// Frames are the rows of the sink's output query, each without its
	// more field, and otherwise as the sink sent it: its time is whole
	// nanoseconds since the epoch.
	Frames []json.RawMessage `json:"frames"` // [] when none, never null
	More   bool              `json:"more"`   // frames remain past these
}

// Output is the output of the run whose key or run ID is id, from the
// offsets stdout and stderr on, as the sink's output query gives it for the
// run's run ID, from the hourly files since about the run's submit when
// the ledger has it: ErrNoSuchRun or ErrNeverStarted when the ledger gives no
// run ID (or, with part of the ledger unread, an error saying so; see
// ledgerRunID), ErrLaptopFiles when the ledger or the files naming the
// sink cannot be read, ErrNoSink when the laptop has none, and the sink's
// error when it does not answer. A negative offset is refused before anything is asked.
// It never prompts. The caller's ctx bounds the time it takes.
func (h *Hoard) Output(ctx context.Context, id string, stdout, stderr int64) (Output, error) {
	if stdout < 0 || stderr < 0 {
		return Output{}, fmt.Errorf("an output offset is negative: stdout %d, stderr %d", stdout, stderr)
	}
	r, err := h.ledgerRunID(id)
	if err != nil {
		return Output{}, err
	}
	if err := h.sinkFiles(); err != nil {
		return Output{}, err
	}
	req := sinkquery.Request{Name: sinkquery.Output, RunIDs: []string{r.runID}, StdoutOffset: stdout, StderrOffset: stderr}
	if !r.submitted.IsZero() {
		// The sink reads only the hourly files from about the run's submit
		// on: as many hours back from its current hour as the submit is old
		// by the laptop's clock, rounded up, and one more. The sink names
		// its files and counts back by its own clock, so a steady
		// difference between the two clocks cancels out; the extra hour
		// allows for the difference changing by up to an hour since the
		// submit. The window stays open to now, as a runner holds frames
		// while the sink cannot reach it and sends them later. A run with
		// no submit in the ledger, such as one this laptop only attached
		// to, is read from every file the sink keeps.
		req.Hours = (&runsQuery{now: h.now()}).hoursSince(r.submitted)
	}
	rows, err := h.SinkQuery(ctx, req)
	if err != nil {
		return Output{}, err
	}
	out := Output{Frames: []json.RawMessage{}}
	dec := json.NewDecoder(bytes.NewReader(rows))
	for {
		var row json.RawMessage
		if err := dec.Decode(&row); errors.Is(err, io.EOF) {
			return out, nil
		} else if err != nil {
			return Output{}, fmt.Errorf("decoding the sink's answer: row %d: %w", len(out.Frames)+1, err)
		}
		frame, more, err := withoutMember(row, "more")
		if err != nil {
			return Output{}, fmt.Errorf("decoding the sink's answer: row %d: %w", len(out.Frames)+1, err)
		}
		if more != nil {
			// The same on every row.
			if err := json.Unmarshal(more, &out.More); err != nil {
				return Output{}, fmt.Errorf("decoding the sink's answer: row %d: more: %w", len(out.Frames)+1, err)
			}
		}
		out.Frames = append(out.Frames, frame)
	}
}

// withoutMember is the JSON object obj without its member name, and that
// member's value, nil when obj has none. The other members are obj's own
// bytes, in obj's order: nothing is decoded and encoded again, so nothing is
// escaped, reordered or rounded.
func withoutMember(obj json.RawMessage, name string) (json.RawMessage, json.RawMessage, error) {
	dec := json.NewDecoder(bytes.NewReader(obj))
	if tok, err := dec.Token(); err != nil {
		return nil, nil, err
	} else if tok != json.Delim('{') {
		return nil, nil, fmt.Errorf("a row is not an object: %s", obj)
	}
	kept := []byte{'{'}
	var value json.RawMessage
	for dec.More() {
		start := dec.InputOffset()
		key, err := dec.Token()
		if err != nil {
			return nil, nil, err
		}
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return nil, nil, err
		}
		if key == name {
			value = v
			continue
		}
		// From the end of the last value: the comma and spaces before
		// this member, then the member itself.
		member := bytes.TrimLeft(obj[start:dec.InputOffset()], ", \t\r\n")
		if len(kept) > 1 {
			kept = append(kept, ',')
		}
		kept = append(kept, member...)
	}
	return append(kept, '}'), value, nil
}

// Cancel cancels the run whose key or run ID is id on the runner the ledger
// names, as `allmyram cancel` does, but through the Laptop's CancelRun,
// which never prompts: with no usable day key it fails with the error the
// queries give. ErrNoSuchRun or ErrNeverStarted when the ledger gives no
// run ID (or, with part of the ledger unread, an error saying so; see
// ledgerRunID); ErrStillStopping, with the runner's words, when the runner is
// still stopping the run's sandbox. Cancelling a run that has ended does
// nothing.
func (h *Hoard) Cancel(ctx context.Context, id string) error {
	r, err := h.ledgerRunID(id)
	if err != nil {
		return err
	}
	err = h.laptop.CancelRun(ctx, r.runner, r.runID)
	if err != nil && strings.Contains(err.Error(), runner.StillStopping) {
		return stillStopping{err}
	}
	return err
}

// stillStopping is the runner's refusal err, which is also ErrStillStopping.
type stillStopping struct{ err error }

func (e stillStopping) Error() string   { return e.err.Error() }
func (e stillStopping) Unwrap() []error { return []error{ErrStillStopping, e.err} }
