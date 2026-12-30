// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package client

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"allmyram.org/internal/ledger"
	"allmyram.org/internal/runner"
	"allmyram.org/internal/sshsrv"
	"allmyram.org/internal/version"
	"allmyram.org/job"
)

// A serving run's ports and idle length reach the runner and the ledger;
// another run's ledger lines say nothing of serving.
func TestRunSendsAndRecordsServe(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	g.backend.previews = true
	dir := workRepo(t, map[string]string{"a.txt": "a\n"})
	g.writeLog()
	g.exited(0)
	c := g.client(runnerName)
	serve := &runner.Serve{Ports: []int{8000, 9000}, Idle: 10*time.Minute + 500*time.Millisecond}
	var stderr bytes.Buffer
	if code := c.Run(context.Background(), RunRequest{Dir: dir, Job: testJob(), Self: os.Args[0], Serve: serve}, io.Discard, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	var status bytes.Buffer
	if err := c.Status(context.Background(), g.backend.runIDs()[0], &status); err != nil {
		t.Fatal(err)
	}
	if want := `"serve":{"ports":[8000,9000],"idle":"10m0.5s"}`; !strings.Contains(status.String(), want) {
		t.Errorf("status %s, want it to hold %s", status.String(), want)
	}
	lines, all := g.readLedger()
	want := &ledger.Serve{Ports: []int{8000, 9000}, Idle: "10m0.5s"}
	if len(lines) == 0 || lines[0].Submit == nil || !reflect.DeepEqual(lines[0].Submit.Serve, want) {
		t.Fatalf("ledger %s, want a submit line with serve %+v", all, want)
	}
	if !strings.Contains(string(all), `"serve":{"ports":[8000,9000],"idle":"10m0.5s"}`) {
		t.Errorf("ledger %s: wrong serve field", all)
	}

	before := len(all)
	if code := c.Run(context.Background(), RunRequest{Dir: dir, Job: testJob(), Self: os.Args[0]}, io.Discard, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	_, all = g.readLedger()
	if added := string(all[before:]); strings.Contains(added, `"serve"`) {
		t.Errorf("a run that serves nothing recorded %s", added)
	}
}

// A run the runner stopped for idling says so, with the runner's idle
// length, and has an exit status of its own.
func TestIdleStopExits122(t *testing.T) {
	t.Parallel()
	var stderr bytes.Buffer
	f := &follower{c: &Client{name: runnerName}, runID: "r-0123456789abcdef", stderr: &stderr}
	code := f.conclude(context.Background(), finalLine{State: runner.Stopped, Reason: "Idle", ExitCode: -1,
		Detail: "nothing used a forward for 30m"})
	if code != ExitIdle || ExitIdle != 122 {
		t.Errorf("exit %d, want %d (122)", code, ExitIdle)
	}
	want := "allmyram: run r-0123456789abcdef was stopped because nothing used a forward for 30m\n"
	if stderr.String() != want {
		t.Errorf("stderr %q, want %q", stderr.String(), want)
	}
}

// oldRunnerSubmit answers submit as a runner from before serving runs does:
// it refuses a request with a field it does not know.
func oldRunnerSubmit(commands map[string]sshsrv.Handler) {
	commands["submit"] = func(_ context.Context, s sshsrv.Session) error {
		var req struct {
			Job            job.Job `json:"job"`
			Repo           string  `json:"repo"`
			Snapshot       string  `json:"snapshot"`
			IdempotencyKey string  `json:"idempotency_key,omitempty"`
			Branch         string  `json:"branch,omitempty"`
		}
		dec := json.NewDecoder(s.Stdin())
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			return fmt.Errorf("submit: %w", version.CantRead("the request", err))
		}
		return fmt.Errorf("old runner: the request decoded")
	}
}

func TestServeOnARunnerTooOld(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	g.restartSSH(func() { g.wrapCommands = oldRunnerSubmit })
	dir := workRepo(t, map[string]string{"a.txt": "a\n"})
	var stdout, stderr bytes.Buffer
	code := g.client(runnerName).Run(context.Background(), RunRequest{Dir: dir, Job: testJob(), Self: os.Args[0],
		Serve: &runner.Serve{Ports: []int{8000}, Idle: time.Hour}, Detach: true}, &stdout, &stderr)
	if code != ExitFailed {
		t.Errorf("exit %d, want 125", code)
	}
	want := `runner "smaug" is too old to serve previews; upgrade it`
	if got := stderr.String(); got != "allmyram: "+want+"\n" {
		t.Errorf("stderr %q, want only %q", got, want)
	}
	lines, all := g.readLedger()
	if len(lines) != 2 || lines[1].End == nil || lines[1].End.Reason != ledger.ReasonRefused || lines[1].End.Detail != want {
		t.Errorf("ledger %s, want the submit then its refusal as %q", all, want)
	}
}
