// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

// Package shipper sends the runner's telemetry to the sink.
package shipper

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Kind is the OTLP signal a record belongs to. A batch holds one kind.
type Kind uint8

const (
	Logs    Kind = 1
	Metrics Kind = 2
)

// Path is the kind's name in OTLP's endpoint, /v1/<path>.
func (k Kind) Path() string {
	switch k {
	case Logs:
		return "logs"
	case Metrics:
		return "metrics"
	}
	return ""
}

// BufferOptions configures a Buffer. Zero fields take the defaults.
type BufferOptions struct {
	Dir        string        // where spill.0 and spill.1 live
	RAMBytes   int64         // spill once the records in RAM pass this (1 MiB)
	SpillAfter time.Duration // spill once a record waits this long unconfirmed (30 s)
	SpillCap   int64         // the two spill files together hold at most this (64 MiB)
	Now        func() time.Time
}

// Stats describes what the buffer holds.
type Stats struct {
	RAMBytes int64
	// SpillBytes is the disk the spill files use, including confirmed bytes
	// of a file not yet deleted.
	SpillBytes int64
	// OldestAge is how long the oldest unconfirmed record has waited. With
	// records on disk it is approximate: it counts from the first record
	// written to the draining file, so it is overstated once part of that
	// file is confirmed, and for a file left by a previous process it comes
	// from the file's mtime, so it can be understated.
	OldestAge time.Duration
	Dropped   int64 // records dropped at the cap since the last TakeDropped
}

// Batch is the oldest run of same-kind records, concatenated.
type Batch struct {
	Kind Kind
	Body []byte
	seq  uint64
}

// Buffer holds telemetry records until the sink confirms them. Records live
// in RAM while the sink keeps up. When it falls behind, they spill to disk:
// the sender drains one file while new records append to the other, and
// when both are empty the buffer returns to RAM. Records always leave in the
// order they were added.
//
// Many goroutines may Add; one sender calls Next and Confirm.
type Buffer struct {
	dir        string
	ramLimit   int64
	spillAfter time.Duration
	fileCap    int64 // SpillCap/2: each file's share
	now        func() time.Time
	ready      chan struct{}

	mu       sync.Mutex
	ram      []ramRecord // RAM mode only
	ramBytes int64
	// In spill mode draining is never nil, and every record is in a file:
	// the oldest in draining, which the sender reads, and the newer in
	// active, which takes new records.
	draining *spillFile
	active   *spillFile
	nextSeq  uint64
	sent     *sentBatch // what the latest Next returned
	dropped  int64
}

type ramRecord struct {
	kind  Kind
	data  []byte
	added time.Time
}

// spillFile is one spill file: records of [kind byte][uvarint length][bytes].
type spillFile struct {
	f          *os.File
	name       string
	size       int64 // bytes of complete records
	records    int64
	read       int64 // confirmed bytes from the start
	readCount  int64 // confirmed records
	firstAdded time.Time
}

func (s *spillFile) unread() bool { return s.read < s.size }

// sentBatch says where the records of the latest batch are, so Confirm can
// remove them: the first count records in RAM when file is nil, otherwise
// the bytes [start, end) of file.
type sentBatch struct {
	seq        uint64
	count      int64
	file       *spillFile
	start, end int64
}

// OpenBuffer creates o.Dir and loads any spill files a previous process
// left there, oldest first, as records to send. RAMBytes may not pass
// SpillCap/2, so the first spill fits in its file's share of the cap.
func OpenBuffer(o BufferOptions) (*Buffer, error) {
	if o.RAMBytes == 0 {
		o.RAMBytes = 1 << 20
	}
	if o.SpillAfter == 0 {
		o.SpillAfter = 30 * time.Second
	}
	if o.SpillCap == 0 {
		o.SpillCap = 64 << 20
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.RAMBytes > o.SpillCap/2 {
		return nil, fmt.Errorf("shipper: RAM buffer of %d bytes is more than half the %d byte spill cap", o.RAMBytes, o.SpillCap)
	}
	if err := os.MkdirAll(o.Dir, 0o700); err != nil {
		return nil, err
	}
	b := &Buffer{
		dir:        o.Dir,
		ramLimit:   o.RAMBytes,
		spillAfter: o.SpillAfter,
		fileCap:    o.SpillCap / 2,
		now:        o.Now,
		ready:      make(chan struct{}, 1),
	}
	var left []*spillFile
	var mtimes []time.Time
	for _, name := range []string{"spill.0", "spill.1"} {
		s, mtime, err := loadSpillFile(filepath.Join(o.Dir, name))
		if err != nil {
			b.closeFiles(left...)
			return nil, err
		}
		if s != nil {
			left = append(left, s)
			mtimes = append(mtimes, mtime)
		}
	}
	// The draining file was last written before the active one started.
	if len(left) == 2 && mtimes[1].Before(mtimes[0]) {
		left[0], left[1] = left[1], left[0]
	}
	if len(left) > 0 {
		b.draining = left[0]
	}
	if len(left) > 1 {
		b.active = left[1]
	}
	return b, nil
}

// loadSpillFile opens a leftover spill file, cutting off an incomplete
// final record. It returns nil when there is no file or no complete record.
func loadSpillFile(path string) (*spillFile, time.Time, error) {
	f, err := os.OpenFile(path, os.O_RDWR, 0o600)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, time.Time{}, nil
	}
	if err != nil {
		return nil, time.Time{}, err
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, time.Time{}, err
	}
	s := &spillFile{f: f, name: path, firstAdded: info.ModTime()}
	r := bufio.NewReader(io.NewSectionReader(f, 0, info.Size()))
	for {
		_, n, hdr, err := readHeader(r)
		if err != nil || n > uint64(info.Size()-s.size) {
			break
		}
		if _, err := r.Discard(int(n)); err != nil {
			break
		}
		s.size += int64(hdr) + int64(n)
		s.records++
	}
	if s.records == 0 {
		f.Close()
		return nil, time.Time{}, os.Remove(path)
	}
	if s.size < info.Size() {
		if err := f.Truncate(s.size); err != nil {
			f.Close()
			return nil, time.Time{}, err
		}
	}
	return s, info.ModTime(), nil
}

// readHeader reads a spilled record's kind and length. hdr is the header's
// size in bytes.
func readHeader(r *bufio.Reader) (k Kind, n uint64, hdr int, err error) {
	c, err := r.ReadByte()
	if err != nil {
		return 0, 0, 0, err
	}
	k = Kind(c)
	if k != Logs && k != Metrics {
		return 0, 0, 0, errors.New("shipper: spill record of unknown kind")
	}
	n, err = binary.ReadUvarint(r)
	if err != nil {
		return 0, 0, 0, err
	}
	return k, n, 1 + uvarintLen(n), nil
}

func uvarintLen(n uint64) int {
	var buf [binary.MaxVarintLen64]byte
	return binary.PutUvarint(buf[:], n)
}

// Add appends a record. It never blocks on the sink; past the spill cap the
// oldest records are dropped and counted. The buffer keeps rec itself, so
// the caller must not modify it afterwards.
func (b *Buffer) Add(k Kind, rec []byte) {
	b.mu.Lock()
	now := b.now()
	if b.draining != nil {
		b.appendSpill(k, rec, now)
	} else {
		b.ram = append(b.ram, ramRecord{kind: k, data: rec, added: now})
		b.ramBytes += int64(len(rec))
		b.spillIfBehind()
	}
	b.mu.Unlock()
	select {
	case b.ready <- struct{}{}:
	default:
	}
}

// Ready receives after an Add.
func (b *Buffer) Ready() <-chan struct{} { return b.ready }

// spillIfBehind moves the RAM records to a spill file once they pass
// RAMBytes or the oldest has waited SpillAfter.
func (b *Buffer) spillIfBehind() {
	if len(b.ram) == 0 {
		return
	}
	if b.ramBytes <= b.ramLimit && b.now().Sub(b.ram[0].added) < b.spillAfter {
		return
	}
	b.spillRAM()
}

// SpillRAM writes the records held in RAM to a spill file, which the next
// process to open the buffer sends. Call it once the sender has stopped.
func (b *Buffer) SpillRAM() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.spillRAM()
}

// spillRAM moves every RAM record to a spill file. b.mu must be held.
func (b *Buffer) spillRAM() {
	if len(b.ram) == 0 {
		return
	}
	ram, sent := b.ram, b.sent
	b.ram, b.ramBytes = nil, 0
	var sentEnd int64
	for i, r := range ram {
		if !b.appendSpill(r.kind, r.data, r.added) {
			sent = nil // its records are no longer where it says
		}
		if sent != nil && sent.file == nil && int64(i+1) == sent.count {
			sentEnd = b.active.size
		}
	}
	if sent != nil && sent.file == nil {
		sent.file, sent.start, sent.end = b.active, 0, sentEnd
	}
	b.sent = sent
	// The file just written is the oldest: drain it, and send new records
	// to the other.
	b.settle()
}

// appendSpill writes a record to the active spill file, starting it if
// needed. When the active file has used its half of the cap while the
// draining file still holds records, the draining file's records are
// dropped and the files swap. A record that can't be written is dropped.
func (b *Buffer) appendSpill(k Kind, rec []byte, added time.Time) bool {
	encoded := make([]byte, 0, 1+binary.MaxVarintLen64+len(rec))
	encoded = append(encoded, byte(k))
	encoded = binary.AppendUvarint(encoded, uint64(len(rec)))
	encoded = append(encoded, rec...)

	if b.active != nil && b.active.size+int64(len(encoded)) > b.fileCap && b.draining != nil {
		b.dropDraining()
		b.draining, b.active = b.active, nil
	}
	if b.active == nil {
		name := "spill.0"
		if b.draining != nil && filepath.Base(b.draining.name) == name {
			name = "spill.1"
		}
		path := filepath.Join(b.dir, name)
		f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_TRUNC, 0o600)
		if err != nil {
			b.dropped++
			return false
		}
		b.active = &spillFile{f: f, name: path, firstAdded: added}
	}
	// WriteAt the known end, so a failed partial write is overwritten by the
	// next record rather than left in the middle of the file.
	if _, err := b.active.f.WriteAt(encoded, b.active.size); err != nil {
		b.dropped++
		return false
	}
	b.active.size += int64(len(encoded))
	b.active.records++
	return true
}

// dropDraining discards the draining file and counts its unconfirmed
// records as dropped.
func (b *Buffer) dropDraining() {
	b.dropped += b.draining.records - b.draining.readCount
	if b.sent != nil && b.sent.file == b.draining {
		b.sent = nil
	}
	b.removeFile(b.draining)
	b.draining = nil
}

func (b *Buffer) removeFile(s *spillFile) {
	s.f.Close()
	os.Remove(s.name)
}

// settle deletes fully confirmed files and keeps the draining file the
// oldest one with records. With nothing left on disk the buffer is back in
// RAM mode.
func (b *Buffer) settle() {
	if b.draining != nil && !b.draining.unread() {
		b.removeFile(b.draining)
		b.draining = nil
	}
	if b.draining == nil && b.active != nil {
		if b.active.unread() {
			b.draining = b.active
		} else {
			b.removeFile(b.active)
		}
		b.active = nil
	}
}

// Next returns the oldest run of same-kind records, concatenated, at most
// maxBytes long; a single larger record comes alone. It removes nothing:
// calling it again before Confirm returns the same records.
func (b *Buffer) Next(maxBytes int) (Batch, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.draining == nil {
		b.spillIfBehind()
	}
	if b.draining == nil {
		return b.nextFromRAM(maxBytes)
	}
	for b.draining != nil {
		batch, ok, err := b.nextFromFile(maxBytes)
		if err == nil {
			return batch, ok
		}
		// An unreadable file can't be sent; drop it and go on to the next.
		b.dropDraining()
		b.settle()
	}
	return b.nextFromRAM(maxBytes)
}

func (b *Buffer) nextFromRAM(maxBytes int) (Batch, bool) {
	if len(b.ram) == 0 {
		return Batch{}, false
	}
	kind := b.ram[0].kind
	var body []byte
	var count int64
	for _, r := range b.ram {
		if count > 0 && (r.kind != kind || len(body)+len(r.data) > maxBytes) {
			break
		}
		body = append(body, r.data...)
		count++
	}
	b.nextSeq++
	b.sent = &sentBatch{seq: b.nextSeq, count: count}
	return Batch{Kind: kind, Body: body, seq: b.nextSeq}, true
}

func (b *Buffer) nextFromFile(maxBytes int) (Batch, bool, error) {
	s := b.draining
	r := bufio.NewReader(io.NewSectionReader(s.f, s.read, s.size-s.read))
	var kind Kind
	var body []byte
	var count int64
	end := s.read
	for end < s.size {
		k, n, hdr, err := readHeader(r)
		if err != nil {
			return Batch{}, false, err
		}
		if count > 0 && (k != kind || len(body)+int(n) > maxBytes) {
			break
		}
		kind = k
		start := len(body)
		body = append(body, make([]byte, n)...)
		if _, err := io.ReadFull(r, body[start:]); err != nil {
			return Batch{}, false, err
		}
		end += int64(hdr) + int64(n)
		count++
	}
	b.nextSeq++
	b.sent = &sentBatch{seq: b.nextSeq, count: count, file: s, start: s.read, end: end}
	return Batch{Kind: kind, Body: body, seq: b.nextSeq}, true, nil
}

// Confirm removes the batch's records. It also discards a batch the sink
// rejected. A batch whose records were dropped meanwhile changes nothing.
func (b *Buffer) Confirm(batch Batch) {
	b.mu.Lock()
	defer b.mu.Unlock()
	sent := b.sent
	if sent == nil || sent.seq != batch.seq {
		return
	}
	b.sent = nil
	if sent.file == nil {
		for _, r := range b.ram[:sent.count] {
			b.ramBytes -= int64(len(r.data))
		}
		b.ram = b.ram[sent.count:]
		return
	}
	if sent.file.read != sent.start {
		return
	}
	sent.file.read = sent.end
	sent.file.readCount += sent.count
	b.settle()
}

// Stats reports what the buffer holds.
func (b *Buffer) Stats() Stats {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := Stats{RAMBytes: b.ramBytes, Dropped: b.dropped}
	for _, f := range []*spillFile{b.draining, b.active} {
		if f != nil {
			s.SpillBytes += f.size
		}
	}
	switch {
	case b.draining != nil:
		s.OldestAge = b.now().Sub(b.draining.firstAdded)
	case len(b.ram) > 0:
		s.OldestAge = b.now().Sub(b.ram[0].added)
	}
	return s
}

// TakeDropped returns the count of records dropped since the last call and
// resets it.
func (b *Buffer) TakeDropped() int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := b.dropped
	b.dropped = 0
	return n
}

// Clear drops every record, without counting them, and deletes both spill
// files.
func (b *Buffer) Clear() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.closeFiles(b.draining, b.active)
	b.draining, b.active = nil, nil
	b.ram, b.ramBytes, b.sent = nil, 0, nil
	var errs []error
	for _, name := range []string{"spill.0", "spill.1"} {
		err := os.Remove(filepath.Join(b.dir, name))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (b *Buffer) closeFiles(files ...*spillFile) {
	for _, s := range files {
		if s != nil {
			s.f.Close()
		}
	}
}
