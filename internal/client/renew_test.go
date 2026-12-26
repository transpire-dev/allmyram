// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package client

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"allmyram.org/internal/trust"
)

// shortLivedClientCert replaces the laptop's client certificate with one from
// a day key that expires after left, and returns when it expires.
func (g *rig) shortLivedClientCert(left time.Duration) time.Time {
	g.t.Helper()
	day, _, err := trust.NewDayKey(g.owner, time.Now().Add(left-trust.DayKeyLifetime))
	if err != nil {
		g.t.Fatal(err)
	}
	g.writeClientCert(day)
	return time.Unix(int64(day.Cert.ValidBefore), 0)
}

// writeClientCert has day certify the laptop's client key, as a renewal
// does, replacing client-cert.pub.
func (g *rig) writeClientCert(day trust.DayKey) {
	g.t.Helper()
	approval, err := trust.SignApproval(g.owner, g.clientKey)
	if err != nil {
		g.t.Fatal(err)
	}
	cert, err := day.SignClient(g.clientKey, approval, time.Now())
	if err != nil {
		g.t.Fatal(err)
	}
	path := filepath.Join(filepath.Dir(g.configPath), "client-cert.pub")
	if err := os.WriteFile(path+".new", ssh.MarshalAuthorizedKey(cert), 0o644); err != nil {
		g.t.Fatal(err)
	}
	if err := os.Rename(path+".new", path); err != nil {
		g.t.Fatal(err)
	}
}

// waitFor waits until cond holds.
func (g *rig) waitFor(what string, cond func() bool) {
	g.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			g.t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// startRun starts a run that prints "one" and keeps running, followed by a
// client loaded with the laptop's long-lived certificate, and returns its ID
// and a channel that receives the run's exit status.
func (g *rig) startRun() (string, <-chan int) {
	g.t.Helper()
	dir := workRepo(g.t, map[string]string{"a.txt": "a\n"})
	g.writeLog(criLine("stdout", "F", "one"))
	g.running()
	stdout, stderr := newStreams(nil)
	done := make(chan int, 1)
	c := g.client(runnerName)
	go func() {
		done <- c.Run(context.Background(), RunRequest{Dir: dir, Job: testJob(), Self: os.Args[0]}, stdout, stderr)
	}()
	g.waitFor("the run to start", func() bool { return stdout.String() == "one\n" })
	return g.backend.runIDs()[0], done
}

// countedDial returns an Options.Dial that dials through the rig and counts
// its own dials. The rig's g.dials also counts the run's own client, which
// redials after g.drop(), so a test asserting on one client's dials uses
// this instead.
func (g *rig) countedDial() (dial func(context.Context, string, string, io.Writer) (net.Conn, error), dials *atomic.Int32) {
	dials = new(atomic.Int32)
	return func(ctx context.Context, addr, keyFile string, tailcatLog io.Writer) (net.Conn, error) {
		dials.Add(1)
		return g.dial(ctx, addr, keyFile, tailcatLog)
	}, dials
}

// testClock runs at real speed from an offset the test moves, so a test can
// jump past a certificate's expiry without waiting for it.
type testClock struct{ offset atomic.Int64 }

func (c *testClock) now() time.Time { return time.Now().Add(time.Duration(c.offset.Load())) }

// setTo moves the clock so that it reads at now.
func (c *testClock) setTo(at time.Time) { c.offset.Store(int64(time.Until(at))) }

// An attach that outlives the day key it started with gets a new client
// certificate and reconnects, as the runner closes the connection at the old
// one's expiry.
func TestAttachSpansDayKeyRenewal(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// refresh renews the certificate when the client asks; otherwise
		// another allmyram command renews it on disk before the reconnect.
		refresh bool
		// runnerAhead is how far the runner's clock runs ahead of the
		// laptop's, so it refuses the certificate before the laptop sees
		// it expire. It is under trust.Skew, so the laptop retries.
		runnerAhead time.Duration
	}{
		{name: "renewed through refresh", refresh: true},
		{name: "renewed by another command"},
		{name: "runner clock ahead", refresh: true, runnerAhead: time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newRig(t)
			var laptop, runner testClock
			g.restartSSH(func() { g.srvNow = runner.now })
			runID, ran := g.startRun()
			expires := g.shortLivedClientCert(time.Hour)

			var refreshes atomic.Int32
			dial, attachDials := g.countedDial()
			opts := Options{Now: laptop.now, Dial: dial}
			if tc.refresh {
				opts.Refresh = func(ctx context.Context) error {
					refreshes.Add(1)
					g.writeClientCert(g.day)
					return nil
				}
			}
			c := g.clientWith(runnerName, opts)
			stdout, stderr := newStreams(nil)
			done := make(chan int)
			go func() { done <- c.Attach(context.Background(), runID, stdout, stderr) }()

			g.waitFor("the first line", func() bool { return stdout.String() == "one\n" })
			// The certificate expires by the runner's clock, which closes the
			// connection; the laptop's clock is runnerAhead behind.
			runner.setTo(expires)
			laptop.setTo(expires.Add(-tc.runnerAhead))
			if !tc.refresh {
				g.writeClientCert(g.day)
			}
			dials := attachDials.Load()
			g.drop()
			if tc.runnerAhead != 0 {
				// The runner refuses the certificate the laptop still
				// thinks valid, and the laptop retries, until its own clock
				// reaches the expiry too.
				g.waitFor("the attach to redial twice", func() bool { return attachDials.Load() >= dials+2 })
				if got := refreshes.Load(); got != 0 {
					t.Errorf("refreshed %d times before the laptop's clock reached the expiry", got)
				}
				laptop.setTo(expires)
			}
			g.appendLog(criLine("stdout", "F", "two"))
			g.exited(0)

			if code := <-done; code != 0 {
				t.Fatalf("exit code %d, want 0; stderr %q", code, stderr.String())
			}
			if got, want := stdout.String(), "one\ntwo\n"; got != want {
				t.Errorf("stdout %q, want %q", got, want)
			}
			if code := <-ran; code != 0 {
				t.Errorf("the run's own client exited %d, want 0", code)
			}
			want := int32(0)
			if tc.refresh {
				want = 1
			}
			if got := refreshes.Load(); got != want {
				t.Errorf("refreshed %d times, want %d", got, want)
			}
		})
	}
}

// A certificate that can't be renewed ends the attach with why, not with the
// runner's refusal.
func TestAttachReportsFailedRenewal(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	runID, _ := g.startRun()
	expires := g.shortLivedClientCert(time.Hour)
	var laptop testClock
	dial, attachDials := g.countedDial()
	c := g.clientWith(runnerName, Options{Now: laptop.now, Dial: dial, Refresh: func(context.Context) error {
		return errors.New("the agent refused")
	}})
	stdout, stderr := newStreams(nil)
	done := make(chan int)
	go func() { done <- c.Attach(context.Background(), runID, stdout, stderr) }()
	g.waitFor("the first line", func() bool { return stdout.String() == "one\n" })
	laptop.setTo(expires)
	dials := attachDials.Load()
	g.drop()
	if code := <-done; code != ExitFailed {
		t.Fatalf("exit code %d, want %d; stderr %q", code, ExitFailed, stderr.String())
	}
	if !strings.Contains(stderr.String(), "the agent refused") || !strings.Contains(stderr.String(), "renew the client certificate") {
		t.Errorf("stderr %q does not say the renewal failed and why", stderr.String())
	}
	if !strings.Contains(stderr.String(), "allmyram attach"+g.cfg()+" --runner "+runnerName) {
		t.Errorf("stderr %q does not say how to reattach", stderr.String())
	}
	if got := attachDials.Load(); got != dials {
		t.Errorf("dialled %d more times with a certificate the runner would refuse", got-dials)
	}
}
