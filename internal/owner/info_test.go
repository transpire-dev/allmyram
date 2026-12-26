// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package owner

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"allmyram.org/internal/laptopdir"
	"allmyram.org/internal/skew"
	"allmyram.org/internal/trust"
	"allmyram.org/internal/trust/trusttest"
)

func TestInfoNeverSigns(t *testing.T) {
	l, agent := newLaptop(t, -time.Hour)
	var info Info
	var err error
	n := signsDuring(agent, func() { info, err = l.Info(ctx) })
	must(t, err)
	if n != 0 {
		t.Errorf("Info asked for %d signatures with an expired day key, want 0", n)
	}
	// The expired day key is still reported, as the time it ended.
	if want := time.Unix(now.Add(-time.Hour).Unix(), 0); !info.DayKeyExpires.Equal(want) {
		t.Errorf("DayKeyExpires = %s, want %s", info.DayKeyExpires, want)
	}
}

func TestInfoReports(t *testing.T) {
	l, _ := newLaptop(t, 10*time.Hour)
	ownerPub, err := l.Dir.OwnerPub()
	must(t, err)
	owner := ownerSigner(t, l)
	for range 2 {
		r, err := trust.SignRevocation(owner, trusttest.Ed25519Signer(t).PublicKey())
		must(t, err)
		must(t, l.Dir.UpdateRevocations(func(revs *trust.Revocations) error {
			_, err := revs.Merge([]trust.Revocation{r})
			return err
		}))
	}
	setRunner(t, l, "smaug", laptopdir.RunnerEntry{Address: "a", HostKey: "k"})
	setRunner(t, l, "balrog", laptopdir.RunnerEntry{Address: "b", HostKey: "k"})
	seen := time.Unix(now.Add(20*24*time.Hour).Unix(), 0)
	must(t, l.Dir.RecordHostExpiry("smaug", seen))
	must(t, l.Dir.RecordHostExpiry("gone", seen)) // no longer in client.json

	info, err := l.Info(ctx)
	must(t, err)
	if info.OwnerFingerprint != ssh.FingerprintSHA256(ownerPub) {
		t.Errorf("OwnerFingerprint = %q, want %q", info.OwnerFingerprint, ssh.FingerprintSHA256(ownerPub))
	}
	if !info.OwnerInAgent || info.AgentErr != nil {
		t.Errorf("OwnerInAgent = %v, AgentErr = %v; the agent holds the owner key", info.OwnerInAgent, info.AgentErr)
	}
	if want := ssh.FingerprintSHA256(activeKey(t, l)); info.ClientKeyFingerprint != want {
		t.Errorf("ClientKeyFingerprint = %q, want %q", info.ClientKeyFingerprint, want)
	}
	if !info.ApprovalOK || info.ClientKeyRevoked {
		t.Errorf("ApprovalOK = %v, ClientKeyRevoked = %v; want an approved, unrevoked key", info.ApprovalOK, info.ClientKeyRevoked)
	}
	wantEnds := time.Unix(now.Add(10*time.Hour).Unix(), 0)
	if !info.DayKeyExpires.Equal(wantEnds) || !info.ClientCertExpires.Equal(wantEnds) {
		t.Errorf("day key ends %s, client certificate %s; want both %s", info.DayKeyExpires, info.ClientCertExpires, wantEnds)
	}
	if got, err := l.ClientCertExpires(); err != nil || !got.Equal(wantEnds) {
		t.Errorf("ClientCertExpires = %s, %v; want %s", got, err, wantEnds)
	}
	want := []MemberInfo{{Name: "balrog"}, {Name: "smaug", HostCertExpires: seen}}
	if !slices.EqualFunc(info.Runners, want, func(a, b MemberInfo) bool {
		return a.Name == b.Name && a.HostCertExpires.Equal(b.HostCertExpires)
	}) {
		t.Errorf("Runners = %v, want %v", info.Runners, want)
	}
	if info.Revocations != 2 {
		t.Errorf("Revocations = %d, want 2", info.Revocations)
	}
}

// Info lists the sinks in client.json apart from the runners, each with its
// host certificate's expiry as last seen.
func TestInfoListsSinks(t *testing.T) {
	l, _ := newLaptop(t, 10*time.Hour)
	setRunner(t, l, "smaug", laptopdir.RunnerEntry{Address: "a", HostKey: "k"})
	must(t, l.Dir.UpdateConfig(func(c *laptopdir.Config) error {
		if err := c.AddSink("collector", laptopdir.SinkEntry{Address: "b", HostKey: "k", ClientNodeKey: "n"}); err != nil {
			return err
		}
		return c.AddSink("archive", laptopdir.SinkEntry{Address: "c", HostKey: "k", ClientNodeKey: "n"})
	}))
	seen := time.Unix(now.Add(20*24*time.Hour).Unix(), 0)
	must(t, l.Dir.RecordHostExpiry("collector", seen))

	info, err := l.Info(ctx)
	must(t, err)
	same := func(a, b MemberInfo) bool { return a.Name == b.Name && a.HostCertExpires.Equal(b.HostCertExpires) }
	if want := []MemberInfo{{Name: "archive"}, {Name: "collector", HostCertExpires: seen}}; !slices.EqualFunc(info.Sinks, want, same) {
		t.Errorf("Sinks = %v, want %v", info.Sinks, want)
	}
	if want := []MemberInfo{{Name: "smaug"}}; !slices.EqualFunc(info.Runners, want, same) {
		t.Errorf("Runners = %v, want %v", info.Runners, want)
	}
}

// Expiries gives what Info does of the certificates, the runners and the
// sinks, and never connects to the agent.
func TestExpiriesNeedNoAgent(t *testing.T) {
	l, _ := newLaptop(t, 10*time.Hour)
	setRunner(t, l, "alpha", laptopdir.RunnerEntry{Address: "a", HostKey: "k"})
	must(t, l.Dir.UpdateConfig(func(c *laptopdir.Config) error {
		return c.AddSink("collector", laptopdir.SinkEntry{Address: "b", HostKey: "k", ClientNodeKey: "n"})
	}))
	seen := time.Unix(now.Add(20*24*time.Hour).Unix(), 0)
	must(t, l.Dir.RecordHostExpiry("alpha", seen))
	must(t, l.Dir.RecordHostExpiry("collector", seen.Add(time.Hour)))
	info, err := l.Info(ctx)
	must(t, err)

	// An agent socket that counts connections, in a short directory: macOS
	// limits unix socket paths to about 104 bytes.
	dir, err := os.MkdirTemp("", "agent")
	must(t, err)
	t.Cleanup(func() { os.RemoveAll(dir) })
	socket := dir + "/s"
	ln, err := net.Listen("unix", socket)
	must(t, err)
	t.Cleanup(func() { ln.Close() })
	var conns atomic.Int32
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			conns.Add(1)
			c.Close()
		}
	}()
	must(t, l.Dir.UpdateConfig(func(c *laptopdir.Config) error {
		c.OwnerAgentSocket = socket
		return nil
	}))

	ex, err := l.Expiries()
	must(t, err)
	time.Sleep(100 * time.Millisecond) // for a connection to be accepted
	if n := conns.Load(); n != 0 {
		t.Errorf("Expiries connected to the agent %d times", n)
	}
	if !ex.DayKey.Equal(info.DayKeyExpires) || !ex.ClientCert.Equal(info.ClientCertExpires) || ex.DayKey.IsZero() {
		t.Errorf("Expiries day key %s, client certificate %s; want Info's %s and %s",
			ex.DayKey, ex.ClientCert, info.DayKeyExpires, info.ClientCertExpires)
	}
	same := func(a, b MemberInfo) bool { return a.Name == b.Name && a.HostCertExpires.Equal(b.HostCertExpires) }
	if !slices.EqualFunc(ex.Runners, info.Runners, same) || !slices.EqualFunc(ex.Sinks, info.Sinks, same) || len(ex.Sinks) != 1 {
		t.Errorf("Expiries runners %v, sinks %v; want Info's %v and %v", ex.Runners, ex.Sinks, info.Runners, info.Sinks)
	}
}

func TestInfoApprovalOfAnotherKey(t *testing.T) {
	l, _ := newLaptop(t, 10*time.Hour)
	other, err := trust.SignApproval(ownerSigner(t, l), trusttest.Ed25519Signer(t).PublicKey())
	must(t, err)
	must(t, os.WriteFile(l.Dir.File(laptopdir.ApprovalFile), other.Marshal(), 0o600))
	info, err := l.Info(ctx)
	must(t, err)
	if info.ApprovalOK {
		t.Error("ApprovalOK with an approval of another key")
	}
}

func TestInfoWithoutFiles(t *testing.T) {
	// Missing derived files read as not there, not as a failure.
	l, _ := newLaptop(t, 10*time.Hour)
	for _, f := range []string{laptopdir.ApprovalFile, laptopdir.DayCertFile, laptopdir.ClientCertFile} {
		must(t, os.Remove(l.Dir.File(f)))
	}
	info, err := l.Info(ctx)
	must(t, err)
	if info.ApprovalOK || !info.DayKeyExpires.IsZero() || !info.ClientCertExpires.IsZero() {
		t.Errorf("Info = %+v; want no approval and zero expiries", info)
	}
	if got, err := l.ClientCertExpires(); err != nil || !got.IsZero() {
		t.Errorf("ClientCertExpires = %s, %v; want zero", got, err)
	}
}

func TestInfoShowsRevokedActiveKey(t *testing.T) {
	l, _ := newLaptop(t, 10*time.Hour)
	r, err := trust.SignRevocation(ownerSigner(t, l), activeKey(t, l))
	must(t, err)
	must(t, l.Dir.UpdateRevocations(func(revs *trust.Revocations) error {
		_, err := revs.Merge([]trust.Revocation{r})
		return err
	}))
	info, err := l.Info(ctx)
	must(t, err)
	if !info.ClientKeyRevoked {
		t.Error("ClientKeyRevoked is false, but the laptop holds a revocation of its own key")
	}
}

func TestInfoWithoutAgent(t *testing.T) {
	l, _ := newLaptop(t, 10*time.Hour)
	must(t, l.Dir.UpdateConfig(func(c *laptopdir.Config) error {
		c.OwnerAgentSocket = filepath.Join(t.TempDir(), "no-agent")
		return nil
	}))
	info, err := l.Info(ctx)
	must(t, err)
	if info.OwnerInAgent || info.AgentErr == nil {
		t.Errorf("OwnerInAgent = %v, AgentErr = %v; want false and the reason", info.OwnerInAgent, info.AgentErr)
	}
	if info.OwnerFingerprint == "" || info.ClientKeyFingerprint == "" || !info.ApprovalOK || info.DayKeyExpires.IsZero() {
		t.Errorf("Info = %+v; the rest should be filled without the agent", info)
	}
}

// countingNTP is a Laptop.NTPQuery answering fast, counting the queries.
func countingNTP(fast time.Duration, n *int) skew.QueryFunc {
	return func(string) (time.Duration, error) { *n++; return fast, nil }
}

// The laptop measures its clock at most once an hour, and Info shows the
// last measurement without measuring.
func TestClockOffsetCachedAndShown(t *testing.T) {
	l, _ := newLaptop(t, 10*time.Hour)
	queries := 0
	l.NTPQuery = countingNTP(-7*time.Minute, &queries)
	info, err := l.Info(ctx)
	must(t, err)
	if info.LaptopClock.Kind != skew.Unknown || info.NTPOff || queries != 0 {
		t.Errorf("before any disagreement: LaptopClock %+v, NTPOff %v, %d queries", info.LaptopClock, info.NTPOff, queries)
	}
	for range 2 {
		if got := l.ClockOffset(); got.Kind != skew.Measured || got.Fast != -7*time.Minute {
			t.Errorf("ClockOffset = %+v, want measured 7m slow", got)
		}
	}
	if queries != 1 {
		t.Errorf("%d queries within the hour, want 1", queries)
	}
	info, err = l.Info(ctx)
	must(t, err)
	if info.LaptopClock.Kind != skew.Measured || info.LaptopClock.Fast != -7*time.Minute || !info.LaptopClock.At.Equal(time.Unix(now.Unix(), 0)) || queries != 1 {
		t.Errorf("after a measurement: LaptopClock %+v after %d queries", info.LaptopClock, queries)
	}
	at := l.Now()
	l.Now = func() time.Time { return at.Add(time.Hour) }
	l.ClockOffset()
	if queries != 2 {
		t.Errorf("%d queries an hour later, want 2", queries)
	}
}

// client.json's ntp_server picks the server, and "off" stops the queries.
func TestClockOffsetSetting(t *testing.T) {
	l, _ := newLaptop(t, 10*time.Hour)
	var asked []string
	l.NTPQuery = func(server string) (time.Duration, error) { asked = append(asked, server); return 0, nil }
	l.ClockOffset()
	must(t, l.Dir.UpdateConfig(func(c *laptopdir.Config) error { c.NTPServer = "time.example.org"; return nil }))
	l.Now = func() time.Time { return now.Add(time.Hour) }
	l.ClockOffset()
	if !slices.Equal(asked, []string{skew.DefaultNTPServer, "time.example.org"}) {
		t.Errorf("asked %q", asked)
	}
	must(t, l.Dir.UpdateConfig(func(c *laptopdir.Config) error { c.NTPServer = "off"; return nil }))
	l.Now = func() time.Time { return now.Add(2 * time.Hour) }
	if got := l.ClockOffset(); got.Kind != skew.Unknown || len(asked) != 2 {
		t.Errorf("with NTP off: %+v, asked %q", got, asked)
	}
	info, err := l.Info(ctx)
	must(t, err)
	if !info.NTPOff {
		t.Error("Info does not say NTP is off")
	}
}

// Info says when the laptop's last check of its clock failed.
func TestClockOffsetFailureShown(t *testing.T) {
	l, _ := newLaptop(t, 10*time.Hour)
	l.NTPQuery = func(string) (time.Duration, error) { return 0, errors.New("timeout") }
	if got := l.ClockOffset(); got.Kind != skew.Unknown {
		t.Errorf("ClockOffset = %+v, want unknown", got)
	}
	info, err := l.Info(ctx)
	must(t, err)
	if info.LaptopClock.Kind != skew.Unknown || !info.LaptopClockFailedAt.Equal(time.Unix(now.Unix(), 0)) {
		t.Errorf("LaptopClock %+v, LaptopClockFailedAt %v; want a failed check at %v", info.LaptopClock, info.LaptopClockFailedAt, now)
	}
}

func TestInfoMarksHoardsAgent(t *testing.T) {
	l, _ := newLaptop(t, 10*time.Hour)
	info, err := l.Info(ctx)
	must(t, err)
	if info.OwnerAgentIsHoard {
		t.Error("OwnerAgentIsHoard for an agent that is not Hoard's")
	}
	socket, err := l.Dir.AgentSocket()
	must(t, err)
	l.HoardSocket = socket
	info, err = l.Info(ctx)
	must(t, err)
	if !info.OwnerAgentIsHoard || !info.OwnerInAgent {
		t.Errorf("OwnerAgentIsHoard = %v, OwnerInAgent = %v, want both", info.OwnerAgentIsHoard, info.OwnerInAgent)
	}
}

func TestInfoStartsHoard(t *testing.T) {
	l, hoard := newLaptop(t, 10*time.Hour)
	start, calls := stoppedHoard(t, hoard)
	l.HoardSocket, l.StartHoard, l.HoardWait = hoard.Socket, start, 5*time.Second
	info, err := l.Info(ctx)
	must(t, err)
	if calls.Load() != 1 || !info.OwnerInAgent || info.AgentErr != nil {
		t.Errorf("starts = %d, OwnerInAgent = %v, AgentErr = %v", calls.Load(), info.OwnerInAgent, info.AgentErr)
	}
}

func TestInfoHoardWontStart(t *testing.T) {
	l, hoard := newLaptop(t, 10*time.Hour)
	_, _ = stoppedHoard(t, hoard)
	l.HoardSocket, l.StartHoard, l.HoardWait = hoard.Socket, func(context.Context) error { return nil }, 200*time.Millisecond
	info, err := l.Info(ctx)
	must(t, err)
	if !errors.Is(info.AgentErr, ErrHoardAgentSilent) || info.OwnerInAgent {
		t.Errorf("AgentErr = %v, OwnerInAgent = %v", info.AgentErr, info.OwnerInAgent)
	}
}
