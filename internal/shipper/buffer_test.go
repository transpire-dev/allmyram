// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package shipper

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// open returns a Buffer in a fresh directory unless o names one. The
// directory is a level below t.TempDir() so OpenBuffer must create it.
func open(t *testing.T, o BufferOptions) *Buffer {
	t.Helper()
	if o.Dir == "" {
		o.Dir = filepath.Join(t.TempDir(), "telemetry")
	}
	b, err := OpenBuffer(o)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// dirBytes is the total size of the files in dir.
func dirBytes(t *testing.T, dir string) int64 {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var n int64
	for _, e := range entries {
		info, err := e.Info()
		if err != nil {
			t.Fatal(err)
		}
		n += info.Size()
	}
	return n
}

func dirNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func exists(t *testing.T, path string) bool {
	t.Helper()
	_, err := os.Stat(path)
	if err == nil {
		return true
	}
	if !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return false
}

// clock is a fake time source for BufferOptions.Now.
type clock struct{ t time.Time }

func newClock() *clock                   { return &clock{t: time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)} }
func (c *clock) now() time.Time          { return c.t }
func (c *clock) advance(d time.Duration) { c.t = c.t.Add(d) }

// rec is a record whose bytes say which one it is, so order can be checked.
func rec(i int) []byte { return []byte(fmt.Sprintf("<%04d>", i)) }

// drainAll sends every batch and confirms it, returning the bodies in order.
func drainAll(t *testing.T, b *Buffer, maxBytes int) []Batch {
	t.Helper()
	var out []Batch
	for {
		batch, ok := b.Next(maxBytes)
		if !ok {
			return out
		}
		out = append(out, batch)
		b.Confirm(batch)
		if len(out) > 100000 {
			t.Fatal("buffer never empties")
		}
	}
}

func joined(batches []Batch) string {
	var s []byte
	for _, b := range batches {
		s = append(s, b.Body...)
	}
	return string(s)
}

func want(from, to int) string {
	var s []byte
	for i := from; i < to; i++ {
		s = append(s, rec(i)...)
	}
	return string(s)
}

func TestKindPath(t *testing.T) {
	if Logs.Path() != "logs" || Metrics.Path() != "metrics" {
		t.Fatalf("paths are %q and %q", Logs.Path(), Metrics.Path())
	}
}

func TestAddNextConfirmInTurn(t *testing.T) {
	b := open(t, BufferOptions{})
	for i := 0; i < 1000; i++ {
		b.Add(Metrics, rec(i))
		batch, ok := b.Next(1 << 20)
		if !ok {
			t.Fatal("no batch after Add")
		}
		if string(batch.Body) != string(rec(i)) {
			t.Fatalf("batch %d is %q", i, batch.Body)
		}
		b.Confirm(batch)
	}
	if _, ok := b.Next(1 << 20); ok {
		t.Fatal("batch left after confirming everything")
	}
	if s := b.Stats(); s != (Stats{}) {
		t.Fatalf("stats of an empty buffer: %+v", s)
	}
}

func TestSpillOnSize(t *testing.T) {
	b := open(t, BufferOptions{RAMBytes: 20})
	b.Add(Logs, rec(0))
	b.Add(Logs, rec(1))
	b.Add(Logs, rec(2))
	if exists(t, filepath.Join(b.dir, "spill.0")) {
		t.Fatal("spilled before passing RAMBytes")
	}
	b.Add(Logs, rec(3)) // 24 bytes, past 20
	if !exists(t, filepath.Join(b.dir, "spill.0")) {
		t.Fatal("no spill.0 after passing RAMBytes")
	}
	if s := b.Stats(); s.RAMBytes != 0 || s.SpillBytes == 0 {
		t.Fatalf("stats after spill: %+v", s)
	}
	for i := 4; i < 10; i++ {
		b.Add(Logs, rec(i))
	}
	if got := joined(drainAll(t, b, 6)); got != want(0, 10) {
		t.Fatalf("drained %q", got)
	}
	if names := dirNames(t, b.dir); len(names) != 0 {
		t.Fatalf("files left after draining: %v", names)
	}
}

func TestSpillOnAge(t *testing.T) {
	c := newClock()
	b := open(t, BufferOptions{Now: c.now})
	b.Add(Logs, rec(0))
	c.advance(29 * time.Second)
	b.Next(1 << 20)
	if names := dirNames(t, b.dir); len(names) != 0 {
		t.Fatalf("spilled before SpillAfter: %v", names)
	}
	c.advance(time.Second)
	b.Next(1 << 20) // the check runs on Next as well as Add
	if !exists(t, filepath.Join(b.dir, "spill.0")) {
		t.Fatal("no spill after a record waited SpillAfter")
	}
	b.Add(Logs, rec(1))
	if got := joined(drainAll(t, b, 1<<20)); got != want(0, 2) {
		t.Fatalf("drained %q", got)
	}
}

func TestConfirmAfterSpillRemovesSentRecords(t *testing.T) {
	c := newClock()
	b := open(t, BufferOptions{Now: c.now})
	b.Add(Logs, rec(0))
	b.Add(Logs, rec(1))
	sent, _ := b.Next(1 << 20) // both records, from RAM
	c.advance(time.Minute)
	b.Add(Logs, rec(2)) // spills, with the sent batch still outstanding
	if !exists(t, filepath.Join(b.dir, "spill.0")) {
		t.Fatal("no spill")
	}
	b.Confirm(sent)
	if got := joined(drainAll(t, b, 1<<20)); got != want(2, 3) {
		t.Fatalf("after confirming the batch sent before the spill, drained %q", got)
	}
}

func TestSpillKeepsOrder(t *testing.T) {
	b := open(t, BufferOptions{RAMBytes: 100, SpillCap: 1 << 20})
	var got []byte
	i := 0
	// Before the spill: sent and confirmed from RAM.
	for ; i < 5; i++ {
		b.Add(Logs, rec(i))
	}
	batch, _ := b.Next(12)
	b.Confirm(batch)
	got = append(got, batch.Body...)
	// During: enough to pass RAMBytes, with a batch taken from each side.
	for ; i < 40; i++ {
		b.Add(Logs, rec(i))
		if i%7 == 0 {
			batch, _ := b.Next(18)
			b.Confirm(batch)
			got = append(got, batch.Body...)
		}
	}
	// After: drain while still adding.
	for ; i < 80; i++ {
		b.Add(Logs, rec(i))
		batch, _ := b.Next(6)
		b.Confirm(batch)
		got = append(got, batch.Body...)
	}
	got = append(got, joined(drainAll(t, b, 30))...)
	if string(got) != want(0, 80) {
		t.Fatalf("records out of order:\n got %q\nwant %q", got, want(0, 80))
	}
}

func TestDrainWhileAdding(t *testing.T) {
	b := open(t, BufferOptions{RAMBytes: 10, SpillCap: 1 << 20})
	spill0 := filepath.Join(b.dir, "spill.0")
	spill1 := filepath.Join(b.dir, "spill.1")
	b.Add(Logs, rec(0))
	b.Add(Logs, rec(1)) // spills both to spill.0, which starts draining
	b.Add(Logs, rec(2)) // new records go to spill.1
	if !exists(t, spill0) || !exists(t, spill1) {
		t.Fatalf("files after spill: %v", dirNames(t, b.dir))
	}
	batch, _ := b.Next(1 << 20)
	if string(batch.Body) != want(0, 2) {
		t.Fatalf("first spilled batch is %q", batch.Body)
	}
	b.Add(Logs, rec(3))
	b.Confirm(batch)
	if exists(t, spill0) {
		t.Fatal("spill.0 kept after it was fully confirmed")
	}
	b.Add(Logs, rec(4)) // spill.1 is draining now, so this goes to spill.0
	if !exists(t, spill0) || !exists(t, spill1) {
		t.Fatalf("files after swap: %v", dirNames(t, b.dir))
	}
	batch, _ = b.Next(1 << 20)
	if string(batch.Body) != want(2, 4) {
		t.Fatalf("second spilled batch is %q", batch.Body)
	}
	b.Confirm(batch)
	if exists(t, spill1) {
		t.Fatal("spill.1 kept after it was fully confirmed")
	}
	if got := joined(drainAll(t, b, 1<<20)); got != want(4, 5) {
		t.Fatalf("drained %q", got)
	}
	if names := dirNames(t, b.dir); len(names) != 0 {
		t.Fatalf("files after both drained: %v", names)
	}
	// Back in RAM mode: a small add writes nothing.
	b.Add(Logs, rec(5))
	if names := dirNames(t, b.dir); len(names) != 0 {
		t.Fatalf("an add after draining went to disk: %v", names)
	}
	if s := b.Stats(); s.SpillBytes != 0 || s.RAMBytes != int64(len(rec(5))) {
		t.Fatalf("stats back in RAM mode: %+v", s)
	}
}

func TestReopenDrainsLeftoverSpill(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "telemetry")
	b := open(t, BufferOptions{Dir: dir, RAMBytes: 10})
	for i := 0; i < 4; i++ {
		b.Add(Logs, rec(i))
	}
	b.Add(Metrics, rec(4))
	b.Add(Logs, rec(5))

	again := open(t, BufferOptions{Dir: dir})
	again.Add(Logs, rec(6))
	batches := drainAll(t, again, 1<<20)
	if got := joined(batches); got != want(0, 7) {
		t.Fatalf("after reopening, drained %q", got)
	}
	for _, batch := range batches {
		if (batch.Kind == Metrics) != (string(batch.Body) == string(rec(4))) {
			t.Fatalf("leftover kinds not kept: %v %q", batch.Kind, batch.Body)
		}
	}
}

func TestReopenOrdersLeftoversByAge(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "telemetry")
	b := open(t, BufferOptions{Dir: dir, RAMBytes: 10})
	b.Add(Logs, rec(0))
	b.Add(Logs, rec(1)) // spill.0 drains
	b.Add(Logs, rec(2)) // spill.1
	batch, _ := b.Next(1 << 20)
	b.Confirm(batch)    // spill.0 gone; spill.1 drains
	b.Add(Logs, rec(3)) // spill.0 again, now the newer file

	// File times can tie on coarse clocks; make the order unambiguous.
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(filepath.Join(dir, "spill.1"), old, old); err != nil {
		t.Fatal(err)
	}

	again := open(t, BufferOptions{Dir: dir})
	if got := joined(drainAll(t, again, 1<<20)); got != want(2, 4) {
		t.Fatalf("after reopening, drained %q", got)
	}
}

func TestReopenDropsTruncatedRecord(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "telemetry")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	var file []byte
	for i := 0; i < 2; i++ {
		file = append(file, byte(Logs))
		file = binary.AppendUvarint(file, uint64(len(rec(i))))
		file = append(file, rec(i)...)
	}
	complete := len(file)
	file = append(file, byte(Logs))
	file = binary.AppendUvarint(file, 100)
	file = append(file, "cut short"...)
	if err := os.WriteFile(filepath.Join(dir, "spill.0"), file, 0o600); err != nil {
		t.Fatal(err)
	}

	b := open(t, BufferOptions{Dir: dir})
	if s := b.Stats(); s.SpillBytes != int64(complete) {
		t.Fatalf("spill bytes %d, the complete records take %d", s.SpillBytes, complete)
	}
	// Cut from the file too, since a leftover can become the file new
	// records append to.
	if n := dirBytes(t, dir); n != int64(complete) {
		t.Fatalf("spill.0 holds %d bytes, the complete records take %d", n, complete)
	}
	b.Add(Logs, rec(2))
	if got := joined(drainAll(t, b, 1<<20)); got != want(0, 3) {
		t.Fatalf("drained %q", got)
	}
}

func TestReopenDiscardsEmptyLeftover(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "telemetry")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "spill.1"), []byte{byte(Metrics)}, 0o600); err != nil {
		t.Fatal(err)
	}
	b := open(t, BufferOptions{Dir: dir})
	if names := dirNames(t, dir); len(names) != 0 {
		t.Fatalf("a leftover with no complete record was kept: %v", names)
	}
	b.Add(Logs, rec(0))
	if names := dirNames(t, dir); len(names) != 0 {
		t.Fatalf("started in spill mode with nothing spilled: %v", names)
	}
}

// modes runs a test with its records in RAM and again with them all in
// one spill file: RAMBytes is passed by the test's last Add, whose total is
// total bytes.
func modes(total int64) []struct {
	name     string
	ramBytes int64
} {
	return []struct {
		name     string
		ramBytes int64
	}{
		{"ram", 0},
		{"spill", total - 1},
	}
}

func TestNextGroupsByKind(t *testing.T) {
	for _, m := range modes(24) {
		t.Run(m.name, func(t *testing.T) {
			b := open(t, BufferOptions{RAMBytes: m.ramBytes})
			b.Add(Logs, rec(0))
			b.Add(Logs, rec(1))
			b.Add(Metrics, rec(2))
			b.Add(Logs, rec(3))
			batches := drainAll(t, b, 1<<20)
			wantBatches := []Batch{
				{Kind: Logs, Body: []byte(want(0, 2))},
				{Kind: Metrics, Body: []byte(want(2, 3))},
				{Kind: Logs, Body: []byte(want(3, 4))},
			}
			if len(batches) != len(wantBatches) {
				t.Fatalf("got %d batches: %+v", len(batches), batches)
			}
			for i, w := range wantBatches {
				if batches[i].Kind != w.Kind || !bytes.Equal(batches[i].Body, w.Body) {
					t.Fatalf("batch %d is %v %q, want %v %q", i, batches[i].Kind, batches[i].Body, w.Kind, w.Body)
				}
			}
		})
	}
}

func TestNextRespectsMaxBytes(t *testing.T) {
	for _, m := range modes(86) {
		t.Run(m.name, func(t *testing.T) {
			b := open(t, BufferOptions{RAMBytes: m.ramBytes})
			for i := 0; i < 5; i++ {
				b.Add(Logs, rec(i)) // 6 bytes each
			}
			big := bytes.Repeat([]byte("x"), 50)
			b.Add(Logs, big)
			b.Add(Logs, rec(5))
			batches := drainAll(t, b, 13)
			wantBodies := []string{want(0, 2), want(2, 4), want(4, 5), string(big), want(5, 6)}
			if len(batches) != len(wantBodies) {
				t.Fatalf("got %d batches: %+v", len(batches), batches)
			}
			for i, w := range wantBodies {
				if string(batches[i].Body) != w {
					t.Fatalf("batch %d is %q, want %q", i, batches[i].Body, w)
				}
			}
		})
	}
}

func TestNextRemovesNothing(t *testing.T) {
	for _, m := range modes(12) {
		t.Run(m.name, func(t *testing.T) {
			b := open(t, BufferOptions{RAMBytes: m.ramBytes})
			b.Add(Logs, rec(0))
			b.Add(Logs, rec(1))
			first, _ := b.Next(1 << 20)
			again, _ := b.Next(1 << 20)
			if string(first.Body) != want(0, 2) || string(again.Body) != want(0, 2) {
				t.Fatalf("Next twice gave %q then %q", first.Body, again.Body)
			}
			b.Confirm(again)
			if _, ok := b.Next(1 << 20); ok {
				t.Fatal("records left after confirming")
			}
		})
	}
}

func TestCapDropsOldestFile(t *testing.T) {
	b := open(t, BufferOptions{RAMBytes: 1 << 10, SpillCap: 8 << 10})
	for i := 0; i < 200; i++ { // 200 KiB, nothing confirmed
		b.Add(Logs, bytes.Repeat([]byte{byte(i)}, 1<<10))
	}
	if n := dirBytes(t, b.dir); n > 8<<10 {
		t.Fatalf("spill holds %d bytes, cap is 8 KiB", n)
	}
	if b.Stats().Dropped == 0 {
		t.Fatal("dropped records not counted")
	}
	first, _ := b.Next(1 << 20)
	if first.Body[0] < 150 { // only the newest survive
		t.Fatalf("oldest surviving record is #%d", first.Body[0])
	}
}

func TestCapDropsOutstandingBatch(t *testing.T) {
	b := open(t, BufferOptions{RAMBytes: 1 << 10, SpillCap: 8 << 10})
	for i := 0; i < 4; i++ {
		b.Add(Logs, bytes.Repeat([]byte{byte(i)}, 1<<10))
	}
	sent, _ := b.Next(1 << 20) // from the draining file
	for i := 4; i < 20; i++ {
		b.Add(Logs, bytes.Repeat([]byte{byte(i)}, 1<<10))
	}
	b.Confirm(sent) // its records were already dropped; must not remove others
	batches := drainAll(t, b, 1<<20)
	var count int64
	for _, batch := range batches {
		count += int64(len(batch.Body) >> 10)
	}
	if dropped := b.TakeDropped(); count+dropped != 20 {
		t.Fatalf("%d records drained, %d dropped; want 20 in all", count, dropped)
	}
}

func TestTakeDropped(t *testing.T) {
	b := open(t, BufferOptions{RAMBytes: 1 << 10, SpillCap: 8 << 10})
	for i := 0; i < 50; i++ {
		b.Add(Logs, bytes.Repeat([]byte{byte(i)}, 1<<10))
	}
	n := b.Stats().Dropped
	if n == 0 {
		t.Fatal("nothing dropped")
	}
	if got := b.TakeDropped(); got != n {
		t.Fatalf("TakeDropped is %d, Stats said %d", got, n)
	}
	if got := b.Stats().Dropped; got != 0 {
		t.Fatalf("Dropped after TakeDropped is %d", got)
	}
}

func TestStats(t *testing.T) {
	c := newClock()
	b := open(t, BufferOptions{Now: c.now, RAMBytes: 100})
	b.Add(Logs, rec(0))
	c.advance(5 * time.Second)
	b.Add(Logs, rec(1))
	if s := b.Stats(); s.RAMBytes != 12 || s.SpillBytes != 0 || s.OldestAge != 5*time.Second {
		t.Fatalf("RAM stats: %+v", s)
	}
	b.Add(Logs, bytes.Repeat([]byte("x"), 100)) // spills
	c.advance(3 * time.Second)
	s := b.Stats()
	if s.RAMBytes != 0 || s.SpillBytes != dirBytes(t, b.dir) || s.OldestAge != 8*time.Second {
		t.Fatalf("spill stats: %+v, %d bytes on disk", s, dirBytes(t, b.dir))
	}
}

func TestReady(t *testing.T) {
	b := open(t, BufferOptions{})
	select {
	case <-b.Ready():
		t.Fatal("ready before any Add")
	default:
	}
	b.Add(Logs, rec(0))
	b.Add(Logs, rec(1)) // must not block with the first signal unread
	select {
	case <-b.Ready():
	default:
		t.Fatal("not ready after Add")
	}
}

func TestClearDeletesSpill(t *testing.T) {
	b := open(t, BufferOptions{RAMBytes: 10})
	for i := 0; i < 5; i++ {
		b.Add(Logs, rec(i))
	}
	if len(dirNames(t, b.dir)) != 2 {
		t.Fatalf("want both spill files before Clear: %v", dirNames(t, b.dir))
	}
	if err := b.Clear(); err != nil {
		t.Fatal(err)
	}
	if names := dirNames(t, b.dir); len(names) != 0 {
		t.Fatalf("files after Clear: %v", names)
	}
	if _, ok := b.Next(1 << 20); ok {
		t.Fatal("records after Clear")
	}
	if s := b.Stats(); s != (Stats{}) {
		t.Fatalf("stats after Clear: %+v", s)
	}
	b.Add(Logs, rec(9))
	if got := joined(drainAll(t, b, 1<<20)); got != want(9, 10) {
		t.Fatalf("after Clear, drained %q", got)
	}
}

// One sender drains while many producers add, as the shipper uses it. Each
// producer's records must come out in the order it added them.
func TestConcurrentAddsWhileDraining(t *testing.T) {
	b := open(t, BufferOptions{RAMBytes: 1 << 10, SpillCap: 1 << 20})
	const producers, each, size = 8, 500, 8
	var wg sync.WaitGroup
	for p := 0; p < producers; p++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < each; i++ {
				b.Add(Logs, []byte(fmt.Sprintf("%02d%06d", p, i)))
			}
		}()
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	next := make([]int, producers) // the index each producer's next record must have
	for finished := false; ; {
		batch, ok := b.Next(64)
		if ok {
			for body := batch.Body; len(body) > 0; body = body[size:] {
				var p, i int
				if _, err := fmt.Sscanf(string(body[:size]), "%02d%06d", &p, &i); err != nil {
					t.Fatalf("record %q: %v", body[:size], err)
				}
				if i != next[p] {
					t.Fatalf("producer %d: got record %d, want %d", p, i, next[p])
				}
				next[p]++
			}
			b.Confirm(batch)
			continue
		}
		if finished {
			break
		}
		select {
		case <-done:
			finished = true
		case <-b.Ready():
		}
	}
	for p, n := range next {
		if n != each {
			t.Fatalf("producer %d: drained %d records, added %d", p, n, each)
		}
	}
}

func TestOpenRejectsRAMPastHalfTheCap(t *testing.T) {
	_, err := OpenBuffer(BufferOptions{Dir: t.TempDir(), RAMBytes: 5 << 10, SpillCap: 8 << 10})
	if err == nil || !strings.Contains(err.Error(), "more than half") {
		t.Fatalf("OpenBuffer with RAMBytes past SpillCap/2: %v", err)
	}
	if _, err := OpenBuffer(BufferOptions{Dir: t.TempDir(), RAMBytes: 4 << 10, SpillCap: 8 << 10}); err != nil {
		t.Fatalf("OpenBuffer with RAMBytes at SpillCap/2: %v", err)
	}
}

// Reading a batch from a spill file allocates per batch, not per record.
func TestNextFromSpillAllocatesPerBatch(t *testing.T) {
	c := newClock()
	b := open(t, BufferOptions{Now: c.now})
	const records = 1000
	for i := range records {
		b.Add(Logs, rec(i))
	}
	// Every record waited too long, so all spill into one file.
	c.advance(time.Minute)
	b.Next(1 << 20)
	if b.Stats().SpillBytes == 0 {
		t.Fatal("nothing spilled")
	}
	all := want(0, records)
	allocs := testing.AllocsPerRun(5, func() {
		if batch, ok := b.Next(1 << 20); !ok || string(batch.Body) != all {
			t.Fatalf("Next = %d bytes, %v; want every record", len(batch.Body), ok)
		}
	})
	if allocs > 50 {
		t.Errorf("Next of %d spilled records made %.0f allocations, want a few per batch", records, allocs)
	}
}

func TestSpillRAMLeavesRecordsForTheNextProcess(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "telemetry")
	b := open(t, BufferOptions{Dir: dir})
	b.Add(Logs, rec(0))
	b.Add(Metrics, rec(1))
	b.Add(Logs, rec(2))
	if exists(t, filepath.Join(dir, "spill.0")) {
		t.Fatal("spilled before SpillRAM")
	}
	b.SpillRAM()
	if s := b.Stats(); s.RAMBytes != 0 || s.SpillBytes == 0 {
		t.Fatalf("stats after SpillRAM: %+v", s)
	}

	again := open(t, BufferOptions{Dir: dir})
	if got := joined(drainAll(t, again, 1<<20)); got != want(0, 3) {
		t.Fatalf("after reopening, drained %q", got)
	}
}
