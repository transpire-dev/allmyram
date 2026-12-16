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

	// For the tests: files ReadNew opened, and bytes of lines read from
	// them. Checking a place's remembered bytes is not counted.
	opens, bytesRead atomic.Int64
}

// place is how far a file has been read. offset is just past its last whole
// line read, or past the part read of a line being skipped. size is how much
// of the file the last read saw, so a file that has not grown since, even
// one ending in a partial line, is not opened again. info is the file it
// was, and before is the file's last bytes ahead of offset, at most
// beforeBytes of them: a file compressed and recreated between two reads is
// known for another file by either. info alone is not enough, as a
// filesystem may give the new file the old one's number (ext4 does).
type place struct {
	offset, size int64
	skipping     bool // offset is inside a line longer than maxRead
	info         fs.FileInfo
	before       []byte
}

// beforeBytes is how much of a file a place remembers. A ledger line carries
// its time to the nanosecond and its run's key, so another file does not
// hold the same bytes at the same place.
const beforeBytes = 64

// Tail starts at each plain week file's present size, so it gives only lines
// appended from now on.
func (l *Ledger) Tail() *Tail {
	t := &Tail{dir: l.dir, files: map[string]place{}}
	present, _ := t.plainFiles()
	for name, info := range present {
		t.files[name] = place{offset: info.Size(), size: info.Size(), info: info, before: lastBytes(filepath.Join(t.dir, name), info.Size())}
	}
	return t
}

// lastBytes reads the at most beforeBytes of the named file that end at
// offset. A file it cannot read has none, and is then known only by its
// info.
func lastBytes(path string, offset int64) []byte {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	b := make([]byte, min(offset, beforeBytes))
	if _, err := f.ReadAt(b, offset-int64(len(b))); err != nil {
		return nil
	}
	return b
}

// remember returns the at most beforeBytes that now end at a place's offset:
// read is what was just read up to it, and before what the place held.
func remember(before, read []byte) []byte {
	if len(read) >= beforeBytes {
		return slices.Clone(read[len(read)-beforeBytes:])
	}
	b := append(slices.Clone(before), read...)
	return b[max(0, len(b)-beforeBytes):]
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
		p.info = info
		if info.Size() > p.size {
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
	if len(p.before) > 0 {
		// Another file under this name: read it from the start.
		held := make([]byte, len(p.before))
		if _, err := f.ReadAt(held, p.offset-int64(len(held))); err != nil || !bytes.Equal(held, p.before) {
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
				p.before = remember(p.before, b[:i+1])
				p.skipping = false
				continue // read what follows the line from its own place
			}
			p.offset += int64(k)
			p.before = remember(p.before, b)
		case end > 0:
			addLines(b[:end], n)
			p.offset += int64(end)
			p.before = remember(p.before, b[:end])
		case k == len(buf):
			// A line has not ended within maxRead: skip past it.
			n.Skipped++
			p.offset += int64(k)
			p.before = remember(p.before, b)
			p.skipping = true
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
