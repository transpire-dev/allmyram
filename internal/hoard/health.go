// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package hoard

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"time"

	"allmyram.org/internal/owner"
	"allmyram.org/internal/sinkquery"
)

// The states of a runner.
const (
	RunnerUp    RunnerState = "up"
	RunnerQuiet RunnerState = "quiet" // no heartbeat for more than QuietAfter: asleep or off
	RunnerLost  RunnerState = "lost"  // quiet with a run in flight
)

// Health is `hoard --json`, and later GET /v1/hoard.
type Health struct {
	Time Time `json:"time"` // the laptop's clock when it asked
	// Verdict is VerdictOK, VerdictAttention or VerdictWrong: the worst
	// level of Problems, or VerdictOK when there are none. Problems say why,
	// worst first; [] when there are none. See judge.
	Verdict  string    `json:"verdict"`
	Problems []Problem `json:"problems"`
	// Notes say what is worth knowing and is not a problem: each run the
	// sink says is running that has run past its usual time (see
	// Run.Overdue), newest first. They change no verdict. [] when there are
	// none; absent when they could not be checked (see notes), and from the
	// event stream's health, whose runs carry overdue_at for a viewer to
	// compare with its own clock.
	Notes []Note `json:"notes,omitzero"`
	// NotesLedgerUnread is set when Notes is nil because the ledger could
	// not be read whole, so a reader can say so; the sink not answering
	// is in Sink. It is no part of the JSON.
	NotesLedgerUnread bool           `json:"-"`
	Runners           []RunnerHealth `json:"runners"` // every runner in client.json, by name
	Sink              SinkHealth     `json:"sink"`
	Laptop            LaptopHealth   `json:"laptop"`
}

// RunnerState is a runner's state: RunnerUp, RunnerQuiet, RunnerLost, or
// "" when the sink did not answer, which JSON gives as null, as it does the
// other fields the sink gives.
type RunnerState string

func (s RunnerState) MarshalJSON() ([]byte, error) {
	if s == "" {
		return []byte("null"), nil
	}
	return json.Marshal(string(s))
}

type RunnerHealth struct {
	Name string `json:"name"`
	// State is "", null in JSON, when the sink did not answer.
	State RunnerState `json:"state"`
	// LastHeartbeat and AgeSeconds are null when the sink has no heartbeat
	// from the runner in the last 7 days, or did not answer.
	LastHeartbeat *Time    `json:"last_heartbeat"`
	AgeSeconds    *float64 `json:"age_seconds"`
	// HoardableBytes is the memory the runner lends to jobs in all,
	// counting what its running jobs hold, except on a Mac, whose host
	// cannot yet measure its VM and so adds nothing back: there it can
	// fall while a job runs. AvailableForJobsBytes is what is
	// left of it for new jobs. Both are null as LastHeartbeat is, or when
	// the heartbeat could not read the host; AvailableForJobsBytes is also
	// null from a runner older than it, which judge points out.
	HoardableBytes        *int64 `json:"hoardable_bytes"`
	AvailableForJobsBytes *int64 `json:"available_for_jobs_bytes"`
	// ActiveRuns are the runs in the runner's latest heartbeat that have not
	// ended. For a runner that is not up they are as of LastHeartbeat:
	// unknown since then, not running.
	ActiveRuns []ActiveRun `json:"active_runs"` // [] when none
	HostCert   Cert        `json:"host_cert"`
}

// Note is a run that has run past its usual time.
type Note struct {
	RunID  string `json:"run_id"`
	Runner string `json:"runner"`
	Text   string `json:"text"` // a sentence for a person; never parse it
}

type ActiveRun struct {
	RunID       string  `json:"run_id"`
	MemoryBytes int64   `json:"memory_bytes"`
	CPUSeconds  float64 `json:"cpu_seconds"`
}

// Cert is when a certificate ends, as the laptop's own files say.
type Cert struct {
	Expires  *Time `json:"expires"`   // null when the laptop has not seen it
	DaysLeft *int  `json:"days_left"` // whole days, rounded down; negative once it has ended
}

type SinkHealth struct {
	SinkStatus
	HostCert Cert `json:"host_cert"`
}

type LaptopHealth struct {
	DayKey     Cert `json:"day_key"`
	ClientCert Cert `json:"client_cert"`
}

// Health reports the hoard's health. Its error is only a laptop whose own
// files cannot be read; a sink that cannot answer is in Sink.
func (h *Hoard) Health(ctx context.Context) (Health, error) {
	ex, err := h.laptop.Expiries()
	if err != nil {
		return Health{}, err
	}
	now := h.now()
	name, err := h.currentSink()
	var rows []sinkquery.Runner
	var active []sinkquery.ActiveRun
	if err == nil {
		rows, active, err = h.askRunners(ctx)
	}
	sink := h.sinkStatus(name, err)
	if sink.Asked {
		// Asking the sink can write a new client certificate, and notes
		// the host certificate the sink presents. A read that fails keeps
		// what Expiries said.
		if expires, err := h.laptop.ClientCertExpires(); err == nil {
			ex.ClientCert = expires
		}
		if again, err := h.laptop.Expiries(); err == nil {
			ex.Sinks = again.Sinks
		}
	}
	hl := healthOf(ex, now, sink, sinkHostCert(ex, name, now), rows, active, RunnerQuiet)
	hl.Notes, hl.NotesLedgerUnread = h.notes(hl, active, now)
	return hl, nil
}

// notes is hl's notes at now from the sink's active runs: each of this
// laptop's runs that hl shows in flight on an up runner, and that has run
// past its usual time. Only when there is such a run does it read the
// ledger: the weeks of the runs a watch shows, the last pictureSpan, and
// once the weeks before them that their history reaches. It is nil when
// they could not be checked: the sink was asked and did not answer, so
// which runs are running is not known; or, with ledgerUnread, those weeks
// of the ledger could not be read whole (a skipped line among them may be
// a run's own), or a week before them that their history needs could not
// be read. [] would say no run is past its usual time.
func (h *Hoard) notes(hl Health, active []sinkquery.ActiveRun, now time.Time) (notes []Note, ledgerUnread bool) {
	if hl.Sink.Asked && !hl.Sink.Answered {
		return nil, false
	}
	notes = []Note{}
	shown := map[string]bool{} // runner and run ID
	for _, r := range hl.Runners {
		for _, a := range r.ActiveRuns {
			shown[r.Name+" "+a.RunID] = r.State == RunnerUp
		}
	}
	up := map[string]*sinkquery.ActiveRun{}
	for i, a := range active {
		if shown[a.Runner+" "+a.RunID] && a.AgeSeconds <= QuietAfter.Seconds() {
			up[a.RunID] = &active[i]
		}
	}
	if len(up) == 0 {
		return notes, false
	}
	q := h.newRunsQuery(RunsFilter{Since: now.Add(-pictureSpan)})
	q.now = now
	q.read(q.f.Since)
	if l := q.list.Ledger; l.Error != "" || len(l.UnreadFiles) > 0 || l.SkippedLines > 0 {
		return nil, true
	}
	var runs []Run
	for _, r := range q.selectRuns() {
		if a := up[r.RunID]; a != nil && r.RunID != "" && a.Runner == r.Runner {
			runs = append(runs, liveRun(r, a))
		}
	}
	hs := q.history(runs)
	if q.historyPartial {
		return nil, true
	}
	for _, r := range runs {
		fillFigures(&r, now)
		hs.fill(&r)
		if r.Overdue(now) {
			notes = append(notes, Note{RunID: r.RunID, Runner: r.Runner, Text: fmt.Sprintf("%s on %s has run %s; it usually takes %s",
				r.RunID, r.Runner, DurationText(now.Sub(*r.Started)), DurationText(time.Duration(*r.UsualSeconds*float64(time.Second))))})
		}
	}
	return notes, false
}

// healthOf is the hoard's health at the laptop's now, from the laptop's
// files ex, the sink's status and host certificate, and, when the sink
// answered, its runner rows and active runs. A runner of ex with no row and
// no active run is in state unheard: RunnerQuiet for the sink's runners
// query, which looks back 7 days, and "" from a young follow snapshot,
// which cannot yet tell.
func healthOf(ex owner.Expiries, now time.Time, sink SinkStatus, hostCert Cert, rows []sinkquery.Runner, active []sinkquery.ActiveRun, unheard RunnerState) Health {
	hl := Health{
		Time: Time{now},
		Sink: SinkHealth{SinkStatus: sink, HostCert: hostCert},
		Laptop: LaptopHealth{
			DayKey:     certAt(ex.DayKey, now),
			ClientCert: certAt(ex.ClientCert, now),
		},
	}
	byName := map[string]sinkquery.Runner{}
	for _, r := range rows {
		byName[r.Runner] = r
	}
	runs := map[string][]ActiveRun{}
	for _, a := range active {
		runs[a.Runner] = append(runs[a.Runner], ActiveRun{RunID: a.RunID, MemoryBytes: a.MemoryBytes, CPUSeconds: a.CPUSeconds})
	}
	for _, m := range ex.Runners {
		r := RunnerHealth{Name: m.Name, ActiveRuns: []ActiveRun{}, HostCert: certAt(m.HostCertExpires, now)}
		if sink.Answered {
			if len(runs[m.Name]) > 0 {
				r.ActiveRuns = runs[m.Name]
			}
			row, ok := byName[m.Name]
			if ok {
				r.LastHeartbeat = &Time{row.LastHeartbeat.Time}
				r.AgeSeconds = &row.AgeSeconds
				r.HoardableBytes = row.HoardableBytes
				r.AvailableForJobsBytes = row.AvailableForJobsBytes
			}
			switch {
			case ok:
				r.State = runnerState(row.AgeSeconds, len(r.ActiveRuns))
			case len(r.ActiveRuns) > 0:
				r.State = RunnerLost
			default:
				r.State = unheard
			}
		}
		hl.Runners = append(hl.Runners, r)
	}
	hl.Verdict, hl.Problems = judge(hl)
	return hl
}

// runnerState is the state of a runner whose latest heartbeat is
// ageSeconds old and lists activeRuns runs that have not ended. Age is by
// the sink's clock, so the laptop's own clock does not decide whether a
// runner is up.
func runnerState(ageSeconds float64, activeRuns int) RunnerState {
	switch {
	case ageSeconds <= QuietAfter.Seconds():
		return RunnerUp
	case activeRuns > 0:
		return RunnerLost
	default:
		return RunnerQuiet
	}
}

// sinkHostCert is the host certificate of the sink named name, as of now.
func sinkHostCert(ex owner.Expiries, name string, now time.Time) Cert {
	var c Cert
	for _, s := range ex.Sinks {
		if s.Name == name {
			c = certAt(s.HostCertExpires, now)
		}
	}
	return c
}

// askRunners asks the sink runners and then active, both within h.budget.
func (h *Hoard) askRunners(ctx context.Context) ([]sinkquery.Runner, []sinkquery.ActiveRun, error) {
	ctx, cancel := context.WithTimeout(ctx, h.budget)
	defer cancel()
	b, err := h.SinkQuery(ctx, sinkquery.Request{Name: sinkquery.Runners})
	if err != nil {
		return nil, nil, err
	}
	rows, err := sinkquery.Decode[sinkquery.Runner](b)
	if err != nil {
		return nil, nil, err
	}
	if b, err = h.SinkQuery(ctx, sinkquery.Request{Name: sinkquery.Active}); err != nil {
		return nil, nil, err
	}
	active, err := sinkquery.Decode[sinkquery.ActiveRun](b)
	if err != nil {
		return nil, nil, err
	}
	return rows, active, nil
}

// certAt is a certificate ending at expires, as of now; zero expires is one
// the laptop has not seen.
func certAt(expires, now time.Time) Cert {
	if expires.IsZero() {
		return Cert{}
	}
	days := int(math.Floor(expires.Sub(now).Hours() / 24))
	return Cert{Expires: &Time{expires}, DaysLeft: &days}
}
