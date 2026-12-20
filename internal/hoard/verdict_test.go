// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package hoard

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"allmyram.org/internal/owner"
	"allmyram.org/internal/sinkquery"
)

// verdictHealth is the health of a hoard with nothing wrong at testNow:
// alpha up, its certificate and the sink's with a month left.
func verdictHealth() Health {
	month := certAt(testNow.Add(30*24*time.Hour), testNow)
	beat := Time{testNow.Add(-10 * time.Second)}
	age := 10.0
	return Health{
		Time: Time{testNow},
		Runners: []RunnerHealth{
			{Name: "alpha", State: RunnerUp, LastHeartbeat: &beat, AgeSeconds: &age, ActiveRuns: []ActiveRun{}, HostCert: month},
		},
		Sink: SinkHealth{SinkStatus: SinkStatus{Name: "collector", Asked: true, Answered: true}, HostCert: month},
		// The laptop's own keys are short-lived and renewed by any command
		// at a terminal: they never count.
		Laptop: LaptopHealth{DayKey: certAt(testNow.Add(-time.Hour), testNow), ClientCert: certAt(testNow.Add(-time.Hour), testNow)},
	}
}

func TestVerdictOK(t *testing.T) {
	verdict, problems := judge(verdictHealth())
	if verdict != VerdictOK || problems == nil || len(problems) != 0 {
		t.Errorf("judge = %q, %#v; want ok and []", verdict, problems)
	}
}

func TestVerdictProblems(t *testing.T) {
	quietBeat := Time{time.Date(2026, 12, 14, 14, 2, 0, 0, time.UTC)}
	lostBeat := Time{time.Date(2026, 12, 13, 21, 30, 0, 0, time.UTC)}
	for _, tc := range []struct {
		name    string
		change  func(*Health)
		verdict string
		want    []string
	}{
		{"lost", func(h *Health) {
			h.Runners[0].State, h.Runners[0].LastHeartbeat = RunnerLost, &lostBeat
			h.Runners[0].ActiveRuns = []ActiveRun{{RunID: "r-00000000000000a1"}, {RunID: "r-00000000000000a2"}}
		}, VerdictWrong, []string{"alpha is lost, with 2 runs in flight when last seen 2026-12-13 21:30 UTC"}},
		{"lost unseen", func(h *Health) {
			h.Runners[0].State, h.Runners[0].LastHeartbeat = RunnerLost, nil
			h.Runners[0].ActiveRuns = []ActiveRun{{RunID: "r-00000000000000a1"}}
		}, VerdictWrong, []string{"alpha is lost, with 1 run in flight, not seen in 7 days"}},
		// A runner that sleeps when idle is quiet, and that is not a
		// problem (the hoard app's design, section 2).
		{"quiet", func(h *Health) {
			h.Runners[0].State, h.Runners[0].LastHeartbeat = RunnerQuiet, &quietBeat
		}, VerdictOK, []string{}},
		{"quiet unseen", func(h *Health) {
			h.Runners[0].State, h.Runners[0].LastHeartbeat = RunnerQuiet, nil
		}, VerdictOK, []string{}},
		{"lost today", func(h *Health) {
			h.Runners[0].State, h.Runners[0].LastHeartbeat = RunnerLost, &quietBeat
			h.Runners[0].ActiveRuns = []ActiveRun{{RunID: "r-00000000000000a1"}}
		}, VerdictWrong, []string{"alpha is lost, with 1 run in flight when last seen 14:02 UTC"}},
		{"runner certificate expired", func(h *Health) {
			h.Runners[0].HostCert = certAt(time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC), testNow)
		}, VerdictWrong, []string{"alpha's certificate expired 2026-12-12 09:00 UTC"}},
		{"runner certificate ends now", func(h *Health) {
			h.Runners[0].HostCert = certAt(testNow, testNow)
		}, VerdictWrong, []string{"alpha's certificate expired 2026-12-14 22:00 UTC"}},
		{"runner certificate in 3 days", func(h *Health) {
			h.Runners[0].HostCert = certAt(testNow.Add(3*24*time.Hour+time.Hour), testNow)
		}, VerdictAttention, []string{"alpha's certificate expires in 3 days"}},
		{"runner certificate in 7 days exactly", func(h *Health) {
			h.Runners[0].HostCert = certAt(testNow.Add(7*24*time.Hour), testNow)
		}, VerdictAttention, []string{"alpha's certificate expires in 7 days"}},
		{"runner certificate past 7 days", func(h *Health) {
			h.Runners[0].HostCert = certAt(testNow.Add(7*24*time.Hour+time.Nanosecond), testNow)
		}, VerdictOK, []string{}},
		{"runner certificate in 1 day", func(h *Health) {
			h.Runners[0].HostCert = certAt(testNow.Add(30*time.Hour), testNow)
		}, VerdictAttention, []string{"alpha's certificate expires in 1 day"}},
		{"runner certificate within a day", func(h *Health) {
			h.Runners[0].HostCert = certAt(testNow.Add(time.Hour), testNow)
		}, VerdictAttention, []string{"alpha's certificate expires within a day"}},
		{"runner certificate not seen", func(h *Health) {
			h.Runners[0].HostCert = Cert{}
		}, VerdictOK, []string{}},
		{"sink certificate in 2 days", func(h *Health) {
			h.Sink.HostCert = certAt(testNow.Add(2*24*time.Hour+time.Hour), testNow)
		}, VerdictAttention, []string{"the sink collector's certificate expires in 2 days"}},
		{"sink certificate expired", func(h *Health) {
			h.Sink.HostCert = certAt(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), testNow)
		}, VerdictWrong, []string{"the sink collector's certificate expired 2026-12-01 00:00 UTC"}},
		{"sink did not answer", func(h *Health) {
			h.Sink.SinkStatus = SinkStatus{Name: "collector", Asked: true, Error: "the sink did not answer within 10s"}
		}, VerdictAttention, []string{"the sink did not answer: the sink did not answer within 10s"}},
		{"day key busy", func(h *Health) {
			h.Sink.SinkStatus = SinkStatus{Name: "collector", Asked: true, DayKeyBusy: true, Error: "the day key is in use"}
		}, VerdictAttention, []string{"the sink could not be asked: the day key is in use"}},
		{"no sink", func(h *Health) {
			h.Sink = SinkHealth{SinkStatus: SinkStatus{Skipped: "the laptop has no sink"}}
		}, VerdictOK, []string{}},
		// A runner from before available_for_jobs_bytes says how much it
		// lends in all but not how much is left: the figure is missing,
		// and the hoard says why.
		{"older runner", func(h *Health) {
			h.Runners[0].HoardableBytes = int64p(40 << 30)
		}, VerdictAttention, []string{"how much memory alpha has left for new jobs is unknown: it or the sink runs an older allmyram"}},
		{"older runner quiet", func(h *Health) {
			h.Runners[0].State, h.Runners[0].LastHeartbeat = RunnerQuiet, &quietBeat
			h.Runners[0].HoardableBytes = int64p(40 << 30)
		}, VerdictOK, []string{}},
		{"runner that says both", func(h *Health) {
			h.Runners[0].HoardableBytes, h.Runners[0].AvailableForJobsBytes = int64p(40<<30), int64p(0)
		}, VerdictOK, []string{}},
		{"young sink", func(h *Health) {
			h.Runners[0].State, h.Runners[0].LastHeartbeat = "", nil
		}, VerdictOK, []string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := verdictHealth()
			tc.change(&h)
			verdict, problems := judge(h)
			want := []Problem{}
			for _, text := range tc.want {
				want = append(want, Problem{Level: tc.verdict, Text: text})
			}
			if verdict != tc.verdict || !slices.Equal(problems, want) {
				t.Errorf("judge = %q, %q; want %q, %q", verdict, problems, tc.verdict, tc.want)
			}
		})
	}
}

// The problems come worst first: everything wrong before anything that
// needs attention, each in the order of the runners and then the sink,
// with runners whose memory left for new jobs is unknown after every
// certificate.
func TestVerdictWorstFirst(t *testing.T) {
	h := verdictHealth()
	month := h.Runners[0].HostCert
	beat := Time{testNow.Add(-20 * time.Minute)}
	h.Runners = []RunnerHealth{
		{Name: "alpha", State: RunnerQuiet, LastHeartbeat: &beat, ActiveRuns: []ActiveRun{}, HostCert: certAt(testNow.Add(2*24*time.Hour+time.Hour), testNow)},
		{Name: "bravo", State: RunnerLost, LastHeartbeat: &beat, ActiveRuns: []ActiveRun{{RunID: "r-00000000000000b1"}}, HostCert: month},
		{Name: "charlie", State: RunnerUp, ActiveRuns: []ActiveRun{}, HostCert: certAt(testNow.Add(-time.Hour), testNow), HoardableBytes: int64p(8 << 30)},
	}
	h.Sink.SinkStatus = SinkStatus{Name: "collector", Asked: true, Error: "no route"}
	h.Sink.HostCert = certAt(testNow.Add(3*24*time.Hour+time.Hour), testNow)
	verdict, problems := judge(h)
	want := []Problem{
		{VerdictWrong, "bravo is lost, with 1 run in flight when last seen 21:40 UTC"},
		{VerdictWrong, "charlie's certificate expired 2026-12-14 21:00 UTC"},
		{VerdictAttention, "alpha's certificate expires in 2 days"},
		{VerdictAttention, "the sink collector's certificate expires in 3 days"},
		{VerdictAttention, "how much memory charlie has left for new jobs is unknown: it or the sink runs an older allmyram"},
		{VerdictAttention, "the sink did not answer: no route"},
	}
	if verdict != VerdictWrong || !slices.Equal(problems, want) {
		t.Errorf("judge = %q,\n%q\nwant wrong,\n%q", verdict, problems, want)
	}
}

// Health carries the verdict and problems, in its JSON too.
func TestHealthVerdict(t *testing.T) {
	runners, active := statesRows(testNow)
	f := &fakeLaptop{sink: "collector", expiries: healthInfo(nil, time.Time{}, time.Time{}), answer: sinkAnswers(t, runners, active)}
	hl, err := newTestHoard(t, f, testNow).Health(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// statesRows: bravo quiet, charlie lost, delta quiet and never heard.
	want := []Problem{{VerdictWrong, "charlie is lost, with 1 run in flight when last seen 21:50 UTC"}}
	if hl.Verdict != VerdictWrong || !slices.Equal(hl.Problems, want) {
		t.Errorf("Health = %q, %q; want wrong, %q", hl.Verdict, hl.Problems, want)
	}
	b, err := json.Marshal(hl)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"verdict":"wrong","problems":[{"level":"wrong","text":"charlie is lost, with 1 run in flight when last seen 21:50 UTC"}]`) {
		t.Errorf("JSON %s lacks the verdict and problems", b)
	}

	// Asked nothing it could answer: the sink's failure is the problem, and
	// the runners, with no state, are none.
	f = &fakeLaptop{sink: "collector", expiries: healthInfo(nil, time.Time{}, time.Time{}),
		answer: func(context.Context, sinkquery.Request) ([]byte, error) {
			return nil, errors.New("no route to the sink")
		}}
	hl, err = newTestHoard(t, f, testNow).Health(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if want := []Problem{{VerdictAttention, "the sink did not answer: no route to the sink"}}; hl.Verdict != VerdictAttention || !slices.Equal(hl.Problems, want) {
		t.Errorf("Health = %q, %q; want attention, %q", hl.Verdict, hl.Problems, want)
	}
}

// healthOf with no runners still gives [] problems.
func TestVerdictEmptyHoard(t *testing.T) {
	hl := healthOf(owner.Expiries{}, testNow, SinkStatus{Skipped: "the laptop has no sink"}, Cert{}, nil, nil, RunnerQuiet)
	b, err := json.Marshal(hl)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"verdict":"ok","problems":[]`) {
		t.Errorf("JSON %s; want verdict ok and problems []", b)
	}
}
