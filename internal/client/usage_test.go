// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package client

import (
	"bytes"
	"context"
	"reflect"
	"strings"
	"testing"

	"allmyram.org/internal/runner"
)

func TestUsageReport(t *testing.T) {
	t.Parallel()
	const run = "r-0123456789abcdef"
	const mib, gib = 1 << 20, 1 << 30
	exited := runner.Exited
	base := func() *runner.RunUsage { return &runner.RunUsage{MemoryPeakBytes: 2 * gib, CPUSeconds: 90} }
	withDiscarded := func(d runner.Discarded) *runner.RunUsage {
		u := base()
		u.Discarded = &d
		return u
	}
	const used = "allmyram: run " + run + " used 2.0 GiB of memory at its peak and 1m30s of CPU time"
	for name, tc := range map[string]struct {
		usage *runner.RunUsage
		want  []string // each line, in order
	}{
		// An older runner, or a run nothing was measured for, says nothing.
		"no figures": {usage: nil},
		"cgroup figures only": {
			usage: base(),
			want:  []string{used},
		},
		// A native macOS run measures memory and no CPU: no 0s of CPU time.
		"memory only": {
			usage: &runner.RunUsage{MemoryPeakBytes: 2 * gib},
			want:  []string{"allmyram: run " + run + " used 2.0 GiB of memory at its peak"},
		},
		"figures of 0": {usage: &runner.RunUsage{}},
		"CPU only": {
			usage: &runner.RunUsage{CPUSeconds: 90},
			want:  []string{"allmyram: run " + run + " used 1m30s of CPU time"},
		},
		// Nothing notable: the figures, and no advice.
		"quiet": {
			usage: withDiscarded(runner.Discarded{TmpPeakBytes: 5 * mib, OverlayPeakBytes: 30 * mib}),
			want:  []string{used + "; /tmp held at most 5.0 MiB in memory, and at most 30.0 MiB sat on disk outside /workspace and pads"},
		},
		"at the threshold is quiet": {
			usage: withDiscarded(runner.Discarded{TmpPeakBytes: runner.NotableDiscardBytes}),
			want:  []string{used + "; /tmp held at most 256.0 MiB in memory, and at most 0 B sat on disk outside /workspace and pads"},
		},
		"a big /tmp names its largest directory": {
			usage: withDiscarded(runner.Discarded{TmpPeakBytes: 1300 * mib, Largest: []runner.DirUsage{
				{Path: "/tmp/.rustup", Bytes: 1290 * mib, Memory: true}, {Path: "/var/tmp/x", Bytes: 2 * mib}}}),
			want: []string{
				used + "; /tmp held at most 1.3 GiB in memory, and at most 0 B sat on disk outside /workspace and pads",
				"allmyram: run " + run + " held 1.3 GiB in /tmp (memory, counts against --memory), largest /tmp/.rustup 1.3 GiB; a cache there belongs in a pad (see --pad)",
			},
		},
		"a big /tmp with no directory named": {
			usage: withDiscarded(runner.Discarded{TmpPeakBytes: 300 * mib}),
			want: []string{
				used + "; /tmp held at most 300.0 MiB in memory, and at most 0 B sat on disk outside /workspace and pads",
				"allmyram: run " + run + " held 300.0 MiB in /tmp (memory, counts against --memory); a cache there belongs in a pad (see --pad)",
			},
		},
		"a big overlay": {
			usage: withDiscarded(runner.Discarded{OverlayPeakBytes: 600 * mib, Largest: []runner.DirUsage{{Path: "/var/cache/x", Bytes: 600 * mib}}}),
			want: []string{
				used + "; /tmp held at most 0 B in memory, and at most 600.0 MiB sat on disk outside /workspace and pads",
				"allmyram: run " + run + " wrote 600.0 MiB to disk outside /workspace and pads, lost when it ends, largest /var/cache/x 600.0 MiB; a cache there belongs in a pad (see --pad)",
			},
		},
		"both, from a walk that stopped at a cap": {
			usage: withDiscarded(runner.Discarded{TmpPeakBytes: 400 * mib, OverlayPeakBytes: 500 * mib, LargestTruncated: true, Largest: []runner.DirUsage{
				{Path: "/var/cache/x", Bytes: 480 * mib}, {Path: "/tmp/y", Bytes: 390 * mib, Memory: true}}}),
			want: []string{
				used + "; /tmp held at most 400.0 MiB in memory, and at most 500.0 MiB sat on disk outside /workspace and pads",
				"allmyram: run " + run + " held 400.0 MiB in /tmp (memory, counts against --memory), largest /tmp/y at least 390.0 MiB; a cache there belongs in a pad (see --pad)",
				"allmyram: run " + run + " wrote 500.0 MiB to disk outside /workspace and pads, lost when it ends, largest /var/cache/x at least 480.0 MiB; a cache there belongs in a pad (see --pad)",
			},
		},
	} {
		var stderr bytes.Buffer
		f := &follower{c: &Client{name: runnerName}, runID: run, stderr: &stderr}
		if code := f.conclude(context.Background(), finalLine{State: exited, Reason: "Completed", Usage: tc.usage}); code != 0 {
			t.Errorf("%s: exit %d", name, code)
		}
		got := strings.Split(strings.TrimSuffix(stderr.String(), "\n"), "\n")
		if stderr.Len() == 0 {
			got = nil
		}
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: stderr lines\n%q\nwant\n%q", name, got, tc.want)
		}
	}
}

// A run stopped at its time limit still reports what was sampled, ahead of
// the reason it stopped.
func TestUsageIsReportedForARunThatTimedOut(t *testing.T) {
	t.Parallel()
	var stderr bytes.Buffer
	f := &follower{c: &Client{name: runnerName}, runID: "r-0123456789abcdef", stderr: &stderr}
	code := f.conclude(context.Background(), finalLine{State: runner.Stopped, Reason: "TimedOut", ExitCode: -1,
		Usage: &runner.RunUsage{MemoryPeakBytes: 1 << 30, CPUSeconds: 3.25}})
	if code != ExitTimedOut {
		t.Errorf("exit %d, want %d", code, ExitTimedOut)
	}
	lines := strings.Split(strings.TrimSpace(stderr.String()), "\n")
	if len(lines) != 2 || !strings.Contains(lines[0], "used 1.0 GiB of memory at its peak and 3.3s of CPU time") ||
		!strings.Contains(lines[1], "stopped at its time limit") {
		t.Errorf("stderr %q, want the usage line then the time limit", lines)
	}
}

// A run the runner stopped because its disk was nearly full says so, in the
// words the owner can act on, and has an exit status of its own.
func TestDiskFullStopExits123(t *testing.T) {
	t.Parallel()
	var stderr bytes.Buffer
	f := &follower{c: &Client{name: runnerName}, runID: "r-0123456789abcdef", stderr: &stderr}
	code := f.conclude(context.Background(), finalLine{State: runner.Stopped, Reason: "DiskFull", ExitCode: -1})
	if code != ExitDiskFull || ExitDiskFull != 123 {
		t.Errorf("exit %d, want %d (123)", code, ExitDiskFull)
	}
	want := "allmyram: run r-0123456789abcdef was stopped because runner \"" + runnerName + "\"'s disk was nearly full\n"
	if stderr.String() != want {
		t.Errorf("stderr %q, want %q", stderr.String(), want)
	}
}
