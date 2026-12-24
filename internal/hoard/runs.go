// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package hoard

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"time"

	"allmyram.org/internal/ledger"
	"allmyram.org/internal/sinkquery"
)

// The states a run can have beyond the ledger's no_reply, started and ended.
const (
	StateRunning = "running" // the sink's latest heartbeat from its runner lists it
	StateUnknown = "unknown" // it was running when its runner went quiet
)

// Run is one run as the API gives it: the ledger's fields, flat, and what
// the sink adds.
type Run struct {
	ledger.Run
	// Elsewhere is set for a run the sink knows and this laptop's ledger
	// does not: it was sent from another machine, so it has no submit.
	Elsewhere bool  `json:"elsewhere,omitempty"`
	Live      *Live `json:"live,omitempty"` // for running and unknown
	// DurationSeconds is how long the run took: end.sink.finished minus
	// end.sink.created when the sink's ending has them, else ended minus
	// started; for a running run, the Hoard's clock minus started. Absent
	// otherwise.
	DurationSeconds *float64 `json:"duration_seconds,omitempty"`
	// PeakMemoryBytes is end.usage.memory_peak_bytes for an ended run whose
	// ending has usage with a peak above 0. Absent otherwise: a peak of 0
	// was not measured, and a running or unknown run's memory so far is
	// live.memory_bytes.
	PeakMemoryBytes *int64 `json:"peak_memory_bytes,omitempty"`
	// UsualSeconds is how long the same command usually takes: the median
	// duration of its history (see history.fill). Absent when it has too
	// little history.
	UsualSeconds *float64 `json:"usual_seconds,omitempty"`
	// OverdueAt is when the run, if still running, has run past its usual
	// time (see Overdue). Absent with UsualSeconds, and for a run that has
	// ended or has no start.
	OverdueAt *Time `json:"overdue_at,omitempty"`
}

// Live is a run's reading in its runner's latest heartbeat.
type Live struct {
	Seen        Time    `json:"seen"`
	AgeSeconds  float64 `json:"age_seconds"`
	MemoryBytes int64   `json:"memory_bytes"`
	CPUSeconds  float64 `json:"cpu_seconds"`
}

// RunList is `runs --json`, and later GET /v1/runs.
type RunList struct {
	Runs   []Run        `json:"runs"` // newest first; [] when empty, never null
	Ledger LedgerStatus `json:"ledger"`
	Sink   SinkStatus   `json:"sink"`
}

// LedgerStatus says what of the ledger could not be used.
type LedgerStatus struct {
	// Error is why the ledger could not be read at all (its directory cannot
	// be listed); the list then holds only what the sink gave.
	Error        string   `json:"error,omitempty"`
	SkippedLines int      `json:"skipped_lines"`
	UnreadFiles  []string `json:"unread_files"`          // [] when none
	CacheError   string   `json:"cache_error,omitempty"` // a sink ending could not be written back
}

// RunsFilter picks runs. The zero value lists every run.
type RunsFilter struct {
	Since   time.Time // runs whose earliest time is at or after it
	RepoKey string    // snapshot.RepoKey of the repo
	Runner  string
	State   string // one of the five states
	NoSink  bool   // read the ledger alone
	// SinkBudget is all the time the sink is given, connecting included;
	// zero for the Hoard's own, SinkBudget.
	SinkBudget time.Duration
}

// runsQuery is the state of one call to Runs.
type runsQuery struct {
	h      *Hoard
	f      RunsFilter
	now    time.Time
	ledger *ledger.Ledger
	list   RunList
	lines  []ledger.Line
	// allWeeks is set once lines holds every week of the ledger.
	allWeeks bool
	// from is the since lines were read from.
	from time.Time
	// historyReads counts the reads of weeks before from for history.
	historyReads int
	// historyPartial is set when such a read failed or left a file unread:
	// a run may lack much of its history. A skipped line does not set it:
	// it costs at most one run of history. Runs ignores it; Health does
	// not.
	historyPartial bool
}

// Runs lists the laptop's runs with the sink's figures and live state. It
// never fails: a ledger that cannot be read is in the list's Ledger, a sink
// that cannot answer in its Sink.
func (h *Hoard) Runs(ctx context.Context, f RunsFilter) RunList {
	return h.newRunsQuery(f).runs(ctx)
}

// runs is Runs for q's filter.
func (q *runsQuery) runs(ctx context.Context) RunList {
	h, f := q.h, q.f
	// The sink's endings are cached at the runner's finish, which a runner
	// clock that is behind can put in the week before Since's. Reading a
	// week more lets them be read back; selectRuns windows by the laptop's
	// own lines, so the extra week adds no run to the list.
	from := f.Since
	if !from.IsZero() {
		from = from.Add(-7 * 24 * time.Hour)
	}
	// The weeks before from that history needs are read apart, once the
	// runs are known: see history.
	q.read(from)
	runs := q.selectRuns()
	// A run's submit can be in a week before Since's, which Read leaves
	// out, while its end is in the window: a run in flight as the week
	// turned, or one attached to later. Folded without its submit, it would
	// count from its end. Every week holds the run's real start.
	if !q.allWeeks && slices.ContainsFunc(runs, func(r Run) bool { return r.Submit == nil }) {
		q.read(time.Time{})
		runs = q.selectRuns()
	}

	if f.NoSink {
		// Reading the name touches only the laptop's files, never the sink.
		// A laptop with no sink says so, so a reader knows that asking
		// with the sink would add nothing; a name that cannot be found is
		// left out.
		name, err := h.currentSink()
		switch {
		case errors.Is(err, ErrNoSink):
			q.list.Sink = SinkStatus{Skipped: err.Error()}
		case err != nil:
			q.list.Sink = SinkStatus{Skipped: "not asked (--no-sink)"}
		default:
			q.list.Sink = SinkStatus{Name: name, Skipped: "not asked (--no-sink)"}
		}
	} else {
		runs = q.askSink(ctx, runs)
	}

	runs = slices.DeleteFunc(runs, func(r Run) bool { return f.State != "" && r.State != f.State })
	hs := q.history(runs)
	for i := range runs {
		fillFigures(&runs[i], q.now)
		hs.fill(&runs[i])
	}
	slices.SortStableFunc(runs, func(a, b Run) int {
		return cmp.Or(sortTime(b).Compare(sortTime(a)), cmp.Compare(a.RunID, b.RunID), cmp.Compare(a.Key, b.Key))
	})
	q.list.Runs = runs
	if runs == nil {
		q.list.Runs = []Run{}
	}
	return q.list
}

// newRunsQuery is the state of one call to Runs, or Run, with filter f.
func (h *Hoard) newRunsQuery(f RunsFilter) *runsQuery {
	return &runsQuery{
		h: h, f: f, now: h.now(), ledger: ledger.Open(h.dir),
		list: RunList{Ledger: LedgerStatus{UnreadFiles: []string{}}},
	}
}

// budget is the time the sink is given: the filter's, else the Hoard's.
func (q *runsQuery) budget() time.Duration {
	return cmp.Or(q.f.SinkBudget, q.h.budget)
}

// askSink asks the sink, within q.budget(), how each of runs ended and which
// runs are active, and returns the runs selected again with what it
// answered: q.lines folded, with the live runs marked and those from
// elsewhere added. q.list.Sink says how the asking went.
func (q *runsQuery) askSink(ctx context.Context, runs []Run) []Run {
	name, err := q.h.currentSink()
	if err == nil {
		ctx, cancel := context.WithTimeout(ctx, q.budget())
		defer cancel()
		err = q.askEndings(ctx, runs)
		runs = q.selectRuns()
		// active is asked even after runs failed, while the budget lasts;
		// the first failure is the one reported.
		aerr := ctx.Err()
		if aerr == nil {
			aerr = q.askActive(ctx, &runs)
		}
		if err == nil {
			err = aerr
		}
	}
	q.list.Sink = q.h.sinkStatusWithin(name, err, q.budget())
	return runs
}

// read replaces q.lines with the ledger's lines from since's week on, and
// q.list.Ledger with what of them could not be used. A ledger that cannot be
// listed gives no lines.
func (q *runsQuery) read(since time.Time) {
	lines, skipped, unread, err := q.ledger.Read(since)
	q.allWeeks, q.from = since.IsZero(), since
	if err != nil {
		q.list.Ledger.Error = err.Error()
		q.lines = nil
		return
	}
	q.lines = lines
	q.list.Ledger.SkippedLines = skipped
	q.list.Ledger.UnreadFiles = unread
	if unread == nil {
		q.list.Ledger.UnreadFiles = []string{}
	}
}

// selectRuns folds q.lines and keeps the runs in Since's window that pass
// the Runner and RepoKey filters.
func (q *runsQuery) selectRuns() []Run {
	// A run is in the window by this laptop's own lines. The sink's endings
	// are timed by the runner's clock, which may be behind the laptop's:
	// they must not move a run this laptop saw out of the window it saw it
	// in. A run with no line of its own has only the sink's time.
	var own []ledger.Line
	for _, l := range q.lines {
		if l.Kind != ledger.KindEnded || l.End == nil || l.End.From != ledger.FromSink {
			own = append(own, l)
		}
	}
	seen := map[string]time.Time{}
	for _, r := range ledger.Runs(own) {
		seen[runIdentity(r)] = r.Earliest()
	}
	var runs []Run
	for _, r := range ledger.Runs(q.lines) {
		at, ok := seen[runIdentity(r)]
		if !ok {
			at = r.Earliest()
		}
		if at.Before(q.f.Since) ||
			q.f.Runner != "" && r.Runner != q.f.Runner ||
			q.f.RepoKey != "" && (r.Submit == nil || r.Submit.RepoKey != q.f.RepoKey) {
			continue
		}
		runs = append(runs, Run{Run: r})
	}
	return runs
}

// runIdentity names a run of the ledger by its run ID, else its key.
func runIdentity(r ledger.Run) string {
	if r.RunID != "" {
		return "run " + r.RunID
	}
	return "key " + r.Key
}

// askEndings asks the sink how each of runs ended that the ledger has no
// sink ending for (a run ID that is not one, which the sink would refuse
// with its whole batch, is left out), newest first, sinkquery.MaxRunIDs at
// a time, and appends each answer to q.lines and to the ledger. It stops at
// the first batch that fails and returns its error, wrapped with how many
// runs were not asked about when an earlier batch was answered.
func (q *runsQuery) askEndings(ctx context.Context, runs []Run) error {
	var ask []Run
	for _, r := range runs {
		if sinkquery.ValidRunID(r.RunID) && (r.End == nil || r.End.From != ledger.FromSink) {
			ask = append(ask, r)
		}
	}
	for i := 0; i < len(ask); i += sinkquery.MaxRunIDs {
		batch := ask[i:min(i+sinkquery.MaxRunIDs, len(ask))]
		req := sinkquery.Request{Name: sinkquery.Runs, Hours: q.hoursSince(batch[len(batch)-1].Earliest())}
		for _, r := range batch {
			req.RunIDs = append(req.RunIDs, r.RunID)
		}
		rows, err := q.h.SinkQuery(ctx, req)
		if err == nil {
			var ends []sinkquery.RunEnd
			if ends, err = sinkquery.Decode[sinkquery.RunEnd](rows); err == nil {
				q.cacheEndings(req.RunIDs, ends)
				continue
			}
		}
		if i > 0 {
			return fmt.Errorf("%w; %d runs were not asked about", err, len(ask)-i)
		}
		return err
	}
	return nil
}

// hoursSince is the runs query's window that reaches back to t: the whole
// hours from t to now, rounded up, plus one; 0, everything the sink keeps,
// when that is more than sinkquery.MaxHours.
func (q *runsQuery) hoursSince(t time.Time) int {
	hours := math.Ceil(q.now.Sub(t).Hours()) + 1
	switch {
	case hours > sinkquery.MaxHours:
		return 0
	case hours < 1:
		// A run that started after the laptop's clock: the shortest window.
		return 1
	}
	return int(hours)
}

// cacheEndings adds the sink's endings of the runs asked about to q.lines
// and writes them to the ledger, so no later Runs asks again. A row for a
// run that was not asked about is dropped, and so is one with no finished
// time: the ledger times an ending by it, so without it the run would show
// as ended in year 1, and cached it would never be asked about again. Such
// a run stays as the laptop's own lines have it, and the next Runs asks.
func (q *runsQuery) cacheEndings(asked []string, ends []sinkquery.RunEnd) {
	for _, e := range ends {
		if !slices.Contains(asked, e.RunID) || e.Finished == nil {
			continue
		}
		line := sinkEndLine(e)
		q.lines = append(q.lines, line)
		// ErrCompress means the line was written; compressing old weeks is
		// another Append's business.
		if err := q.ledger.Append(line); err != nil && !errors.Is(err, ledger.ErrCompress) && q.list.Ledger.CacheError == "" {
			q.list.Ledger.CacheError = err.Error()
		}
	}
}

// sinkEndLine is the ledger's keyless ended line for the sink's ending e,
// which has a finished time. A created time e lacks is zero, which the
// ledger leaves out.
func sinkEndLine(e sinkquery.RunEnd) ledger.Line {
	var created time.Time
	if e.Created != nil {
		created = e.Created.Time
	}
	usage := &ledger.Usage{MemoryPeakBytes: e.MemoryPeakBytes, CPUSeconds: e.CoreMinutes * 60}
	if e.TmpPeakBytes != nil && e.OverlayPeakBytes != nil {
		usage.Discarded = &ledger.Discarded{TmpPeakBytes: *e.TmpPeakBytes, OverlayPeakBytes: *e.OverlayPeakBytes}
	}
	return ledger.Line{
		Kind: ledger.KindEnded, Time: e.Finished.Time, RunID: e.RunID, Runner: e.Runner,
		End: &ledger.End{
			Reason: e.Reason, ExitCode: e.ExitCode, Usage: usage, From: ledger.FromSink,
			Sink: &ledger.SinkEnd{
				Created: created, Finished: e.Finished.Time, MemoryLimitBytes: e.MemoryLimitBytes,
				UsedGiBMinutes: e.UsedGiBMinutes, ReservedGiBMinutes: e.ReservedGiBMinutes, CoreMinutes: e.CoreMinutes,
			},
		},
	}
}

// askActive asks the sink which runs its runners' latest heartbeats list,
// marks those of runs that have not ended running or unknown, and adds to
// runs those the ledger has no line for.
func (q *runsQuery) askActive(ctx context.Context, runs *[]Run) error {
	b, err := q.h.SinkQuery(ctx, sinkquery.Request{Name: sinkquery.Active})
	if err != nil {
		return err
	}
	rows, err := sinkquery.Decode[sinkquery.ActiveRun](b)
	if err != nil {
		return err
	}
	byID := map[string]int{}
	for i, r := range *runs {
		if r.RunID != "" {
			byID[r.RunID] = i
		}
	}
	var known map[string]bool // every run ID in the lines read
	for _, a := range rows {
		if i, ok := byID[a.RunID]; ok {
			(*runs)[i] = liveRun((*runs)[i], &a)
			continue
		}
		if q.f.Runner != "" && a.Runner != q.f.Runner || q.f.RepoKey != "" {
			continue // no run of the ledger could pass, so neither can this
		}
		if known == nil {
			known = q.knownRunIDs()
		}
		if known[a.RunID] {
			continue // this laptop's run, outside the window or the filters
		}
		*runs = append(*runs, liveRun(Run{
			Run: ledger.Run{RunID: a.RunID, Runner: a.Runner},
			// A ledger that could not be read whole cannot say where a run
			// came from.
			Elsewhere: q.list.Ledger.Error == "" && len(q.list.Ledger.UnreadFiles) == 0 && q.list.Ledger.SkippedLines == 0,
		}, &a))
	}
	return nil
}

// liveRun is r as its runner's latest heartbeat a, which lists it, leaves
// it: running with a's reading as Live, or unknown when a is older than
// QuietAfter by the sink's clock, as Health has it. An ended run, or a nil
// a, leaves r as it is.
func liveRun(r Run, a *sinkquery.ActiveRun) Run {
	if a == nil || r.State == ledger.StateEnded {
		return r
	}
	r.State = StateRunning
	if a.AgeSeconds > QuietAfter.Seconds() {
		r.State = StateUnknown
	}
	r.Live = &Live{Seen: Time{a.Seen.Time}, AgeSeconds: a.AgeSeconds, MemoryBytes: a.MemoryBytes, CPUSeconds: a.CPUSeconds}
	return r
}

// knownRunIDs is every run ID in the ledger's lines, read from every week
// if q.lines does not hold them all. That read's skipped lines and unread
// files, which include those of every earlier read, become q.list.Ledger's.
func (q *runsQuery) knownRunIDs() map[string]bool {
	lines := q.lines
	if !q.allWeeks && q.list.Ledger.Error == "" {
		all, skipped, unread, err := q.ledger.Read(time.Time{})
		if err != nil {
			q.list.Ledger.Error = err.Error()
		} else {
			lines = all
			q.list.Ledger.SkippedLines = skipped
			if unread != nil {
				q.list.Ledger.UnreadFiles = unread
			}
		}
	}
	known := map[string]bool{}
	for _, l := range lines {
		if l.RunID != "" {
			known[l.RunID] = true
		}
	}
	return known
}

// history is the history the usual times of runs are found in: the runs
// of q.lines, and of the weeks before them that the runs' history can
// reach back to, read once for all of runs and only when one of them could
// have a usual time. What of those earlier weeks cannot be read is not
// q.list.Ledger's: it is no part of the list, and a run simply has less
// history. The weeks reach a week further back than its history does, as
// Runs reads a week more for the sink's endings.
func (q *runsQuery) history(runs []Run) *history {
	lines := q.lines
	var first time.Time
	for _, r := range runs {
		if _, ok := historyKey(r.Run); ok && (first.IsZero() || r.Submitted.Before(first)) {
			first = *r.Submitted
		}
	}
	if !first.IsZero() && !q.allWeeks && q.list.Ledger.Error == "" {
		from := first.Add(-HistoryWindow - 7*24*time.Hour)
		if from.Before(q.from) {
			q.historyReads++
			// Only lines matter to the list; what could not be read is
			// left out of its Ledger.
			earlier, _, unread, err := q.ledger.ReadBefore(from, q.from)
			q.historyPartial = err != nil || len(unread) > 0
			if err == nil {
				lines = append(earlier, q.lines...)
			}
		}
	}
	return newHistory(ledger.Runs(lines))
}

// fillFigures sets r's DurationSeconds and PeakMemoryBytes by the rules on
// Run, a running run's duration by the laptop's now.
func fillFigures(r *Run, now time.Time) {
	if d, ok := durationOf(*r, now); ok {
		s := d.Seconds()
		r.DurationSeconds = &s
	}
	// A job that ran cannot have held 0 bytes: a peak of 0 was not measured.
	if r.State == ledger.StateEnded && r.End != nil && r.End.Usage != nil && r.End.Usage.MemoryPeakBytes > 0 {
		m := r.End.Usage.MemoryPeakBytes
		r.PeakMemoryBytes = &m
	}
}

// durationOf is r's duration by the rules on Run.DurationSeconds, a
// running run's by now; false when it has none.
func durationOf(r Run, now time.Time) (time.Duration, bool) {
	var d time.Duration
	switch {
	case r.End != nil && r.End.Sink != nil && !r.End.Sink.Created.IsZero() && !r.End.Sink.Finished.IsZero():
		d = r.End.Sink.Finished.Sub(r.End.Sink.Created)
	case r.State == ledger.StateEnded && r.Ended != nil && r.Started != nil:
		d = r.Ended.Sub(*r.Started)
	case r.State == StateRunning && r.Started != nil:
		d = now.Sub(*r.Started)
	default:
		return 0, false
	}
	return d, d >= 0
}

// sortTime is the time a run sorts by: its earliest in the ledger, or for a
// run the ledger does not hold, when the sink last saw it.
func sortTime(r Run) time.Time {
	if t := r.Earliest(); !t.IsZero() || r.Live == nil {
		return t
	}
	return r.Live.Seen.Time
}
