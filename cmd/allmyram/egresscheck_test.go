// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"allmyram.org/internal/runner"
	"allmyram.org/internal/selfcheck"
	"allmyram.org/internal/warden"
)

type noBackend struct{}

func (noBackend) Create(context.Context, warden.CreateRequest) (warden.CreateResponse, error) {
	return warden.CreateResponse{}, errors.New("unused")
}
func (noBackend) Stop(context.Context, string) (warden.StopResponse, error) {
	return warden.StopResponse{}, nil
}
func (noBackend) Status(context.Context, string) (warden.StatusResponse, error) {
	return warden.StatusResponse{}, errors.New("unused")
}
func (noBackend) Start(context.Context, warden.StartRequest) error {
	return errors.New("unused")
}
func (noBackend) Healthcheck(context.Context, warden.HealthcheckRequest) (warden.HealthcheckResponse, error) {
	return warden.HealthcheckResponse{}, errors.New("unused")
}

func (noBackend) Probe(context.Context, warden.ProbeRequest) (warden.ProbeResponse, error) {
	return warden.ProbeResponse{}, errors.New("unused")
}

func (noBackend) Dial(context.Context, string, int) (net.Conn, error) {
	return nil, errors.New("this backend dials no runs")
}

func (noBackend) DialCheck(context.Context) error {
	return errors.New("this backend dials no runs")
}

func (noBackend) Artifacts(context.Context, warden.ArtifactsRequest) (warden.ArtifactsResponse, error) {
	return warden.ArtifactsResponse{}, nil
}

func TestRunnerRefusesSubmitUntilPassed(t *testing.T) {
	t.Parallel()
	r := runner.New(runner.Config{StateDir: t.TempDir()}, noBackend{})
	defer r.Close()
	var logs bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logs, nil))
	const refusal = "egress self-check has not passed"
	submit := func() error {
		_, err := r.Submit(context.Background(), runner.SubmitRequest{})
		return err
	}

	if err := submit(); err == nil || err.Error() != refusal {
		t.Fatalf("before any report: %v", err)
	}
	applyEgressReport(r, log, selfcheck.Report{Checks: []selfcheck.Check{{Name: "proxy to localhost", Expected: "403", Outcome: "200"}}})
	if err := submit(); err == nil || err.Error() != refusal {
		t.Fatalf("after a failing report: %v", err)
	}
	if !strings.Contains(logs.String(), "proxy to localhost") || !strings.Contains(logs.String(), "level=ERROR") {
		t.Errorf("failing report not logged in full: %s", logs.String())
	}
	applyEgressReport(r, log, selfcheck.Report{Passed: true})
	// Past the gate; the empty request fails on its own invalid job instead.
	if err := submit(); err == nil || err.Error() == refusal {
		t.Fatalf("after a passing report: %v", err)
	}
}

func TestWatchEgressTracksEachCheck(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var gate []bool
	ready := make(chan struct{}, 8)
	g := gateFunc(func(ok bool) {
		mu.Lock()
		gate = append(gate, ok)
		mu.Unlock()
		select {
		case ready <- struct{}{}:
		default:
		}
	})
	results := []func() (selfcheck.Report, error){
		func() (selfcheck.Report, error) { return selfcheck.Report{Passed: true}, nil },
		func() (selfcheck.Report, error) { return selfcheck.Report{}, errors.New("warden down") },
		func() (selfcheck.Report, error) { return selfcheck.Report{Passed: false}, nil },
		func() (selfcheck.Report, error) { return selfcheck.Report{Passed: true}, nil },
	}
	n := 0
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	check := func(context.Context) (selfcheck.Report, error) {
		defer func() { n++ }()
		if n >= len(results) {
			return selfcheck.Report{Passed: true}, nil
		}
		return results[n]()
	}
	log := slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil))
	done := make(chan struct{})
	go func() { watchEgress(ctx, g, log, check, time.Millisecond, time.Millisecond); close(done) }()
	for range results {
		select {
		case <-ready:
		case <-time.After(5 * time.Second):
			t.Fatal("check did not run again")
		}
	}
	cancel()
	<-done
	mu.Lock()
	defer mu.Unlock()
	want := []bool{true, false, false, true}
	for i, w := range want {
		if gate[i] != w {
			t.Fatalf("gate sequence %v, want %v", gate, want)
		}
	}
}

// wardenDownErr is the error a self-check returns when the warden's socket
// is not there yet: a real dial failure, wrapped as selfcheck.Run wraps it.
func wardenDownErr(t *testing.T) error {
	t.Helper()
	_, err := warden.Client{Socket: filepath.Join(t.TempDir(), "absent.sock")}.Status(context.Background(), "r-0000000000000000")
	if err == nil {
		t.Fatal("status through a missing socket succeeded")
	}
	return fmt.Errorf("start the probe job: %w", err)
}

func TestRetryWhileWardenDownWaitsForTheWarden(t *testing.T) {
	t.Parallel()
	down := wardenDownErr(t)
	calls := 0
	check := func(context.Context) (selfcheck.Report, error) {
		calls++
		if calls < 3 {
			return selfcheck.Report{}, down
		}
		return selfcheck.Report{Passed: true}, nil
	}
	rep, err := retryWhileWardenDown(context.Background(), check, time.Millisecond, time.Minute)
	if err != nil || !rep.Passed || calls != 3 {
		t.Fatalf("got %+v, %v after %d calls; want a pass after 3", rep, err, calls)
	}
}

func TestRetryWhileWardenDownGivesUpAfterTheLimit(t *testing.T) {
	t.Parallel()
	down := wardenDownErr(t)
	calls := 0
	check := func(context.Context) (selfcheck.Report, error) {
		calls++
		return selfcheck.Report{}, down
	}
	_, err := retryWhileWardenDown(context.Background(), check, time.Millisecond, 20*time.Millisecond)
	if !errors.Is(err, down) {
		t.Fatalf("err %v, want the warden's dial error", err)
	}
	if calls < 2 {
		t.Fatalf("%d calls; want retries before giving up", calls)
	}
}

func TestRetryWhileWardenDownReturnsOtherErrorsAtOnce(t *testing.T) {
	t.Parallel()
	other := errors.New("the probe job exited with code 1")
	calls := 0
	check := func(context.Context) (selfcheck.Report, error) {
		calls++
		return selfcheck.Report{}, other
	}
	if _, err := retryWhileWardenDown(context.Background(), check, time.Millisecond, time.Minute); !errors.Is(err, other) || calls != 1 {
		t.Fatalf("err %v after %d calls; want the error after 1", err, calls)
	}
}

func TestRetryWhileWardenDownStopsWithTheContext(t *testing.T) {
	t.Parallel()
	down := wardenDownErr(t)
	ctx, cancel := context.WithCancel(context.Background())
	check := func(context.Context) (selfcheck.Report, error) {
		cancel()
		return selfcheck.Report{}, down
	}
	done := make(chan error, 1)
	// The limit leaves room for a second attempt an hour on, so only the
	// context can end the wait in time.
	go func() { _, err := retryWhileWardenDown(ctx, check, time.Hour, 2*time.Hour); done <- err }()
	select {
	case err := <-done:
		if !errors.Is(err, down) {
			t.Fatalf("err %v, want the warden's dial error", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("retryWhileWardenDown kept waiting after its context ended")
	}
}

type gateFunc func(bool)

func (f gateFunc) SetEgressReady(ok bool) { f(ok) }

// The VM's checker opens the gate on a pass and never closes it: on a Mac the
// backend refuses runs into a VM that failed, and a closed gate would refuse
// the very Create that starts the next check.
func TestVMEgressChecker(t *testing.T) {
	t.Parallel()
	var gate []bool
	g := gateFunc(func(ok bool) { gate = append(gate, ok) })
	var logs bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logs, nil))
	pass := selfcheck.Report{Passed: true, RunID: "r-0000000000000001", Checks: []selfcheck.Check{
		{Name: "direct TCP to 1.1.1.1:443", Expected: "blocked", Outcome: "blocked", OK: true},
	}}
	fail := selfcheck.Report{RunID: "r-0000000000000002", Checks: []selfcheck.Check{
		{Name: "direct TCP to 1.1.1.1:443", Expected: "blocked", Outcome: "blocked", OK: true},
		{Name: "proxy to localhost", Expected: "403", Outcome: "200"},
	}}

	check := vmEgressChecker(func(context.Context) (selfcheck.Report, error) { return pass, nil }, g, log)
	if err := check(context.Background()); err != nil {
		t.Errorf("pass: %v", err)
	}
	if len(gate) != 1 || !gate[0] {
		t.Errorf("gate after a pass: %v", gate)
	}
	if !strings.Contains(logs.String(), "r-0000000000000001") || !strings.Contains(logs.String(), "direct TCP to 1.1.1.1:443") {
		t.Errorf("the passing report is not logged in full:\n%s", logs.String())
	}

	gate = nil
	logs.Reset()
	check = vmEgressChecker(func(context.Context) (selfcheck.Report, error) { return fail, nil }, g, log)
	err := check(context.Background())
	if err == nil || !strings.Contains(err.Error(), "proxy to localhost: expected 403, got 200") ||
		strings.Contains(err.Error(), "1.1.1.1") {
		t.Errorf("fail: err %v, want one naming only the failing check", err)
	}
	if len(gate) != 0 {
		t.Errorf("a failed check touched the gate: %v", gate)
	}
	if !strings.Contains(logs.String(), "r-0000000000000002") || !strings.Contains(logs.String(), "direct TCP to 1.1.1.1:443") {
		t.Errorf("the failing report is not logged in full:\n%s", logs.String())
	}

	boom := errors.New("boom")
	check = vmEgressChecker(func(context.Context) (selfcheck.Report, error) { return selfcheck.Report{}, boom }, g, log)
	if err := check(context.Background()); !errors.Is(err, boom) {
		t.Errorf("check that could not run: err %v", err)
	}
	if len(gate) != 0 {
		t.Errorf("a check that could not run touched the gate: %v", gate)
	}
}

// A passing check's line carries no detail, which on the host-address
// canaries lists every address; a failing one keeps it.
func TestLogEgressReportDetailOnlyForFailures(t *testing.T) {
	t.Parallel()
	var logs bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logs, nil))
	logEgressReport(log, selfcheck.Report{RunID: "r-1", Checks: []selfcheck.Check{
		{Name: "direct TCP to host address canary", Expected: "blocked", Outcome: "blocked", Detail: "fe80::1 refused, 192.168.1.5 timed out", OK: true},
		{Name: "direct TCP to LAN gateway", Expected: "blocked", Outcome: "connected", Detail: "192.168.1.1:80 connected"},
	}})
	var pass, fail string
	for _, l := range strings.Split(logs.String(), "\n") {
		switch {
		case strings.Contains(l, "host address canary"):
			pass = l
		case strings.Contains(l, "LAN gateway"):
			fail = l
		}
	}
	if pass == "" || strings.Contains(pass, "detail") || strings.Contains(pass, "fe80") {
		t.Errorf("passing check line: %q", pass)
	}
	if !strings.Contains(fail, `detail="192.168.1.1:80 connected"`) {
		t.Errorf("failing check line: %q", fail)
	}
}

// A check that cannot run, and one that runs and fails, are each tried
// again after retry, not after the far longer every; the first is logged
// as a check that could not run.
func TestWatchEgressRetriesACheckThatCouldNotRunOrFailed(t *testing.T) {
	t.Parallel()
	results := []func() (selfcheck.Report, error){
		func() (selfcheck.Report, error) { return selfcheck.Report{}, errors.New("warden down") },
		func() (selfcheck.Report, error) { return selfcheck.Report{Passed: false}, nil },
		func() (selfcheck.Report, error) { return selfcheck.Report{Passed: true}, nil },
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	// Stops the watcher on every way out, a failed wait included.
	defer func() { cancel(); <-done }()
	checked := make(chan int, len(results))
	n := 0
	check := func(context.Context) (selfcheck.Report, error) {
		defer func() { n++ }()
		select {
		case checked <- n:
		case <-ctx.Done():
		}
		if n >= len(results) {
			return selfcheck.Report{Passed: true}, nil
		}
		return results[n]()
	}
	var logged syncBuffer
	log := slog.New(slog.NewTextHandler(&logged, nil))
	go func() {
		watchEgress(ctx, gateFunc(func(bool) {}), log, check, time.Hour, time.Millisecond)
		close(done)
	}()
	for i := range results {
		select {
		case <-checked:
		case <-time.After(5 * time.Second):
			t.Fatalf("check %d did not run within 5s; the one before it must be retried after retry", i+1)
		}
	}
	if !strings.Contains(logged.String(), selfcheck.CouldNotRunMsg) {
		t.Errorf("log %q does not say the check could not run", logged.String())
	}
}
