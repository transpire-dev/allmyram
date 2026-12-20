// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package tunnel

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestMain lets the test binary be the holder: Dial starts os.Executable()
// with "tunnel ...", as the real one starts allmyram, so holders in these
// tests are real processes. It also shortens the holder's timings, for the
// holder processes and this one alike, from TUNNEL_TEST_* variables that only
// this file reads.
func TestMain(m *testing.M) {
	for env, dst := range map[string]*time.Duration{
		"TUNNEL_TEST_CLIENT_IDLE":    &clientIdle,
		"TUNNEL_TEST_MIN_LIFE":       &minLife,
		"TUNNEL_TEST_START_DEADLINE": &startDeadline,
		"TUNNEL_TEST_DIAL_TIMEOUT":   &dialTimeout,
		"TUNNEL_TEST_DEAD_SILENCE":   &deadSilence,
	} {
		if v := os.Getenv(env); v != "" {
			d, err := time.ParseDuration(v)
			if err != nil {
				fmt.Fprintln(os.Stderr, env, err)
				os.Exit(2)
			}
			*dst = d
		}
	}
	startsFromTests = true
	if len(os.Args) > 1 {
		if mode, ok := childModes[os.Args[1]]; ok {
			os.Exit(mode(os.Args[2:]))
		}
		switch os.Args[1] {
		case "tunnel":
			os.Exit(Main(os.Args[2:], os.Stderr))
		case "wedge": // holds the lock and ignores SIGTERM
			signal.Ignore(syscall.SIGTERM)
			l, err := openLock(os.Args[2])
			if err == nil {
				_, err = l.tryLock()
			}
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
			fmt.Println("wedged")
			time.Sleep(time.Hour)
		case "hold-lock":
			l, err := openLock(os.Args[2])
			if err == nil {
				var ok bool
				if ok, err = l.tryLock(); err == nil && !ok {
					err = fmt.Errorf("lock is held")
				}
			}
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
			fmt.Println("held")
			time.Sleep(time.Hour)
		}
	}
	code := m.Run()
	// No test may leave a holder running: each test stops its own, and an
	// idle one exits by itself. Anything still here is a leak.
	if n := leftoverHolders(); n > 0 {
		fmt.Fprintf(os.Stderr, "FAIL: %d tunnel process(es) left behind by the tests\n", n)
		exec.Command("pkill", "-f", leakPattern).Run()
		code = 1
	}
	os.Exit(code)
}

// leakPattern matches the holders of tests in this package: shortHome puts
// their configs under /tmp/tun<this pid>-, so a second test run is not counted.
var leakPattern = fmt.Sprintf("tunnel --config /tmp/tun%d-", os.Getpid())

// leftoverHolders counts holder processes, from any test run, still alive.
// A holder that is exiting on its own gets a moment to finish.
func leftoverHolders() int {
	for i := 0; ; i++ {
		out, _ := exec.Command("pgrep", "-f", leakPattern).Output()
		n := len(strings.Fields(string(out)))
		if n == 0 || i >= 20 {
			return n
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// childModes are the other things a test binary can be re-executed as, by
// name, registered by the files that need them.
var childModes = map[string]func(args []string) int{}

// holdLock starts a process that holds the lock on path, and returns it.
func holdLock(t *testing.T, path string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(os.Args[0], "hold-lock", path)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	if line, err := bufio.NewReader(out).ReadString('\n'); err != nil || line != "held\n" {
		t.Fatalf("lock holder said %q, %v", line, err)
	}
	return cmd
}
