// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package skew

import (
	"errors"
	"testing"

	"golang.org/x/sys/unix"
)

// The read changes nothing and needs no privilege, so it works in any test.
func TestKernelSyncedReads(t *testing.T) {
	// A gVisor sandbox refuses adjtimex with EPERM even for a read. The probe
	// makes the same call and skips only on that refusal, so any other error
	// from KernelSynced still fails the test.
	if _, err := unix.Adjtimex(&unix.Timex{}); errors.Is(err, unix.EPERM) {
		t.Skipf("adjtimex is refused with EPERM, as in a gVisor sandbox: %v", err)
	}
	if _, err := KernelSynced(); err != nil {
		t.Fatalf("KernelSynced: %v", err)
	}
}

func TestTimexSynced(t *testing.T) {
	for _, tc := range []struct {
		name   string
		state  int
		status int32
		want   bool
	}{
		{"in sync", unix.TIME_OK, 0, true},
		{"in sync, other status bits", unix.TIME_OK, unix.STA_PLL | unix.STA_NANO, true},
		{"leap second pending", unix.TIME_INS, 0, true},
		{"unsync flag", unix.TIME_OK, unix.STA_UNSYNC, false},
		{"unsync among others", unix.TIME_OK, unix.STA_PLL | unix.STA_UNSYNC, false},
		{"error state", unix.TIME_ERROR, 0, false},
	} {
		if got := timexSynced(tc.state, tc.status); got != tc.want {
			t.Errorf("%s: timexSynced(%d, %#x) = %v, want %v", tc.name, tc.state, tc.status, got, tc.want)
		}
	}
}
