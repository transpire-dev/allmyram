// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package ledger

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/fsnotify/fsnotify"
)

// Settle is how long the notifications after a first one are gathered before
// the one read that answers them all.
const Settle = 100 * time.Millisecond

// Watcher hands over the lines appended to the ledger as the operating
// system reports the directory changing. It runs for as long as the app
// that started it, so it is built not to spin: it wakes only for a
// notification, reads at most once per Settle, adds its one watch once, and
// retries a file it cannot read only when the directory changes again.
type Watcher struct {
	fs     *fsnotify.Watcher
	tail   *Tail
	settle time.Duration

	// For the tests: watches added, loop iterations, and calls to ReadNew.
	adds, wakeups, passes atomic.Int64
}

// StartWatch creates the ledger directory, private, if it is missing, adds
// one fsnotify watch on it, and starts a Tail. A failure leaves nothing
// open; it is not retried.
func (l *Ledger) StartWatch() (*Watcher, error) {
	if err := os.MkdirAll(l.dir, 0o700); err != nil {
		return nil, err
	}
	fw, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, err
	}
	w := &Watcher{fs: fw, settle: Settle}
	w.adds.Add(1)
	if err := fw.Add(l.dir); err != nil {
		fw.Close()
		return nil, err
	}
	w.tail = l.Tail()
	return w, nil
}

// Run hands got what each read finds, until ctx ends, then closes the
// watcher. The first notification that can mean new lines arms one
// Settle timer; notifications while it is armed are only noted. When it
// fires, ReadNew reads once. An error from fsnotify counts as a change, since
// one may have been missed; after one, Errors is not received from again
// until the timer has fired, so a backend that repeats an error wakes Run
// at most once per Settle. got is called only when the read found
// something, from Run's goroutine.
func (w *Watcher) Run(ctx context.Context, got func(NewLines)) {
	defer w.Close()
	var settled <-chan time.Time
	var timer *time.Timer
	errs := w.fs.Errors // nil while an error's read is pending
	settle := w.settle
	if settle <= 0 {
		settle = Settle
	}
	arm := func() {
		if settled == nil {
			timer = time.NewTimer(settle)
			settled = timer.C
		}
	}
	for {
		select {
		case <-ctx.Done():
			if timer != nil {
				timer.Stop()
			}
			return
		case ev, ok := <-w.fs.Events:
			if !ok {
				return
			}
			w.wakeups.Add(1)
			if mayHaveNewLines(ev) {
				arm()
			}
		case _, ok := <-errs:
			if !ok {
				return
			}
			w.wakeups.Add(1)
			errs = nil
			arm()
		case <-settled:
			w.wakeups.Add(1)
			settled = nil
			errs = w.fs.Errors
			w.passes.Add(1)
			if n := w.tail.ReadNew(); len(n.Lines) > 0 || n.Skipped > 0 || len(n.Unread) > 0 {
				got(n)
			}
		}
	}
}

// mayHaveNewLines says whether ev can mean lines were added: a plain week
// file created or written. macOS reports a file created and written in one
// open as Create alone. A Chmod, a removal (compression, which moves lines
// already read) and other names (compress.lock, renameio's hidden files, the
// .zst files) cannot.
func mayHaveNewLines(ev fsnotify.Event) bool {
	name := filepath.Base(ev.Name)
	if weekOf(name) == "" || strings.HasSuffix(name, compressedSuffix) {
		return false
	}
	return ev.Has(fsnotify.Create) || ev.Has(fsnotify.Write)
}

// Close closes the fsnotify watcher, for a caller that started a watch and
// will not run it. Run closes it too when it returns; closing twice is
// harmless.
func (w *Watcher) Close() error { return w.fs.Close() }
