package client

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"
)

// runnerClockOff serves the rig's runner with its clock off by d from the
// laptop's. Its host certificate is an hour old, as a runner's is, so that a
// runner clock running behind still finds it valid.
func (g *rig) runnerClockOff(d time.Duration) {
	g.serveHostCertAged(time.Hour)
	g.restartSSH(func() { g.srvNow = func() time.Time { return time.Now().Add(d) } })
}

// A runner that refuses the client certificate because its clock is too far
// from the laptop's is reported as that, not as a revoked key, and not
// retried.
func TestRefusalFromClockSkewSaysSo(t *testing.T) {
	for _, tc := range []struct {
		name      string
		off       time.Duration
		certLeft  time.Duration // 0 keeps the rig's day-long certificate
		direction string
	}{
		// The certificate starts 5 minutes before the laptop's now, which
		// is still ahead of the runner's clock.
		{name: "runner 7 minutes behind", off: -7*time.Minute - 30*time.Second, direction: "behind"},
		// The certificate has 3 minutes left by the laptop's clock, none
		// by the runner's.
		{name: "runner 7 minutes ahead", off: 7*time.Minute + 30*time.Second, certLeft: 3 * time.Minute, direction: "ahead of"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newRig(t)
			g.runnerClockOff(tc.off)
			if tc.certLeft != 0 {
				g.shortLivedClientCert(tc.certLeft)
			}
			var warn bytes.Buffer
			err := g.clientWith(runnerName, Options{Warn: &warn}).SyncTrust(context.Background())
			if err == nil {
				t.Fatal("SyncTrust succeeded")
			}
			msg := err.Error()
			for _, want := range []string{`runner "smaug"'s clock is 7m`, tc.direction + " this laptop's", "clock"} {
				if !strings.Contains(msg, want) {
					t.Errorf("error %q does not contain %q", msg, want)
				}
			}
			if strings.Contains(msg, "rotate-client-key") {
				t.Errorf("error %q suggests a revoked key", msg)
			}
			if !isPermanent(err) {
				t.Errorf("error %v is not permanent", err)
			}
			if g.dials.Load() != 1 {
				t.Errorf("dialled %d times; a clock that is off must not be retried", g.dials.Load())
			}
			if warn.Len() != 0 {
				t.Errorf("warned %q besides the error", warn.String())
			}
		})
	}
}

// A runner whose clock is off by more than a minute, but within what
// certificates allow, is reached, with one warning however often.
func TestSmallClockSkewWarnsOnce(t *testing.T) {
	for _, tc := range []struct {
		off       time.Duration
		direction string
	}{
		{2*time.Minute + 30*time.Second, "ahead of"},
		{-2*time.Minute - 30*time.Second, "behind"},
	} {
		t.Run(tc.direction, func(t *testing.T) {
			g := newRig(t)
			g.runnerClockOff(tc.off)
			var warn bytes.Buffer
			c := g.clientWith(runnerName, Options{Warn: &warn})
			for range 2 {
				if err := c.SyncTrust(context.Background()); err != nil {
					t.Fatalf("SyncTrust = %v", err)
				}
			}
			if lines(warn.String()) != 1 || !strings.Contains(warn.String(), `runner "smaug"'s clock is 2m`) ||
				!strings.Contains(warn.String(), tc.direction+" this laptop's") {
				t.Errorf("warnings %q, want one naming the 2-minute gap %s", warn.String(), tc.direction)
			}
		})
	}
}

// A runner within a minute of the laptop's clock draws no warning.
func TestClockWithinAMinuteIsQuiet(t *testing.T) {
	g := newRig(t)
	g.runnerClockOff(30 * time.Second)
	var warn bytes.Buffer
	if err := g.clientWith(runnerName, Options{Warn: &warn}).SyncTrust(context.Background()); err != nil {
		t.Fatalf("SyncTrust = %v", err)
	}
	if warn.Len() != 0 {
		t.Errorf("warned %q", warn.String())
	}
}
