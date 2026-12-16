// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package owner

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"allmyram.org/internal/filelock"
	"allmyram.org/internal/laptopdir"
	"allmyram.org/internal/sshsrv"
)

// cancels is a runner's cancel command that records the runs it was given
// and refuses those in refuse with their words.
type cancels struct {
	mu     sync.Mutex
	got    []string
	refuse map[string]string
}

func (c *cancels) handle(_ context.Context, s sshsrv.Session) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.got = append(c.got, strings.Join(s.Args(), " "))
	if words, ok := c.refuse[strings.Join(s.Args(), " ")]; ok {
		return errors.New(words)
	}
	return nil
}

func (c *cancels) runs() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.got)
}

// CancelRun cancels the run on the runner named, and only there, with the
// runner's refusal in its words.
func TestCancelRunReachesTheRunner(t *testing.T) {
	l, agent := newJoinLaptop(t, 20*time.Hour)
	rn := newRunnerNet(t, l)
	c := &cancels{refuse: map[string]string{"r-0000000000000002": "run r-0000000000000002 is not stopped yet"}}
	rn.runnerCommands = map[string]sshsrv.Handler{"cancel": c.handle}
	rn.add("a")
	b := rn.add("b")
	// The client certificate is made again from the day key before the
	// runner is dialled.
	must(t, os.Remove(l.Dir.File(laptopdir.ClientCertFile)))

	var err error
	if n := signsDuring(agent, func() { err = l.CancelRun(ctx, "a", "r-0000000000000001") }); n != 0 {
		t.Errorf("the owner key was asked for %d signatures, want none", n)
	}
	must(t, err)
	if got := c.runs(); !slices.Equal(got, []string{"r-0000000000000001"}) {
		t.Errorf("the runners cancelled %q; want r-0000000000000001", got)
	}
	if n := b.dials.Load(); n != 0 {
		t.Errorf("CancelRun dialled b %d times", n)
	}
	err = l.CancelRun(ctx, "a", "r-0000000000000002")
	if err == nil || !strings.Contains(err.Error(), "run r-0000000000000002 is not stopped yet") {
		t.Errorf("CancelRun = %v; want the runner's words", err)
	}
}

// With the day key expired, CancelRun fails naming renew-day-key, without
// asking the owner key for a new day key or dialling the runner.
func TestCancelRunNeverAsksTheAgent(t *testing.T) {
	l, agent := newJoinLaptop(t, 20*time.Hour)
	rn := newRunnerNet(t, l)
	c := &cancels{}
	rn.runnerCommands = map[string]sshsrv.Handler{"cancel": c.handle}
	a := rn.add("a")
	later := time.Now().Add(21 * time.Hour)
	l.Now = func() time.Time { return later }

	var err error
	if n := signsDuring(agent, func() { err = l.CancelRun(ctx, "a", "r-0000000000000001") }); n != 0 {
		t.Errorf("the owner key was asked for %d signatures, want none", n)
	}
	if err == nil || !strings.Contains(err.Error(), "renew-day-key") {
		t.Fatalf("CancelRun = %v, want an error naming renew-day-key", err)
	}
	if n := a.dials.Load(); n != 0 {
		t.Errorf("CancelRun dialled the runner %d times", n)
	}
}

// While another allmyram process holds the day key lock, CancelRun waits
// for it only until ctx ends, and says the day key is busy.
func TestCancelRunGivesUpWhileTheDayKeyIsLocked(t *testing.T) {
	l, _ := newJoinLaptop(t, 20*time.Hour)
	rn := newRunnerNet(t, l)
	rn.runnerCommands = map[string]sshsrv.Handler{"cancel": (&cancels{}).handle}
	a := rn.add("a")
	release, err := filelock.Lock(l.Dir.File(laptopdir.DayKeyLock))
	must(t, err)
	defer release()

	short, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	result := make(chan error, 1)
	go func() { result <- l.CancelRun(short, "a", "r-0000000000000001") }()
	select {
	case err = <-result:
	case <-time.After(2 * time.Second):
		t.Fatal("CancelRun did not return within 2s while the day key was locked")
	}
	if !errors.Is(err, laptopdir.ErrDayKeyBusy) {
		t.Fatalf("CancelRun = %v, want laptopdir.ErrDayKeyBusy", err)
	}
	if n := a.dials.Load(); n != 0 {
		t.Errorf("CancelRun dialled the runner %d times", n)
	}
}
