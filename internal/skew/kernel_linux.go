// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package skew

import "golang.org/x/sys/unix"

// KernelSynced reads, without changing anything (Modes 0), whether the
// kernel keeps the clock in sync: its state is not TIME_ERROR and STA_UNSYNC
// is clear, as chrony or systemd-timesyncd leave it.
var KernelSynced func() (bool, error) = kernelSynced

func kernelSynced() (bool, error) {
	var tx unix.Timex
	state, err := unix.Adjtimex(&tx)
	if err != nil {
		return false, err
	}
	return timexSynced(state, tx.Status), nil
}

// timexSynced reads adjtimex's answer: the clock state it returned and the
// status word it filled in.
func timexSynced(state int, status int32) bool {
	return state != unix.TIME_ERROR && status&unix.STA_UNSYNC == 0
}
