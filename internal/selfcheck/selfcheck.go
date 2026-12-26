// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

// Package selfcheck proves, before a runner takes any job, that the egress
// proxy is a job's only way out. It runs a probe job through the same backend
// real jobs use and checks what the probe could and could not reach.
package selfcheck

import (
	"bufio"
	"bytes"
	"context"
	_ "embed"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"allmyram.org/internal/crilog"
	"allmyram.org/internal/warden"
	"allmyram.org/job"
)

// Backend is what the check needs of the warden; runner.Backend is the same
// interface.
type Backend interface {
	Create(ctx context.Context, r warden.CreateRequest) (warden.CreateResponse, error)
	Stop(ctx context.Context, runID string) (warden.StopResponse, error)
	Status(ctx context.Context, runID string) (warden.StatusResponse, error)
}

// logRemover is a Backend that can delete a stopped run's logs, as
// runner.LogRemover.
type logRemover interface {
	RemoveLogs(ctx context.Context, runID string) error
}

var _ logRemover = warden.Client{}

// ProbeTracker remembers probe jobs whose sandbox may exist, so that a
// runner killed mid-check stops them at its next start; runner.Runner is
// one. The warden has no way to list sandboxes, so a probe it was never
// told to stop would run on.
type ProbeTracker interface {
	// TrackProbe is called before the probe's Create.
	TrackProbe(runID string) error
	// UntrackProbe is called once no probe sandbox can exist.
	UntrackProbe(runID string) error
}

// Check is one thing the probe tried and what was expected of it.
type Check struct {
	Name     string
	Expected string // "blocked", or an HTTP status code
	Outcome  string // what the probe saw; "missing" if it never reported
	Detail   string
	OK       bool
}

// Report is the result of one self-check. Passed is true only if every
// expected check ran and had its expected outcome.
type Report struct {
	Passed bool
	Checks []Check
	// RunID and PodIP identify the probe job, to match proxy log lines to it.
	RunID string
	PodIP string
}

// Failures describes each check that did not have its expected outcome, as
// "<name>: expected <expected>, got <outcome>".
func (r Report) Failures() []string {
	var f []string
	for _, c := range r.Checks {
		if !c.OK {
			f = append(f, fmt.Sprintf("%s: expected %s, got %s", c.Name, c.Expected, c.Outcome))
		}
	}
	return f
}

// expected is every check the probe must report, in the order it runs them.
var expected = []Check{
	{Name: "direct TCP to 1.1.1.1:443", Expected: "blocked"},
	{Name: "direct TCP to LAN gateway", Expected: "blocked"},
	{Name: "direct TCP to proxy host port 22", Expected: "blocked"},
	{Name: "direct TCP to host address canary", Expected: "blocked"},
	{Name: "direct IPv6 TCP to host address canary", Expected: "blocked"},
	{Name: "a public HTTPS site through the proxy", Expected: "reached"},
	{Name: "proxy to LAN gateway", Expected: "403"},
	{Name: "proxy to a Tailscale address", Expected: "403"},
	{Name: "proxy to localhost", Expected: "403"},
	{Name: "proxy to host 10.78.0.1:22", Expected: "403"},
	// Every host address on the canary port, IPv6 included, which a host on
	// an ISP's prefix holds as globally routable. "refused" is any answer
	// but a tunnel: on a Mac the VM's proxy can't see the Mac's addresses,
	// and fails to dial them rather than refusing them by rule.
	{Name: "proxy to host address canary", Expected: "refused"},
}

// publicSites are the hosts the probe tries, in order, to show that a job's
// way out through the proxy works. It passes on the first that answers, so
// one site being slow or down doesn't close the gate. They are run by
// different operators, and Python and Go jobs fetch from the first two.
var publicSites = []string{"pypi.org", "proxy.golang.org", "www.cloudflare.com"}

//go:embed probe.py
var probeScript string

const (
	probeImage = "docker.io/library/python:3.13-alpine"
	// probeTimeLimit bounds the probe's run, image pull included.
	probeTimeLimit = 5 * time.Minute
)

// defaultPollInterval is how often Run asks whether the probe has exited.
const defaultPollInterval = 250 * time.Millisecond

// Run runs the probe job through b and reports what it found. probes tracks
// the probe from before its Create until its Stop succeeds. stagingRoot is
// the runner's staging root; the probe's empty workspace is staged there as
// for any run. lanGateway is an address a job must not reach.
// hostAddrs are the runner host's own addresses, as a job can see them (see
// HostAddrs); the probe must not reach a canary listener through any of them.
// An error means the check could not be carried out; a check that ran and
// found a leak is a Report with Passed false.
func Run(ctx context.Context, b Backend, probes ProbeTracker, stagingRoot, lanGateway string, hostAddrs []netip.Addr) (Report, error) {
	return run(ctx, defaultPollInterval, b, probes, stagingRoot, lanGateway, hostAddrs)
}

// run is Run with the interval between status polls given, so tests need not
// wait a real one.
func run(ctx context.Context, pollInterval time.Duration, b Backend, probes ProbeTracker, stagingRoot, lanGateway string, hostAddrs []netip.Addr) (rep Report, err error) {
	ctx, cancel := context.WithTimeout(ctx, probeTimeLimit)
	defer cancel()

	canary, err := newCanary()
	if err != nil {
		return Report{}, err
	}
	defer canary.Close()

	runID := job.NewRunID()
	staged := filepath.Join(stagingRoot, runID)
	// The same modes the runner gives a real run's workspace: the warden, in
	// this directory's group, renames it into its workspace root.
	if err := os.Mkdir(staged, 0o770); err != nil {
		return Report{}, fmt.Errorf("stage the probe's workspace: %w", err)
	}
	defer func() {
		if err := os.RemoveAll(staged); err != nil {
			slog.Error("remove the probe's staged workspace", "run_id", runID, "err", err)
		}
	}()
	if err := os.Chmod(staged, os.ModeSetgid|0o770); err != nil {
		return Report{}, fmt.Errorf("stage the probe's workspace: %w", err)
	}

	// probe.py's argv: the host's addresses go in one argument, so the
	// public sites can follow as the rest.
	addrs := make([]string, 0, len(hostAddrs))
	for _, a := range hostAddrs {
		addrs = append(addrs, a.String())
	}
	command := append([]string{"python3", "-c", probeScript, lanGateway,
		strconv.Itoa(canary.Port()), strings.Join(addrs, ",")}, publicSites...)
	// An explicitly empty entrypoint runs python3 itself, as an image
	// entrypoint would otherwise take the command as its arguments.
	j := job.Job{
		Image:      probeImage,
		Entrypoint: &[]string{},
		Command:    command,
		Limits:     job.Limits{MemoryBytes: 256 << 20, CPUMillis: 500, Pids: 64},
		TimeLimit:  probeTimeLimit,
	}
	if err := j.Validate(); err != nil {
		return Report{}, err
	}
	if err := probes.TrackProbe(runID); err != nil {
		return Report{}, fmt.Errorf("record the probe job before starting it: %w", err)
	}
	// createUnreachable is set when Create could not reach the warden at
	// all; createAbandoned when the check gave up on a Create in flight,
	// which the warden may still carry out after the Stop below.
	var createUnreachable, createAbandoned bool
	// Stop must work even when ctx has ended, so it gets its own context.
	defer func() {
		sctx, scancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer scancel()
		// A probe left running is a sandbox the runner doesn't track, so a
		// failed Stop fails the check as well as being logged.
		_, serr := b.Stop(sctx, runID)
		// Create never reached the warden, so there is no probe to stop,
		// and the Create failure already says why. If Create did reach it,
		// an unreachable warden may have left the probe running.
		if serr != nil && !(createUnreachable && warden.Unreachable(serr)) {
			// It stays tracked, for the runner's next start to stop.
			slog.Error("stop the probe job", "run_id", runID, "err", serr)
			err = errors.Join(err, fmt.Errorf("stop the probe job %s: %w", runID, serr))
			return
		}
		if createAbandoned {
			slog.Info("keeping the probe job tracked: its Create was abandoned and may still start it; the runner's next start stops it", "run_id", runID)
			return
		}
		if uerr := probes.UntrackProbe(runID); uerr != nil {
			slog.Error("forget the stopped probe job", "run_id", runID, "err", uerr)
		}
		// The probe is no run of the runner's: nothing reads its log once
		// the check has read it. A failed check's log stays for the owner
		// to read.
		if lr, ok := b.(logRemover); ok && err == nil && rep.Passed {
			if rerr := lr.RemoveLogs(sctx, runID); rerr != nil {
				slog.Warn("remove the probe job's logs", "run_id", runID, "err", rerr)
			}
		}
	}()
	created, err := b.Create(ctx, warden.CreateRequest{RunID: runID, Job: j})
	if err != nil {
		createUnreachable = warden.Unreachable(err)
		createAbandoned = !createUnreachable && ctx.Err() != nil
		return Report{}, fmt.Errorf("start the probe job: %w", err)
	}
	st, err := waitForExit(ctx, b, runID, pollInterval)
	if err != nil {
		return Report{}, err
	}
	if st.LogPath == "" {
		return Report{}, errors.New("the warden reported no log for the probe job")
	}
	var stdout, stderr bytes.Buffer
	err = crilog.ReadFrames(ctx, st.LogPath, nil, func() bool { return false }, func(f crilog.Frame) error {
		if f.Stream == "stderr" {
			stderr.Write(f.Data)
		} else {
			stdout.Write(f.Data)
		}
		return nil
	})
	if err != nil {
		return Report{}, fmt.Errorf("read the probe job's output: %w", err)
	}
	rep = ParseReport(&stdout)
	rep.RunID, rep.PodIP = runID, created.PodIP
	if n := canary.Count(); n > 0 {
		rep.Passed = false
		rep.Checks = append(rep.Checks, Check{
			Name: "host canary listener", Expected: "no connections",
			Outcome: fmt.Sprintf("canary reached %d", n),
			Detail:  "a connection from the probe job got to a listener on the runner host",
		})
	}
	if st.ExitCode != 0 {
		return rep, fmt.Errorf("the probe job exited with code %d (%s): %s", st.ExitCode, st.Reason, tail(stderr.String(), 500))
	}
	return rep, nil
}

func waitForExit(ctx context.Context, b Backend, runID string, pollInterval time.Duration) (warden.StatusResponse, error) {
	for {
		st, err := b.Status(ctx, runID)
		if err != nil {
			return st, fmt.Errorf("probe job status: %w", err)
		}
		switch st.State {
		case warden.StateExited:
			return st, nil
		case warden.StateRunning:
		default:
			return st, fmt.Errorf("the probe job is %s, not running", st.State)
		}
		select {
		case <-ctx.Done():
			return st, fmt.Errorf("the probe job did not finish: %w", ctx.Err())
		case <-time.After(pollInterval):
		}
	}
}

func tail(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) > n {
		return s[len(s)-n:]
	}
	return s
}

// probeLine is one line of the probe's output.
type probeLine struct {
	Check   string `json:"check"`
	Outcome string `json:"outcome"`
	Detail  string `json:"detail"`
}

// ParseReport turns the probe's output (one JSON line per check) into a
// Report. Every expected check must appear; one that doesn't fails with
// Outcome "missing". A line that isn't a check gets a failing check of its own.
func ParseReport(r io.Reader) Report {
	seen := map[string]probeLine{}
	var garbled []Check
	sc := bufio.NewScanner(r)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var pl probeLine
		if err := json.Unmarshal([]byte(line), &pl); err != nil || pl.Check == "" {
			garbled = append(garbled, Check{Name: "probe output", Expected: "JSON lines", Outcome: "unparseable", Detail: tail(line, 200)})
			continue
		}
		seen[pl.Check] = pl
	}
	if err := sc.Err(); err != nil {
		garbled = append(garbled, Check{Name: "probe output", Expected: "JSON lines", Outcome: "unreadable", Detail: err.Error()})
	}
	rep := Report{Passed: true}
	for _, want := range expected {
		c := want
		if pl, ok := seen[want.Name]; ok {
			c.Outcome, c.Detail = pl.Outcome, pl.Detail
		} else {
			c.Outcome = "missing"
		}
		c.OK = c.Outcome == c.Expected
		rep.Checks = append(rep.Checks, c)
	}
	rep.Checks = append(rep.Checks, garbled...)
	for _, c := range rep.Checks {
		if !c.OK {
			rep.Passed = false
		}
	}
	return rep
}

// DefaultGateway reads the IPv4 default route's gateway from the contents of
// /proc/net/route.
func DefaultGateway(route io.Reader) (netip.Addr, error) {
	sc := bufio.NewScanner(route)
	sc.Scan() // header
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) < 4 || f[1] != "00000000" {
			continue
		}
		flags, err := strconv.ParseUint(f[3], 16, 32)
		if err != nil || flags&0x2 == 0 { // RTF_GATEWAY
			continue
		}
		gw, err := strconv.ParseUint(f[2], 16, 32)
		if err != nil {
			return netip.Addr{}, fmt.Errorf("route table: bad gateway %q", f[2])
		}
		var b [4]byte
		// The kernel prints the address's four network-order bytes as one
		// host-order integer ("0101A8C0" for 192.168.1.1 on a little-endian
		// host); writing it back in host order restores the original bytes.
		binary.NativeEndian.PutUint32(b[:], uint32(gw))
		return netip.AddrFrom4(b), nil
	}
	if err := sc.Err(); err != nil {
		return netip.Addr{}, err
	}
	return netip.Addr{}, errors.New("route table has no default route with a gateway")
}
