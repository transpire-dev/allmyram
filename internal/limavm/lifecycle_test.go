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
// keeps the VM's status in a file. It returns the stub's path, the argument
// log and the status file.
func stubLimactl(t *testing.T) (limactl, argvLog, statusFile string) {
	t.Helper()
	dir := t.TempDir()
	argvLog = filepath.Join(dir, "argv")
	statusFile = filepath.Join(dir, "status")
	script := `#!/bin/sh
echo "$*" >> "` + argvLog + `"
case "$1" in
list) [ -f "` + statusFile + `" ] && printf '{"name":"allmyram","status":"%s"}\n' "$(cat "` + statusFile + `")" ; exit 0 ;;
create) cat > /dev/null; echo Stopped > "` + statusFile + `" ;;
start) echo Running > "` + statusFile + `" ;;
stop) echo Stopped > "` + statusFile + `" ;;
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
	if err := os.WriteFile(filepath.Join(cfg.BinDir, "install.sh"), []byte("v1"), 0o755); err != nil {
		t.Fatal(err)
	}
	return mustNew(t, cfg), cfg, argvLog, statusFile
}

func setStatus(t *testing.T, statusFile, status string) {
	t.Helper()
	if err := os.WriteFile(statusFile, []byte(status+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

var (
	createCall = "create --tty=false --name allmyram -"
	startCall  = "start --tty=false allmyram"
	verifyCall = "shell allmyram systemctl is-active --quiet allmyram-warden allmyram-egress allmyram-proxy"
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
	if got, want := callsSince(t, argvLog), []string{createCall, startCall, verifyCall}; !slices.Equal(got, want) {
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
	if err := os.WriteFile(filepath.Join(cfg.BinDir, "install.sh"), []byte("v2"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := v.Start(ctx); err != nil {
		t.Fatal(err)
	}
	want := []string{"stop allmyram", "delete --force allmyram", createCall, startCall, verifyCall}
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
	want = []string{"delete --force allmyram", createCall, startCall, verifyCall}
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
	want := []string{"delete --force allmyram", createCall, startCall, verifyCall}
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
	// Serialized, each Rebuild is [stop], [delete], create, start; an interleaving would break the pattern.
	calls := callsSince(t, argvLog)
	for i := 0; i < len(calls); {
		if calls[i] == "stop allmyram" {
			i++
		}
		if i < len(calls) && calls[i] == "delete --force allmyram" {
			i++
		}
		if i+2 >= len(calls) || calls[i] != createCall || calls[i+1] != startCall || calls[i+2] != verifyCall {
			t.Fatalf("calls interleaved at %d: %q", i, calls)
		}
		i += 3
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
	if err := os.WriteFile(filepath.Join(cfg.BinDir, "install.sh"), []byte("changed"), 0o755); err != nil {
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
	if err := os.Rename(filepath.Join(cfg.BinDir, "install.sh"), filepath.Join(cfg.BinDir, "other.sh")); err != nil {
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

func TestStartFailsWhenProvisioningLeftServicesInactive(t *testing.T) {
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
	want := []string{createCall, startCall, verifyCall, verifyCall, verifyCall, "stop allmyram"}
	if got := callsSince(t, argvLog); !slices.Equal(got, want) {
		t.Errorf("failed Start ran %q, want %q", got, want)
	}
	if state, err := v.State(ctx); err != nil || state != Stopped {
		t.Errorf("state after failed Start = %q, %v; want stopped", state, err)
	}

	// The next Start boots and checks again, rather than trusting the VM.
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
