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
// concurrent use; a lookup that must read the ledger holds the others
// until it has.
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
	earliest      time.Time // see ledger.Run.Earliest
}

// ledgerLookup is the ledger's run whose key or run ID is id, if it has
// one; skipped and unread say what of the ledger could not be used, as
// ledger.Read says. err is only a failure to list the ledger's directory.
func (h *Hoard) ledgerLookup(id string) (r indexedRun, found bool, skipped int, unread []string, err error) {
	l := ledger.Open(h.dir)
	// Stamped before it is read: a file that grows during the read is read
	// again next time, never missed.
	stamps, err := l.Stamps()
	if err != nil {
		return indexedRun{}, false, 0, nil, err
	}
	x := &h.ledgerIndex
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.runs == nil || !slices.Equal(stamps, x.stamps) {
		lines, skipped, unread, err := l.Read(time.Time{})
		if err != nil {
			return indexedRun{}, false, 0, nil, err
		}
		runs := indexRuns(lines)
		if len(unread) > 0 {
			x.runs, x.stamps = nil, nil
			r, found := runs[id]
			return r, found && id != "", skipped, unread, nil
		}
		x.runs, x.stamps, x.skipped = runs, stamps, skipped
	}
	r, found = x.runs[id]
	return r, found && id != "", x.skipped, nil, nil
}

// indexRuns is lines folded into runs, by key and by run ID.
func indexRuns(lines []ledger.Line) map[string]indexedRun {
	runs := map[string]indexedRun{}
	for _, r := range ledger.Runs(lines) {
		e := indexedRun{runner: r.Runner, runID: r.RunID, ended: r.State == ledger.StateEnded, earliest: r.Earliest()}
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
