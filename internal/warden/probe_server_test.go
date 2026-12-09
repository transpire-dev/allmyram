// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

//go:build linux

package warden

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
	runtimeapi "k8s.io/cri-api/pkg/apis/runtime/v1"

	"allmyram.org/internal/cri"
	"allmyram.org/internal/probe"
	"allmyram.org/job"
)

// The warden installs its probe before it listens, so no Create can find
// the file missing; in a Mac runner's VM that is after the sweep that
// removes every workspace-root entry that is not a run's.
func TestServeInstallsTheProbeAfterTheVMSweep(t *testing.T) {
	cfg, _ := testConfig(t)
	cfg.InRunnerVM = true
	cfg.Probe = []byte("the probe")
	junk := filepath.Join(cfg.WorkspaceRoot, "junk")
	if err := os.WriteFile(junk, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	startFakeServer(t, cfg, newFakeCRI(false), nil)
	got, err := os.ReadFile(ProbeFile(cfg.WorkspaceRoot))
	if err != nil || string(got) != "the probe" {
		t.Errorf("probe file = %q, %v; want the config's probe", got, err)
	}
	if _, err := os.Lstat(junk); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the sweep left %s: %v", junk, err)
	}
}

func TestServeWithoutAProbeSaysSoAndRemovesAnOldOne(t *testing.T) {
	cfg, logs := testConfig(t)
	if err := os.WriteFile(ProbeFile(cfg.WorkspaceRoot), []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	startFakeServer(t, cfg, newFakeCRI(false), nil)
	if _, err := os.Lstat(ProbeFile(cfg.WorkspaceRoot)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the old probe file is still there: %v", err)
	}
	if got := logs.String(); !strings.Contains(got, "built without the probe") {
		t.Errorf("log %q does not say the warden has no probe", got)
	}
}

// probedRun creates a run of a plain job whose main container started at
// startedAt (CRI's nanoseconds since the epoch).
func probedRun(t *testing.T, startedAt time.Time) (Client, *fakeCRI, string) {
	t.Helper()
	client, cfg, fake := liveServer(t)
	run := createRun(t, client, cfg, simpleJob())
	fake.sandboxMu.Lock()
	fake.containers[mainName].StartedAt = startedAt.UnixNano()
	fake.sandboxMu.Unlock()
	return client, fake, run
}

func probeJSON(t *testing.T, report probe.Report) []byte {
	t.Helper()
	b, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// fsInfo is the root overlay as gVisor's statfs reports it; tmpfsInfo is the
// tmpfs gVisor mounts at an empty /tmp.
func fsInfo(used uint64) *probe.FSInfo {
	return &probe.FSInfo{TotalBytes: 1 << 40, UsedBytes: used, Type: unix.OVERLAYFS_SUPER_MAGIC}
}

func tmpfsInfo(used uint64) *probe.FSInfo {
	return &probe.FSInfo{TotalBytes: 1 << 40, UsedBytes: used, Type: unix.TMPFS_MAGIC}
}

func TestProbeStatfsReportsWhatTheOverlayAndTmpHold(t *testing.T) {
	client, fake, run := probedRun(t, time.Now())
	fake.execResult = fakeExec{stdout: probeJSON(t, probe.Report{Roots: []probe.RootReport{
		{Path: "/", Device: 1, Filesystem: fsInfo(300 << 20)},
		{Path: "/tmp", Device: 2, Filesystem: tmpfsInfo(1300 << 20)},
	}})}
	resp, err := client.Probe(context.Background(), ProbeRequest{RunID: run})
	if err != nil {
		t.Fatal(err)
	}
	if resp.OverlayBytes != 300<<20 || resp.TmpBytes != 1300<<20 || len(resp.Largest) != 0 || resp.Truncated {
		t.Errorf("Probe = %+v, want 300 MiB on the overlay and 1300 MiB in /tmp and nothing named", resp)
	}
	calls := fake.execCalls()
	want := []string{ProbeMount, "statfs", "/", "/tmp"}
	if len(calls) != 1 || calls[0].containerID != "ctr-main" || !slices.Equal(calls[0].cmd, want) {
		t.Errorf("ExecSync calls %+v, want one in the job's container of %v", calls, want)
	}
	// Longer than the probe's own caps, so the warden never cuts it short.
	if calls[0].timeout <= 2*probeMaxTime {
		t.Errorf("exec timeout %v is not above the probe's own caps", calls[0].timeout)
	}
}

func TestProbeWalkNamesTheLargestDirectoriesSinceTheContainerStarted(t *testing.T) {
	started := time.Date(2026, 12, 7, 10, 0, 0, 123, time.UTC)
	client, fake, run := probedRun(t, started)
	fake.execResult = fakeExec{stdout: probeJSON(t, probe.Report{Roots: []probe.RootReport{
		{Path: "/", Device: 1, Filesystem: fsInfo(5 << 20), Walk: &probe.WalkResult{Largest: []probe.Dir{{Path: "/var", AllocatedBytes: 4 << 20}}}},
		{Path: "/tmp", Device: 2, Filesystem: tmpfsInfo(1300 << 20), Walk: &probe.WalkResult{Truncated: true, TruncatedBy: "time",
			Largest: []probe.Dir{{Path: "/tmp/.rustup", AllocatedBytes: 1200 << 20}, {Path: "/tmp/x", AllocatedBytes: 10 << 20}}}},
	}})}
	resp, err := client.Probe(context.Background(), ProbeRequest{RunID: run, Walk: true})
	if err != nil {
		t.Fatal(err)
	}
	want := []ProbeDir{{"/tmp/.rustup", 1200 << 20, true}, {"/tmp/x", 10 << 20, true}, {"/var", 4 << 20, false}}
	if !slices.Equal(resp.Largest, want) || !resp.Truncated {
		t.Errorf("Probe = %+v, want largest %v (biggest first) and truncated", resp, want)
	}
	cmd := fake.execCalls()[0].cmd
	if cmd[0] != ProbeMount || cmd[1] != "walk" || !slices.Contains(cmd, "-since") ||
		cmd[slices.Index(cmd, "-since")+1] != started.Format(time.RFC3339Nano) || cmd[len(cmd)-2] != "/" || cmd[len(cmd)-1] != "/tmp" {
		t.Errorf("walk command = %v, want walk -since %s ... / /tmp", cmd, started.Format(time.RFC3339Nano))
	}
}

// When the image's /tmp has files in it, gVisor mounts no tmpfs there: /tmp
// is part of the root overlay, disk, and its files are counted once, under /.
func TestProbeCountsATmpThatIsPartOfTheOverlayAsDisk(t *testing.T) {
	client, fake, run := probedRun(t, time.Now())
	fake.execResult = fakeExec{stdout: probeJSON(t, probe.Report{Roots: []probe.RootReport{
		{Path: "/", Device: 7, Filesystem: fsInfo(900 << 20), Walk: &probe.WalkResult{Largest: []probe.Dir{{Path: "/tmp", AllocatedBytes: 800 << 20}}}},
		{Path: "/tmp", Device: 7, Filesystem: fsInfo(900 << 20), Walk: &probe.WalkResult{Largest: []probe.Dir{{Path: "/tmp/cache", AllocatedBytes: 800 << 20}}}},
	}})}
	resp, err := client.Probe(context.Background(), ProbeRequest{RunID: run, Walk: true})
	if err != nil {
		t.Fatal(err)
	}
	if resp.TmpBytes != 0 || resp.OverlayBytes != 900<<20 {
		t.Errorf("Probe = %+v, want nothing in memory and 900 MiB on disk", resp)
	}
	if want := []ProbeDir{{"/tmp", 800 << 20, false}}; !slices.Equal(resp.Largest, want) {
		t.Errorf("largest = %+v, want %+v: the /tmp walk is the same files again", resp.Largest, want)
	}
}

// An image that declares VOLUME /tmp gets a host directory there, bind
// mounted through gVisor's gofer: another device from /, but disk, and
// statfs reports the host filesystem's use. It is in neither figure.
func TestProbeCountsATmpVolumeAsNeitherMemoryNorTheOverlay(t *testing.T) {
	client, fake, run := probedRun(t, time.Now())
	fake.execResult = fakeExec{stdout: probeJSON(t, probe.Report{Roots: []probe.RootReport{
		{Path: "/", Device: 1, Filesystem: fsInfo(5 << 20), Walk: &probe.WalkResult{Largest: []probe.Dir{{Path: "/var", AllocatedBytes: 4 << 20}}}},
		{Path: "/tmp", Device: 3, Filesystem: &probe.FSInfo{TotalBytes: 1 << 40, UsedBytes: 400 << 30, Type: unix.V9FS_MAGIC},
			Walk: &probe.WalkResult{Largest: []probe.Dir{{Path: "/tmp/data", AllocatedBytes: 300 << 20}}}},
	}})}
	resp, err := client.Probe(context.Background(), ProbeRequest{RunID: run, Walk: true})
	if err != nil {
		t.Fatal(err)
	}
	if resp.TmpBytes != 0 || resp.OverlayBytes != 5<<20 {
		t.Errorf("Probe = %+v, want nothing in memory and the overlay's 5 MiB on disk", resp)
	}
	if want := []ProbeDir{{"/var", 4 << 20, false}}; !slices.Equal(resp.Largest, want) {
		t.Errorf("largest = %+v, want %+v: the volume's files are not the job's discarded ones", resp.Largest, want)
	}
}

// A job started before the warden was upgraded keeps the earlier probe's
// file mounted, and that probe reports no filesystem type: a /tmp on its own
// device is then taken for gVisor's tmpfs, as that probe's warden took it.
func TestProbeFromAnEarlierBuildCountsATmpOfItsOwnAsMemory(t *testing.T) {
	client, fake, run := probedRun(t, time.Now())
	fake.execResult = fakeExec{stdout: probeJSON(t, probe.Report{Roots: []probe.RootReport{
		{Path: "/", Device: 1, Filesystem: &probe.FSInfo{TotalBytes: 1 << 40, UsedBytes: 5 << 20}},
		{Path: "/tmp", Device: 2, Filesystem: &probe.FSInfo{TotalBytes: 1 << 40, UsedBytes: 300 << 20}},
	}})}
	resp, err := client.Probe(context.Background(), ProbeRequest{RunID: run})
	if err != nil {
		t.Fatal(err)
	}
	if resp.TmpBytes != 300<<20 || resp.OverlayBytes != 5<<20 {
		t.Errorf("Probe = %+v, want 300 MiB in memory and 5 MiB on disk", resp)
	}
}

// A walk that could not keep every directory says its names are partial.
func TestProbeSaysWhenTheWalkCouldNotKeepEveryDirectory(t *testing.T) {
	client, fake, run := probedRun(t, time.Now())
	fake.execResult = fakeExec{stdout: probeJSON(t, probe.Report{Roots: []probe.RootReport{
		{Path: "/", Device: 1, Filesystem: fsInfo(1), Walk: &probe.WalkResult{LargestIncomplete: true}},
		{Path: "/tmp", Device: 2, Filesystem: tmpfsInfo(1), Walk: &probe.WalkResult{}},
	}})}
	resp, err := client.Probe(context.Background(), ProbeRequest{RunID: run, Walk: true})
	if err != nil || !resp.Truncated {
		t.Errorf("Probe = %+v, %v; want it marked partial", resp, err)
	}
}

// What the probe can't measure, and a run that has nothing to measure, are
// refusals: the runner treats each as a missing sample.
func TestProbeRefusals(t *testing.T) {
	ctx := context.Background()
	t.Run("no pod", func(t *testing.T) {
		client, _, _ := probedRun(t, time.Now())
		_, err := client.Probe(ctx, ProbeRequest{RunID: job.NewRunID()})
		var werr *Error
		if !errors.As(err, &werr) || werr.Detail != SandboxGoneDetail {
			t.Errorf("err = %v, want the sandbox-gone refusal", err)
		}
	})
	t.Run("job not running", func(t *testing.T) {
		client, fake, run := probedRun(t, time.Now())
		fake.sandboxMu.Lock()
		fake.containers[mainName].State = runtimeapi.ContainerState_CONTAINER_EXITED
		fake.sandboxMu.Unlock()
		if _, err := client.Probe(ctx, ProbeRequest{RunID: run}); err == nil || len(fake.execCalls()) != 0 {
			t.Errorf("err = %v after %d execs, want a refusal with nothing run", err, len(fake.execCalls()))
		}
	})
	t.Run("bad run id", func(t *testing.T) {
		client, _, _ := probedRun(t, time.Now())
		if _, err := client.Probe(ctx, ProbeRequest{RunID: "../x"}); err == nil {
			t.Error("a run id that is not a run's was accepted")
		}
	})
	t.Run("probe missing from the image's view", func(t *testing.T) {
		client, fake, run := probedRun(t, time.Now())
		fake.execResult = fakeExec{err: fmt.Errorf("%w: no such file", cri.ErrExecCannotRun)}
		if _, err := client.Probe(ctx, ProbeRequest{RunID: run}); err == nil {
			t.Error("an exec that could not run reported figures")
		}
	})
	t.Run("timed out", func(t *testing.T) {
		client, fake, run := probedRun(t, time.Now())
		fake.execResult = fakeExec{err: cri.ErrExecTimedOut}
		if _, err := client.Probe(ctx, ProbeRequest{RunID: run}); err == nil {
			t.Error("a timed-out probe reported figures")
		}
	})
	t.Run("exit status", func(t *testing.T) {
		client, fake, run := probedRun(t, time.Now())
		fake.execResult = fakeExec{exit: 1, stdout: probeJSON(t, probe.Report{Roots: []probe.RootReport{{Path: "/", Error: "boom"}}})}
		if _, err := client.Probe(ctx, ProbeRequest{RunID: run}); err == nil {
			t.Error("a probe that could not measure a root reported figures")
		}
	})
	t.Run("not json", func(t *testing.T) {
		client, fake, run := probedRun(t, time.Now())
		fake.execResult = fakeExec{stdout: []byte("hello")}
		if _, err := client.Probe(ctx, ProbeRequest{RunID: run}); err == nil {
			t.Error("unreadable probe output reported figures")
		}
	})
}

// Stop cancels a probe in flight before it waits for the run's lock.
func TestStopCancelsProbe(t *testing.T) {
	client, fake, run := probedRun(t, time.Now())
	fake.blockExec.Store(true)
	done := make(chan error, 1)
	go func() {
		_, err := client.Probe(boundedCtx(t), ProbeRequest{RunID: run, Walk: true})
		done <- err
	}()
	waitSignal(t, fake.blocked, "the probe's exec")
	stopPromptly(t, client, fake, run)
	if err := waitSignal(t, done, "the probe's answer"); err == nil {
		t.Error("a probe cut short by Stop reported no error")
	}
}
