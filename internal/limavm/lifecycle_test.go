// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package limavm

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// stubLimactl writes a small limactl stand-in that records its arguments and
// keeps the VM's status in a file, and whether the data disk exists in
// another (dataDiskFile). It returns the stub's path, the argument log and
// the status file.
func stubLimactl(t *testing.T) (limactl, argvLog, statusFile string) {
	t.Helper()
	dir := t.TempDir()
	argvLog = filepath.Join(dir, "argv")
	statusFile = filepath.Join(dir, "status")
	diskFile := filepath.Join(dir, "disk")
	script := `#!/bin/sh
echo "$*" >> "` + argvLog + `"
case "$1" in
list) [ -f "` + statusFile + `" ] && printf '{"name":"allmyram","status":"%s"}\n' "$(cat "` + statusFile + `")" ; exit 0 ;;
disk)
  # As Lima 2.3.0: listing a disk that doesn't exist prints nothing on
  # stdout and exits 0; creating one that exists fails.
  case "$2" in
  list) [ -f "` + diskFile + `" ] && printf '{"name":"allmyram-data","size":107374182400,"format":"raw","dir":"%s","instance":"","instanceDir":"","mountPoint":"/mnt/lima-allmyram-data"}\n' "$LIMA_HOME/_disks/allmyram-data" ; exit 0 ;;
  create)
    [ -z "$STUB_DISK_CREATE_FAIL" ] || exit 1
    [ ! -f "` + diskFile + `" ] || exit 1
    touch "` + diskFile + `" ;;
  delete) rm -f "` + diskFile + `" ;;
  esac ;;
create) cat > /dev/null; echo Stopped > "` + statusFile + `" ;;
start)
  # Lima starts each host agent with a fresh log.
  rm -f "$LIMA_HOME/allmyram/ha.stderr.log"
  [ -z "$STUB_START_FAIL" ] || exit 1
  echo Running > "` + statusFile + `" ;;
stop)
  [ -z "$STUB_STOP_FAIL" ] || exit 1
  # A guest that powers off is logged by Lima's vz driver; one that doesn't
  # within Lima's timeout is killed, and limactl stop still exits 0.
  if [ -z "$STUB_STOP_UNCLEAN" ]; then
    mkdir -p "$LIMA_HOME/allmyram"
    echo '{"level":"info","msg":"[VZ] - vm state change: stopped","time":"2026-11-24T14:11:19-08:00"}' >> "$LIMA_HOME/allmyram/ha.stderr.log"
  fi
  echo Stopped > "` + statusFile + `" ;;
delete) rm -f "` + statusFile + `" ;;
shell)
  [ -z "$STUB_SHELL_FAIL" ] || exit 1
  if [ -n "$STUB_FAIL_COUNT_FILE" ]; then
    n=$(cat "$STUB_FAIL_COUNT_FILE")
    if [ "$n" -gt 0 ]; then echo $((n - 1)) > "$STUB_FAIL_COUNT_FILE"; exit 1; fi
  fi ;;
esac
`
	limactl = filepath.Join(dir, "limactl")
	if err := os.WriteFile(limactl, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return limactl, argvLog, statusFile
}

// callsSince returns the limactl calls other than list made since the last
// call, and clears the log.
func callsSince(t *testing.T, argvLog string) []string {
	t.Helper()
	b, err := os.ReadFile(argvLog)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if err := os.Remove(argvLog); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	var calls []string
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if line != "" && !strings.HasPrefix(line, "list") {
			calls = append(calls, line)
		}
	}
	return calls
}

func stubbedVM(t *testing.T) (v *VM, cfg Config, argvLog, statusFile string) {
	t.Helper()
	cfg = testConfig(t)
	cfg.Limactl, argvLog, statusFile = stubLimactl(t)
	if err := os.MkdirAll(cfg.BinDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfg.BinDir, "allmyram"), []byte("v1"), 0o755); err != nil {
		t.Fatal(err)
	}
	return mustNew(t, cfg), cfg, argvLog, statusFile
}

// dataDiskFile is where the stub limactl of cfg records that the data disk
// exists.
func dataDiskFile(cfg Config) string {
	return filepath.Join(filepath.Dir(cfg.Limactl), "disk")
}

func setStatus(t *testing.T, statusFile, status string) {
	t.Helper()
	if err := os.WriteFile(statusFile, []byte(status+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

var (
	diskListCall   = "disk list --json allmyram-data"
	diskCreateCall = "disk create allmyram-data --size 100GiB --format raw"
	createCall     = "create --tty=false --name allmyram -"
	startCall      = "start --tty=false allmyram"
	verifyCall     = "shell allmyram systemctl is-active --quiet allmyram-binaries allmyram-warden allmyram-egress allmyram-proxy"
)

func TestStartRecreatesStaleOrBrokenVM(t *testing.T) {
	ctx := context.Background()
	v, cfg, argvLog, statusFile := stubbedVM(t)
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	defer slog.SetDefault(prev)

	if err := v.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if got, want := callsSince(t, argvLog), []string{diskListCall, diskCreateCall, createCall, startCall, verifyCall}; !slices.Equal(got, want) {
		t.Errorf("first Start ran %q, want %q", got, want)
	}
	if v.storedHash() == "" {
		t.Error("no template hash stored")
	}

	if err := v.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if got := callsSince(t, argvLog); len(got) != 0 {
		t.Errorf("Start of an up-to-date running VM ran %q", got)
	}

	// A new binary in BinDir makes the VM stale.
	oldHash := v.storedHash()
	if err := os.WriteFile(filepath.Join(cfg.BinDir, "allmyram"), []byte("v2"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := v.Start(ctx); err != nil {
		t.Fatal(err)
	}
	want := []string{"stop allmyram", "delete --force allmyram", diskListCall, createCall, startCall, verifyCall}
	if got := callsSince(t, argvLog); !slices.Equal(got, want) {
		t.Errorf("Start of a stale VM ran %q, want %q", got, want)
	}
	if v.storedHash() == oldHash {
		t.Error("stored hash did not change with BinDir")
	}

	// A broken VM is deleted and created again.
	setStatus(t, statusFile, "Broken")
	if err := v.Start(ctx); err != nil {
		t.Fatal(err)
	}
	want = []string{"delete --force allmyram", diskListCall, createCall, startCall, verifyCall}
	if got := callsSince(t, argvLog); !slices.Equal(got, want) {
		t.Errorf("Start of a broken VM ran %q, want %q", got, want)
	}
	if n := strings.Count(logs.String(), "recreating"); n != 2 {
		t.Errorf("logged the recreation %d times, want 2: %s", n, logs.String())
	}
}

func TestRebuildRecoversBrokenVM(t *testing.T) {
	ctx := context.Background()
	v, _, argvLog, statusFile := stubbedVM(t)
	setStatus(t, statusFile, "Broken")
	if err := v.Rebuild(ctx); err != nil {
		t.Fatal(err)
	}
	want := []string{"delete --force allmyram", diskListCall, diskCreateCall, createCall, startCall, verifyCall}
	if got := callsSince(t, argvLog); !slices.Equal(got, want) {
		t.Errorf("Rebuild of a broken VM ran %q, want %q", got, want)
	}
	if err := v.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if got := callsSince(t, argvLog); !slices.Equal(got, []string{"stop allmyram"}) {
		t.Errorf("Stop ran %q", got)
	}
}

func TestConcurrentLifecycleCallsDoNotInterleave(t *testing.T) {
	ctx := context.Background()
	v, _, argvLog, _ := stubbedVM(t)
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := v.Rebuild(ctx); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	// Serialized, each Rebuild is [stop], [delete], disk list, [disk create],
	// create, start, verify; an interleaving would break the pattern.
	calls := callsSince(t, argvLog)
	for i := 0; i < len(calls); {
		if calls[i] == "stop allmyram" {
			i++
		}
		if i < len(calls) && calls[i] == "delete --force allmyram" {
			i++
		}
		if i >= len(calls) || calls[i] != diskListCall {
			t.Fatalf("calls interleaved at %d: %q", i, calls)
		}
		i++
		if i < len(calls) && calls[i] == diskCreateCall {
			i++
		}
		if i+2 >= len(calls) || calls[i] != createCall || calls[i+1] != startCall || calls[i+2] != verifyCall {
			t.Fatalf("calls interleaved at %d: %q", i, calls)
		}
		i += 3
	}
}

// The data disk is made once, before the first create, and every later
// create reuses it: no rebuild deletes it.
func TestDataDiskOutlivesTheInstance(t *testing.T) {
	ctx := context.Background()
	v, cfg, argvLog, statusFile := stubbedVM(t)

	if err := v.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if got, want := callsSince(t, argvLog), []string{diskListCall, diskCreateCall, createCall, startCall, verifyCall}; !slices.Equal(got, want) {
		t.Errorf("Start of an absent VM ran %q, want %q", got, want)
	}

	var all []string
	// Rebuild.
	if err := v.Rebuild(ctx); err != nil {
		t.Fatal(err)
	}
	all = append(all, callsSince(t, argvLog)...)
	// An unclean stop, then Start recreates the instance.
	setStatus(t, statusFile, "Stopped")
	if err := v.Start(ctx); err != nil {
		t.Fatal(err)
	}
	all = append(all, callsSince(t, argvLog)...)
	// A stale VM.
	if err := os.WriteFile(filepath.Join(cfg.BinDir, "allmyram"), []byte("v2"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := v.Start(ctx); err != nil {
		t.Fatal(err)
	}
	all = append(all, callsSince(t, argvLog)...)
	// A broken VM.
	setStatus(t, statusFile, "Broken")
	if err := v.Start(ctx); err != nil {
		t.Fatal(err)
	}
	all = append(all, callsSince(t, argvLog)...)

	if n := strings.Count(strings.Join(all, "\n"), "delete --force allmyram"); n != 4 {
		t.Errorf("the instance was deleted %d times, want 4: %q", n, all)
	}
	for _, c := range all {
		if strings.HasPrefix(c, "disk ") && c != diskListCall {
			t.Errorf("a recreate ran %q; the data disk is only ever listed once it exists", c)
		}
	}
	if _, err := os.Stat(dataDiskFile(cfg)); err != nil {
		t.Errorf("the data disk is gone: %v", err)
	}
	// destroy, which the tests' clean-up uses too, leaves the disk.
	if err := v.destroy(ctx, Running); err != nil {
		t.Fatal(err)
	}
	if got := callsSince(t, argvLog); slices.ContainsFunc(got, func(c string) bool { return strings.HasPrefix(c, "disk ") }) {
		t.Errorf("destroy ran %q", got)
	}
}

// A data disk that is already there, from an instance deleted earlier, is
// attached as it is.
func TestStartReusesExistingDataDisk(t *testing.T) {
	ctx := context.Background()
	v, cfg, argvLog, _ := stubbedVM(t)
	if err := os.WriteFile(dataDiskFile(cfg), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := v.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if got, want := callsSince(t, argvLog), []string{diskListCall, createCall, startCall, verifyCall}; !slices.Equal(got, want) {
		t.Errorf("Start with the data disk present ran %q, want %q", got, want)
	}
}

// Config.DataDisk sizes a new data disk.
func TestDataDiskSize(t *testing.T) {
	ctx := context.Background()
	cfg := testConfig(t)
	var argvLog string
	cfg.Limactl, argvLog, _ = stubLimactl(t)
	if err := os.MkdirAll(cfg.BinDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg.DataDisk = "50GiB"
	if err := mustNew(t, cfg).Start(ctx); err != nil {
		t.Fatal(err)
	}
	want := "disk create allmyram-data --size 50GiB --format raw"
	if got := callsSince(t, argvLog); !slices.Contains(got, want) {
		t.Errorf("Start ran %q, want %q among them", got, want)
	}
}

// A data disk that can't be made fails the Start before the instance is
// created: a VM without it would keep job data on its root disk.
func TestStartFailsWithoutDataDisk(t *testing.T) {
	ctx := context.Background()
	v, _, argvLog, _ := stubbedVM(t)
	t.Setenv("STUB_DISK_CREATE_FAIL", "1")
	err := v.Start(ctx)
	if err == nil || !strings.Contains(err.Error(), "disk create allmyram-data") {
		t.Errorf("err = %v, want the failed disk create", err)
	}
	if got, want := callsSince(t, argvLog), []string{diskListCall, diskCreateCall}; !slices.Equal(got, want) {
		t.Errorf("Start ran %q, want %q", got, want)
	}
	if state, err := v.State(ctx); err != nil || state != Absent {
		t.Errorf("state = %q, %v; want absent", state, err)
	}
}

func TestBuildHashCoversBinDir(t *testing.T) {
	v, cfg, _, _ := stubbedVM(t)
	before, err := v.buildHash()
	if err != nil {
		t.Fatal(err)
	}
	again, err := v.buildHash()
	if err != nil {
		t.Fatal(err)
	}
	if before != again {
		t.Error("buildHash is not deterministic")
	}
	if err := os.WriteFile(filepath.Join(cfg.BinDir, "allmyram"), []byte("changed"), 0o755); err != nil {
		t.Fatal(err)
	}
	after, err := v.buildHash()
	if err != nil {
		t.Fatal(err)
	}
	if after == before {
		t.Error("changing a BinDir file kept the hash")
	}
	// Renaming a file, content unchanged, changes it too.
	if err := os.Rename(filepath.Join(cfg.BinDir, "allmyram"), filepath.Join(cfg.BinDir, "other")); err != nil {
		t.Fatal(err)
	}
	renamed, err := v.buildHash()
	if err != nil {
		t.Fatal(err)
	}
	if renamed == after {
		t.Error("renaming a BinDir file kept the hash")
	}
}

func TestStartFailsWhenImageServicesAreInactive(t *testing.T) {
	verifyAttempts, verifyInterval = 3, time.Millisecond
	t.Cleanup(func() { verifyAttempts, verifyInterval = 5, 2*time.Second })
	t.Setenv("STUB_SHELL_FAIL", "1")
	ctx := context.Background()
	v, _, argvLog, _ := stubbedVM(t)

	err := v.Start(ctx)
	if err == nil || !strings.Contains(err.Error(), "services are not active") {
		t.Errorf("err = %v, want a services-not-active error", err)
	}
	// The check retried, then the VM was stopped.
	want := []string{diskListCall, diskCreateCall, createCall, startCall, verifyCall, verifyCall, verifyCall, "stop allmyram"}
	if got := callsSince(t, argvLog); !slices.Equal(got, want) {
		t.Errorf("failed Start ran %q, want %q", got, want)
	}
	if state, err := v.State(ctx); err != nil || state != Stopped {
		t.Errorf("state after failed Start = %q, %v; want stopped", state, err)
	}
	// That stop was clean, so the next Start boots the same VM.
	if !cleanStopMarked(t, v) {
		t.Error("stopping the VM after a failed check left no clean-stop marker")
	}

	// The next Start boots the VM and checks it again.
	err = v.Start(ctx)
	if err == nil {
		t.Error("second Start succeeded")
	}
	want = []string{startCall, verifyCall, verifyCall, verifyCall, "stop allmyram"}
	if got := callsSince(t, argvLog); !slices.Equal(got, want) {
		t.Errorf("second Start ran %q, want %q", got, want)
	}

	// Once the services are healthy, Start succeeds and leaves it running.
	t.Setenv("STUB_SHELL_FAIL", "")
	if err := v.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if state, _ := v.State(ctx); state != Running {
		t.Errorf("state = %q, want running", state)
	}
}

func TestVerifyToleratesServicesStillActivating(t *testing.T) {
	verifyAttempts, verifyInterval = 5, time.Millisecond
	t.Cleanup(func() { verifyAttempts, verifyInterval = 5, 2*time.Second })
	ctx := context.Background()
	v, cfg, argvLog, _ := stubbedVM(t)
	// Fail the first two checks, then pass: the stub fails while the marker exists.
	marker := filepath.Join(filepath.Dir(cfg.Limactl), "fail-count")
	if err := os.WriteFile(marker, []byte("2"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("STUB_FAIL_COUNT_FILE", marker)
	if err := v.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(strings.Join(callsSince(t, argvLog), "\n"), verifyCall); n != 3 {
		t.Errorf("verify ran %d times, want 3", n)
	}
}

// cleanStopMarked reports whether the VM's clean-stop marker is present.
func cleanStopMarked(t *testing.T, v *VM) bool {
	t.Helper()
	_, err := os.Stat(v.cleanStopPath())
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return err == nil
}

func TestStartRebuildsVMAfterUncleanStop(t *testing.T) {
	ctx := context.Background()
	v, _, argvLog, statusFile := stubbedVM(t)
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	defer slog.SetDefault(prev)
	rebuild := []string{"delete --force allmyram", diskListCall, createCall, startCall, verifyCall}

	if err := v.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if cleanStopMarked(t, v) {
		t.Error("a freshly created and started VM has a clean-stop marker")
	}
	callsSince(t, argvLog)

	// A clean Stop leaves the marker, and the next Start boots the same VM
	// and removes it.
	if err := v.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if !cleanStopMarked(t, v) {
		t.Error("Stop left no clean-stop marker")
	}
	callsSince(t, argvLog)
	if err := v.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if got, want := callsSince(t, argvLog), []string{startCall, verifyCall}; !slices.Equal(got, want) {
		t.Errorf("Start after a clean stop ran %q, want %q", got, want)
	}
	if cleanStopMarked(t, v) {
		t.Error("the clean-stop marker survived a start")
	}

	// The VM stops without the runner stopping it: its process died, or the
	// Mac lost power, or someone ran limactl stop -f.
	setStatus(t, statusFile, "Stopped")
	if err := v.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if got := callsSince(t, argvLog); !slices.Equal(got, rebuild) {
		t.Errorf("Start after an unclean stop ran %q, want %q", got, rebuild)
	}
	if n := strings.Count(logs.String(), "the VM stopped without a clean shutdown; rebuilding it"); n != 1 {
		t.Errorf("logged the unclean-stop rebuild %d times, want 1: %s", n, logs.String())
	}

	// limactl stop succeeds, but the guest didn't power off in time and Lima
	// killed it.
	t.Setenv("STUB_STOP_UNCLEAN", "1")
	if err := v.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if cleanStopMarked(t, v) {
		t.Error("a stop in which the guest never powered off left a clean-stop marker")
	}
	if !strings.Contains(logs.String(), "the VM did not power off by itself") {
		t.Errorf("an unclean limactl stop was not logged: %s", logs.String())
	}
	t.Setenv("STUB_STOP_UNCLEAN", "")
	callsSince(t, argvLog)
	if err := v.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if got := callsSince(t, argvLog); !slices.Equal(got, rebuild) {
		t.Errorf("Start after a stop that killed the guest ran %q, want %q", got, rebuild)
	}
}

// A stop that worked is not failed by its marker: with Home unwritable the
// marker can't be written, Stop logs a warning and succeeds, and the VM,
// having no marker, is rebuilt at its next start.
func TestUnwritableCleanStopMarkerIsAWarning(t *testing.T) {
	ctx := context.Background()
	v, cfg, _, _ := stubbedVM(t)
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	defer slog.SetDefault(prev)
	if err := v.Start(ctx); err != nil {
		t.Fatal(err)
	}
	// The instance's directory, where the stub logs the guest's power-off,
	// stays writable.
	if err := os.MkdirAll(filepath.Join(cfg.Home, instanceName), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(cfg.Home, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(cfg.Home, 0o700) })
	if err := v.Stop(ctx); err != nil {
		t.Fatalf("Stop failed on its marker: %v", err)
	}
	if cleanStopMarked(t, v) {
		t.Error("a clean-stop marker exists in a Home that can't be written")
	}
	if !strings.Contains(logs.String(), "level=WARN") || !strings.Contains(logs.String(), "record a clean stop") {
		t.Errorf("the failed marker write was not logged as a warning: %s", logs.String())
	}
}

func TestFailedStopLeavesNoCleanStopMarker(t *testing.T) {
	ctx := context.Background()
	v, _, _, _ := stubbedVM(t)
	if err := v.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Setenv("STUB_STOP_FAIL", "1")
	if err := v.Stop(ctx); err == nil {
		t.Fatal("Stop succeeded though limactl stop failed")
	}
	if cleanStopMarked(t, v) {
		t.Error("a failed stop left a clean-stop marker")
	}
}

func TestFailedStartLeavesNoCleanStopMarker(t *testing.T) {
	ctx := context.Background()
	v, _, _, _ := stubbedVM(t)
	if err := v.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := v.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	t.Setenv("STUB_START_FAIL", "1")
	if err := v.Start(ctx); err == nil {
		t.Fatal("Start succeeded though limactl start failed")
	}
	if cleanStopMarked(t, v) {
		t.Error("the clean-stop marker survived a failed start")
	}
}
