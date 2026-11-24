//go:build integration && darwin

package limavm

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"allmyram/internal/crilog"
	"allmyram/internal/job"
	"allmyram/internal/warden"
)

// TestRunJobInVM runs a job through the Backend in a real VM: the VM starts
// for the Create, the job reads its staged workspace, and its log is read
// from the Mac through the translated LogPath.
func TestRunJobInVM(t *testing.T) {
	cfg := integrationConfig(t)
	v := mustNew(t, cfg)
	ctx := context.Background()
	passes := func(context.Context) error { return nil }
	b := NewBackend(v, warden.Client{Socket: v.WardenSocket()}, passes, time.Hour, cfg.ShareDir, GuestShare)

	runID := job.NewRunID()
	staged := filepath.Join(cfg.ShareDir, "staging", runID)
	if err := os.MkdirAll(staged, 0o755); err != nil {
		t.Fatal(err)
	}
	const content = "hello from the Mac's share\n"
	if err := os.WriteFile(filepath.Join(staged, "f.txt"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	begin := time.Now()
	resp, err := b.Create(ctx, warden.CreateRequest{RunID: runID, Job: job.Job{
		Image:   "docker.io/library/alpine:3.20",
		Command: []string{"sh", "-c", "cat /workspace/f.txt; exit 3"},
		Limits:  job.Limits{MemoryBytes: 256 << 20, CPUMillis: 500, Pids: 64},
	}})
	if err != nil {
		t.Fatalf("Create: %v (detail %q)", err, resp.Detail)
	}
	t.Logf("Create (VM created and started) took %v; pod IP %s", time.Since(begin).Round(time.Second), resp.PodIP)

	var st warden.StatusResponse
	deadline := time.Now().Add(3 * time.Minute)
	for {
		st, err = b.Status(ctx, runID)
		if err != nil {
			t.Fatalf("Status: %v", err)
		}
		if st.State == warden.StateExited {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("run not exited after 3 minutes: %+v", st)
		}
		time.Sleep(time.Second)
	}
	if st.ExitCode != 3 {
		t.Errorf("exit code %d (%s), want 3", st.ExitCode, st.Reason)
	}
	if want := filepath.Join(cfg.ShareDir, "logs", runID, "main.log"); st.LogPath != want {
		t.Errorf("LogPath = %q, want %q", st.LogPath, want)
	}
	var stdout strings.Builder
	err = crilog.ReadFrames(ctx, st.LogPath, nil, func() bool { return false }, func(f crilog.Frame) error {
		if f.Stream == "stdout" {
			stdout.Write(f.Data)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("ReadFrames: %v", err)
	}
	if stdout.String() != content {
		t.Errorf("job's stdout = %q, want the staged file's %q", stdout.String(), content)
	}

	if err := b.Stop(ctx, runID); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if _, err := os.Stat(filepath.Join(cfg.ShareDir, "workspaces", runID)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("workspace still in place after Stop: %v", err)
	}
	// The warden's Stop moves the workspace back to staging, where the runner
	// removes it. Making it removable first is what the runner does too: a
	// job can take away its directories' permissions.
	if out, err := exec.Command("chmod", "-R", "u+rwX", staged).CombinedOutput(); err != nil {
		t.Fatalf("chmod: %v\n%s", err, out)
	}
	if err := os.RemoveAll(staged); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"staging", "workspaces"} {
		entries, err := os.ReadDir(filepath.Join(cfg.ShareDir, dir))
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 0 {
			t.Errorf("%s left in the share's %s/", entries[0].Name(), dir)
		}
	}

	if err := b.StopIfRunning(ctx); err != nil {
		t.Fatalf("StopIfRunning: %v", err)
	}
	if state, err := v.State(ctx); err != nil || state != Stopped {
		t.Errorf("VM %s, %v after StopIfRunning; want stopped", state, err)
	}
}
