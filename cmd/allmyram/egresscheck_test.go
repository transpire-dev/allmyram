package main

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"allmyram/internal/helper"
	"allmyram/internal/runner"
	"allmyram/internal/selfcheck"
)

type noBackend struct{}

func (noBackend) Create(context.Context, helper.CreateRequest) (helper.CreateResponse, error) {
	return helper.CreateResponse{}, errors.New("unused")
}
func (noBackend) Stop(context.Context, string) error { return nil }
func (noBackend) Status(context.Context, string) (helper.StatusResponse, error) {
	return helper.StatusResponse{}, errors.New("unused")
}

func TestRunnerRefusesSubmitUntilPassed(t *testing.T) {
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
		func() (selfcheck.Report, error) { return selfcheck.Report{}, errors.New("helper down") },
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

type gateFunc func(bool)

func (f gateFunc) SetEgressReady(ok bool) { f(ok) }
