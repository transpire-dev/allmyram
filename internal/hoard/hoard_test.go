// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package hoard

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"allmyram.org/internal/filelock"
	"allmyram.org/internal/laptopdir"
	"allmyram.org/internal/sinkquery"
)

var testNow = time.Date(2026, 12, 14, 22, 0, 0, 0, time.UTC)

func TestQuietAfterIsTwoIntervals(t *testing.T) {
	if QuietAfter != 60*time.Second {
		t.Errorf("QuietAfter = %v; want 1m0s", QuietAfter)
	}
}

func TestSinkQueryWithoutASink(t *testing.T) {
	f := &fakeLaptop{}
	h := newTestHoard(t, f, testNow)
	_, err := h.SinkQuery(context.Background(), sinkquery.Request{Name: sinkquery.Runners})
	if !errors.Is(err, ErrNoSink) {
		t.Errorf("SinkQuery = %v; want ErrNoSink", err)
	}
	if got := f.requests(); len(got) != 0 {
		t.Errorf("QuerySink was given %+v; want nothing", got)
	}
}

func TestSinkQueryValidatesFirst(t *testing.T) {
	f := &fakeLaptop{sink: "collector"}
	h := newTestHoard(t, f, testNow)
	_, err := h.SinkQuery(context.Background(), sinkquery.Request{Name: sinkquery.Runs, RunIDs: []string{"r-123"}})
	if err == nil {
		t.Error("SinkQuery accepted a bad run ID")
	}
	if got := f.requests(); len(got) != 0 {
		t.Errorf("QuerySink was given %+v; want nothing", got)
	}

	// The same Hoard sends a good request on.
	req := sinkquery.Request{Name: sinkquery.Runners}
	if _, err := h.SinkQuery(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if got := f.requests(); len(got) != 1 || got[0].Name != sinkquery.Runners {
		t.Errorf("QuerySink was given %+v; want the runners query", got)
	}
}

func TestSinkStatus(t *testing.T) {
	h := newTestHoard(t, &fakeLaptop{sink: "collector"}, testNow)

	if got, want := h.sinkStatus("collector", nil), (SinkStatus{Name: "collector", Asked: true, Answered: true}); got != want {
		t.Errorf("sinkStatus(nil) = %+v; want %+v", got, want)
	}
	if got, want := h.sinkStatus("", ErrNoSink), (SinkStatus{Skipped: "the laptop has no sink"}); got != want {
		t.Errorf("sinkStatus(ErrNoSink) = %+v; want %+v", got, want)
	}
	for _, err := range []error{context.DeadlineExceeded, fmt.Errorf("asking about runs: %w", context.DeadlineExceeded)} {
		got := h.sinkStatus("collector", err)
		if got.Name != "collector" || !got.Asked || got.Answered || !strings.Contains(got.Error, "did not answer within 10s") {
			t.Errorf("sinkStatus(%v) = %+v; want asked, not answered, within 10s", err, got)
		}
	}
	late := fmt.Errorf("%w; 100 runs were not asked about", context.DeadlineExceeded)
	if got := h.sinkStatus("collector", late); got.Error != "the sink did not answer within 10s; 100 runs were not asked about" {
		t.Errorf("sinkStatus(%v) says %q; want the budget and the caller's words", late, got.Error)
	}
	h.budget = 3 * time.Second
	if got := h.sinkStatus("collector", context.DeadlineExceeded); got.Error != "the sink did not answer within 3s" {
		t.Errorf("sinkStatus with a 3s budget says %q", got.Error)
	}
	// The day key held by another process: the sink was never reached, so
	// nothing says it did not answer.
	unlock, err := filelock.Lock(h.dir.File(laptopdir.DayKeyLock))
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, busy := h.dir.LockDayKey(ctx)
	for _, err := range []error{busy, fmt.Errorf("%w; 100 runs were not asked about", busy)} {
		got := h.sinkStatus("collector", err)
		if got.Name != "collector" || !got.Asked || got.Answered || !got.DayKeyBusy || got.Error != err.Error() ||
			!strings.HasPrefix(got.Error, "the day key is in use by another allmyram process") || strings.Contains(got.Error, "did not answer") {
			t.Errorf("sinkStatus(%v) = %+v; want the day key in use, and nothing of the sink not answering", err, got)
		}
	}

	unsupported := fmt.Errorf("%w; 100 runs were not asked about", sinkquery.ErrUnsupported)
	want := SinkStatus{Name: "collector", Asked: true, TooOld: true, Error: unsupported.Error()}
	if got := h.sinkStatus("collector", unsupported); got != want {
		t.Errorf("sinkStatus(unsupported) = %+v; want %+v", got, want)
	}
	noFollow := fmt.Errorf(`sink "collector": %w`, sinkquery.ErrFollowUnsupported)
	want = SinkStatus{Name: "collector", Asked: true, TooOld: true, Error: noFollow.Error()}
	if got := h.sinkStatus("collector", noFollow); got != want {
		t.Errorf("sinkStatus(follow unsupported) = %+v; want %+v", got, want)
	}
	// too_old is left out of JSON when false, and there when true.
	if b := mustJSON(t, h.sinkStatus("collector", errors.New("lost"))); strings.Contains(b, "too_old") {
		t.Errorf("an unreachable sink's status is %s; want no too_old", b)
	}
	if b := mustJSON(t, h.sinkStatus("collector", unsupported)); !strings.Contains(b, `"too_old":true`) {
		t.Errorf("a too old sink's status is %s; want too_old true", b)
	}
	// A day key problem stopped the query: the words stay serve's, and
	// day_key_problem names it for a reader that offers the renewal.
	for _, problem := range []laptopdir.DayKeyProblem{laptopdir.DayKeyEnded, laptopdir.NoDayKey, laptopdir.DayKeyBroken} {
		stopped := fmt.Errorf("%w (or run `allmyram renew-day-key`)", laptopdir.DayKeyError(problem, "the day key has expired"))
		want = SinkStatus{Name: "collector", Asked: true, DayKeyProblem: problem, Error: stopped.Error()}
		if got := h.sinkStatus("collector", stopped); got != want {
			t.Errorf("sinkStatus(day key %s) = %+v; want %+v", problem, got, want)
		}
		if b := mustJSON(t, h.sinkStatus("collector", stopped)); !strings.Contains(b, `"day_key_problem":"`+string(problem)+`"`) {
			t.Errorf("a day key %s status is %s; want day_key_problem %q", problem, b, problem)
		}
	}
	if b := mustJSON(t, h.sinkStatus("collector", errors.New("the day key has expired"))); strings.Contains(b, "day_key_problem") {
		t.Errorf("a failure that only says the words is %s; want no day_key_problem", b)
	}
	// A deadline with no busy day key in it is the sink being late.
	if got := h.sinkStatus("collector", context.DeadlineExceeded); got.DayKeyBusy {
		t.Errorf("sinkStatus(DeadlineExceeded) = %+v; want DayKeyBusy false", got)
	}
}

func TestSinkQueryErrorSaysWhenTheSinkWasLate(t *testing.T) {
	for _, c := range []struct {
		err  error
		want string
	}{
		{fmt.Errorf("sink %q: %w", "collector", context.DeadlineExceeded), `sink "collector": the sink did not answer within 30s`},
		{context.DeadlineExceeded, "the sink did not answer within 30s"},
		{ErrNoSink, "the laptop has no sink"},
	} {
		if got := SinkQueryErrorText(c.err); got != c.want {
			t.Errorf("%v: %q, want %q", c.err, got, c.want)
		}
	}
}

// A day key another process holds stops the query before the sink is
// reached, and the words say only that.
func TestSinkQueryErrorWhenTheDayKeyIsBusy(t *testing.T) {
	d := newTestHoard(t, &fakeLaptop{}, testNow).dir
	unlock, err := filelock.Lock(d.File(laptopdir.DayKeyLock))
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, busy := d.LockDayKey(ctx)
	if got := SinkQueryErrorText(busy); got != laptopdir.ErrDayKeyBusy.Error() {
		t.Errorf("SinkQueryErrorText = %q; want %q", got, laptopdir.ErrDayKeyBusy.Error())
	}
}
