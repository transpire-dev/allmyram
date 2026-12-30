// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package limavm

import (
	"context"
	"errors"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

var testPod = netip.MustParseAddrPort("10.78.0.2:8000")

// stubSSH puts a script in ssh's place that runs probe when it is asked to
// run nc and stream when it is asked for -W. It returns a VM and the file that
// logs the script's arguments.
func stubSSH(t *testing.T, probe, stream string) (v *VM, argvLog string) {
	t.Helper()
	dir := t.TempDir()
	argvLog = filepath.Join(dir, "argv")
	script := `#!/bin/sh
echo "$*" >> "` + argvLog + `"
case "$*" in
*" nc -z "*) ` + probe + ` ;;
*) ` + stream + ` ;;
esac
`
	stub := filepath.Join(dir, "ssh")
	if err := os.WriteFile(stub, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	real := sshPath
	sshPath = stub
	t.Cleanup(func() { sshPath = real })
	return mustNew(t, testConfig(t)), argvLog
}

func sshCalls(t *testing.T, argvLog string) []string {
	t.Helper()
	b, err := os.ReadFile(argvLog)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(b)), "\n")
}

// The pod reads the request to its end, and its whole reply still arrives.
func TestDialPodCarriesAnExchange(t *testing.T) {
	v, argvLog := stubSSH(t, "exit 0", `req=$(cat); printf 'you said %s' "$req"`)
	pod, err := v.DialPod(t.Context(), testPod)
	if err != nil {
		t.Fatal(err)
	}
	defer pod.Close()
	if _, err := io.WriteString(pod, "hello"); err != nil {
		t.Fatal(err)
	}
	if err := pod.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	if got, err := io.ReadAll(pod); err != nil || string(got) != "you said hello" {
		t.Errorf("read %q, %v", got, err)
	}
	opts := "-F " + filepath.Join(v.cfg.Home, "allmyram", "ssh.config") + " -o BatchMode=yes "
	assertEvents(t, sshCalls(t, argvLog),
		opts+"lima-allmyram nc -z -w 2 10.78.0.2 8000",
		opts+"-W 10.78.0.2:8000 lima-allmyram")
}

func TestDialPodProbeFailures(t *testing.T) {
	for name, tc := range map[string]struct {
		probe   string
		refused bool
		says    string
	}{
		"nothing listens":  {"exit 1", true, "10.78.0.2:8000"},
		"nc is missing":    {"echo 'nc: not found' >&2; exit 127", false, "exit status 127"},
		"ssh itself fails": {"echo 'no route to the VM' >&2; exit 255", false, "no route to the VM"},
	} {
		t.Run(name, func(t *testing.T) {
			v, argvLog := stubSSH(t, tc.probe, "exit 0")
			_, err := v.DialPod(t.Context(), testPod)
			if err == nil || errors.Is(err, syscall.ECONNREFUSED) != tc.refused || !strings.Contains(err.Error(), tc.says) {
				t.Errorf("DialPod: %v; want connection refused: %v, naming %q", err, tc.refused, tc.says)
			}
			if calls := sshCalls(t, argvLog); len(calls) != 1 {
				t.Errorf("ssh ran %q, want the probe alone", calls)
			}
		})
	}
}

// A port that closes after the probe, or a connection to the VM that breaks,
// must not read as the pod's own end of stream.
func TestDialPodStreamFailureIsNotAnEnd(t *testing.T) {
	v, _ := stubSSH(t, "exit 0", "printf half; echo 'refused by peer' >&2; exit 255")
	pod, err := v.DialPod(t.Context(), testPod)
	if err != nil {
		t.Fatal(err)
	}
	defer pod.Close()
	got, err := io.ReadAll(pod)
	if string(got) != "half" || err == nil || !strings.Contains(err.Error(), "refused by peer") {
		t.Errorf("read %q, %v; want half and what ssh said", got, err)
	}
}

func TestDialPodEndsItsProcess(t *testing.T) {
	for name, end := range map[string]func(cancel context.CancelFunc, pod podConn){
		"close": func(_ context.CancelFunc, pod podConn) { pod.Close() },
		"cancel": func(cancel context.CancelFunc, pod podConn) {
			cancel()
			if _, err := io.ReadAll(pod); err == nil {
				t.Error("a cancelled stream ended cleanly")
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			v, _ := stubSSH(t, "exit 0", "echo $$; exec sleep 60")
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			pod, err := v.DialPod(ctx, testPod)
			if err != nil {
				t.Fatal(err)
			}
			defer pod.Close()
			buf := make([]byte, 32)
			n, err := pod.Read(buf)
			if err != nil {
				t.Fatal(err)
			}
			pid, err := strconv.Atoi(strings.TrimSpace(string(buf[:n])))
			if err != nil {
				t.Fatal(err)
			}
			start := time.Now()
			end(cancel, pod)
			// A process that is dead but not reaped still takes a signal.
			if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
				t.Errorf("ssh (pid %d) is still there: %v", pid, err)
			}
			if d := time.Since(start); d > 10*time.Second {
				t.Errorf("ending the stream took %v", d)
			}
		})
	}
}

// The connection ssh shares keeps copies of a probe's output pipes, so they
// stay open after the ssh that was asked is killed.
func TestDialPodProbeEndsThoughItsPipesStayOpen(t *testing.T) {
	v, _ := stubSSH(t, "sleep 10 & exec sleep 10", "exit 0")
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	start := time.Now()
	_, err := v.DialPod(ctx, testPod)
	if err == nil || errors.Is(err, syscall.ECONNREFUSED) {
		t.Errorf("DialPod = %v, want a failure that is not connection refused", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("DialPod took %v after its probe was killed", d)
	}
}
