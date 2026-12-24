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
// prints nothing. A memory peak or CPU time of 0 was not measured, as a
// native macOS run's CPU is not, and is left out; the discarded peaks print
// even when 0.
func (f *follower) reportUsage(u *runner.RunUsage) {
	if u == nil {
		return
	}
	var used []string
	if u.MemoryPeakBytes > 0 {
		used = append(used, FormatBytes(u.MemoryPeakBytes)+" of memory at its peak")
	}
	if u.CPUSeconds > 0 {
		cpu := time.Duration(u.CPUSeconds * float64(time.Second)).Round(100 * time.Millisecond)
		used = append(used, fmt.Sprintf("%v of CPU time", cpu))
	}
	d := u.Discarded
	if len(used) == 0 && d == nil {
		return
	}
	line := "allmyram: run " + f.runID
	if len(used) > 0 {
		line += " used " + strings.Join(used, " and ")
	}
	if d == nil {
		fmt.Fprintln(f.stderr, line)
		return
	}
	fmt.Fprintf(f.stderr, "%s; /tmp held at most %s in memory, and at most %s sat on disk outside /workspace and pads\n",
		line, FormatBytes(d.TmpPeakBytes), FormatBytes(d.OverlayPeakBytes))
	if d.TmpPeakBytes > runner.NotableDiscardBytes {
		fmt.Fprintf(f.stderr, "allmyram: run %s held %s in /tmp (memory, counts against --memory)%s; a cache there belongs in a pad (see --pad)\n",
			f.runID, FormatBytes(d.TmpPeakBytes), largestIn(d, true))
	}
	if d.OverlayPeakBytes > runner.NotableDiscardBytes {
		fmt.Fprintf(f.stderr, "allmyram: run %s wrote %s to disk outside /workspace and pads, lost when it ends%s; a cache there belongs in a pad (see --pad)\n",
			f.runID, FormatBytes(d.OverlayPeakBytes), largestIn(d, false))
	}
}

// largestIn names the biggest directory the walk found in /tmp (memory) or
// on disk, as ", largest PATH SIZE", or "" if it found none.
func largestIn(d *runner.Discarded, memory bool) string {
	for _, dir := range d.Largest {
		if dir.Memory != memory {
			continue
		}
		atLeast := ""
		if d.LargestTruncated {
			atLeast = "at least "
		}
		return fmt.Sprintf(", largest %s %s%s", dir.Path, atLeast, FormatBytes(dir.Bytes))
	}
	return ""
}
