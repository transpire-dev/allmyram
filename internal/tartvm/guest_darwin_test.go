// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package tartvm

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"allmyram.org/internal/crilog"
)

func TestGuestWorkspace(t *testing.T) {
	src := t.TempDir()
	if err := os.Mkdir(filepath.Join(src, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, ".git", "HEAD"), []byte("head"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../outside", filepath.Join(src, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "run"), []byte("#!/bin/bash\ncat .git/HEAD; printf '%s' \"$1\"; printf 'oops' >&2; exit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}

	dest := filepath.Join(t.TempDir(), "guest")
	unpack := exec.CommandContext(t.Context(), "/bin/bash", "-ec", unpackScript, "unpack", dest)
	if err := transfer(unpack, src); err != nil {
		t.Fatal(err)
	}
	if link, err := os.Readlink(filepath.Join(dest, "work", "link")); err != nil || link != "../outside" {
		t.Fatalf("link %q: %v", link, err)
	}
	arg := "a * $(echo expanded)\n' --"
	cmd := exec.CommandContext(t.Context(), "/bin/bash", "-ec", runScript, "run", dest, "./run", arg)
	logPath := filepath.Join(t.TempDir(), "run.log")
	if err := runLogged(cmd, logPath); err != nil {
		t.Fatal(err)
	}
	status := exec.CommandContext(t.Context(), "/bin/cat", filepath.Join(dest, "status"))
	if code, err := readStatus(status); err != nil || code != 1 {
		t.Fatalf("guest exit: %d %v", code, err)
	}
	assertLog(t, logPath, "head"+arg, "oops")
}

func assertLog(t *testing.T, path, stdout, stderr string) {
	t.Helper()
	got := map[string]string{}
	err := crilog.ReadFrames(t.Context(), path, nil, func() bool { return false }, func(f crilog.Frame) error {
		got[f.Stream] += string(f.Data)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if got["stdout"] != stdout || got["stderr"] != stderr {
		t.Fatalf("wrong streams: stdout %d bytes, stderr %d bytes", len(got["stdout"]), len(got["stderr"]))
	}
}

func TestGuestLogs(t *testing.T) {
	path := filepath.Join(t.TempDir(), "job")
	data := strings.Repeat("x", 200000) + "\r\n\n\x00tail"
	cmd := exec.CommandContext(t.Context(), "/bin/cat")
	cmd.Stdin = strings.NewReader(data)
	if err := runLogged(cmd, path); err != nil {
		t.Fatal(err)
	}
	assertLog(t, path, data, "")
	if err := runLogged(exec.CommandContext(t.Context(), "/usr/bin/false"), path); err == nil {
		t.Fatal("transport failure treated as a job exit")
	}
}

func TestGuestStatus(t *testing.T) {
	for _, text := range []string{"", "1junk", "-1", "256", strings.Repeat("0", 1<<16)} {
		cmd := exec.CommandContext(t.Context(), "/bin/cat")
		cmd.Stdin = bytes.NewBufferString(text)
		if _, err := readStatus(cmd); err == nil {
			t.Fatal("accepted malformed guest status")
		}
	}
	cmd := exec.CommandContext(t.Context(), "/bin/bash", "-c", "printf 0; exit 1")
	if _, err := readStatus(cmd); err == nil {
		t.Fatal("accepted status after transport failed")
	}
}

func TestIncompleteWorkspace(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := transfer(exec.CommandContext(ctx, "/bin/cat"), t.TempDir()); err == nil {
		t.Fatal("cancelled transfer succeeded")
	}
	if err := transfer(exec.CommandContext(t.Context(), "/bin/cat"), filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Fatal("missing directory succeeded")
	}
}

func TestGuestStopsReadingWorkspace(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "large"), make([]byte, 4<<20), 0600); err != nil {
		t.Fatal(err)
	}
	// Even a zero exit is a failure if the guest closes stdin before EOF.
	if err := transfer(exec.CommandContext(t.Context(), "/usr/bin/true"), dir); err == nil {
		t.Fatal("accepted incomplete workspace transfer")
	}
}
