// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

//go:build linux

package hostinstall

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

// fakeUDPBufferHost is a temp root with the two limits under proc/sys and an
// empty etc/sysctl.d.
func fakeUDPBufferHost(t *testing.T, rmem, wmem int64) (procDir, dropIn string) {
	t.Helper()
	root := t.TempDir()
	procDir = filepath.Join(root, "proc", "sys")
	if err := os.MkdirAll(filepath.Join(procDir, "net", "core"), 0o755); err != nil {
		t.Fatal(err)
	}
	setLimit(t, procDir, rmemMax, rmem)
	setLimit(t, procDir, wmemMax, wmem)
	return procDir, filepath.Join(root, "etc", "sysctl.d", "90-allmyram-udp-buffers.conf")
}

func setLimit(t *testing.T, procDir, key string, v int64) {
	t.Helper()
	if err := os.WriteFile(limitPath(procDir, key), []byte(strconv.FormatInt(v, 10)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// installUDPBuffers runs install's part for the limits: facts, plan, apply.
func installUDPBuffers(t *testing.T, procDir, dropIn string) string {
	t.Helper()
	f, err := readUDPBufferFacts(procDir, dropIn)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := applyUDPBuffers(planUDPBuffers(f), procDir, dropIn, false, &out); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

func TestApplyUDPBuffersRaisesOnlyTheLowLimit(t *testing.T) {
	const high = 16 << 20
	procDir, dropIn := fakeUDPBufferHost(t, 212992, high)

	out := installUDPBuffers(t, procDir, dropIn)
	if want := "raised net.core.rmem_max to 7340032 for tailcat's UDP buffers\n"; out != want {
		t.Errorf("output %q, want %q", out, want)
	}
	f, err := readUDPBufferFacts(procDir, dropIn)
	if err != nil {
		t.Fatal(err)
	}
	if f.Live[rmemMax] != udpBufferTarget || f.Live[wmemMax] != high {
		t.Errorf("live limits %v, want rmem raised and wmem left at %d", f.Live, high)
	}
	got, err := os.ReadFile(dropIn)
	if err != nil {
		t.Fatal(err)
	}
	if want := udpBufferDropInContent([]string{rmemMax}); !bytes.Equal(got, want) {
		t.Errorf("drop-in:\n%s\nwant:\n%s", got, want)
	}

	// A rerun, as after a reboot that applied the drop-in, keeps it and says
	// nothing.
	if out := installUDPBuffers(t, procDir, dropIn); out != "" {
		t.Errorf("rerun printed %q", out)
	}
	if !exists(dropIn) {
		t.Fatal("rerun removed the drop-in that holds the limit")
	}

	// The host now sets both limits higher itself: the drop-in goes.
	setLimit(t, procDir, rmemMax, high)
	if out := installUDPBuffers(t, procDir, dropIn); out != "" {
		t.Errorf("printed %q when nothing was raised", out)
	}
	if exists(dropIn) {
		t.Fatal("the drop-in stayed though both limits meet the target")
	}
}

func TestApplyUDPBuffersLeavesHighLimitsAlone(t *testing.T) {
	procDir, dropIn := fakeUDPBufferHost(t, udpBufferTarget, 8<<20)
	if out := installUDPBuffers(t, procDir, dropIn); out != "" {
		t.Errorf("printed %q", out)
	}
	if exists(dropIn) {
		t.Fatal("wrote a drop-in for limits that already meet the target")
	}
	f, err := readUDPBufferFacts(procDir, dropIn)
	if err != nil {
		t.Fatal(err)
	}
	if f.Live[rmemMax] != udpBufferTarget || f.Live[wmemMax] != 8<<20 {
		t.Errorf("live limits changed: %v", f.Live)
	}
}

// A limit raised past the target after the plan read it is not lowered.
func TestApplyUDPBuffersRechecksBeforeWriting(t *testing.T) {
	const high = 16 << 20
	procDir, dropIn := fakeUDPBufferHost(t, 212992, 212992)
	f, err := readUDPBufferFacts(procDir, dropIn)
	if err != nil {
		t.Fatal(err)
	}
	p := planUDPBuffers(f)
	setLimit(t, procDir, rmemMax, high)
	var out bytes.Buffer
	if err := applyUDPBuffers(p, procDir, dropIn, false, &out); err != nil {
		t.Fatal(err)
	}
	if want := "raised net.core.wmem_max to 7340032 for tailcat's UDP buffers\n"; out.String() != want {
		t.Errorf("output %q, want %q", out.String(), want)
	}
	if f, err = readUDPBufferFacts(procDir, dropIn); err != nil {
		t.Fatal(err)
	}
	if f.Live[rmemMax] != high {
		t.Errorf("rmem_max = %d, want %d left alone", f.Live[rmemMax], high)
	}
}

func TestApplyUDPBuffersRaisesBoth(t *testing.T) {
	procDir, dropIn := fakeUDPBufferHost(t, 212992, 212992)
	out := installUDPBuffers(t, procDir, dropIn)
	if want := "raised net.core.rmem_max and net.core.wmem_max to 7340032 for tailcat's UDP buffers\n"; out != want {
		t.Errorf("output %q, want %q", out, want)
	}
	got, err := os.ReadFile(dropIn)
	if err != nil {
		t.Fatal(err)
	}
	if want := udpBufferDropInContent([]string{rmemMax, wmemMax}); !bytes.Equal(got, want) {
		t.Errorf("drop-in:\n%s\nwant:\n%s", got, want)
	}
}
