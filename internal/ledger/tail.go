// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package ledger

import (
	"bytes"
	"encoding/json"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
)

// NewLines is what one ReadNew found.
type NewLines struct {
	Lines   []Line
	Skipped int      // lines that were not a JSON object with a kind
	Unread  []string // files that could not be read; tried again on the next change
}

// Tail reads the lines appended to the ledger's plain week files since it
// last read them. It is not safe for concurrent use.
type Tail struct {
	dir   string
	files map[string]place // by name, the plain week files it has a place in

	// For the tests: files opened, and bytes read from them.
	opens, bytesRead atomic.Int64
}

// place is how far a file has been read: offset is just past its last whole
// line read. info is the file it was, so one compressed and recreated
// between two reads is known for another file.
type place struct {
	offset int64
	info   fs.FileInfo
}

// Tail starts at each plain week file's present size, so it gives only lines
// appended from now on.
func (l *Ledger) Tail() *Tail {
	t := &Tail{dir: l.dir, files: map[string]place{}}
	for name, info := range t.plainFiles() {
		t.files[name] = place{offset: info.Size(), info: info}
	}
	return t
}

// plainFiles lists the plain week files in the directory with what lstat
// says of them. A directory it cannot list has none.
func (t *Tail) plainFiles() map[string]fs.FileInfo {
	entries, _ := os.ReadDir(t.dir)
	files := map[string]fs.FileInfo{}
	for _, e := range entries {
		name := e.Name()
		if !e.Type().IsRegular() || weekOf(name) == "" || strings.HasSuffix(name, compressedSuffix) {
			continue
		}
		if info, err := e.Info(); err == nil {
			files[name] = info
		}
	}
	return files
}

// ReadNew lists the directory once, then reads only the plain files that
// grew, each from its place. It forgets a file that is gone, and reads one
// that is shorter than its place, or is another file, from the start. Each
// file is read up to its last newline; a partial line is left for the next
// read. Compressed files are not read: compression only moves lines already
// read.
func (t *Tail) ReadNew() NewLines {
	var n NewLines
	present := t.plainFiles()
	for name := range t.files {
		if _, ok := present[name]; !ok {
			delete(t.files, name)
		}
	}
	// Week names sort by date, so older lines come first.
	for _, name := range slices.Sorted(maps.Keys(present)) {
		info := present[name]
		p, known := t.files[name]
		if !known || info.Size() < p.offset || !os.SameFile(info, p.info) {
			p = place{}
		}
		p.info = info
		if info.Size() > p.offset {
			read, err := t.readFrom(name, p.offset, &n)
			if err != nil {
				n.Unread = append(n.Unread, name)
			}
			p.offset += read
		}
		t.files[name] = p
	}
	return n
}

// readFrom adds the whole lines of the named file from offset on to n, and
// returns how many bytes they took. On an error it adds nothing and
// returns 0, so the file keeps its place.
func (t *Tail) readFrom(name string, offset int64, n *NewLines) (int64, error) {
	t.opens.Add(1)
	f, err := os.Open(filepath.Join(t.dir, name))
	if err != nil {
		return 0, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.NewSectionReader(f, offset, 1<<62))
	t.bytesRead.Add(int64(len(b)))
	if err != nil {
		return 0, err
	}
	end := bytes.LastIndexByte(b, '\n') + 1
	for raw := range bytes.Lines(b[:end]) {
		raw = bytes.TrimSpace(raw)
		if len(raw) == 0 {
			continue
		}
		var line Line
		if json.Unmarshal(raw, &line) != nil || line.Kind == "" {
			n.Skipped++
			continue
		}
		n.Lines = append(n.Lines, line)
	}
	return int64(end), nil
}
