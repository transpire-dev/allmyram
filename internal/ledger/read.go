// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package ledger

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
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

// FileStamp is a ledger file as a listing of the directory sees it. The
// ledger only appends to a file, which changes its size, and compression
// replaces a plain file with a compressed one of another name, so two
// listings with equal stamps saw the same lines.
type FileStamp struct {
	Name    string
	Size    int64
	ModTime int64 // nanoseconds since the epoch
}

// Stamps lists the stamps of every week file, plain and compressed, by
// name. A missing directory has none.
func (l *Ledger) Stamps() ([]FileStamp, error) {
	entries, err := os.ReadDir(l.dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var stamps []FileStamp
	for _, e := range entries {
		if weekOf(e.Name()) == "" || e.IsDir() {
			continue
		}
		info, err := e.Info()
		if errors.Is(err, fs.ErrNotExist) {
			continue // compression just replaced it
		}
		if err != nil {
			return nil, err
		}
		stamps = append(stamps, FileStamp{Name: e.Name(), Size: info.Size(), ModTime: info.ModTime().UnixNano()})
	}
	return stamps, nil
}

// Read returns the lines of every week that could hold a line at or after
// since, oldest first, from plain and compressed files. skipped counts the
// lines that were not a JSON object with a kind. unread names the files that
// could not be opened, decompressed or read to the end; the lines they gave
// before failing are kept. err is only a failure to list the directory.
func (l *Ledger) Read(since time.Time) (lines []Line, skipped int, unread []string, err error) {
	return l.readWeeks(weekOf(weekFile(since)), "")
}

// ReadBefore is Read of the weeks from since's up to, and not including,
// before's: the weeks a Read(before) leaves out.
func (l *Ledger) ReadBefore(since, before time.Time) (lines []Line, skipped int, unread []string, err error) {
	return l.readWeeks(weekOf(weekFile(since)), weekOf(weekFile(before)))
}

// readWeeks is Read of the weeks from first on and, unless end is "",
// before end.
func (l *Ledger) readWeeks(first, end string) (lines []Line, skipped int, unread []string, err error) {
	weeks, err := l.weekNames()
	if err != nil {
		return nil, 0, nil, err
	}
	for _, w := range weeks {
		if w < first || end != "" && w >= end {
			continue
		}
		// The compressed part of a week holds the older lines, so it is
		// read first. The plain file is opened before it all the same:
		// compression writes the .zst and then removes the plain file, so
		// a plain file opened first still holds its lines however the two
		// race. At worst a line is read from both, which Runs tolerates; it
		// is never lost.
		plainName, zstName := w+plainSuffix, w+compressedSuffix
		plain, perr := l.openFile(plainName)
		zst, zerr := l.openFile(zstName)
		for _, f := range []struct {
			name string
			file *os.File
			err  error
		}{{zstName, zst, zerr}, {plainName, plain, perr}} {
			n, err := readFile(f.name, f.file, f.err, &lines)
			skipped += n
			if err != nil {
				unread = append(unread, f.name)
			}
		}
	}
	return lines, skipped, unread, nil
}

// openFile opens the named ledger file, or returns nil and no error when it
// is gone, because compression just replaced it.
func (l *Ledger) openFile(name string) (*os.File, error) {
	f, err := os.OpenFile(filepath.Join(l.dir, name), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return f, err
}

// readFile appends the lines of the named ledger file f to lines, closes f,
// and returns how many lines it skipped. openErr is the error opening it
// gave, returned as it is; a nil f holds nothing.
func readFile(name string, f *os.File, openErr error, lines *[]Line) (skipped int, err error) {
	if f == nil || openErr != nil {
		return 0, openErr
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return 0, err
	}
	if !info.Mode().IsRegular() {
		return 0, fmt.Errorf("%s is not a regular ledger file", name)
	}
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
