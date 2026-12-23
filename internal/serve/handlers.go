// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package serve

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"allmyram.org/internal/hoard"
	"allmyram.org/internal/laptopdir"
	"allmyram.org/internal/snapshot"
)

// GET /v1/hoard: the hoard's Health. Its error is only the laptop's own
// files, a 500.
func (s *Server) handleHoard(w http.ResponseWriter, r *http.Request) {
	if _, ok := params(w, r); !ok {
		return
	}
	// Health gives the sink hoard.SinkBudget, as `allmyram hoard` does.
	h, err := s.b.Health(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, h)
}

// GET /v1/runs: the RunList of `allmyram runs --json` with the same
// filters.
func (s *Server) handleRuns(w http.ResponseWriter, r *http.Request) {
	q, ok := params(w, r, "since", "repo", "runner", "state", "sink")
	if !ok {
		return
	}
	since := "24h"
	if v, ok := q["since"]; ok {
		since = v
	}
	if _, err := hoard.ParseSince(since, time.Now()); err != nil {
		writeError(w, http.StatusBadRequest, "since: "+err.Error())
		return
	}
	f := hoard.RunsFilter{Runner: q["runner"]}
	if v := q["state"]; v != "" {
		if f.State, ok = hoard.ParseState(v); !ok {
			writeError(w, http.StatusBadRequest, fmt.Sprintf("state: %q is not no_reply, started, running, unknown or ended", v))
			return
		}
	}
	if v, given := q["sink"]; given {
		switch v {
		case "1":
		case "0":
			f.NoSink = true
		default:
			writeError(w, http.StatusBadRequest, fmt.Sprintf("sink: %q is not 0 or 1", v))
			return
		}
	}
	if repo, given := q["repo"]; given {
		// The repo is a path on this machine, read as `runs --repo` reads it.
		if repo == "" {
			writeError(w, http.StatusBadRequest, "repo: the path is empty")
			return
		}
		var err error
		if f.RepoKey, err = snapshot.RepoKey(r.Context(), repo); err != nil {
			writeError(w, http.StatusBadRequest, "repo: "+err.Error())
			return
		}
	}
	// The window ends now, after the repo's git lookup, however long it took.
	f.Since, _ = hoard.ParseSince(since, time.Now())
	// The sink gets hoard.SinkQueryBudget, longer than `allmyram runs`
	// gives it: Hoard asks with sink=0 first and shows that list while
	// this one waits, so nothing waits on the sink but its figures.
	f.SinkBudget = hoard.SinkQueryBudget
	writeJSON(w, http.StatusOK, s.b.Runs(r.Context(), f))
}

// GET /v1/runs/ID: one run of the ledger, joined with the sink.
func (s *Server) handleRun(w http.ResponseWriter, r *http.Request) {
	if _, ok := params(w, r); !ok {
		return
	}
	run, sink, err := s.b.Run(r.Context(), r.PathValue("id"))
	if err != nil {
		writeHoardError(w, err, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, RunAnswer{Run: run, Sink: sink})
}

// GET /v1/runs/ID/output: the run's output from the stdout and stderr
// offsets, within the time `allmyram sink-query` gives the sink.
func (s *Server) handleOutput(w http.ResponseWriter, r *http.Request) {
	q, ok := params(w, r, "stdout", "stderr")
	if !ok {
		return
	}
	var offsets [2]int64
	for i, name := range []string{"stdout", "stderr"} {
		v, given := q[name]
		if !given {
			continue
		}
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 0 {
			writeError(w, http.StatusBadRequest, fmt.Sprintf("%s: %q is not a byte offset", name, v))
			return
		}
		offsets[i] = n
	}
	ctx, cancel := context.WithTimeout(r.Context(), hoard.SinkQueryBudget)
	defer cancel()
	out, err := s.b.Output(ctx, r.PathValue("id"), offsets[0], offsets[1])
	if err != nil {
		// A sink out of time is worded as sink-query words it.
		writeHoardError(w, err, hoard.SinkQueryErrorText(err))
		return
	}
	// Each frame goes on as the sink sent it, which encoding the answer
	// whole would not keep: it escapes <, > and & and drops spaces.
	body := []byte(`{"frames":[`)
	for i, frame := range out.Frames {
		if i > 0 {
			body = append(body, ',')
		}
		body = append(body, frame...)
	}
	body = fmt.Appendf(body, `],"more":%t}`, out.More)
	writeBody(w, http.StatusOK, body)
}

// POST /v1/runs/ID/cancel: cancel the run on its runner. `allmyram cancel`
// sets no time of its own, so neither does this; the runner connection's
// own limits hold.
func (s *Server) handleCancel(w http.ResponseWriter, r *http.Request) {
	if _, ok := params(w, r); !ok {
		return
	}
	if err := s.b.Cancel(r.Context(), r.PathValue("id")); err != nil {
		writeHoardError(w, err, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, CancelAnswer{Cancelled: true})
}

// params is the request's query, each of whose parameters must be one of
// names and given once: else it answers 400 and is false. An unknown
// parameter is refused so that a viewer's typo is seen.
func params(w http.ResponseWriter, r *http.Request, names ...string) (map[string]string, bool) {
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		writeError(w, http.StatusBadRequest, "the query cannot be read: "+err.Error())
		return nil, false
	}
	q := make(map[string]string, len(values))
	for name, vs := range values {
		known := false
		for _, n := range names {
			known = known || n == name
		}
		switch {
		case !known:
			writeError(w, http.StatusBadRequest, fmt.Sprintf("%s takes no parameter %q", r.URL.Path, name))
			return nil, false
		case len(vs) != 1:
			writeError(w, http.StatusBadRequest, fmt.Sprintf("%s: given %d times; give it once", name, len(vs)))
			return nil, false
		}
		q[name] = vs[0]
	}
	return q, true
}

// writeHoardError answers err, from the Backend's Run, Output or Cancel,
// with the contract's status and words, err's own or as the caller put
// them: a run not found or never
// started 404, a sandbox still stopping 409, the laptop's own files 500,
// and anything else, the sink, the runner or the day key, 502.
func writeHoardError(w http.ResponseWriter, err error, words string) {
	status := http.StatusBadGateway
	switch {
	case errors.Is(err, hoard.ErrNoSuchRun), errors.Is(err, hoard.ErrNeverStarted):
		status = http.StatusNotFound
	case errors.Is(err, hoard.ErrStillStopping):
		status = http.StatusConflict
	case errors.Is(err, hoard.ErrLaptopFiles):
		status = http.StatusInternalServerError
	}
	writeJSON(w, status, ErrorBody{Error: words, DayKeyProblem: laptopdir.DayKeyProblemOf(err)})
}

// writeError answers status with an ErrorBody of words.
func writeError(w http.ResponseWriter, status int, words string) {
	writeJSON(w, status, ErrorBody{Error: words})
}

// writeJSON answers status with v as JSON. A write that fails is the
// viewer gone, and nothing is left to tell.
func writeJSON(w http.ResponseWriter, status int, v any) {
	body, err := json.Marshal(v)
	if err != nil {
		status, body = http.StatusInternalServerError, []byte(`{"error":"the answer could not be written as JSON"}`)
	}
	writeBody(w, status, body)
}

// writeBody answers status with body, which is JSON, and a newline.
func writeBody(w http.ResponseWriter, status int, body []byte) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	w.Write(append(body, '\n'))
}
