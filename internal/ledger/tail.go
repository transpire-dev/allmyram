// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package ledger

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
)

// maxRead caps one read of a file. A line that has not ended within it of
// the file's place is skipped past, so a writer that never finishes a line
// cannot make every change reread a growing tail. Ledger lines are at most
// MaxLineBytes.
const maxRead = 1 << 20

// NewLines is what one ReadNew found.
type NewLines struct {
	Lines   []Line
	Skipped int // lines that were not a JSON object with a kind, or too long
	// Unread names the files that could not be read, or the ledger
	// directory's own name when it could not be listed; each is tried
	// again on the next change.
	Unread []string
}

// Tail reads the lines appended to the ledger's plain week files since it
// last read them. It is not safe for concurrent use.
type Tail struct {
	dir   string
	files map[string]place // by name, the plain week files it has a place in

	// For the tests: files ReadNew opened, and bytes read from them at
	// their places. Reading a file's start to know it is not counted.
	opens, bytesRead atomic.Int64
}

// place is how far a file has been read. offset is just past its last whole
// line read, or past the part read of a line being skipped. size is how much
// of the file the last read saw, so a file that has not grown since, even
// one ending in a partial line, is not opened again. info is the file it
// was, and start is the file's first bytes, at most startBytes of them: a
// file compressed and recreated between two reads is known for another file
// by either. info alone is not enough, as a filesystem may give the new file
// the old one's number (ext4 does).
type place struct {
	offset, size int64
	skipping     bool // offset is inside a line longer than maxRead
	info         fs.FileInfo
	start        []byte
}

// startBytes is how much of a file's start a place remembers. A ledger line
// begins with its kind, its time to the nanosecond and its run's key, all
// within startBytes, so another file does not start with the same bytes.
const startBytes = 128

// Tail starts at each plain week file's present size, so it gives only lines
// appended from now on.
func (l *Ledger) Tail() *Tail {
	t := &Tail{dir: l.dir, files: map[string]place{}}
	present, _ := t.plainFiles()
	for name, info := range present {
		p := place{offset: info.Size(), size: info.Size(), info: info}
		if f, err := os.Open(filepath.Join(t.dir, name)); err == nil {
			p.start = startOf(f, info.Size())
			f.Close()
		}
		t.files[name] = p
	}
	return t
}

// startOf reads the first bytes of f, at most startBytes and no more than
// upTo. A file it cannot read has none, and is then known only by its info.
func startOf(f *os.File, upTo int64) []byte {
	b := make([]byte, min(upTo, startBytes))
	if _, err := f.ReadAt(b, 0); err != nil {
		return nil
	}
	return b
}

// plainFiles lists the plain week files in the directory with what lstat
// says of them. A missing directory has none.
func (t *Tail) plainFiles() (map[string]fs.FileInfo, error) {
	entries, err := os.ReadDir(t.dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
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
	return files, nil
}

// ReadNew lists the directory once, then reads only the plain files that
// grew, each from its place. It forgets a file that is gone, and reads one
// that is shorter than it was, or is another file, from the start. Each
// file is read up to its last newline; a partial line is left for the next
// read. Compressed files are not read: compression only moves lines already
// read. A directory it cannot list keeps every place.
func (t *Tail) ReadNew() NewLines {
	var n NewLines
	present, err := t.plainFiles()
	if err != nil {
		n.Unread = []string{filepath.Base(t.dir)}
		return n
	}
	for name := range t.files {
		if _, ok := present[name]; !ok {
			delete(t.files, name)
		}
	}
	// Week names sort by date, so older lines come first.
	for _, name := range slices.Sorted(maps.Keys(present)) {
		info := present[name]
		p, known := t.files[name]
		if !known || info.Size() < p.size || !os.SameFile(info, p.info) {
			p = place{}
		}
		// A write that left the size as it was is not an append.
		rewritten := known && info.Size() == p.size && p.size > 0 && !info.ModTime().Equal(p.info.ModTime())
		p.info = info
		if info.Size() > p.size || rewritten {
			var err error
			if p, err = t.readFrom(name, p, &n); err != nil {
				n.Unread = append(n.Unread, name)
			}
		}
		t.files[name] = p
	}
	return n
}

// readFrom adds the whole lines of the named file from p on to n, at most
// maxRead at a time, and returns the place they lead to. After an error the
// place keeps what was read before it, and its size is unchanged, so the
// file is read again on the next change.
func (t *Tail) readFrom(name string, p place, n *NewLines) (place, error) {
	t.opens.Add(1)
	f, err := os.Open(filepath.Join(t.dir, name))
	if err != nil {
		return p, err
	}
	defer f.Close()
	if len(p.start) > 0 {
		// Another file under this name: read it from the start.
		if now := startOf(f, int64(len(p.start))); !bytes.Equal(now, p.start) {
			p = place{info: p.info}
		}
	}
	buf := make([]byte, maxRead)
	for {
		at := p.offset
		k, err := f.ReadAt(buf, at)
		t.bytesRead.Add(int64(k))
		if err != nil && !errors.Is(err, io.EOF) {
			return p, err
		}
		b := buf[:k]
		switch end := bytes.LastIndexByte(b, '\n') + 1; {
		case p.skipping:
			if i := bytes.IndexByte(b, '\n'); i >= 0 {
				p.offset += int64(i + 1)
				p.skipping = false
				continue // read what follows the line from its own place
			}
			p.offset += int64(k)
		case end > 0:
			addLines(b[:end], n)
			p.offset += int64(end)
		case k == len(buf):
			// A line has not ended within maxRead: skip past it.
			n.Skipped++
			p.offset += int64(k)
			p.skipping = true
		}
		if len(p.start) < startBytes && p.offset > int64(len(p.start)) {
			p.start = startOf(f, p.offset)
		}
		if err != nil { // io.EOF: read to the end
			p.size = at + int64(k)
			return p, nil
		}
	}
}

// addLines adds the lines of b, each ending in a newline, to n, skipping as
// Ledger.Read does those that are too long or are not a JSON object with a
// kind.
func addLines(b []byte, n *NewLines) {
	for raw := range bytes.Lines(b) {
		if len(raw) > MaxLineBytes {
			n.Skipped++
			continue
		}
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
}
