// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package runner

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"allmyram.org/internal/telemetry"
	"allmyram.org/internal/warden"
	"allmyram.org/job"
)

// fastCheck is a healthcheck with timings short enough for tests.
func fastCheck() job.Healthcheck {
	return job.Healthcheck{Test: []string{"CMD", "pg_isready"}, Interval: 20 * time.Millisecond,
		Timeout: time.Second, StartInterval: 5 * time.Millisecond, Retries: 3}
}

// waitingJob is testJob with a service db, checked by hc, whose health the
// job's own container waits on.
func waitingJob(hc job.Healthcheck) job.Job {
	j := testJob()
	j.Services = []job.Service{{Name: "db", Image: "postgres:17", Healthcheck: &hc}}
	j.DependsOn = []job.Dependency{{Service: "db", Condition: job.ServiceHealthy}}
	return j
}

// submitJob submits j against a fresh snapshot.
func (g *testRig) submitJob(j job.Job) (string, error) {
	g.t.Helper()
	repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
	return g.r.Submit(context.Background(), SubmitRequest{Job: j, Repo: repo, Snapshot: snap})
}

// mustSubmit submits j and fails the test if Submit does.
func (g *testRig) mustSubmit(j job.Job) string {
	g.t.Helper()
	id, err := g.submitJob(j)
	if err != nil {
		g.t.Fatal(err)
	}
	return id
}

// alwaysUnhealthy answers every check with output.
func alwaysUnhealthy(output string) func(context.Context, string, int) (warden.HealthcheckResponse, error) {
	return func(context.Context, string, int) (warden.HealthcheckResponse, error) {
		return warden.HealthcheckResponse{Output: output, LogTail: "db log\n"}, nil
	}
}

// waitForChecks waits until service has been checked at least n times.
func (g *testRig) waitForChecks(service string, n int) {
	g.t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for len(g.backend.checksOf(service)) < n {
		if time.Now().After(deadline) {
			g.t.Fatalf("service %s checked %d times, want at least %d", service, len(g.backend.checksOf(service)), n)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestSubmitAnswersBeforeHealthy(t *testing.T) {
	t.Parallel()
	s := newSSHRig(t)
	hc := fastCheck()
	hc.StartPeriod = time.Hour // failures don't count, so the run keeps waiting
	s.backend.healthcheck = alwaysUnhealthy("no response")
	id := s.mustSubmit(waitingJob(hc))

	rec := s.record(id)
	if rec.State != WaitingForServices || !slices.Equal(rec.WaitingFor, []string{"db"}) || rec.PodIP != "10.78.0.10" {
		t.Fatalf("record after Submit %+v, want WaitingForServices for db with the pod's IP", rec)
	}
	s.waitForChecks("db", 2)
	out, stderr, status := s.run("status "+id, "")
	if status != 0 {
		t.Fatalf("status: %d %q", status, stderr)
	}
	var st struct {
		State      State    `json:"state"`
		WaitingFor []string `json:"waiting_for"`
	}
	if err := json.Unmarshal([]byte(out), &st); err != nil {
		t.Fatalf("status output %q: %v", out, err)
	}
	if st.State != WaitingForServices || !slices.Equal(st.WaitingFor, []string{"db"}) {
		t.Errorf("status %q, want WaitingForServices and waiting_for [db]", out)
	}
	if slices.Contains(s.backend.opLog(), "start main") {
		t.Errorf("calls %q: the job's container started before db was healthy", s.backend.opLog())
	}
}

func TestWaitThenRun(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	g.backend.healthcheck = func(_ context.Context, _ string, n int) (warden.HealthcheckResponse, error) {
		return warden.HealthcheckResponse{Healthy: n >= 3, Output: "not yet"}, nil
	}
	id := g.mustSubmit(waitingJob(fastCheck()))
	rec := g.waitFor(id, func(rec Record) bool { return rec.State == Running })
	if rec.WaitingFor != nil {
		t.Errorf("waiting for %q once running, want nothing", rec.WaitingFor)
	}
	want := []string{"healthcheck db", "healthcheck db", "healthcheck db", "start main"}
	if got := g.backend.opLog(); !slices.Equal(got, want) {
		t.Errorf("calls %q, want %q", got, want)
	}
	g.backend.setStatus(id, warden.StatusResponse{State: warden.StateExited, Reason: "Completed", LogPath: "/logs/main.log"})
	rec = g.waitFor(id, tornDown)
	if rec.State != Exited || rec.Reason != "Completed" || rec.ExitCode != 0 || rec.LogPath != "/logs/main.log" {
		t.Errorf("record %+v, want Exited/Completed", rec)
	}
	if got := g.backend.opLog(); !slices.Equal(got, want) {
		t.Errorf("calls %q after the run, want no more than %q", got, want)
	}
}

// The record leaves the job's environments out, so the containers a run
// starts once its services are healthy get them from the job as submitted.
func TestWaitThenRunKeepsTheEnvironment(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	j := waitingJob(fastCheck())
	j.Env = map[string]string{"TOKEN": "job-secret"}
	j.Services = append(j.Services, job.Service{Name: "app", Image: "app:1", Env: map[string]string{"PASSWORD": "app-secret"},
		DependsOn: []job.Dependency{{Service: "db", Condition: job.ServiceHealthy}}})
	id := g.mustSubmit(j)
	g.waitFor(id, func(rec Record) bool { return rec.State == Running })
	g.backend.mu.Lock()
	starts := slices.Clone(g.backend.starts)
	g.backend.mu.Unlock()
	if len(starts) != 2 {
		t.Fatalf("Start calls %+v, want app's and the job's", starts)
	}
	for _, s := range starts {
		if !reflect.DeepEqual(s.Job.Env, j.Env) || !reflect.DeepEqual(s.Job.Services, j.Services) {
			t.Errorf("Start of %s had job %+v, want the submitted job's environments", s.Container, s.Job)
		}
	}
	if rec := g.record(id); rec.Job.Env != nil || rec.Job.Services[1].Env != nil {
		t.Errorf("record keeps environments: %+v", rec.Job)
	}
}

func TestHealthRules(t *testing.T) {
	t.Parallel()
	t.Run("start period", func(t *testing.T) {
		// Failures in the start period don't count and come every
		// StartInterval; after it, Retries failures, Interval apart, end the
		// run.
		g := newTestRig(t)
		hc := fastCheck()
		hc.StartPeriod, hc.StartInterval, hc.Interval, hc.Retries = 200*time.Millisecond, 10*time.Millisecond, 60*time.Millisecond, 2
		g.backend.healthcheck = alwaysUnhealthy("no response")
		id := g.mustSubmit(waitingJob(hc))
		rec := g.waitFor(id, tornDown)
		if rec.Reason != "StartFailed" || !strings.HasPrefix(rec.FailureDetail, `service "db" did not become healthy after 2 checks: `) {
			t.Fatalf("record %+v, want StartFailed after 2 checks", rec)
		}
		t0, checks := g.backend.lastCreate(), g.backend.checksOf("db")
		var inPeriod []time.Time
		for _, c := range checks {
			if c.Sub(t0) < 190*time.Millisecond {
				inPeriod = append(inPeriod, c)
			}
		}
		if len(inPeriod) < 5 {
			t.Errorf("%d checks in the start period, want them every 10ms", len(inPeriod))
		} else if avg := inPeriod[len(inPeriod)-1].Sub(inPeriod[0]) / time.Duration(len(inPeriod)-1); avg > 40*time.Millisecond {
			t.Errorf("checks in the start period %v apart on average, want the 10ms start interval", avg)
		}
		last := checks[len(checks)-2:]
		if last[0].Sub(t0) < hc.StartPeriod || last[1].Sub(last[0]) < hc.Interval {
			t.Errorf("counted checks at %v and %v after the start, want both after the 200ms start period and 60ms apart",
				last[0].Sub(t0), last[1].Sub(t0))
		}
	})
	t.Run("retries at interval", func(t *testing.T) {
		g := newTestRig(t)
		hc := fastCheck()
		hc.Interval, hc.Retries = 30*time.Millisecond, 3
		g.backend.healthcheck = alwaysUnhealthy("no response")
		id := g.mustSubmit(waitingJob(hc))
		rec := g.waitFor(id, tornDown)
		if rec.Reason != "StartFailed" || !strings.HasPrefix(rec.FailureDetail, `service "db" did not become healthy after 3 checks: `) {
			t.Fatalf("record %+v, want StartFailed after 3 checks", rec)
		}
		t0, checks := g.backend.lastCreate(), g.backend.checksOf("db")
		if len(checks) != 3 {
			t.Fatalf("%d checks, want 3", len(checks))
		}
		// As Docker does, the first check comes an interval after the start.
		prev := t0
		for i, c := range checks {
			if c.Sub(prev) < hc.Interval {
				t.Errorf("check %d came %v after the one before, want at least the 30ms interval", i+1, c.Sub(prev))
			}
			prev = c
		}
	})
	t.Run("success in the start period", func(t *testing.T) {
		g := newTestRig(t)
		hc := fastCheck()
		hc.StartPeriod, hc.Retries = time.Hour, 1
		g.backend.healthcheck = func(_ context.Context, _ string, n int) (warden.HealthcheckResponse, error) {
			return warden.HealthcheckResponse{Healthy: n == 4}, nil
		}
		id := g.mustSubmit(waitingJob(hc))
		g.waitFor(id, func(rec Record) bool { return rec.State == Running })
		if n := len(g.backend.checksOf("db")); n != 4 {
			t.Errorf("%d checks, want 4", n)
		}
	})
	t.Run("healthy for good", func(t *testing.T) {
		// db passes at once; cache only on its 4th check. db is not checked
		// again while the run waits for cache.
		g := newTestRig(t)
		dbHC, cacheHC := fastCheck(), fastCheck()
		cacheHC.Retries = 5
		j := testJob()
		j.Services = []job.Service{
			{Name: "db", Image: "postgres:17", Healthcheck: &dbHC},
			{Name: "cache", Image: "redis:7", Healthcheck: &cacheHC},
		}
		j.DependsOn = []job.Dependency{{Service: "db", Condition: job.ServiceHealthy}, {Service: "cache", Condition: job.ServiceHealthy}}
		g.backend.healthcheck = func(_ context.Context, svc string, n int) (warden.HealthcheckResponse, error) {
			return warden.HealthcheckResponse{Healthy: svc == "db" || n == 4}, nil
		}
		id := g.mustSubmit(j)
		g.waitFor(id, func(rec Record) bool { return rec.State == Running })
		if n := len(g.backend.checksOf("db")); n != 1 {
			t.Errorf("db checked %d times, want once", n)
		}
		if n := len(g.backend.checksOf("cache")); n != 4 {
			t.Errorf("cache checked %d times, want 4", n)
		}
	})
}

func TestServiceExitedWhileWaiting(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	hc := fastCheck()
	hc.StartPeriod = time.Hour // an exit ends the wait even in the start period
	g.backend.healthcheck = func(context.Context, string, int) (warden.HealthcheckResponse, error) {
		return warden.HealthcheckResponse{Exited: true, LogTail: "FATAL: bad config\n"}, nil
	}
	id := g.mustSubmit(waitingJob(hc))
	rec := g.waitFor(id, tornDown)
	want := "service \"db\" exited before it was healthy\n--- end of its log ---\nFATAL: bad config\n"
	if rec.State != Stopped || rec.Reason != "StartFailed" || rec.FailureDetail != want {
		t.Errorf("record %+v, want Stopped/StartFailed with detail %q", rec, want)
	}
	if rec.WaitingFor != nil {
		t.Errorf("an ended run still waits for %q", rec.WaitingFor)
	}
	if got := g.backend.stopped(); !slices.Equal(got, []string{id}) {
		t.Errorf("Stop calls %v, want one for %s", got, id)
	}
	if slices.Contains(g.backend.opLog(), "start main") {
		t.Errorf("calls %q: the job's container started", g.backend.opLog())
	}
}

func TestUnhealthyDetail(t *testing.T) {
	t.Parallel()
	t.Run("short", func(t *testing.T) {
		g := newTestRig(t)
		g.backend.healthcheck = func(context.Context, string, int) (warden.HealthcheckResponse, error) {
			return warden.HealthcheckResponse{Output: "localhost:5432 - no response\n", LogTail: "starting\n"}, nil
		}
		id := g.mustSubmit(waitingJob(fastCheck()))
		rec := g.waitFor(id, tornDown)
		want := "service \"db\" did not become healthy after 3 checks: localhost:5432 - no response\n--- end of its log ---\nstarting\n"
		if rec.Reason != "StartFailed" || rec.FailureDetail != want {
			t.Errorf("record %+v, want StartFailed with detail %q", rec, want)
		}
	})
	t.Run("capped", func(t *testing.T) {
		g := newTestRig(t)
		// Each end is marked, so a cut from the wrong end shows.
		output, tail := "HEAD"+strings.Repeat("o", 6000)+"END", "START"+strings.Repeat("l", 6000)+"TAIL"
		g.backend.healthcheck = func(context.Context, string, int) (warden.HealthcheckResponse, error) {
			return warden.HealthcheckResponse{Output: output, LogTail: tail}, nil
		}
		id := g.mustSubmit(waitingJob(fastCheck()))
		rec := g.waitFor(id, tornDown)
		d := rec.FailureDetail
		if len(d) > 9<<10 {
			t.Errorf("detail is %d bytes, want at most 9 KiB", len(d))
		}
		head, rest, ok := strings.Cut(d, "\n--- end of its log ---\n")
		if !ok || head != `service "db" did not become healthy after 3 checks: `+output[:warden.MaxReportBytes] || rest != tail[len(tail)-warden.MaxReportBytes:] {
			t.Errorf("detail %q..., want the start of the output and the end of the log, %d bytes each", d[:min(100, len(d))], warden.MaxReportBytes)
		}
	})
}

// The caps cut on a character boundary, keeping whole characters only.
func TestCapsCutOnCharacters(t *testing.T) {
	t.Parallel()
	s := strings.Repeat("é", 5) // 10 bytes, two to a character
	if got := capHead(s, 5); got != "éé" {
		t.Errorf("capHead(%q, 5) = %q, want %q", s, got, "éé")
	}
	if got := capTail(s, 5); got != "éé" {
		t.Errorf("capTail(%q, 5) = %q, want %q", s, got, "éé")
	}
}

func TestCheckFailureDetail(t *testing.T) {
	t.Parallel()
	// The client is given the warden's Detail, never its Error, which can
	// hold runsc's text.
	const runscText = `runsc: exec "pg_isready": executable file not found in $PATH`
	for _, tc := range []struct {
		name, detail, want string
	}{
		{"with detail", `service "db"'s healthcheck could not run in its image`,
			"service \"db\"'s healthcheck could not run in its image\n--- end of its log ---\ndb log\n"},
		{"without detail", "",
			"could not run service \"db\"'s healthcheck (details in the runner's log)\n--- end of its log ---\ndb log\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newTestRig(t)
			g.backend.healthcheck = func(context.Context, string, int) (warden.HealthcheckResponse, error) {
				resp := warden.HealthcheckResponse{LogTail: "db log\n", Error: runscText, Detail: tc.detail}
				return resp, &warden.Error{Message: runscText, Detail: tc.detail}
			}
			id := g.mustSubmit(waitingJob(fastCheck()))
			rec := g.waitFor(id, tornDown)
			if rec.Reason != "StartFailed" || rec.FailureDetail != tc.want {
				t.Errorf("record %+v, want StartFailed with detail %q", rec, tc.want)
			}
			if n := len(g.backend.checksOf("db")); n != 1 {
				t.Errorf("%d checks, want the first refusal to end the run", n)
			}
		})
	}
}

func TestHealthcheckCallFailureIsRetried(t *testing.T) {
	t.Parallel()
	// A call that never reached the warden says nothing about the service:
	// it is logged and tried again, and doesn't count as a failed check.
	g := newTestRig(t)
	hc := fastCheck()
	hc.Retries = 1
	g.backend.healthcheck = func(_ context.Context, _ string, n int) (warden.HealthcheckResponse, error) {
		if n < 3 {
			return warden.HealthcheckResponse{}, errWardenDown
		}
		return warden.HealthcheckResponse{Healthy: true}, nil
	}
	id := g.mustSubmit(waitingJob(hc))
	g.waitFor(id, func(rec Record) bool { return rec.State == Running })
	if n := len(g.backend.checksOf("db")); n != 3 {
		t.Errorf("%d checks, want 3", n)
	}
	if logs := g.logs.String(); strings.Count(logs, "could not reach the warden to check a service's health") != 1 {
		t.Errorf("logs %q, want the failing calls logged once", logs)
	}
}

func TestStartRefusedDetail(t *testing.T) {
	t.Parallel()
	const runscText = "warden: start container: /var/lib/allmyram/secret-path"
	for _, tc := range []struct {
		name, container, detail, want string
	}{
		{"job's container with detail", "main", `image "alpine" is not allowed on this runner`, `image "alpine" is not allowed on this runner`},
		{"job's container without detail", "main", "", "the warden could not start the job's container (details in the runner's log)"},
		{"service without detail", "web", "", `the warden could not start service "web" (details in the runner's log)`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newTestRig(t)
			g.backend.startErr = func(container string) error {
				if container != tc.container {
					return nil
				}
				return &warden.Error{Message: runscText, Detail: tc.detail}
			}
			dbHC := fastCheck()
			j := testJob()
			j.Services = []job.Service{
				{Name: "db", Image: "postgres:17", Healthcheck: &dbHC},
				{Name: "web", Image: "nginx", DependsOn: []job.Dependency{{Service: "db", Condition: job.ServiceHealthy}}},
			}
			id := g.mustSubmit(j)
			rec := g.waitFor(id, tornDown)
			if rec.State != Stopped || rec.Reason != "StartFailed" || rec.FailureDetail != tc.want {
				t.Errorf("record %+v, want Stopped/StartFailed with detail %q", rec, tc.want)
			}
		})
	}
}

func TestServiceToServiceHealth(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	aHC := fastCheck()
	j := testJob()
	j.Services = []job.Service{
		{Name: "a", Image: "postgres:17", Healthcheck: &aHC},
		{Name: "b", Image: "app", DependsOn: []job.Dependency{{Service: "a", Condition: job.ServiceHealthy}}},
	}
	j.DependsOn = []job.Dependency{{Service: "b", Condition: job.ServiceStarted}}
	g.backend.healthcheck = func(_ context.Context, _ string, n int) (warden.HealthcheckResponse, error) {
		return warden.HealthcheckResponse{Healthy: n == 2}, nil
	}
	id := g.mustSubmit(j)
	g.waitFor(id, func(rec Record) bool { return rec.State == Running })
	want := []string{"healthcheck a", "healthcheck a", "start b", "start main"}
	if got := g.backend.opLog(); !slices.Equal(got, want) {
		t.Errorf("calls %q, want %q", got, want)
	}
}

// blockingCheck makes every healthcheck wait until its context ends, then
// sends the context's error on ended. entered is signalled as each begins.
func blockingCheck(entered chan<- struct{}, ended chan<- error) func(context.Context, string, int) (warden.HealthcheckResponse, error) {
	return func(ctx context.Context, _ string, _ int) (warden.HealthcheckResponse, error) {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-ctx.Done()
		ended <- ctx.Err()
		return warden.HealthcheckResponse{}, ctx.Err()
	}
}

func TestCancelWhileWaiting(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	entered, ended := make(chan struct{}, 1), make(chan error, 1)
	g.backend.healthcheck = blockingCheck(entered, ended)
	id := g.mustSubmit(waitingJob(fastCheck()))
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("no healthcheck began")
	}
	start := time.Now()
	if err := g.r.Cancel(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Errorf("Cancel took %v", elapsed)
	}
	if rec := g.record(id); rec.State != Stopped || rec.Reason != "Cancelled" || rec.TeardownPending {
		t.Errorf("record %+v, want Stopped/Cancelled and torn down", rec)
	}
	select {
	case err := <-ended:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("the blocked healthcheck's context ended with %v, want cancelled", err)
		}
	case <-time.After(time.Second):
		t.Error("the blocked healthcheck's context was not cancelled")
	}
}

// Shutting the runner down ends a waiting run as RunnerRestarted, as it
// does a running one, and ends the healthcheck it was blocked in.
func TestCloseWhileWaiting(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	entered, ended := make(chan struct{}, 1), make(chan error, 1)
	g.backend.healthcheck = blockingCheck(entered, ended)
	id := g.mustSubmit(waitingJob(fastCheck()))
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("no healthcheck began")
	}
	closed := make(chan struct{})
	go func() { g.r.Close(); close(closed) }()
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("Close did not return while a run waited for its services")
	}
	if rec := g.record(id); rec.State != Stopped || rec.Reason != "RunnerRestarted" || rec.TeardownPending {
		t.Errorf("record %+v, want Stopped/RunnerRestarted and torn down", rec)
	}
	if g.r.Active(id) {
		t.Error("the run is still active after Close")
	}
	if !slices.Contains(g.backend.stopped(), id) {
		t.Errorf("%s was not stopped", id)
	}
	if slices.Contains(g.backend.opLog(), "start main") {
		t.Error("the job's container was started during shutdown")
	}
	select {
	case err := <-ended:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("the blocked healthcheck's context ended with %v, want cancelled", err)
		}
	default:
		t.Error("the blocked healthcheck's context did not end")
	}
	assertEmpty(t, g.cfg.StagingRoot)
}

func TestTimeLimitCoversWaiting(t *testing.T) {
	t.Parallel()
	const limit = 200 * time.Millisecond
	t.Run("checks keep failing", func(t *testing.T) {
		g := newTestRig(t)
		hc := fastCheck()
		hc.StartPeriod = time.Hour
		g.backend.healthcheck = alwaysUnhealthy("no response")
		j := waitingJob(hc)
		j.TimeLimit = limit
		id := g.mustSubmit(j)
		if rec := g.waitFor(id, tornDown); rec.State != Exited || rec.Reason != "TimedOut" {
			t.Errorf("record %+v, want Exited/TimedOut", rec)
		}
	})
	t.Run("blocked check", func(t *testing.T) {
		g := newTestRig(t)
		entered, ended := make(chan struct{}, 1), make(chan error, 1)
		g.backend.healthcheck = blockingCheck(entered, ended)
		j := waitingJob(fastCheck())
		j.TimeLimit = limit
		id := g.mustSubmit(j)
		answered := time.Now()
		rec := g.waitFor(id, finished)
		if rec.State != Exited || rec.Reason != "TimedOut" {
			t.Errorf("record %+v, want Exited/TimedOut", rec)
		}
		if late := time.Since(answered) - limit; late > g.r.poll+300*time.Millisecond {
			t.Errorf("timed out %v after the limit, want within a poll", late)
		}
		select {
		case err := <-ended:
			if err == nil {
				t.Error("the blocked healthcheck's context did not end")
			}
		case <-time.After(time.Second):
			t.Error("the blocked healthcheck's context did not end")
		}
	})
}

func TestAttachWhileWaiting(t *testing.T) {
	t.Parallel()
	s := newSSHRig(t)
	release := make(chan struct{})
	s.backend.healthcheck = func(context.Context, string, int) (warden.HealthcheckResponse, error) {
		select {
		case <-release:
			return warden.HealthcheckResponse{Healthy: true}, nil
		default:
			return warden.HealthcheckResponse{Output: "not yet"}, nil
		}
	}
	hc := fastCheck()
	hc.StartPeriod = time.Hour
	id := s.mustSubmit(waitingJob(hc))
	logPath := filepath.Join(t.TempDir(), "main.log")
	if err := os.WriteFile(logPath, []byte(criLine("stdout", "F", "hello")), 0o644); err != nil {
		t.Fatal(err)
	}
	s.backend.setStatus(id, warden.StatusResponse{State: warden.StateRunning, LogPath: logPath})
	lines := s.attachStreaming(id)
	select {
	case l, ok := <-lines:
		t.Fatalf("attach sent %q (open %v) while the run waited, want it to wait too", l, ok)
	case <-time.After(150 * time.Millisecond):
	}
	close(release)
	select {
	case l := <-lines:
		if !strings.Contains(l, b64("hello\n")) {
			t.Fatalf("attach's first line %q, want the job's output", l)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("attach sent nothing once the job's container started")
	}
	s.backend.setStatus(id, warden.StatusResponse{State: warden.StateExited, Reason: "Completed", LogPath: logPath})
	var rest []string
	for l := range lines {
		rest = append(rest, l)
	}
	if len(rest) != 1 || !strings.Contains(rest[0], `"reason":"Completed"`) {
		t.Errorf("attach ended with %q, want the Completed final line", rest)
	}
}

func TestNoServicesUnchanged(t *testing.T) {
	t.Parallel()
	startedOnly := testJob()
	startedOnly.Services = []job.Service{{Name: "db", Image: "postgres:17"}}
	startedOnly.DependsOn = []job.Dependency{{Service: "db", Condition: job.ServiceStarted}}
	for name, j := range map[string]job.Job{"no services": testJob(), "only service_started": startedOnly} {
		t.Run(name, func(t *testing.T) {
			g := newTestRig(t)
			id := g.mustSubmit(j)
			if rec := g.record(id); rec.State != Running || rec.WaitingFor != nil {
				t.Fatalf("record after Submit %+v, want Running", rec)
			}
			g.backend.setStatus(id, warden.StatusResponse{State: warden.StateExited, Reason: "Completed"})
			if rec := g.waitFor(id, tornDown); rec.State != Exited || rec.Reason != "Completed" {
				t.Errorf("record %+v, want Exited/Completed", rec)
			}
			if ops := g.backend.opLog(); len(ops) != 0 {
				t.Errorf("calls %q, want no Start or Healthcheck", ops)
			}
		})
	}
}

// A waiting run whose sandbox has gone (its pod, or a Mac runner's whole VM)
// ends at once, as a running run does when Status finds no sandbox.
func TestSandboxGoneWhileWaiting(t *testing.T) {
	t.Parallel()
	gone := &warden.Error{Message: "limavm: the VM is not running (Stopped), so run r-1 has no sandbox", Detail: warden.SandboxGoneDetail}
	for _, tc := range []struct {
		name  string
		setup func(*fakeBackend)
	}{
		{"healthcheck", func(f *fakeBackend) {
			f.healthcheck = func(context.Context, string, int) (warden.HealthcheckResponse, error) {
				return warden.HealthcheckResponse{}, gone
			}
		}},
		{"start", func(f *fakeBackend) {
			f.startErr = func(string) error { return gone }
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newTestRig(t)
			tc.setup(g.backend)
			id := g.mustSubmit(waitingJob(fastCheck())) // the default 2h time limit
			rec := g.waitFor(id, tornDown)
			if rec.State != Stopped || rec.Reason != "Error" || rec.ExitCode != -1 || rec.FailureDetail != "" {
				t.Errorf("record %+v, want Stopped/Error/-1, as for a running run whose sandbox is gone", rec)
			}
			if logs := g.logs.String(); !strings.Contains(logs, "run's sandbox is gone") {
				t.Errorf("logs %q, want the lost sandbox logged", logs)
			}
		})
	}
}

// A run that ends before the job's own container started ran nothing that
// could write to its pads, so it publishes none, even for an outcome that
// otherwise publishes (TimedOut, Error), and reports its pads as a
// Cancelled run does. A :fresh pad's empty clone must never replace the
// pad's last version.
func TestPadsNotPublishedWhenTheJobNeverStarted(t *testing.T) {
	t.Parallel()
	gone := &warden.Error{Message: "limavm: the VM is not running (Stopped), so run r-1 has no sandbox", Detail: warden.SandboxGoneDetail}
	for _, tc := range []struct {
		name   string
		reason string
		setup  func(*testRig, *job.Job)
	}{
		{"timed out while waiting", "TimedOut", func(g *testRig, j *job.Job) {
			hc := fastCheck()
			hc.StartPeriod = time.Hour
			j.Services[0].Healthcheck = &hc
			j.TimeLimit = 100 * time.Millisecond
			g.backend.healthcheck = alwaysUnhealthy("no response")
		}},
		{"sandbox gone while waiting", "Error", func(g *testRig, _ *job.Job) {
			g.backend.healthcheck = func(context.Context, string, int) (warden.HealthcheckResponse, error) {
				return warden.HealthcheckResponse{}, gone
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newTestRig(t)
			g.usePads()
			repo, snap := g.seed(map[string]string{"a.txt": "a\n"})

			// A first run leaves the pad's last version holding f.
			g.writeInPad("target", "f", "hello")
			id, err := g.r.Submit(context.Background(), SubmitRequest{Job: padJob(targetPad), Repo: repo, Snapshot: snap, Branch: "main"})
			if err != nil {
				t.Fatal(err)
			}
			g.backend.setStatus(id, warden.StatusResponse{State: warden.StateExited, Reason: "Completed"})
			g.waitFor(id, tornDown)
			before, err := g.r.pads.listVersions()
			if err != nil || len(before) != 1 {
				t.Fatalf("versions %v (err %v), want the first run's one", before, err)
			}
			g.backend.onCreate = nil

			fresh := targetPad
			fresh.Fresh = true
			j := waitingJob(fastCheck())
			j.Pads = []job.Pad{fresh}
			tc.setup(g, &j)
			id, err = g.r.Submit(context.Background(), SubmitRequest{Job: j, Repo: repo, Snapshot: snap, Branch: "main"})
			if err != nil {
				t.Fatal(err)
			}
			rec := g.waitFor(id, tornDown)
			if rec.Reason != tc.reason {
				t.Fatalf("record %+v, want %s", rec, tc.reason)
			}
			want := []PadResult{{Name: "target", Scope: job.PadRepo, Copied: g.r.padsCopied}}
			if !slices.Equal(rec.PadResults, want) {
				t.Errorf("pad results %+v, want %+v: not published, and no error", rec.PadResults, want)
			}
			after, err := g.r.pads.listVersions()
			if err != nil || len(after) != 1 || after[0].path != before[0].path {
				t.Errorf("versions %v (err %v), want only the first run's %v", after, err, before[0].path)
			}
			if b, err := os.ReadFile(filepath.Join(before[0].path, "f")); err != nil || string(b) != "hello" {
				t.Errorf("the pad's last version holds %q (err %v), want the first run's hello", b, err)
			}
			assertEmpty(t, g.cfg.StagingRoot)
		})
	}
}

// A waiting run's services use memory and CPU before the job starts: each
// healthcheck's answer carries the run's usage, which heartbeats show and
// the run-end report counts. The poll is long, so the usage here comes
// from the checks alone.
func TestUsageWhileWaiting(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	g.r.poll = time.Hour
	ends := g.collectRunEnds()
	use := warden.Usage{MemoryCurrent: 512 << 20, MemoryPeak: gibibyte, CPUUsec: 1500000}
	g.backend.healthcheck = func(context.Context, string, int) (warden.HealthcheckResponse, error) {
		return warden.HealthcheckResponse{Output: "not yet", Usage: use}, nil
	}
	hc := fastCheck()
	hc.StartPeriod = time.Hour
	j := waitingJob(hc)
	j.TimeLimit = 300 * time.Millisecond
	id := g.mustSubmit(j)
	want := []telemetry.RunGauge{{RunID: id, Memory: 512 << 20, CPU: 1500 * time.Millisecond}}
	deadline := time.Now().Add(2 * time.Second)
	for !slices.Equal(g.r.RunGauges(), want) {
		if time.Now().After(deadline) {
			t.Fatalf("run gauges %+v, want %+v while the run waits", g.r.RunGauges(), want)
		}
		time.Sleep(5 * time.Millisecond)
	}
	e := nextRunEnd(t, ends)
	if e.Reason != "TimedOut" || e.MemoryPeak != gibibyte || e.UsedGiBMinutes <= 0 || e.CoreMinutes <= 0 {
		t.Errorf("run end %+v, want TimedOut with the waiting run's usage", e)
	}
}

// With a check interval longer than the time limit no healthcheck ever runs,
// yet the services use memory and CPU all along: the waiter samples the
// run's usage through Status every poll, so heartbeats show it and the
// run-end report counts it.
func TestUsageWhileWaitingWithoutChecks(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	ends := g.collectRunEnds()
	use := warden.Usage{MemoryCurrent: 512 << 20, MemoryPeak: gibibyte, CPUUsec: 1500000}
	hc := fastCheck()
	hc.Interval, hc.StartInterval = 30*time.Second, 30*time.Second
	j := waitingJob(hc)
	j.TimeLimit = 300 * time.Millisecond
	id := g.mustSubmit(j)
	g.backend.setStatus(id, warden.StatusResponse{State: warden.StateRunning, Usage: use})
	want := []telemetry.RunGauge{{RunID: id, Memory: 512 << 20, CPU: 1500 * time.Millisecond}}
	deadline := time.Now().Add(2 * time.Second)
	for !slices.Equal(g.r.RunGauges(), want) {
		if time.Now().After(deadline) {
			t.Fatalf("run gauges %+v, want %+v while the run waits", g.r.RunGauges(), want)
		}
		time.Sleep(5 * time.Millisecond)
	}
	e := nextRunEnd(t, ends)
	if e.Reason != "TimedOut" || e.MemoryPeak != gibibyte || e.UsedGiBMinutes <= 0 || e.CoreMinutes <= 0 {
		t.Errorf("run end %+v, want TimedOut with the waiting run's usage", e)
	}
	if checks := g.backend.checksOf("db"); len(checks) != 0 {
		t.Errorf("db checked %d times, want none within the limit", len(checks))
	}
}

// Sampling a waiting run's usage must not hold up its services: a Status
// call that never answers is given up after a poll, and the healthy
// service's dependant still starts within about one poll.
func TestStalledUsageSampleDoesNotDelayTheStart(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	g.r.poll = 50 * time.Millisecond
	g.r.logPathWait = 150 * time.Millisecond
	g.backend.hangStatus = true
	j := waitingJob(fastCheck())
	j.TimeLimit = time.Minute
	id := g.mustSubmit(j)
	began := time.Now()
	g.waitFor(id, func(rec Record) bool { return rec.State == Running })
	// One poll for a stalled sample, the check's interval, and room for a
	// slow machine under parallel -race load; far below the 1-minute time
	// limit the stall would otherwise last.
	if took := time.Since(began); took > 3*time.Second {
		t.Errorf("the job started %v after submit, want within about a poll of its service being healthy", took)
	}
}

// A waiting run whose sandbox is gone, as Status reports it with no error
// (the pod or the Mac's VM is gone), ends as one whose sandbox is gone
// does, keeping the usage sampled before rather than counting the gone
// sandbox's zeros.
func TestSandboxGoneWhileSamplingUsage(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	ends := g.collectRunEnds()
	use := warden.Usage{MemoryCurrent: 512 << 20, MemoryPeak: gibibyte, CPUUsec: 1500000}
	hc := fastCheck()
	hc.Interval, hc.StartInterval = 30*time.Second, 30*time.Second
	j := waitingJob(hc)
	j.TimeLimit = time.Minute
	id := g.mustSubmit(j)
	g.backend.setStatus(id, warden.StatusResponse{State: warden.StateRunning, Usage: use})
	want := []telemetry.RunGauge{{RunID: id, Memory: 512 << 20, CPU: 1500 * time.Millisecond}}
	deadline := time.Now().Add(2 * time.Second)
	for !slices.Equal(g.r.RunGauges(), want) {
		if time.Now().After(deadline) {
			t.Fatalf("run gauges %+v, want %+v while the run waits", g.r.RunGauges(), want)
		}
		time.Sleep(5 * time.Millisecond)
	}
	g.backend.setStatus(id, warden.StatusResponse{State: warden.StateUnknown})
	rec := g.waitFor(id, tornDown)
	if rec.State != Stopped || rec.Reason != "Error" || rec.ExitCode != -1 {
		t.Errorf("record %+v, want Stopped/Error/-1, as for a run whose sandbox is gone", rec)
	}
	if logs := g.logs.String(); !strings.Contains(logs, "run's sandbox is gone") {
		t.Errorf("logs %q, want the lost sandbox logged", logs)
	}
	if e := nextRunEnd(t, ends); e.MemoryPeak != gibibyte || e.CoreMinutes != 1.5/60 {
		t.Errorf("run end %+v, want the usage sampled before the sandbox went", e)
	}
}

// The time limit can fire at any point around the job's own Start. Whatever
// the runner saw of that call, a run publishes its pads exactly when the
// warden's Stop says the job's container started. When no Stop can tell
// (the pod was already gone) nothing is published, and the pad says why:
// publishing a job that never ran would let a :fresh pad's empty clone
// replace the pad's last version, while skipping loses one run's updates.
func TestPadsPublishedExactlyWhenTheJobStarted(t *testing.T) {
	t.Parallel()
	const unconfirmed = "not published: the runner could not confirm the job's container ran"
	for _, tc := range []struct {
		name      string
		setup     func(*testRig, *job.Job)
		published bool
		padErr    string // a pad not published says this
	}{
		{"its Start was never sent", func(g *testRig, _ *job.Job) {
			g.backend.unsentStart = func(ctx context.Context) error { return ctx.Err() }
		}, false, ""},
		{"the warden started it but its reply was lost", func(g *testRig, _ *job.Job) {
			g.backend.lostStart = job.MainContainer
		}, true, ""},
		{"the warden can't tell, and its Start was sent", func(g *testRig, _ *job.Job) {
			g.backend.lostStart = job.MainContainer
			g.backend.podGone = true
		}, false, unconfirmed},
		{"the warden can't tell, and its Start was never asked for", func(g *testRig, j *job.Job) {
			hc := fastCheck()
			hc.StartPeriod = time.Hour
			j.Services[0].Healthcheck = &hc
			g.backend.healthcheck = alwaysUnhealthy("no response")
			g.backend.podGone = true
		}, false, unconfirmed},
		{"a Stop removed the pod but its reply was lost", func(g *testRig, j *job.Job) {
			hc := fastCheck()
			hc.StartPeriod = time.Hour
			j.Services[0].Healthcheck = &hc
			g.backend.healthcheck = alwaysUnhealthy("no response")
			g.backend.loseFirstStop = true
		}, false, unconfirmed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newTestRig(t)
			g.usePads()
			repo, snap := g.seed(map[string]string{"a.txt": "a\n"})

			// A first run leaves the pad's last version holding f.
			g.writeInPad("target", "f", "hello")
			id, err := g.r.Submit(context.Background(), SubmitRequest{Job: padJob(targetPad), Repo: repo, Snapshot: snap, Branch: "main"})
			if err != nil {
				t.Fatal(err)
			}
			g.backend.setStatus(id, warden.StatusResponse{State: warden.StateExited, Reason: "Completed"})
			g.waitFor(id, tornDown)
			before, err := g.r.pads.listVersions()
			if err != nil || len(before) != 1 {
				t.Fatalf("versions %v (err %v), want the first run's one", before, err)
			}
			g.backend.onCreate = nil

			fresh := targetPad
			fresh.Fresh = true
			j := waitingJob(fastCheck())
			j.Pads = []job.Pad{fresh}
			j.TimeLimit = 200 * time.Millisecond
			tc.setup(g, &j)
			id, err = g.r.Submit(context.Background(), SubmitRequest{Job: j, Repo: repo, Snapshot: snap, Branch: "main"})
			if err != nil {
				t.Fatal(err)
			}
			rec := g.waitFor(id, tornDown)
			if rec.Reason != "TimedOut" || rec.JobStarted != tc.published {
				t.Errorf("record reason %s, JobStarted %v; want TimedOut with JobStarted %v", rec.Reason, rec.JobStarted, tc.published)
			}
			after, err := g.r.pads.listVersions()
			if err != nil {
				t.Fatal(err)
			}
			if !tc.published {
				want := []PadResult{{Name: "target", Scope: job.PadRepo, Copied: g.r.padsCopied, Error: tc.padErr}}
				if !slices.Equal(rec.PadResults, want) {
					t.Errorf("pad results %+v, want %+v", rec.PadResults, want)
				}
				if len(after) != 1 || after[0].path != before[0].path {
					t.Errorf("versions %v, want only the first run's %v", after, before[0].path)
				}
				if b, err := os.ReadFile(filepath.Join(before[0].path, "f")); err != nil || string(b) != "hello" {
					t.Errorf("the pad's last version holds %q (err %v), want the first run's hello", b, err)
				}
				return
			}
			if len(rec.PadResults) != 1 || !rec.PadResults[0].Published {
				t.Errorf("pad results %+v, want target published", rec.PadResults)
			}
			if len(after) != 1 || after[0].path == before[0].path {
				t.Errorf("versions %v, want the second run's in place of the first's %v", after, before[0].path)
			}
		})
	}
}

// Until a run's Stop has worked, attach can't know whether its job started,
// so it waits on the teardown as for any run the runner stopped. Once the
// Stop has worked, a run whose job never started has no output and no pads
// to wait for, and attach ends at once.
func TestAttachOfARunWhoseJobNeverStartedEndsWithItsTeardown(t *testing.T) {
	t.Parallel()
	s := newSSHRig(t)
	s.usePads()
	s.r.outputWait, s.r.padResultWait = time.Hour, time.Hour
	s.backend.setStopErr(errWardenDown)
	s.backend.healthcheck = alwaysUnhealthy("no response")
	hc := fastCheck()
	hc.StartPeriod = time.Hour
	j := waitingJob(hc)
	j.Pads = []job.Pad{targetPad}
	j.TimeLimit = 100 * time.Millisecond
	repo, snap := s.seed(map[string]string{"a.txt": "a\n"})
	id, err := s.r.Submit(context.Background(), SubmitRequest{Job: j, Repo: repo, Snapshot: snap, Branch: "main"})
	if err != nil {
		t.Fatal(err)
	}
	if rec := s.waitFor(id, finished); rec.Reason != "TimedOut" || !rec.TeardownPending {
		t.Fatalf("record %+v, want TimedOut with its teardown pending", rec)
	}
	out := s.attachInBackground(id)
	select {
	case got := <-out:
		t.Fatalf("attach ended with %q while the run's Stop kept failing", got)
	case <-time.After(300 * time.Millisecond):
	}
	s.backend.setStopErr(nil)
	select {
	case got := <-out:
		if !strings.Contains(got, `"reason":"TimedOut"`) || strings.Contains(got, "output_may_be_incomplete") ||
			strings.Contains(got, "pads_pending") || !strings.Contains(got, `"name":"target"`) {
			t.Errorf("attach output %q, want the TimedOut ending with its pads, no warning and nothing pending", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("attach waited on a run whose job never started after its Stop worked")
	}
	if rec := s.record(id); rec.JobStarted {
		t.Errorf("record %+v, want JobStarted false, as the warden's Stop said", rec)
	}
}

// A healthcheck that comes due while a usage sample stalls runs as soon as
// that sample gives up: the next sampling tick, ready at the same moment,
// never goes first. Status here stalls for a whole poll every time.
func TestDueHealthcheckWinsOverAStalledSample(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	g.r.poll = 100 * time.Millisecond
	g.backend.hangStatus = true
	var statusMu sync.Mutex
	var statusAt []time.Time
	g.backend.onStatus = func(string) {
		statusMu.Lock()
		statusAt = append(statusAt, time.Now())
		statusMu.Unlock()
	}
	hc := fastCheck()
	hc.Interval, hc.StartInterval = 250*time.Millisecond, 250*time.Millisecond
	j := waitingJob(hc)
	j.TimeLimit = time.Minute
	id := g.mustSubmit(j)
	g.waitFor(id, func(rec Record) bool { return rec.State == Running })
	g.backend.mu.Lock()
	g.backend.hangStatus = false // so the run's ending needn't wait on it
	g.backend.mu.Unlock()
	checks := g.backend.checksOf("db")
	if len(checks) == 0 {
		t.Fatal("db never checked")
	}
	// Samples begin a poll apart, each stalling a poll, so two have begun
	// by the time the check comes due at 250ms; the check must go before a
	// third. When both are ready, Go's select picks at random, so a runner
	// that lost the check's priority fails this about half the time.
	statusMu.Lock()
	before := 0
	for _, at := range statusAt {
		if at.Before(checks[0]) {
			before++
		}
	}
	statusMu.Unlock()
	if before > 2 {
		t.Errorf("%d usage samples began before db's first check, want at most 2", before)
	}
	// Due 250ms after Create; a sample under way then ends within a poll.
	if late := checks[0].Sub(g.backend.lastCreate()); late > 250*time.Millisecond+g.r.poll+60*time.Millisecond {
		t.Errorf("db's first check began %v after Create, want within a poll of its being due at 250ms", late)
	}
}
