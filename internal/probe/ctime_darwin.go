// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package probe

import (
	"syscall"
	"time"
)

// changeTime is when the inode last changed, which a user cannot set.
func changeTime(st *syscall.Stat_t) time.Time {
	return time.Unix(int64(st.Ctimespec.Sec), int64(st.Ctimespec.Nsec))
}
