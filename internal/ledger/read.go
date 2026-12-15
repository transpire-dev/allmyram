// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package ledger

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/klauspost/compress/zstd"
)

const (
	plainSuffix      = ".jsonl"
	compressedSuffix = ".jsonl.zst"
)

// weekOf is the name a ledger file has before its suffix, "2026-W50", or ""
// when name is not a ledger file.
func weekOf(name string) string {
	w, ok := strings.CutSuffix(name, compressedSuffix)
	if !ok {
		w, ok = strings.CutSuffix(name, plainSuffix)
	}
	if !ok || !weekName.MatchString(w) {
		return ""
	}
	return w
}

var weekName = regexp.MustCompile(`^\d{4}-W\d{2}$`)

// weekNames lists the weeks that have a file in the ledger directory, oldest
// first. Zero-padded names sort by date. A missing directory has no weeks.
func (l *Ledger) weekNames() ([]string, error) {
	entries, err := os.ReadDir(l.dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var weeks []string
	for _, e := range entries {
		if w := weekOf(e.Name()); w != "" && !e.IsDir() {
			weeks = append(weeks, w)
		}
	}
	slices.Sort(weeks)
	return slices.Compact(weeks), nil
}

// Read returns the lines of every week that could hold a line at or after
// since, oldest first, from plain and compressed files. skipped counts the
// lines that were not a JSON object with a kind. unread names the files that
// could not be opened, decompressed or read to the end; the lines they gave
// before failing are kept. err is only a failure to list the directory.
func (l *Ledger) Read(since time.Time) (lines []Line, skipped int, unread []string, err error) {
	weeks, err := l.weekNames()
	if err != nil {
		return nil, 0, nil, err
	}
	first := weekOf(weekFile(since))
	for _, w := range weeks {
		if w < first {
			continue
		}
		// The compressed part of a week holds the older lines.
		for _, name := range []string{w + compressedSuffix, w + plainSuffix} {
			n, err := l.readFile(name, &lines)
			skipped += n
			if err != nil {
				unread = append(unread, name)
			}
		}
	}
	return lines, skipped, unread, nil
}

// readFile appends the lines of the named ledger file to lines and returns how
// many it skipped. A file that is gone, because compression just replaced it,
// holds nothing.
func (l *Ledger) readFile(name string, lines *[]Line) (skipped int, err error) {
	f, err := os.Open(filepath.Join(l.dir, name))
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	defer f.Close()
	var r io.Reader = f
	if strings.HasSuffix(name, compressedSuffix) {
		zr, err := zstd.NewReader(f)
		if err != nil {
			return 0, err
		}
		defer zr.Close()
		r = zr
	}
	br := bufio.NewReaderSize(r, MaxLineBytes)
	for {
		raw, err := br.ReadSlice('\n')
		tooLong := errors.Is(err, bufio.ErrBufferFull)
		if tooLong {
			// Drop the rest of an oversized line; it counts once.
			for errors.Is(err, bufio.ErrBufferFull) {
				_, err = br.ReadSlice('\n')
			}
			skipped++
			raw = nil
		}
		if err != nil && !errors.Is(err, io.EOF) {
			return skipped, err
		}
		if raw = bytes.TrimSpace(raw); len(raw) > 0 {
			var line Line
			if json.Unmarshal(raw, &line) != nil || line.Kind == "" {
				skipped++
			} else {
				*lines = append(*lines, line)
			}
		}
		if err != nil {
			return skipped, nil
		}
	}
}
