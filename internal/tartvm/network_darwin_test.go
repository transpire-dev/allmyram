// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package tartvm

import (
	"errors"
	"os/exec"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestOfflineNetwork(t *testing.T) {
	t.Parallel()
	nic, err := newOfflineNetwork()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { nic.close() })

	// Exercise the same descriptor inheritance used by tart run.
	cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", "printf frame >&3")
	if err := nic.attach(cmd); err != nil {
		t.Fatal(err)
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if err := nic.attach(cmd); err == nil {
		t.Fatal("accepted an occupied fd 3")
	}

	// More data than a socket buffer can hold must drain without a reply.
	frame := make([]byte, 1500)
	end := time.Now().Add(5 * time.Second)
	for sent := 0; sent < 1024; {
		_, err = nic.guest.Write(frame)
		if errors.Is(err, unix.ENOBUFS) && time.Now().Before(end) {
			time.Sleep(time.Millisecond)
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		sent++
	}
	_, _, err = unix.Recvfrom(int(nic.guest.Fd()), frame, unix.MSG_DONTWAIT)
	if !errors.Is(err, unix.EAGAIN) {
		t.Fatalf("unexpected reply: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for nic.frames.Load() != 1025 {
		if time.Now().After(deadline) {
			t.Fatalf("discarded %d frames, want 1025", nic.frames.Load())
		}
		time.Sleep(time.Millisecond)
	}
}
