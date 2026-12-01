// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

// Package crilog turns containerd's CRI log file for a container into resumable
// frames of job output.
package crilog

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"
)

// maxLine bounds one CRI log line, counting its prefix, content and trailing
// newline: a line of exactly maxLine bytes is accepted, one more byte is an
// error. containerd splits job output into pieces far smaller than this.
const maxLine = 64 << 10

// ErrTruncatedFinalLine reports that the log ended in a line with no newline,
// as when the container exits mid-write. Everything before it was emitted.
var ErrTruncatedFinalLine = errors.New("CRI log ends in an unterminated line")

const pollInterval = 100 * time.Millisecond

// Frame is a run of job output bytes from one stream. Offset counts job output
// bytes in that stream before Data, as a client sees them, not log-file bytes.
type Frame struct {
	Stream string `json:"stream"` // "stdout" or "stderr"
	Offset int64  `json:"offset"`
	Data   []byte `json:"data"` // base64 in JSON
}

// ParseCRILine parses one CRI log line (without its trailing newline):
// "<RFC3339Nano> <stdout|stderr> <F|P> <content>". F marks the end of a line the
// job wrote; P marks a partial chunk.
func ParseCRILine(line []byte) (stream string, partial bool, content []byte, err error) {
	rest := line
	next := func() ([]byte, bool) {
		i := bytes.IndexByte(rest, ' ')
		if i < 0 {
			return nil, false
		}
		field := rest[:i]
		rest = rest[i+1:]
		return field, true
	}
	tsField, ok := next()
	if !ok {
		return "", false, nil, fmt.Errorf("malformed CRI log line %q", line)
	}
	if _, err := time.Parse(time.RFC3339Nano, string(tsField)); err != nil {
		return "", false, nil, fmt.Errorf("malformed CRI log timestamp in %q: %w", line, err)
	}
	streamField, ok := next()
	if !ok {
		return "", false, nil, fmt.Errorf("malformed CRI log line %q", line)
	}
	switch string(streamField) {
	case "stdout", "stderr":
		stream = string(streamField)
	default:
		return "", false, nil, fmt.Errorf("unknown CRI log stream %q", streamField)
	}
	// The tag is the last field before the content; an empty written line ends
	// right after the tag's separator or at the tag itself.
	tag := rest
	if i := bytes.IndexByte(rest, ' '); i >= 0 {
		tag, content = rest[:i], rest[i+1:]
	} else {
		content = nil
	}
	switch string(tag) {
	case "F":
	case "P":
		partial = true
	default:
		return "", false, nil, fmt.Errorf("unknown CRI log tag %q", tag)
	}
	return stream, partial, content, nil
}

// ReadFrames streams the job output in the CRI log at criLog, skipping the
// first from[stream] bytes of each stream, and passes it to emit as frames. A
// partial (P) line contributes its content; a full (F) line contributes its
// content and a newline. At the end of the file it returns if follow reports
// false, after one last read that picks up anything written before follow was
// asked; otherwise it polls for more. A final line with no newline is
// reported as ErrTruncatedFinalLine, never silently dropped. It reads a bounded amount at a time.
func ReadFrames(ctx context.Context, criLog string, from map[string]int64, follow func() bool, emit func(Frame) error) error {
	return ReadFramesFlushing(ctx, criLog, from, follow, emit, func() error { return nil })
}

// ReadFramesFlushing is ReadFrames that also calls flush each time the read
// reaches the end of what the file holds: before it polls for more, and
// before it returns. A caller gathering frames into batches sends its batch
// there, so no frame waits on a file that has stopped growing. An error
// from flush ends the read with that error.
func ReadFramesFlushing(ctx context.Context, criLog string, from map[string]int64, follow func() bool, emit func(Frame) error, flush func() error) error {
	f, err := os.Open(criLog)
	if err != nil {
		return err
	}
	defer f.Close()

	r := bufio.NewReaderSize(f, maxLine)
	pos := map[string]int64{}
	var pending []byte // a line whose newline has not been written yet
	lastPass := false

	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		data, err := r.ReadSlice('\n')
		if errors.Is(err, bufio.ErrBufferFull) {
			return fmt.Errorf("CRI log line longer than %d bytes", maxLine)
		}
		if len(data) > 0 {
			pending = append(pending, data...)
			if len(pending) > maxLine {
				return fmt.Errorf("CRI log line longer than %d bytes", maxLine)
			}
		}
		if err == nil {
			if err := emitLine(bytes.TrimSuffix(pending, []byte("\n")), pos, from, emit); err != nil {
				return err
			}
			pending = pending[:0]
			continue
		}
		if !errors.Is(err, io.EOF) {
			return err
		}
		if err := flush(); err != nil {
			return err
		}
		if lastPass {
			if len(pending) > 0 {
				return fmt.Errorf("%w: %d bytes without a newline", ErrTruncatedFinalLine, len(pending))
			}
			return nil
		}
		if !follow() {
			lastPass = true
			continue
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(pollInterval):
		}
	}
}

func emitLine(line []byte, pos, from map[string]int64, emit func(Frame) error) error {
	stream, partial, content, err := ParseCRILine(line)
	if err != nil {
		return err
	}
	chunk := content
	if !partial {
		chunk = append(append(make([]byte, 0, len(content)+1), content...), '\n')
	}
	start := pos[stream]
	end := start + int64(len(chunk))
	pos[stream] = end
	skip := from[stream]
	if end <= skip {
		return nil
	}
	if start < skip {
		chunk = chunk[skip-start:]
		start = skip
	}
	// emit may retain Data, so hand it its own copy.
	return emit(Frame{Stream: stream, Offset: start, Data: append([]byte(nil), chunk...)})
}
