// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package client

import (
	"fmt"
	"strings"
	"time"

	"allmyram.org/internal/runner"
)

// reportUsage prints what the run used, and, when the job held or wrote a
// lot that was lost when it ended, a line saying where and what to do. A
// run with no figures (an older runner, or a run nothing was measured for)
// prints nothing.
func (f *follower) reportUsage(u *runner.RunUsage) {
	if u == nil {
		return
	}
	cpu := time.Duration(u.CPUSeconds * float64(time.Second)).Round(100 * time.Millisecond)
	line := fmt.Sprintf("allmyram: run %s used %s of memory at its peak and %v of CPU time", f.runID, formatBytes(u.MemoryPeakBytes), cpu)
	d := u.Discarded
	if d == nil {
		fmt.Fprintln(f.stderr, line)
		return
	}
	fmt.Fprintf(f.stderr, "%s; /tmp held at most %s, and at most %s sat on disk outside /workspace and pads\n",
		line, formatBytes(d.TmpPeakBytes), formatBytes(d.OverlayPeakBytes))
	if d.TmpPeakBytes > runner.NotableDiscardBytes {
		fmt.Fprintf(f.stderr, "allmyram: run %s held %s in /tmp (memory, counts against --memory)%s; a cache there belongs in a pad (see --pad)\n",
			f.runID, formatBytes(d.TmpPeakBytes), largestIn(d, true))
	}
	if d.OverlayPeakBytes > runner.NotableDiscardBytes {
		fmt.Fprintf(f.stderr, "allmyram: run %s wrote %s to disk outside /workspace and pads, lost when it ends%s; a cache there belongs in a pad (see --pad)\n",
			f.runID, formatBytes(d.OverlayPeakBytes), largestIn(d, false))
	}
}

// largestIn names the biggest directory the walk found under /tmp (tmp) or
// elsewhere, as ", largest PATH SIZE", or "" if it found none.
func largestIn(d *runner.Discarded, tmp bool) string {
	for _, dir := range d.Largest {
		if (dir.Path == "/tmp" || strings.HasPrefix(dir.Path, "/tmp/")) != tmp {
			continue
		}
		atLeast := ""
		if d.LargestTruncated {
			atLeast = "at least "
		}
		return fmt.Sprintf(", largest %s %s%s", dir.Path, atLeast, formatBytes(dir.Bytes))
	}
	return ""
}
