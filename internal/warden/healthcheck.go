// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package warden

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"strings"
	"unicode/utf8"

	"allmyram.org/internal/crilog"
	"allmyram.org/job"
)

// healthcheckArgv is the command a healthcheck runs, as Compose runs it:
// ["CMD", argv...] runs argv, and ["CMD-SHELL", script] runs the script
// under /bin/sh -c. job.Validate has checked the test's form.
func healthcheckArgv(h job.Healthcheck) []string {
	if h.Test[0] == "CMD-SHELL" {
		return []string{"/bin/sh", "-c", h.Test[1]}
	}
	return h.Test[1:]
}

// capText returns b as valid UTF-8 text of at most limit bytes: its start, or
// with keepEnd its end, cut at a character boundary. Invalid bytes become
// U+FFFD before the cut, so JSON carries the text without growing it.
func capText(b []byte, limit int, keepEnd bool) string {
	s := strings.ToValidUTF8(string(b), "\uFFFD")
	if len(s) <= limit {
		return s
	}
	if keepEnd {
		start := len(s) - limit
		for start < len(s) && !utf8.RuneStart(s[start]) {
			start++
		}
		return s[start:]
	}
	end := limit
	for end > 0 && !utf8.RuneStart(s[end]) {
		end--
	}
	return s[:end]
}

// logTailReadBytes is how much of the end of a CRI log logTail reads. CRI
// adds about 40 bytes of framing to each line, so this holds far more than
// MaxReportBytes of text for all but the shortest lines.
const logTailReadBytes = 64 << 10

// logTail returns the end of the text in the CRI log file at path, at most
// limit bytes: each line's content without its timestamp, stream and tag,
// partial lines joined. A line cut by where the read starts, a line not yet
// finished, and a line that isn't CRI's are left out.
func logTail(path string, limit int) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("warden: log tail: %w", err)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return "", fmt.Errorf("warden: log tail: %w", err)
	}
	off := fi.Size() - logTailReadBytes
	if off < 0 {
		off = 0
	}
	buf := make([]byte, fi.Size()-off)
	n, err := f.ReadAt(buf, off)
	if err != nil && err != io.EOF {
		return "", fmt.Errorf("warden: log tail: %w", err)
	}
	lines := bytes.Split(buf[:n], []byte("\n"))
	// The last piece follows the last newline: empty, or a line not yet
	// finished.
	lines = lines[:len(lines)-1]
	if off > 0 && len(lines) > 0 {
		lines = lines[1:] // starts mid-line
	}
	var text []byte
	for _, line := range lines {
		_, partial, content, err := crilog.ParseCRILine(line)
		if err != nil {
			continue
		}
		text = append(text, content...)
		if !partial {
			text = append(text, '\n')
		}
	}
	return capText(text, limit, true), nil
}
