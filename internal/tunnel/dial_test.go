// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package tunnel

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// These tests start real holder processes (this test binary, see TestMain)
// through Dial. A member's address is not a real tailcat address, so a holder
// never reaches a runner; only what happens before that is under test.

func dial(t *testing.T, cfg, name string) (io.ReadWriteCloser, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	c, err := Dial(ctx, cfg, name, nil)
	if err != nil {
		return nil, err
	}
	t.Cleanup(func() { c.Close() })
	return c, nil
}

// holderPid is the pid of the process holding cfg's tunnel lock, or 0.
func holderPid(t *testing.T, cfg string) int {
	t.Helper()
	s, err := Load(cfg)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := lockOwner(s.LockPath())
	if err != nil {
		t.Fatal(err)
	}
	return pid
}

// tunnelProcesses lists the live processes running the holder for cfg.
func tunnelProcesses(t *testing.T, cfg string) []int {
	t.Helper()
	real, _ := filepath.EvalSymlinks(cfg)
	out, _ := exec.Command("pgrep", "-f", "tunnel --config "+real).Output()
	var pids []int
	for _, f := range strings.Fields(string(out)) {
		if pid, err := strconv.Atoi(f); err == nil {
			pids = append(pids, pid)
		}
	}
	return pids
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

// killHolders stops whatever holder is left at the end of a test, so no test
// leaves a process behind.
func killHolders(t *testing.T, cfg string) {
	t.Cleanup(func() {
		for _, pid := range tunnelProcesses(t, cfg) {
			syscall.Kill(pid, syscall.SIGKILL)
		}
	})
}

func TestDialStartsAHolderWithItsFiles(t *testing.T) {
	home := shortHome(t)
	cfg := writeConfig(t, filepath.Join(home, "c"), "tc.json", map[string]string{"smaug": "tcpbogus"})
	killHolders(t, cfg)
	if _, err := dial(t, cfg, "smaug"); err != nil {
		t.Fatal(err)
	}
	s, _ := Load(cfg)
	for _, f := range []string{s.LockPath(), s.ConfigFile(), s.LogPath(), s.SocketPath(s.Members[0])} {
		info, err := os.Stat(f)
		if err != nil {
			t.Errorf("after Dial: %v", err)
			continue
		}
		if info.Mode().Perm()&0o077 != 0 {
			t.Errorf("%s has mode %v, want no access for others", f, info.Mode().Perm())
		}
	}
	got, err := os.ReadFile(s.ConfigFile())
	if err != nil || string(got) != s.ConfigPath {
		t.Errorf("config file holds %q, %v; want the config's real path %q", got, err, s.ConfigPath)
	}
}

func TestStartersRaceLeavesOneHolder(t *testing.T) {
	home := shortHome(t)
	cfg := writeConfig(t, filepath.Join(home, "c"), "tc.json", map[string]string{"smaug": "tcpbogus", "mini": "tcpbogus2"})
	killHolders(t, cfg)
	var wg sync.WaitGroup
	errs := make(chan error, 10)
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			name := []string{"smaug", "mini"}[i%2]
			if _, err := dial(t, cfg, name); err != nil {
				errs <- err
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	waitFor(t, "the losing starters to exit", func() bool { return len(tunnelProcesses(t, cfg)) == 1 })
	if pid := holderPid(t, cfg); pid == 0 || pid != tunnelProcesses(t, cfg)[0] {
		t.Errorf("the lock is held by %d, the process is %v", pid, tunnelProcesses(t, cfg))
	}
}

func TestKilledHolderLeavesStaleFilesThatRecover(t *testing.T) {
	home := shortHome(t)
	cfg := writeConfig(t, filepath.Join(home, "c"), "tc.json", map[string]string{"smaug": "tcpbogus"})
	killHolders(t, cfg)
	if _, err := dial(t, cfg, "smaug"); err != nil {
		t.Fatal(err)
	}
	old := holderPid(t, cfg)
	syscall.Kill(old, syscall.SIGKILL)
	waitFor(t, "the lock to drop", func() bool { return holderPid(t, cfg) == 0 })
	s, _ := Load(cfg)
	if _, err := os.Stat(s.SocketPath(s.Members[0])); err != nil {
		t.Fatalf("a killed holder should leave its socket behind, got %v", err)
	}
	if _, err := dial(t, cfg, "smaug"); err != nil {
		t.Fatalf("Dial after kill -9: %v", err)
	}
	if now := holderPid(t, cfg); now == 0 || now == old {
		t.Errorf("holder pid %d after recovery, was %d", now, old)
	}
}

func TestConfigChangeRestartsTheHolderNeverTwo(t *testing.T) {
	home := shortHome(t)
	dir := filepath.Join(home, "c")
	cfg := writeConfig(t, dir, "tc.json", map[string]string{"smaug": "tcpbogus"})
	killHolders(t, cfg)
	if _, err := dial(t, cfg, "smaug"); err != nil {
		t.Fatal(err)
	}
	first := holderPid(t, cfg)

	// A member is added.
	writeConfig(t, dir, "tc.json", map[string]string{"smaug": "tcpbogus", "mini": "tcpbogus2"})
	if _, err := dial(t, cfg, "mini"); err != nil {
		t.Fatalf("Dial of the added member: %v", err)
	}
	second := holderPid(t, cfg)
	if second == 0 || second == first {
		t.Errorf("holder pid %d after adding a member, was %d", second, first)
	}
	waitFor(t, "one holder process", func() bool { return len(tunnelProcesses(t, cfg)) == 1 })
	if err := syscall.Kill(first, 0); err == nil {
		t.Errorf("the old holder %d is still running", first)
	}

	// A member is re-addressed.
	writeConfig(t, dir, "tc.json", map[string]string{"smaug": "tcpother", "mini": "tcpbogus2"})
	if _, err := dial(t, cfg, "smaug"); err != nil {
		t.Fatalf("Dial of the re-addressed member: %v", err)
	}
	third := holderPid(t, cfg)
	if third == 0 || third == second {
		t.Errorf("holder pid %d after re-addressing, was %d", third, second)
	}
	waitFor(t, "one holder process", func() bool { return len(tunnelProcesses(t, cfg)) == 1 })
}

func TestSecondConfigWithTheSameKeyIsRefused(t *testing.T) {
	home := shortHome(t)
	one := writeConfig(t, filepath.Join(home, "one"), "tc.json", map[string]string{"smaug": "tcpbogus"})
	killHolders(t, one)
	if _, err := dial(t, one, "smaug"); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(home, "two"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(filepath.Join(home, "one", "tc.json"), filepath.Join(home, "two", "tc.json")); err != nil {
		t.Fatal(err)
	}
	two := writeConfig(t, filepath.Join(home, "two"), "tc.json", map[string]string{"smaug": "tcpbogus"})
	holder := holderPid(t, one)
	_, err := dial(t, two, "smaug")
	if err == nil || !strings.Contains(err.Error(), "one") || !strings.Contains(err.Error(), "same") {
		t.Fatalf("second config with the same key gave %v; want an error naming the first config", err)
	}
	if now := holderPid(t, one); now != holder {
		t.Errorf("the first config's holder was replaced (%d, was %d)", holder, now)
	}
}

func TestDialFailureReachesTheClientNamingTheLog(t *testing.T) {
	home := shortHome(t)
	cfg := writeConfig(t, filepath.Join(home, "c"), "tc.json", map[string]string{"smaug": "tcpbogus"})
	killHolders(t, cfg)
	c, err := dial(t, cfg, "smaug")
	if err != nil {
		t.Fatal(err)
	}
	// An SSH client writes its version line first.
	fmt.Fprintf(c, "SSH-2.0-test\r\n")
	_, err = io.ReadAll(c)
	s, _ := Load(cfg)
	if err == nil || !strings.Contains(err.Error(), s.LogPath()) {
		t.Fatalf("read after a failed upstream dial gave %v; want an error naming %s", err, s.LogPath())
	}
	// The SSH client retries what is an EOF and refuses the rest.
	if !errors.Is(err, io.EOF) {
		t.Errorf("the error %v does not wrap io.EOF, so the SSH client would take it for a refusal", err)
	}
	log, _ := os.ReadFile(s.LogPath())
	if !strings.Contains(string(log), "dial") {
		t.Errorf("the log does not say what failed:\n%s", log)
	}
}

func TestNoNameOrAddressInPathsArgsOrLog(t *testing.T) {
	home := shortHome(t)
	cfg := writeConfig(t, filepath.Join(home, "c"), "tc.json", map[string]string{"membername": "tcpSECRETADDRESSVALUE"})
	killHolders(t, cfg)
	c, err := dial(t, cfg, "membername")
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprintf(c, "SSH-2.0-test\r\n")
	io.ReadAll(c) // the failed dial is logged
	s, _ := Load(cfg)
	pid := holderPid(t, cfg)
	args, _ := exec.Command("ps", "-o", "args=", "-p", strconv.Itoa(pid)).Output()
	var all []string
	all = append(all, string(args))
	filepath.Walk(s.Dir, func(p string, _ os.FileInfo, _ error) error { all = append(all, p); return nil })
	log, _ := os.ReadFile(s.LogPath())
	all = append(all, string(log))
	for _, text := range all {
		for _, secret := range []string{"membername", "SECRETADDRESSVALUE"} {
			if strings.Contains(text, secret) {
				t.Errorf("%q appears in %q", secret, text)
			}
		}
	}
}

func TestDirectoryOthersMayEnterIsRefused(t *testing.T) {
	home := shortHome(t)
	cfg := writeConfig(t, filepath.Join(home, "c"), "tc.json", map[string]string{"smaug": "tcpbogus"})
	killHolders(t, cfg)
	s, _ := Load(cfg)
	if err := s.EnsureDir(); err != nil {
		t.Fatal(err)
	}
	os.Chmod(s.Dir, 0o755)
	if _, err := dial(t, cfg, "smaug"); err == nil || !strings.Contains(err.Error(), "0700") {
		t.Errorf("Dial in a 0755 directory gave %v", err)
	}
	if len(tunnelProcesses(t, cfg)) != 0 {
		t.Error("a holder started in a directory others may enter")
	}
}

func TestRemovedMemberIsAnError(t *testing.T) {
	home := shortHome(t)
	cfg := writeConfig(t, filepath.Join(home, "c"), "tc.json", map[string]string{"smaug": "tcpbogus"})
	if _, err := dial(t, cfg, "gone"); err == nil || !strings.Contains(err.Error(), "gone") {
		t.Errorf("Dial of a member the config lacks gave %v", err)
	}
}

func TestHolderLeavesNothingButItsLogAndLockWhenIdle(t *testing.T) {
	t.Setenv("TUNNEL_TEST_MIN_LIFE", "200ms")
	home := shortHome(t)
	cfg := writeConfig(t, filepath.Join(home, "c"), "tc.json", map[string]string{"smaug": "tcpbogus"})
	killHolders(t, cfg)
	c, err := dial(t, cfg, "smaug")
	if err != nil {
		t.Fatal(err)
	}
	c.Close()
	s, _ := Load(cfg)
	waitFor(t, "the idle holder to exit", func() bool { return len(tunnelProcesses(t, cfg)) == 0 })
	entries, _ := os.ReadDir(s.Dir)
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if got := strings.Join(names, " "); got != "lock log" {
		t.Errorf("an exited holder left %q, want only the lock file and the log", got)
	}
}

func TestDialNeverFailsAsTheHolderWindsDown(t *testing.T) {
	t.Setenv("TUNNEL_TEST_MIN_LIFE", "50ms")
	home := shortHome(t)
	cfg := writeConfig(t, filepath.Join(home, "c"), "tc.json", map[string]string{"smaug": "tcpbogus"})
	killHolders(t, cfg)
	for i := 0; i < 25; i++ {
		c, err := dial(t, cfg, "smaug")
		if err != nil {
			t.Fatalf("Dial %d: %v", i, err)
		}
		c.Close()
		time.Sleep(time.Duration(i*7) * time.Millisecond) // lands at every point of the exit
	}
}

func TestWedgedHolderFailsTheStarterNamingPidAndLog(t *testing.T) {
	t.Setenv("TUNNEL_TEST_START_DEADLINE", "2s")
	home := shortHome(t)
	dir := filepath.Join(home, "c")
	cfg := writeConfig(t, dir, "tc.json", map[string]string{"smaug": "tcpbogus"})
	killHolders(t, cfg)
	s, _ := Load(cfg)
	if err := s.EnsureDir(); err != nil {
		t.Fatal(err)
	}
	// A holder of an older config that ignores SIGTERM: its lock and config
	// file are there, the socket the client wants is not.
	cmd := exec.Command(os.Args[0], "wedge", s.LockPath())
	out, _ := cmd.StdoutPipe()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	buf := make([]byte, 6)
	io.ReadFull(out, buf)
	os.WriteFile(s.ConfigFile(), []byte(s.ConfigPath), 0o600)
	_, err := dial(t, cfg, "smaug")
	if err == nil || !strings.Contains(err.Error(), strconv.Itoa(cmd.Process.Pid)) || !strings.Contains(err.Error(), s.LogPath()) {
		t.Errorf("a wedged holder gave %v; want an error naming pid %d and %s", err, cmd.Process.Pid, s.LogPath())
	}
}

func TestHolderExitsWhenItsDirectoryIsRemoved(t *testing.T) {
	t.Setenv("TUNNEL_TEST_MIN_LIFE", "10m") // idle exit cannot be what ends it
	home := shortHome(t)
	cfg := writeConfig(t, filepath.Join(home, "c"), "tc.json", map[string]string{"smaug": "tcpbogus"})
	killHolders(t, cfg)
	c, err := dial(t, cfg, "smaug")
	if err != nil {
		t.Fatal(err)
	}
	c.Close()
	s, _ := Load(cfg)
	if err := os.Remove(s.ConfigFile()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the holder to notice its config file is gone", func() bool { return len(tunnelProcesses(t, cfg)) == 0 })
}

// A holder nobody ever connects to still leaves by itself.
func TestHolderNobodyConnectsToExitsAfterMinLife(t *testing.T) {
	t.Setenv("TUNNEL_TEST_MIN_LIFE", "300ms")
	home := shortHome(t)
	cfg := writeConfig(t, filepath.Join(home, "c"), "tc.json", map[string]string{"smaug": "tcpbogus"})
	killHolders(t, cfg)
	s, _ := Load(cfg)
	cmd := exec.Command(os.Args[0], "tunnel", "--config", s.ConfigPath, "--want", s.Members[0].ID)
	r, w, err := os.Pipe() // the starter's end, which the test never reads from
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	cmd.ExtraFiles = []*os.File{w}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	w.Close()
	t.Cleanup(func() { cmd.Process.Kill() })
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("a holder nobody connected to was still running after 10 s")
	}
	if log, _ := os.ReadFile(s.LogPath()); !strings.Contains(string(log), "tunnel ready") || !strings.Contains(string(log), "nothing left to hold") {
		t.Errorf("the holder did not become ready and then leave by itself:\n%s", log)
	}
}

func TestDialRefusesToStartATunnelFromAnotherTestBinary(t *testing.T) {
	startsFromTests = false
	defer func() { startsFromTests = true }()
	home := shortHome(t)
	cfg := writeConfig(t, filepath.Join(home, "c"), "tc.json", map[string]string{"smaug": "tcpbogus"})
	if _, err := dial(t, cfg, "smaug"); err == nil || !strings.Contains(err.Error(), "test binary") {
		t.Errorf("Dial from a test binary gave %v; want a refusal", err)
	}
	if len(tunnelProcesses(t, cfg)) != 0 {
		t.Error("a tunnel was started")
	}
}

func TestCancelledDialStartsNothing(t *testing.T) {
	home := shortHome(t)
	cfg := writeConfig(t, filepath.Join(home, "c"), "tc.json", map[string]string{"smaug": "tcpbogus"})
	killHolders(t, cfg)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Dial(ctx, cfg, "smaug", nil); !errors.Is(err, context.Canceled) {
		t.Errorf("Dial with a cancelled context gave %v", err)
	}
	if n := len(tunnelProcesses(t, cfg)); n != 0 {
		t.Errorf("%d tunnel process(es) after a cancelled Dial", n)
	}
}

func TestDialRefusesWhenTailcatWouldLogTheAddress(t *testing.T) {
	t.Setenv("TS_DEBUG_ADDR", "1")
	home := shortHome(t)
	cfg := writeConfig(t, filepath.Join(home, "c"), "tc.json", map[string]string{"smaug": "tcpbogus"})
	killHolders(t, cfg)
	if _, err := dial(t, cfg, "smaug"); err == nil || !strings.Contains(err.Error(), "TS_DEBUG_ADDR") {
		t.Errorf("Dial with TS_DEBUG_ADDR set gave %v", err)
	}
}

// A holder whose lock file was removed and recreated, as when the directory
// was cleared, must not stay beside the holder that replaces it, even though
// the new holder's config file is there.
func TestHolderLeavesWhenItsLockFileIsReplaced(t *testing.T) {
	t.Setenv("TUNNEL_TEST_MIN_LIFE", "10m")
	home := shortHome(t)
	cfg := writeConfig(t, filepath.Join(home, "c"), "tc.json", map[string]string{"smaug": "tcpbogus"})
	killHolders(t, cfg)
	c, err := dial(t, cfg, "smaug")
	if err != nil {
		t.Fatal(err)
	}
	c.Close()
	s, _ := Load(cfg)
	old := holderPid(t, cfg)
	if err := os.Remove(s.LockPath()); err != nil {
		t.Fatal(err)
	}
	// Someone else's lock file, in the same place, with a config file beside it.
	if err := os.WriteFile(s.LockPath(), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the old holder to leave", func() bool { return syscall.Kill(old, 0) != nil })
}
