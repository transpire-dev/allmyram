package client

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"allmyram/internal/trust"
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

// An attach that outlives the day key it started with gets a new client
// certificate and reconnects, as the runner closes the connection at the old
// one's expiry.
func TestAttachSpansDayKeyRenewal(t *testing.T) {
	for _, tc := range []struct {
		name string
		// refresh renews the certificate when the client asks; otherwise
		// another allmyram command renews it on disk before the reconnect.
		refresh bool
		// runnerAhead is how far the runner's clock runs ahead of the
		// laptop's, so it ends the connection before the laptop sees the
		// certificate expire.
		runnerAhead time.Duration
	}{
		{name: "renewed through refresh", refresh: true},
		{name: "renewed by another command"},
		{name: "runner clock ahead", refresh: true, runnerAhead: time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newRig(t)
			if tc.runnerAhead != 0 {
				g.restartSSH(func() {
					g.srvNow = func() time.Time { return time.Now().Add(tc.runnerAhead) }
				})
			}
			runID, ran := g.startRun()
			// Long enough for the attach to connect and print its first
			// line under a loaded test run, before the certificate expires.
			expires := g.shortLivedClientCert(6 * time.Second)

			var refreshes atomic.Int32
			opts := Options{}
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
			// The runner closes the connection when, by its clock, the
			// certificate has expired.
			time.Sleep(time.Until(expires.Add(-tc.runnerAhead)))
			if !tc.refresh {
				g.writeClientCert(g.day)
			}
			g.drop()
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
	g := newRig(t)
	runID, _ := g.startRun()
	expires := g.shortLivedClientCert(4 * time.Second)
	c := g.clientWith(runnerName, Options{Refresh: func(context.Context) error {
		return errors.New("the agent refused")
	}})
	stdout, stderr := newStreams(nil)
	done := make(chan int)
	go func() { done <- c.Attach(context.Background(), runID, stdout, stderr) }()
	g.waitFor("the first line", func() bool { return stdout.String() == "one\n" })
	time.Sleep(time.Until(expires))
	dials := g.dials.Load()
	g.drop()
	if code := <-done; code != ExitFailed {
		t.Fatalf("exit code %d, want %d; stderr %q", code, ExitFailed, stderr.String())
	}
	if !strings.Contains(stderr.String(), "the agent refused") || !strings.Contains(stderr.String(), "renew the client certificate") {
		t.Errorf("stderr %q does not say the renewal failed and why", stderr.String())
	}
	if !strings.Contains(stderr.String(), "allmyram attach --runner "+runnerName) {
		t.Errorf("stderr %q does not say how to reattach", stderr.String())
	}
	if got := g.dials.Load(); got != dials {
		t.Errorf("dialled %d more times with a certificate the runner would refuse", got-dials)
	}
}
