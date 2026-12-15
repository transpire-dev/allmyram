// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package ledger

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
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
	if w, ok := strings.CutSuffix(name, compressedSuffix); ok {
		return w
	}
	w, _ := strings.CutSuffix(name, plainSuffix)
	if w == name {
		return ""
	}
	return w
}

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
// lines that were not a JSON object with a kind.
func (l *Ledger) Read(since time.Time) (lines []Line, skipped int, err error) {
	weeks, err := l.weekNames()
	if err != nil {
		return nil, 0, err
	}
	first := weekOf(weekFile(since))
	for _, w := range weeks {
		if w < first {
			continue
		}
		// The compressed part of a week holds the older lines.
		for _, name := range []string{w + compressedSuffix, w + plainSuffix} {
			n, err := l.readFile(name, &lines)
			if err != nil {
				return nil, 0, err
			}
			skipped += n
		}
	}
	return lines, skipped, nil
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
	sc := bufio.NewScanner(r)
	sc.Buffer(nil, MaxLineBytes)
	for sc.Scan() {
		raw := sc.Bytes()
		if len(raw) == 0 {
			continue
		}
		var line Line
		if json.Unmarshal(raw, &line) != nil || line.Kind == "" {
			skipped++
			continue
		}
		*lines = append(*lines, line)
	}
	return skipped, sc.Err()
}
