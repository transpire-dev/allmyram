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
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"allmyram.org/internal/hoard"
	"allmyram.org/internal/laptopdir"
	"allmyram.org/internal/ledger"
)

func TestHoard(t *testing.T) {
	f := &fakeBackend{health: hoard.Health{Verdict: "ok", Problems: []hoard.Problem{}}}
	sv := serveFor(t, f)
	status, _, body := sv.do(http.MethodGet, "/v1/hoard", nil)
	if want := mustJSON(t, f.health) + "\n"; status != http.StatusOK || body != want {
		t.Errorf("GET /v1/hoard: %d %s; want 200 %s", status, body, want)
	}
	if calls := f.called(); len(calls) != 1 || calls[0].left != 0 {
		t.Errorf("calls %+v; want one Health with no deadline of serve's own (hoard gives the sink 10s)", calls)
	}

	// The laptop's own files that cannot be read are a 500, in their words.
	f.healthErr = fmt.Errorf("reading client.json: %w", errors.New("permission denied"))
	status, _, body = sv.do(http.MethodGet, "/v1/hoard", nil)
	if status != http.StatusInternalServerError || errorWords(t, body) != f.healthErr.Error() {
		t.Errorf("GET /v1/hoard failing: %d %s; want 500 with its words", status, body)
	}
}

func TestRunsParameters(t *testing.T) {
	f := &fakeBackend{runs: hoard.RunList{Runs: []hoard.Run{}, Ledger: hoard.LedgerStatus{UnreadFiles: []string{}}}}
	sv := serveFor(t, f)
	repo := newRepo(t)
	repoKey := strings.TrimSpace(git(t, repo, "rev-list", "--max-parents=0", "HEAD"))

	for _, c := range []struct {
		query string
		since time.Duration
		want  hoard.RunsFilter // Since is checked against since
	}{
		{"", 24 * time.Hour, hoard.RunsFilter{}},
		{"?since=90m", 90 * time.Minute, hoard.RunsFilter{}},
		{"?since=7d&runner=alpha&state=no_reply&sink=0", 7 * 24 * time.Hour, hoard.RunsFilter{Runner: "alpha", State: ledger.StateNoReply, NoSink: true}},
		{"?state=running&sink=1", 24 * time.Hour, hoard.RunsFilter{State: hoard.StateRunning}},
		{"?state=&runner=", 24 * time.Hour, hoard.RunsFilter{}},
		{"?repo=" + url.QueryEscape(repo), 24 * time.Hour, hoard.RunsFilter{RepoKey: repoKey}},
		{"?since=all", 0, hoard.RunsFilter{}},
	} {
		before := time.Now()
		status, _, body := sv.do(http.MethodGet, "/v1/runs"+c.query, nil)
		after := time.Now()
		if want := mustJSON(t, f.runs) + "\n"; status != http.StatusOK || body != want {
			t.Errorf("GET /v1/runs%s: %d %s; want 200 %s", c.query, status, body, want)
			continue
		}
		calls := f.called()
		got := calls[len(calls)-1].filter
		if c.query == "?since=all" {
			if !got.Since.IsZero() {
				t.Errorf("GET /v1/runs%s: since %v; want the zero time, every week", c.query, got.Since)
			}
		} else if got.Since.Before(before.Add(-c.since)) || got.Since.After(after.Add(-c.since)) {
			t.Errorf("GET /v1/runs%s: since %v; want %v before now", c.query, got.Since, c.since)
		}
		// The run list gives the sink longer than `allmyram runs` does:
		// Hoard shows the ledger's list while it waits.
		if got.SinkBudget != hoard.SinkQueryBudget {
			t.Errorf("GET /v1/runs%s: sink budget %v; want %v", c.query, got.SinkBudget, hoard.SinkQueryBudget)
		}
		got.Since = time.Time{}
		got.SinkBudget = 0
		if got != c.want {
			t.Errorf("GET /v1/runs%s: filter %+v; want %+v", c.query, got, c.want)
		}
		if left := calls[len(calls)-1].left; left != 0 {
			t.Errorf("GET /v1/runs%s: a deadline %v away; want none of serve's own", c.query, left)
		}
	}

	n := len(f.called())
	for _, query := range []string{
		"?since=soon", "?since=", "?since=-1h", "?state=done", "?sink=2", "?sink=", "?sink=true",
		"?repo=", "?repo=" + url.QueryEscape(t.TempDir()), "?limit=5", "?Since=1h", "?since=1h&since=2h", "?since=%zz", "?since=All",
	} {
		status, header, body := sv.do(http.MethodGet, "/v1/runs"+query, nil)
		if status != http.StatusBadRequest || header.Get("Content-Type") != "application/json" {
			t.Errorf("GET /v1/runs%s: %d %s; want 400", query, status, body)
			continue
		}
		errorWords(t, body)
	}
	if got := len(f.called()); got != n {
		t.Errorf("a parameter that cannot be read still asked the hoard: %+v", f.called()[n:])
	}
}

func TestRun(t *testing.T) {
	f := &fakeBackend{
		run:     hoard.Run{Run: ledger.Run{Key: "k1", RunID: "r-1", Runner: "alpha", State: ledger.StateEnded}},
		runSink: hoard.SinkStatus{Name: "collector", Asked: true, Answered: true},
	}
	sv := serveFor(t, f)
	status, _, body := sv.do(http.MethodGet, "/v1/runs/k1", nil)
	if want := mustJSON(t, RunAnswer{Run: f.run, Sink: f.runSink}) + "\n"; status != http.StatusOK || body != want {
		t.Errorf("GET /v1/runs/k1: %d %s; want 200 %s", status, body, want)
	}
	if calls := f.called(); len(calls) != 1 || calls[0].args != "k1" || calls[0].left != 0 {
		t.Errorf("calls %+v; want Run(k1) with no deadline of serve's own", calls)
	}
	if status, _, body := sv.do(http.MethodGet, "/v1/runs/k1?verbose=1", nil); status != http.StatusBadRequest {
		t.Errorf("GET /v1/runs/k1?verbose=1: %d %s; want 400", status, body)
	}
}

// Each of the hoard's errors has the contract's status, and the error's
// own words.
func TestErrorStatuses(t *testing.T) {
	stopping := fmt.Errorf("runner %q: run r-1 is not stopped yet: %w", "alpha", hoard.ErrStillStopping)
	for _, c := range []struct {
		name string
		err  error
		want int
	}{
		{"no such run", fmt.Errorf("run %q: %w", "k9", hoard.ErrNoSuchRun), http.StatusNotFound},
		{"never started", fmt.Errorf("run k2: %w", hoard.ErrNeverStarted), http.StatusNotFound},
		{"still stopping", stopping, http.StatusConflict},
		{"laptop files", fmt.Errorf("the ledger: %w", hoard.ErrLaptopFiles), http.StatusInternalServerError},
		{"no sink", hoard.ErrNoSink, http.StatusBadGateway},
		{"day key busy", fmt.Errorf("sink: %w", laptopdir.ErrDayKeyBusy), http.StatusBadGateway},
		{"runner", errors.New(`runner "alpha": connection refused`), http.StatusBadGateway},
		{"day key ended", fmt.Errorf("%w (or run that)", laptopdir.DayKeyError(laptopdir.DayKeyEnded, "the day key has expired")), http.StatusBadGateway},
		{"no day key", fmt.Errorf("%w (or run that)", laptopdir.DayKeyError(laptopdir.NoDayKey, "the laptop has no day key yet")), http.StatusBadGateway},
	} {
		f := &fakeBackend{runErr: c.err, outputErr: c.err, cancelErr: c.err}
		sv := serveFor(t, f)
		for _, req := range []struct{ method, path string }{
			{http.MethodGet, "/v1/runs/k1"},
			{http.MethodGet, "/v1/runs/k1/output"},
			{http.MethodPost, "/v1/runs/k1/cancel"},
		} {
			want := c.want
			if req.path == "/v1/runs/k1" && (want == http.StatusConflict || laptopdir.DayKeyProblemOf(c.err) != "") {
				// Run never refuses so: a day key that stops the sink
				// query is in its answer's sink status, with a 200.
				continue
			}
			status, _, body := sv.do(req.method, req.path, nil)
			if status != want || errorWords(t, body) != c.err.Error() {
				t.Errorf("%s %s, %s: %d %s; want %d with the error's words", req.method, req.path, c.name, status, body, want)
			}
			// day_key_problem tells a viewer a new day key mends it, never
			// the words; it is left out for any other error.
			problem := laptopdir.DayKeyProblemOf(c.err)
			if problem != "" && !strings.Contains(body, `"day_key_problem":"`+string(problem)+`"`) ||
				problem == "" && strings.Contains(body, "day_key_problem") {
				t.Errorf("%s %s, %s: %s; want day_key_problem only for a day key problem, naming it", req.method, req.path, c.name, body)
			}
		}
	}
}

func TestOutput(t *testing.T) {
	f := &fakeBackend{output: hoard.Output{Frames: []json.RawMessage{json.RawMessage(`{"stream":"stdout","text":"hello\n"}`)}, More: true}}
	sv := serveFor(t, f)
	for _, c := range []struct{ query, args string }{
		{"", "k1 0 0"},
		{"?stdout=6", "k1 6 0"},
		{"?stdout=6&stderr=9223372036854775807", "k1 6 9223372036854775807"},
		{"?stderr=0", "k1 0 0"},
	} {
		status, _, body := sv.do(http.MethodGet, "/v1/runs/k1/output"+c.query, nil)
		if want := mustJSON(t, f.output) + "\n"; status != http.StatusOK || body != want {
			t.Errorf("GET output%s: %d %s; want 200 %s", c.query, status, body, want)
			continue
		}
		calls := f.called()
		last := calls[len(calls)-1]
		if last.args != c.args {
			t.Errorf("GET output%s: Output(%s); want Output(%s)", c.query, last.args, c.args)
		}
		// sink-query's 30 seconds.
		if last.left <= 29*time.Second || last.left > hoard.SinkQueryBudget {
			t.Errorf("GET output%s: a deadline %v away; want %v", c.query, last.left, hoard.SinkQueryBudget)
		}
	}
	n := len(f.called())
	for _, query := range []string{"?stdout=-1", "?stderr=-5", "?stdout=x", "?stdout=", "?stdout=1.5", "?stdout=9223372036854775808", "?offset=3", "?stdout=1&stdout=2"} {
		status, _, body := sv.do(http.MethodGet, "/v1/runs/k1/output"+query, nil)
		if status != http.StatusBadRequest {
			t.Errorf("GET output%s: %d %s; want 400", query, status, body)
			continue
		}
		errorWords(t, body)
	}
	if got := len(f.called()); got != n {
		t.Errorf("an offset that cannot be read still asked the hoard: %+v", f.called()[n:])
	}
}

// Each frame is passed on byte for byte, as the sink sent it.
func TestOutputFramesAsTheSinkSentThem(t *testing.T) {
	frame := `{"stream":"stdout", "text":"a < b && c > d\n"}`
	f := &fakeBackend{output: hoard.Output{Frames: []json.RawMessage{json.RawMessage(frame), json.RawMessage(`{"stream":"stderr"}`)}}}
	sv := serveFor(t, f)
	status, _, body := sv.do(http.MethodGet, "/v1/runs/k1/output", nil)
	if want := `{"frames":[` + frame + `,{"stream":"stderr"}],"more":false}` + "\n"; status != http.StatusOK || body != want {
		t.Errorf("GET output: %d %s; want 200 %s", status, body, want)
	}
	f.output = hoard.Output{Frames: []json.RawMessage{}, More: true}
	if _, _, body := sv.do(http.MethodGet, "/v1/runs/k1/output", nil); body != `{"frames":[],"more":true}`+"\n" {
		t.Errorf("GET output with no frames: %s", body)
	}
}

// A query out of time says so as sink-query does.
func TestOutputLate(t *testing.T) {
	f := &fakeBackend{outputErr: fmt.Errorf("sink %q: %w", "collector", context.DeadlineExceeded)}
	sv := serveFor(t, f)
	status, _, body := sv.do(http.MethodGet, "/v1/runs/k1/output", nil)
	if want := `sink "collector": the sink did not answer within 30s`; status != http.StatusBadGateway || errorWords(t, body) != want {
		t.Errorf("GET output late: %d %s; want 502 %q", status, body, want)
	}
}

func TestCancel(t *testing.T) {
	f := &fakeBackend{}
	sv := serveFor(t, f)
	status, _, body := sv.do(http.MethodPost, "/v1/runs/r-1/cancel", nil)
	if status != http.StatusOK || body != `{"cancelled":true}`+"\n" {
		t.Errorf("POST cancel: %d %s; want 200 cancelled", status, body)
	}
	if calls := f.called(); len(calls) != 1 || calls[0].args != "r-1" || calls[0].left != 0 {
		t.Errorf("calls %+v; want Cancel(r-1) with no deadline of serve's own, as allmyram cancel has none", calls)
	}
	if status, _, body := sv.do(http.MethodPost, "/v1/runs/r-1/cancel?force=1", nil); status != http.StatusBadRequest {
		t.Errorf("POST cancel?force=1: %d %s; want 400", status, body)
	}
	if status, _, body := sv.do(http.MethodGet, "/v1/hoard?x=1", nil); status != http.StatusBadRequest {
		t.Errorf("GET /v1/hoard?x=1: %d %s; want 400", status, body)
	}
	if status, _, body := sv.do(http.MethodGet, "/v1/events?x=1", nil); status != http.StatusBadRequest {
		t.Errorf("GET /v1/events?x=1: %d %s; want 400", status, body)
	}
}

// With the real Hoard over a temp config and ledger, and no sink: the
// list from the ledger alone, and one run found by key and by run ID.
func TestRealHoard(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "allmyram")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(dir, "client.json") // not there: the laptop has no sink
	d, err := laptopdir.Open(config)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(-time.Hour).UTC()
	for _, l := range []ledger.Line{
		{Kind: ledger.KindSubmit, Time: at, Key: "k1", Runner: "alpha", Submit: &ledger.Submit{RepoPath: "/src/example", RepoKey: "rk", Command: []string{"just", "check"}}},
		{Kind: ledger.KindStarted, Time: at.Add(time.Second), Key: "k1", RunID: "r-1", Runner: "alpha"},
		{Kind: ledger.KindEnded, Time: at.Add(time.Minute), RunID: "r-1", End: &ledger.End{State: "Exited", Reason: "Completed", From: "client"}},
	} {
		if err := ledger.Open(d).Append(l); err != nil {
			t.Fatal(err)
		}
	}
	h, err := hoard.Open(config)
	if err != nil {
		t.Fatal(err)
	}
	sv := serveFor(t, h)

	status, _, body := sv.do(http.MethodGet, "/v1/runs?sink=0", nil)
	var list hoard.RunList
	if err := json.Unmarshal([]byte(body), &list); status != http.StatusOK || err != nil {
		t.Fatalf("GET /v1/runs?sink=0: %d %s", status, body)
	}
	if len(list.Runs) != 1 || list.Runs[0].Key != "k1" || list.Runs[0].RunID != "r-1" || list.Runs[0].State != ledger.StateEnded || list.Sink.Asked {
		t.Errorf("GET /v1/runs?sink=0 = %s; want k1 ended, the sink not asked", body)
	}

	for _, id := range []string{"k1", "r-1"} {
		status, _, body := sv.do(http.MethodGet, "/v1/runs/"+id, nil)
		// A Run reads back as its ledger.Run, its own fields aside.
		var a struct {
			Run  ledger.Run       `json:"run"`
			Sink hoard.SinkStatus `json:"sink"`
		}
		if err := json.Unmarshal([]byte(body), &a); status != http.StatusOK || err != nil {
			t.Fatalf("GET /v1/runs/%s: %d %s", id, status, body)
		}
		if a.Run.Key != "k1" || a.Run.RunID != "r-1" || a.Run.State != ledger.StateEnded || a.Sink.Asked || a.Sink.Skipped != "the laptop has no sink" {
			t.Errorf("GET /v1/runs/%s = %s; want k1 and a sink skipped for want of one", id, body)
		}
	}
	status, _, body = sv.do(http.MethodGet, "/v1/runs/k9", nil)
	if want := `run "k9": no such run in this laptop's ledger`; status != http.StatusNotFound || errorWords(t, body) != want {
		t.Errorf("GET /v1/runs/k9: %d %s; want 404 %q", status, body, want)
	}
}

// git runs git in dir and returns its output.
func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.org", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.org")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

// newRepo is a git repository with one commit.
func newRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	git(t, dir, "init", "-q")
	git(t, dir, "commit", "-q", "--allow-empty", "-m", "first")
	return dir
}
