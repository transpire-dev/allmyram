// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package hoard

import (
	"slices"
	"sync"
	"time"

	"allmyram.org/internal/ledger"
)

// ledgerIndex is what Output and Cancel look up in the ledger, kept between
// calls so that a long-lived Hoard (serve's, which the app asks for each
// page of a run's output) reads the whole ledger again only when it has
// changed: when a file of it has another size or time, or has come or gone.
// It holds one small entry per run in the ledger and is replaced whole,
// never added to. A ledger that could not be read whole is not kept, so a
// file that failed is tried again on the next lookup. It is safe for
// concurrent use. The lock is not held while the ledger is read: lookups
// that find it changed each read it, as they all did before it was kept.
type ledgerIndex struct {
	mu     sync.Mutex
	stamps []ledger.FileStamp // the ledger's files when runs was read
	runs   map[string]indexedRun
	// skipped counts the lines of the ledger that could not be used; it is
	// kept with runs, as a line that cannot be used stays so.
	skipped int
}

// indexedRun is a run of the ledger as a lookup needs it.
type indexedRun struct {
	runner, runID string
	ended         bool
	// submitted is when this laptop sent the run's submit, by its clock,
	// before the runner could start it; zero when the ledger has no submit
	// for it, as for a run this laptop only attached to, or when the run's
	// start is recorded before its submit, as by a clock that stepped back
	// between them. The time it heard the run start is no bound: the reply
	// can come long after the start, as to a laptop that slept.
	submitted time.Time
}

// ledgerLookup is the ledger's run whose key or run ID is id, if it has
// one; skipped and unread say what of the ledger could not be used, as
// ledger.Read says. err is only a failure to list the ledger's directory.
func (h *Hoard) ledgerLookup(id string) (r indexedRun, found bool, skipped int, unread []string, err error) {
	l := ledger.Open(h.dir)
	stamps, err := l.Stamps()
	if err != nil {
		return indexedRun{}, false, 0, nil, err
	}
	x := &h.ledgerIndex
	x.mu.Lock()
	if x.runs != nil && slices.Equal(stamps, x.stamps) {
		r, found = x.runs[id]
		skipped = x.skipped
		x.mu.Unlock()
		return r, found && id != "", skipped, nil, nil
	}
	x.mu.Unlock()

	lines, skipped, unread, err := l.Read(time.Time{})
	if err != nil {
		return indexedRun{}, false, 0, nil, err
	}
	runs := indexRuns(lines)
	// Kept only when the files were the same before the read and after
	// it, so a file that came, or changed, during the read is read again
	// next time.
	if after, err := l.Stamps(); len(unread) == 0 && err == nil && slices.Equal(stamps, after) {
		x.mu.Lock()
		x.runs, x.stamps, x.skipped = runs, stamps, skipped
		x.mu.Unlock()
	}
	r, found = runs[id]
	return r, found && id != "", skipped, unread, nil
}

// indexRuns is lines folded into runs, by key and by run ID.
func indexRuns(lines []ledger.Line) map[string]indexedRun {
	runs := map[string]indexedRun{}
	for _, r := range ledger.Runs(lines) {
		e := indexedRun{runner: r.Runner, runID: r.RunID, ended: r.State == ledger.StateEnded}
		if r.Submitted != nil && (r.Started == nil || !r.Started.Before(*r.Submitted)) {
			e.submitted = *r.Submitted
		}
		// Runs gives newest first; a key or run ID named twice is the
		// newest run's, as ledgerRunID found it by going through them.
		for _, id := range []string{r.Key, r.RunID} {
			if _, taken := runs[id]; id != "" && !taken {
				runs[id] = e
			}
		}
	}
	return runs
}
