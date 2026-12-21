// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package owner

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"allmyram.org/internal/laptopdir"
	"allmyram.org/internal/trust/trusttest"
)

// stoppedHoard is an agent standing in for Hoard that is not running: its
// socket is moved out of the way, and starter() puts it back, as launching
// Hoard would bring its socket up. calls counts the starter's runs.
func stoppedHoard(t *testing.T, a *trusttest.Agent) (starter HoardStarter, calls *atomic.Int32) {
	t.Helper()
	away := a.Socket + ".away"
	if err := os.Rename(a.Socket, away); err != nil {
		t.Fatal(err)
	}
	calls = new(atomic.Int32)
	starter = func(context.Context) error {
		calls.Add(1)
		return os.Rename(away, a.Socket)
	}
	return starter, calls
}

func TestReachHoardOtherAgent(t *testing.T) {
	var called atomic.Int32
	start := func(context.Context) error { called.Add(1); return nil }
	for _, hoardSocket := range []string{filepath.Join(t.TempDir(), "hoard"), ""} {
		if err := reachHoard(ctx, filepath.Join(t.TempDir(), "other"), hoardSocket, start, time.Second); err != nil {
			t.Errorf("reachHoard for another agent (hoard socket %q) = %v", hoardSocket, err)
		}
	}
	if called.Load() != 0 {
		t.Errorf("the starter ran %d times for an agent that is not Hoard's", called.Load())
	}
}

// client.json keeps a socket as it was typed: another spelling of Hoard's
// path is still Hoard's.
func TestIsHoardSocketCleansBoth(t *testing.T) {
	hoard := "/Users/someone/Library/Application Support/Hoard/agent.sock"
	for _, socket := range []string{hoard, "/Users/someone//Library/Application Support/Hoard/./agent.sock", "/Users/someone/Library/Application Support/Hoard/x/../agent.sock"} {
		if !isHoardSocket(hoard, socket) || !isHoardSocket(socket, hoard) {
			t.Errorf("isHoardSocket(%q, %q) = false", hoard, socket)
		}
	}
	for _, socket := range []string{"", "/Users/someone/agent.sock", "agent.sock"} {
		if isHoardSocket(hoard, socket) {
			t.Errorf("isHoardSocket(%q, %q) = true", hoard, socket)
		}
	}
	if isHoardSocket("", "") {
		t.Error("isHoardSocket(\"\", \"\") = true")
	}
}

func TestReachHoardRunning(t *testing.T) {
	a := trusttest.StartAgent(t)
	var called atomic.Int32
	if err := reachHoard(ctx, a.Socket, a.Socket, func(context.Context) error { called.Add(1); return nil }, time.Second); err != nil {
		t.Fatal(err)
	}
	if called.Load() != 0 {
		t.Errorf("the starter ran for a Hoard that answers")
	}
}

func TestReachHoardStartsIt(t *testing.T) {
	a := trusttest.StartAgent(t)
	start, calls := stoppedHoard(t, a)
	if err := reachHoard(ctx, a.Socket, a.Socket, start, 5*time.Second); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 1 {
		t.Errorf("the starter ran %d times, want 1", calls.Load())
	}
}

func TestReachHoardGivesUp(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "hoard")
	began := time.Now()
	err := reachHoard(ctx, socket, socket, func(context.Context) error { return nil }, 300*time.Millisecond)
	// The launch worked, so Hoard is open: it is its agent that is silent.
	if !errors.Is(err, ErrHoardAgentSilent) || errors.Is(err, ErrHoardNotRunning) {
		t.Fatalf("err = %v, want ErrHoardAgentSilent", err)
	}
	if took := time.Since(began); took < 300*time.Millisecond {
		t.Errorf("gave up after %v, before the wait", took)
	}
}

func TestReachHoardStartFails(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "hoard")
	boom := errors.New("open: no such app")
	err := reachHoard(ctx, socket, socket, func(context.Context) error { return boom }, time.Second)
	if !errors.Is(err, ErrHoardNotRunning) || !errors.Is(err, boom) {
		t.Fatalf("err = %v, want ErrHoardNotRunning wrapping the starter's error", err)
	}
}

func TestReachHoardEndsWithContext(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "hoard")
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	err := reachHoard(cancelled, socket, socket, func(context.Context) error { return nil }, time.Minute)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

func TestReachHoardCancelledNeverStarts(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "hoard")
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	var called atomic.Int32
	err := reachHoard(cancelled, socket, socket, func(context.Context) error { called.Add(1); return nil }, time.Minute)
	if !errors.Is(err, context.Canceled) || called.Load() != 0 {
		t.Fatalf("err = %v, starter ran %d times; want context.Canceled and no launch", err, called.Load())
	}
}

func TestErrHoardNotRunningText(t *testing.T) {
	if got, want := ErrHoardNotRunning.Error(), "Hoard holds the owner key and isn't running; open Hoard and try again"; got != want {
		t.Errorf("ErrHoardNotRunning = %q, want %q", got, want)
	}
	if got, want := ErrHoardAgentSilent.Error(), "Hoard was opened, but its ssh-agent did not answer; Hoard runs only with someone logged in at the Mac's screen, and its Settings says why if its agent could not start"; got != want {
		t.Errorf("ErrHoardAgentSilent = %q, want %q", got, want)
	}
}

func TestRenewStartsHoard(t *testing.T) {
	l, hoard := newLaptop(t, time.Hour)
	start, calls := stoppedHoard(t, hoard)
	l.HoardSocket, l.StartHoard, l.HoardWait = hoard.Socket, start, 5*time.Second
	must(t, l.RenewDayKey(ctx))
	if calls.Load() != 1 {
		t.Errorf("the starter ran %d times, want 1", calls.Load())
	}
	if hoard.Signs() != 1 {
		t.Errorf("Hoard signed %d times, want 1", hoard.Signs())
	}
}

func TestRenewDoesNotStartOtherAgents(t *testing.T) {
	l, agent := newLaptop(t, time.Hour)
	l.HoardSocket = filepath.Join(t.TempDir(), "hoard.sock")
	l.StartHoard = func(context.Context) error { t.Error("started Hoard for an agent that is not Hoard's"); return nil }
	must(t, l.RenewDayKey(ctx))
	if agent.Signs() != 1 {
		t.Errorf("agent signed %d times, want 1", agent.Signs())
	}
}

func TestRenewHoardNeverComesUp(t *testing.T) {
	l, _ := newLaptop(t, time.Hour)
	socket := filepath.Join(t.TempDir(), "hoard.sock")
	must(t, l.Dir.UpdateConfig(func(c *laptopdir.Config) error { c.OwnerAgentSocket = socket; return nil }))
	l.HoardSocket, l.StartHoard, l.HoardWait = socket, func(context.Context) error { return nil }, 200*time.Millisecond
	err := l.RenewDayKey(ctx)
	if !errors.Is(err, ErrHoardAgentSilent) {
		t.Fatalf("RenewDayKey = %v, want ErrHoardAgentSilent", err)
	}
}

func TestReadSetupStateNotSetUp(t *testing.T) {
	got, err := ReadSetupState(filepath.Join(t.TempDir(), "allmyram", "client.json"))
	if err != nil {
		t.Fatal(err)
	}
	want := SetupState{Runners: []string{}, Sinks: []string{}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("ReadSetupState = %+v, want %+v", got, want)
	}
}

func TestReadSetupState(t *testing.T) {
	l, agent := newLaptop(t, time.Hour)
	must(t, l.Dir.UpdateConfig(func(c *laptopdir.Config) error {
		must(t, c.AddRunner("smaug", laptopdir.RunnerEntry{}))
		must(t, c.AddRunner("balrog", laptopdir.RunnerEntry{}))
		must(t, c.AddSink("collector", laptopdir.SinkEntry{}))
		return nil
	}))
	pub, err := l.Dir.OwnerPub()
	must(t, err)
	got, err := ReadSetupState(l.Dir.ConfigPath)
	must(t, err)
	want := SetupState{
		SetUp:            true,
		OwnerFingerprint: ssh.FingerprintSHA256(pub),
		OwnerAgentSocket: agent.Socket,
		Runners:          []string{"balrog", "smaug"},
		Sinks:            []string{"collector"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("ReadSetupState = %+v, want %+v", got, want)
	}
	if agent.Signs() != 0 {
		t.Errorf("ReadSetupState asked the agent to sign")
	}
}

func TestHoardLaunchArgs(t *testing.T) {
	for _, tc := range []struct {
		exe  string
		want []string
	}{
		{"/Applications/Hoard.app/Contents/Helpers/allmyram", []string{"/usr/bin/open", "-g", "/Applications/Hoard.app"}},
		{"/Users/g/My Apps/Hoard.app/Contents/Helpers/allmyram", []string{"/usr/bin/open", "-g", "/Users/g/My Apps/Hoard.app"}},
		{"/Users/g/.local/bin/allmyram", []string{"/usr/bin/open", "-g", "-b", "org.allmyram.hoard"}},
		{"/usr/local/bin/allmyram", []string{"/usr/bin/open", "-g", "-b", "org.allmyram.hoard"}},
	} {
		if got := hoardLaunchArgs(tc.exe); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("hoardLaunchArgs(%q) = %q, want %q", tc.exe, got, tc.want)
		}
	}
}

func TestOpenSetsHoardSocketOnMacOnly(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	l, _ := newLaptop(t, time.Hour)
	opened, err := Open(l.Dir.ConfigPath)
	must(t, err)
	want := ""
	if runtime.GOOS == "darwin" {
		want = laptopdir.HoardAgentSocket(home)
	}
	if opened.HoardSocket != want {
		t.Errorf("HoardSocket = %q, want %q on %s", opened.HoardSocket, want, runtime.GOOS)
	}
}

// silentHoard is a socket that accepts connections and never answers, as a
// Hoard stuck mid-request would.
func silentHoard(t *testing.T) string {
	t.Helper()
	// macOS limits unix socket paths to about 104 bytes, which t.TempDir
	// often exceeds, so use a short directory.
	dir, err := os.MkdirTemp("", "silent")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	socket := filepath.Join(dir, "s")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	t.Cleanup(func() { close(done); ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() { <-done; c.Close() }()
			go io.Copy(io.Discard, c)
		}
	}()
	return socket
}

// Hoard's identity listing carries a deadline, so a stuck Hoard cannot hold
// the day-key and revocations locks for ever.
func TestRenewHoardThatNeverAnswers(t *testing.T) {
	l, _ := newLaptop(t, time.Hour)
	socket := silentHoard(t)
	must(t, l.Dir.UpdateConfig(func(c *laptopdir.Config) error { c.OwnerAgentSocket = socket; return nil }))
	l.HoardSocket, l.HoardListWait = socket, 200*time.Millisecond
	l.StartHoard = func(context.Context) error { t.Error("started a Hoard that accepts connections"); return nil }
	began := time.Now()
	err := within(t, 10*time.Second, func() error { return l.RenewDayKey(ctx) })
	if err == nil || !strings.Contains(err.Error(), "Hoard did not answer") {
		t.Fatalf("RenewDayKey = %v, want it to say Hoard did not answer", err)
	}
	if took := time.Since(began); took > 5*time.Second {
		t.Errorf("took %v", took)
	}
}

func TestInfoHoardThatNeverAnswers(t *testing.T) {
	l, _ := newLaptop(t, time.Hour)
	socket := silentHoard(t)
	must(t, l.Dir.UpdateConfig(func(c *laptopdir.Config) error { c.OwnerAgentSocket = socket; return nil }))
	l.HoardSocket, l.HoardListWait = socket, 200*time.Millisecond
	began := time.Now()
	type result struct {
		info Info
		err  error
	}
	r := within(t, 10*time.Second, func() result { i, err := l.Info(ctx); return result{i, err} })
	info, err := r.info, r.err
	must(t, err)
	if info.AgentErr == nil || !strings.Contains(info.AgentErr.Error(), "Hoard did not answer") {
		t.Fatalf("AgentErr = %v, want it to say Hoard did not answer", info.AgentErr)
	}
	if took := time.Since(began); took > 5*time.Second {
		t.Errorf("took %v", took)
	}
}

// within runs f and fails the test if it has not returned in limit, so that a
// regressed deadline fails the test instead of hanging it.
func within[T any](t *testing.T, limit time.Duration, f func() T) T {
	t.Helper()
	done := make(chan T, 1)
	go func() { done <- f() }()
	select {
	case v := <-done:
		return v
	case <-time.After(limit):
		t.Fatalf("still waiting after %v", limit)
		panic("unreachable")
	}
}

// A Hoard that starts listening before the wait ends, between polls, is
// found by the last look at the deadline.
func TestReachHoardFindsItAtTheDeadline(t *testing.T) {
	a := trusttest.StartAgent(t)
	start, calls := stoppedHoard(t, a)
	// The wait is shorter than the poll interval: no poll happens.
	if err := reachHoard(ctx, a.Socket, a.Socket, start, hoardPollEvery/4); err != nil {
		t.Fatalf("reachHoard = %v, want nil: the socket was up at the deadline", err)
	}
	if calls.Load() != 1 {
		t.Errorf("the starter ran %d times", calls.Load())
	}
}

// Cancelling while the launch runs is the caller's cancellation, not a
// failure to start Hoard.
func TestReachHoardCancelledDuringLaunch(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "hoard")
	limited, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	block := func(c context.Context) error { <-c.Done(); return errors.New("signal: killed") }
	err := within(t, 5*time.Second, func() error { return reachHoard(limited, socket, socket, block, time.Minute) })
	if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrHoardNotRunning) {
		t.Fatalf("err = %v, want the context's error", err)
	}
}

// Hoard's agent fails a listing when it has the owner key's file but can't
// use the key just now, as when the Mac is locked. That is never a lost key.
func TestHoardThatCanNotUseTheKeyIsNotLost(t *testing.T) {
	l, hoard := newLaptop(t, time.Hour)
	l.HoardSocket = hoard.Socket
	l.StartHoard = func(context.Context) error { t.Error("started a Hoard that answers"); return nil }
	hoard.RefuseLists()
	notLost := func(what string, err error) {
		t.Helper()
		if !errors.Is(err, ErrHoardCanNotUseKey) {
			t.Errorf("%s = %v, want ErrHoardCanNotUseKey", what, err)
		}
		if err != nil && (strings.Contains(err.Error(), "lost") || strings.Contains(err.Error(), "new owner key")) {
			t.Errorf("%s = %v, which reads as a lost key", what, err)
		}
	}
	notLost("RenewDayKey", l.RenewDayKey(ctx))
	info, err := l.Info(ctx)
	must(t, err)
	notLost("Info's AgentErr", info.AgentErr)
	if got, want := ErrHoardCanNotUseKey.Error(), "Hoard could not use the owner key just now; the Mac may be locked: unlock it and try again (Hoard's Settings says why)"; got != want {
		t.Errorf("ErrHoardCanNotUseKey = %q, want %q", got, want)
	}
}

func TestInitWithAHoardThatCanNotUseTheKey(t *testing.T) {
	opts, hoard, ownerPub := hoardFixture(t)
	hoard.RefuseLists()
	_, err := Init(ctx, opts)
	if !errors.Is(err, ErrHoardCanNotUseKey) {
		t.Errorf("Init with Hoard's key = %v, want ErrHoardCanNotUseKey", err)
	}
	opts.OwnerFingerprint, opts.AgentSocket = ssh.FingerprintSHA256(ownerPub), hoard.Socket
	_, err = Init(ctx, opts)
	if !errors.Is(err, ErrHoardCanNotUseKey) {
		t.Errorf("Init naming Hoard's key = %v, want ErrHoardCanNotUseKey", err)
	}
	wantSigns(t, hoard, 0)
}
