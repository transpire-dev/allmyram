// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package ledger

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/fsnotify/fsnotify"
	"golang.org/x/sys/unix"
)

// openFDs counts the process's open descriptors. Reading /dev/fd takes a
// descriptor of its own (two on macOS), so only the numbers still open after
// the listing is closed are counted.
func openFDs(t *testing.T) int {
	t.Helper()
	d, err := os.Open("/dev/fd")
	if err != nil {
		t.Fatal(err)
	}
	names, err := d.Readdirnames(-1)
	d.Close()
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, name := range names {
		fd, err := strconv.Atoi(name)
		if err != nil {
			continue
		}
		if _, err := unix.FcntlInt(uintptr(fd), unix.F_GETFD, 0); err == nil {
			n++
		}
	}
	return n
}

// fdsReach waits up to two seconds for count to give want, since fsnotify's
// own goroutine opens and closes descriptors after the event that causes it
// has been handed over, and returns the last count.
func fdsReach(t *testing.T, count func(*testing.T) int, want int) int {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		got := count(t)
		if got == want || time.Now().After(deadline) {
			return got
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// fsnotifyReader is the line of a goroutine dump that marks fsnotify's
// reading goroutine, one per watcher, on macOS (kqueue) and Linux
// (inotify): newBackend starts it and no other goroutine. The line is there
// whatever the goroutine is doing, before it has first run (when the dump
// shows only the go statement's wrapper) and while its deferred cleanup
// runs.
const fsnotifyReader = "created by github.com/fsnotify/fsnotify.newBackend in goroutine "

// fsnotifyReaders counts the fsnotify watchers whose reading goroutine is
// still alive.
func fsnotifyReaders() int {
	buf := make([]byte, 1<<20)
	for {
		n := runtime.Stack(buf, true)
		if n < len(buf) {
			buf = buf[:n]
			break
		}
		buf = make([]byte, 2*len(buf))
	}
	count := 0
	for _, g := range strings.Split(string(buf), "\n\n") {
		if strings.Contains(g, fsnotifyReader) {
			count++
		}
	}
	return count
}

// baselineFDs counts the open descriptors once exactly watchers fsnotify
// watchers are alive: those the test itself has running. On macOS a closed
// watcher's kqueue and the read end of its wake-up pipe are closed by its
// reading goroutine when it gets to run, after Close has returned, and
// fsnotify closes its Events channel before them, so there is nothing to
// wait on but the goroutine's end. An earlier test's watcher, or a test's
// probe, still closing those two would make a baseline taken at once two
// too high. Waits up to two seconds; a dump that never shows the test's own
// watchers means fsnotifyReader no longer marks fsnotify's goroutine.
func baselineFDs(t *testing.T, watchers int) int {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		n := fsnotifyReaders()
		if n == watchers {
			return openFDs(t)
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d fsnotify reading goroutines alive after 2s, want %d", n, watchers)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// running is a Watcher whose Run is going in a goroutine, handing what it
// reads to got.
type running struct {
	*Watcher
	got    chan NewLines
	cancel context.CancelFunc
	done   chan struct{}
}

func runWatch(t *testing.T, l *Ledger) *running {
	t.Helper()
	w, err := l.StartWatch()
	if err != nil {
		t.Fatal(err)
	}
	return runWatcher(t, w)
}

// runWatcher starts w's Run in a goroutine. got never blocks Run past the
// end of its context, so a Run that reads too often cannot hang the cleanup.
func runWatcher(t *testing.T, w *Watcher) *running {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	r := &running{Watcher: w, got: make(chan NewLines, 100), cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(r.done)
		w.Run(ctx, func(n NewLines) {
			select {
			case r.got <- n:
			case <-ctx.Done():
			}
		})
	}()
	t.Cleanup(func() { r.stop(t) })
	return r
}

// stop cancels Run and waits up to two seconds for it to return.
func (r *running) stop(t *testing.T) {
	t.Helper()
	r.cancel()
	select {
	case <-r.done:
	case <-time.After(2 * time.Second):
		t.Error("Run still going 2s after its context ended")
	}
}

// next is the next NewLines Run hands over, within two seconds.
func (r *running) next(t *testing.T) NewLines {
	t.Helper()
	select {
	case n := <-r.got:
		return n
	case <-time.After(2 * time.Second):
		t.Fatal("nothing read within 2s")
		return NewLines{}
	}
}

// nothingMore fails if Run hands anything over in the next few Settle periods.
func (r *running) nothingMore(t *testing.T) {
	t.Helper()
	select {
	case n := <-r.got:
		t.Errorf("read again: %d lines, unread %v", len(n.Lines), n.Unread)
	case <-time.After(3 * Settle):
	}
}

// run is the submit, started and ended lines of one run at at.
func run(at time.Time, i int) []Line {
	key := fmt.Sprintf("k%03d", i)
	id := fmt.Sprintf("r%03d", i)
	return []Line{
		{Kind: KindSubmit, Time: at, Key: key, Runner: "alpha", Submit: &Submit{
			RepoPath: "/work/alpha", RepoKey: "rk", Snapshot: "snap", Image: "example.org/img",
			Command: []string{"make", "test"}, ClientVersion: "v1",
		}},
		{Kind: KindStarted, Time: at, Key: key, RunID: id, Runner: "alpha"},
		{Kind: KindEnded, Time: at, Key: key, RunID: id, Runner: "alpha", End: &End{State: "exited", Reason: "Completed", From: FromClient}},
	}
}

func appendAll(t *testing.T, l *Ledger, lines ...Line) {
	t.Helper()
	for _, ln := range lines {
		if err := l.Append(ln); err != nil {
			t.Fatal(err)
		}
	}
}

func TestWatchIdleMakesNoReadsOrWakeups(t *testing.T) {
	t.Parallel()
	l, _ := openLedger(t)
	writeWeek(t, l, week50, jsonLine(t, KindSubmit, week50, "a"))
	r := runWatch(t, l)
	time.Sleep(3 * time.Second)
	if w, p, o := r.wakeups.Load(), r.passes.Load(), r.tail.opens.Load(); w != 0 || p != 0 || o != 0 {
		t.Errorf("idle for 3s: %d wakeups, %d passes, %d opens; want 0 of each", w, p, o)
	}
}

// TestWatchBurstIsOneRead: notifications that come together are gathered
// for Settle and answered with one read. The proof holds only for a burst
// that ends well inside one Settle, so a burst the machine slowed past
// Settle/2 (a disk pause under a loaded suite) proves nothing either way
// and is tried again, on a fresh ledger, up to burstTries times. A burst
// that did fit must still give exactly one pass: a loop that read per
// notification makes dozens.
func TestWatchBurstIsOneRead(t *testing.T) {
	const burstTries = 5
	var lines []Line
	for i := range 100 {
		lines = append(lines, run(week50, i)...)
	}
	var slow []time.Duration
	for range burstTries {
		l, _ := openLedger(t)
		writeWeek(t, l, week50, "")
		r := runWatch(t, l)
		start := time.Now()
		appendAll(t, l, lines...)
		if took := time.Since(start); took > Settle/2 {
			slow = append(slow, took)
			r.stop(t)
			continue
		}
		if n := r.next(t); len(n.Lines) != 300 {
			t.Errorf("first read gave %d lines, want 300", len(n.Lines))
		}
		r.nothingMore(t)
		if p := r.passes.Load(); p != 1 {
			t.Errorf("%d passes, want 1", p)
		}
		return
	}
	// Nothing was learned about the watch: the machine is too slow to make
	// a burst, as a loaded sandbox is.
	t.Skipf("300 appends took over Settle/2 (%v) in each of %d tries (%v): no burst fit one gathering", Settle/2, burstTries, slow)
}

func TestWatchReadsOnlyWhatIsNew(t *testing.T) {
	t.Parallel()
	l, _ := openLedger(t)
	fillWeek(t, l, 1<<20)
	path := filepath.Join(l.dir, weekFile(week50))
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	r := runWatch(t, l)
	appendAll(t, l, run(week50, 1)...)
	after, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := keys(r.next(t).Lines); got != "k001,k001,k001" {
		t.Errorf("keys %q, want the three lines of k001", got)
	}
	if got, want := r.tail.bytesRead.Load(), after.Size()-before.Size(); got != want {
		t.Errorf("read %d bytes, want %d (the three lines appended)", got, want)
	}
}

func TestWatchUnreadableFileIsRetriedOnTheNextChangeOnly(t *testing.T) {
	t.Parallel()
	l, _ := openLedger(t)
	writeWeek(t, l, week50, "")
	path := filepath.Join(l.dir, weekFile(week50))
	r := runWatch(t, l)
	if err := os.Chmod(path, 0o200); err != nil {
		t.Fatal(err)
	}
	appendAll(t, l, run(week50, 1)[0])
	if n := r.next(t); len(n.Lines) != 0 || !slices.Equal(n.Unread, []string{weekFile(week50)}) {
		t.Fatalf("gave %d lines, unread %v; want none and the week's file", len(n.Lines), n.Unread)
	}
	time.Sleep(2 * time.Second)
	if p := r.passes.Load(); p != 1 {
		t.Fatalf("%d passes 2s after a failed read with no change, want 1", p)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	appendAll(t, l, run(week50, 1)[1])
	n := r.next(t)
	if got := keys(n.Lines); got != "k001,k001" || len(n.Unread) != 0 {
		t.Errorf("keys %q, unread %v; want both lines of k001 and nothing unread", got, n.Unread)
	}
	if p := r.passes.Load(); p != 2 {
		t.Errorf("%d passes, want 2", p)
	}
}

func TestWatchAddsOneWatchAndLeaksNothing(t *testing.T) {
	l, _ := openLedger(t)
	writeWeek(t, l, week50, "")
	path := filepath.Join(l.dir, weekFile(week50))
	w, err := l.StartWatch()
	if err != nil {
		t.Fatal(err)
	}
	w.settle = 15 * time.Millisecond
	r := runWatcher(t, w)
	if n := len(r.fs.WatchList()); n != 1 {
		t.Fatalf("%d watches after start, want 1", n)
	}
	base := baselineFDs(t, 1)
	// 50 failed reads, each of a file four lines longer.
	for i := range 50 {
		if err := os.Chmod(path, 0o200); err != nil {
			t.Fatal(err)
		}
		for j := range 4 {
			appendAll(t, l, run(week50, i*4+j)[0])
		}
		if n := r.next(t); len(n.Unread) != 1 {
			t.Fatalf("read %d: unread %v, want the week's file", i, n.Unread)
		}
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	appendAll(t, l, run(week50, 200)[0])
	if n := r.next(t); len(n.Lines) != 201 {
		t.Errorf("read %d lines once readable, want all 201", len(n.Lines))
	}
	if got := openFDs(t); got != base {
		t.Errorf("%d descriptors open, %d after start", got, base)
	}
	if n := len(r.fs.WatchList()); n != 1 {
		t.Errorf("%d watches at the end, want 1", n)
	}
	if a := r.adds.Load(); a != 1 {
		t.Errorf("Add called %d times, want once", a)
	}
}

func TestWatchCreatesAMissingLedgerDirectoryPrivately(t *testing.T) {
	t.Parallel()
	l, _ := openLedger(t)
	r := runWatch(t, l)
	fi, err := os.Stat(l.dir)
	if err != nil {
		t.Fatal(err)
	}
	if !fi.IsDir() || fi.Mode().Perm() != 0o700 {
		t.Errorf("ledger directory %v, want a directory with mode 0700", fi.Mode())
	}
	appendAll(t, l, Line{Kind: KindSubmit, Key: "a"})
	if got := keys(r.next(t).Lines); got != "a" {
		t.Errorf("keys %q, want a", got)
	}
}

func TestWatchCannotBeAddedIsAnError(t *testing.T) {
	t.Run("the ledger is a file", func(t *testing.T) {
		l, _ := openLedger(t)
		if err := os.WriteFile(l.dir, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		base := baselineFDs(t, 0)
		if w, err := l.StartWatch(); err == nil {
			w.fs.Close()
			t.Fatal("StartWatch on a regular file succeeded")
		}
		if got := fdsReach(t, openFDs, base); got != base {
			t.Errorf("%d descriptors open after the failure, %d before", got, base)
		}
	})
	t.Run("the ledger cannot be read", func(t *testing.T) {
		l, _ := openLedger(t)
		if err := os.Mkdir(l.dir, 0o000); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Chmod(l.dir, 0o700) })
		if _, err := os.ReadDir(l.dir); err == nil {
			t.Skip("this user reads a directory whatever its mode, as root and a sandbox's user do")
		}
		// gVisor adds a watch on a directory the user cannot read, where
		// Linux and macOS refuse.
		if probe, err := fsnotify.NewWatcher(); err == nil {
			added := probe.Add(l.dir) == nil
			probe.Close()
			if added {
				t.Skip("this kernel adds a watch on a directory the user cannot read")
			}
		}
		base := baselineFDs(t, 0)
		if w, err := l.StartWatch(); err == nil {
			w.fs.Close()
			t.Fatal("StartWatch on a directory it cannot read succeeded")
		}
		if got := fdsReach(t, openFDs, base); got != base {
			t.Errorf("%d descriptors open after the failure, %d before", got, base)
		}
	})
}

// The line before the turn is read before the turn is made. The first
// new-week append compresses the old week and removes its plain file, so an
// old-week line is missed by the live read if the file is gone before the
// read opens it: with reads Settle after a change, a line appended just
// before the turn. It stays in the ledger, where a starting read finds it.
// That is accepted.
func TestWatchAcrossAWeekTurn(t *testing.T) {
	l, _ := openLedger(t)
	lastOfWeek := time.Date(2026, 12, 20, 23, 59, 59, 900_000_000, time.UTC) // Sunday of 2026-W51
	now := lastOfWeek
	l.now = func() time.Time { return now }
	r := runWatch(t, l)

	appendAll(t, l, Line{Kind: KindSubmit, Key: "before"})
	if got := keys(r.next(t).Lines); got != "before" {
		t.Fatalf("keys %q, want before", got)
	}
	r.nothingMore(t)
	files := func() int {
		entries, err := os.ReadDir(l.dir)
		if err != nil {
			t.Fatal(err)
		}
		return len(entries)
	}
	baseFDs, baseFiles := baselineFDs(t, 1), files()

	now = lastOfWeek.Add(100 * time.Millisecond) // Monday of 2026-W52
	appendAll(t, l, Line{Kind: KindSubmit, Key: "after"})
	if _, err := os.Stat(filepath.Join(l.dir, "2026-W51.jsonl.zst")); err != nil {
		t.Fatalf("the turn did not compress the old week: %v", err)
	}
	if got := keys(r.next(t).Lines); got != "after" {
		t.Errorf("keys %q, want after", got)
	}
	r.nothingMore(t)

	// kqueue holds a descriptor for each entry in the directory; inotify holds
	// one for the directory whatever is in it. Every descriptor is counted,
	// those of removed files too: on macOS fsnotify keeps one for a file
	// removed between its opening the file and registering it with kqueue,
	// so a short-lived file in the directory would leak one.
	want := baseFDs
	if runtime.GOOS == "darwin" {
		want += files() - baseFiles
	}
	if got := fdsReach(t, openFDs, want); got != want {
		t.Errorf("%d descriptors after the turn, want %d (%d before)", got, want, baseFDs)
	}
}

func TestWatchStopsWithItsContext(t *testing.T) {
	l, _ := openLedger(t)
	writeWeek(t, l, week50, "")
	base := baselineFDs(t, 0)
	r := runWatch(t, l)
	appendAll(t, l, run(week50, 1)[0])
	if got := keys(r.next(t).Lines); got != "k001" {
		t.Errorf("keys %q, want k001", got)
	}
	r.cancel()
	select {
	case <-r.done:
	case <-time.After(2 * time.Second):
		t.Fatal("Run still going 2s after its context ended")
	}
	if got := fdsReach(t, openFDs, base); got != base {
		t.Errorf("%d descriptors after Run returned, %d before StartWatch", got, base)
	}
}

func TestWatchWakesForWeekFilesCreatedOrWrittenOnly(t *testing.T) {
	dir := "ledger"
	for _, c := range []struct {
		name string
		op   fsnotify.Op
		want bool
	}{
		{"2026-W51.jsonl", fsnotify.Write, true},
		{"2026-W51.jsonl", fsnotify.Create, true}, // macOS: created and written in one open
		{"2026-W51.jsonl", fsnotify.Write | fsnotify.Chmod, true},
		{"2026-W51.jsonl", fsnotify.Chmod, false},
		{"2026-W51.jsonl", fsnotify.Remove, false},
		{"2026-W51.jsonl", fsnotify.Rename, false},
		{"2026-W51.jsonl.zst", fsnotify.Create, false},
		{".2026-W51.jsonl.zst3197027265", fsnotify.Create, false},
		{"compress.lock", fsnotify.Create, false},
		{"2026-W51.before-edit.jsonl", fsnotify.Write, false},
	} {
		ev := fsnotify.Event{Name: filepath.Join(dir, c.name), Op: c.op}
		if got := mayHaveNewLines(ev); got != c.want {
			t.Errorf("%v: %v, want %v", ev, got, c.want)
		}
	}
}

func TestWatchErrorStormWakesAtMostOncePerSettle(t *testing.T) {
	l, _ := openLedger(t)
	writeWeek(t, l, week50, "")
	w, err := l.StartWatch()
	if err != nil {
		t.Fatal(err)
	}
	// Closed even if the baseline below fails before Run starts, so the
	// next tests do not wait on this watcher's reader.
	t.Cleanup(func() { w.Close() })
	// Events and Errors are fsnotify's exported channels; Run reads whatever
	// they hold. No file event reaches Run, so only errors can bring about a
	// read, and the line appended mid-storm, a second after the first read,
	// arrives only if Run takes errors again after a read.
	errs := make(chan error)
	w.fs.Errors = errs
	w.fs.Events = make(chan fsnotify.Event)
	base := baselineFDs(t, 1)
	r := runWatcher(t, w)

	stop := make(chan struct{})
	var once sync.Once
	stopStorm := func() { once.Do(func() { close(stop) }) }
	taken := make(chan int, 1)
	start := time.Now()
	go func() {
		n := 0
		for {
			select {
			case errs <- fsnotify.ErrEventOverflow:
				n++
			case <-stop:
				taken <- n
				return
			}
		}
	}()
	t.Cleanup(stopStorm)
	// The append comes after a first read has finished, so only a later
	// read, from an error taken after it, can find the line.
	for deadline := time.Now().Add(2 * time.Second); r.passes.Load() == 0; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("no read within 2s of the storm starting")
		}
	}
	time.Sleep(time.Second)
	appendAll(t, l, run(week50, 1)[0])
	time.Sleep(time.Second)
	stopStorm()
	n := <-taken
	elapsed := time.Since(start)
	passes, wakeups := r.passes.Load(), r.wakeups.Load()

	limit := int64(elapsed/Settle) + 2
	if int64(n) > limit {
		t.Errorf("Run took %d errors in %v, want at most %d (one per Settle, and 2)", n, elapsed, limit)
	}
	if passes > limit {
		t.Errorf("%d passes in %v, want at most %d", passes, elapsed, limit)
	}
	// Each error taken and each settle timer is a wake-up.
	if wakeups > 2*limit {
		t.Errorf("%d wake-ups in %v, want at most %d", wakeups, elapsed, 2*limit)
	}
	if got := keys(r.next(t).Lines); got != "k001" {
		t.Errorf("keys %q, want k001, appended during the storm", got)
	}
	if a := r.adds.Load(); a != 1 {
		t.Errorf("Add called %d times, want once", a)
	}
	if got := fdsReach(t, openFDs, base); got != base {
		t.Errorf("%d descriptors after the storm, %d before", got, base)
	}
}

func TestWatchCloseWithoutRunLeavesNothingOpen(t *testing.T) {
	l, _ := openLedger(t)
	writeWeek(t, l, week50, "")
	base := baselineFDs(t, 0)
	w, err := l.StartWatch()
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Errorf("second Close: %v", err)
	}
	if got := fdsReach(t, openFDs, base); got != base {
		t.Errorf("%d descriptors after Close, %d before StartWatch", got, base)
	}
}

func TestWatchCloseAfterRunIsHarmless(t *testing.T) {
	l, _ := openLedger(t)
	writeWeek(t, l, week50, "")
	base := baselineFDs(t, 0)
	r := runWatch(t, l)
	r.stop(t)
	if err := r.Close(); err != nil {
		t.Errorf("Close after Run returned: %v", err)
	}
	if got := fdsReach(t, openFDs, base); got != base {
		t.Errorf("%d descriptors after Close, %d before StartWatch", got, base)
	}
}
