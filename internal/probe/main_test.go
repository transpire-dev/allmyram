// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

//go:build unix

package probe

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

func runProbe(t *testing.T, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errb bytes.Buffer
	code = Main(args, &out, &errb)
	return code, out.String(), errb.String()
}

func decodeReport(t *testing.T, stdout string) Report {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(stdout))
	dec.DisallowUnknownFields()
	var r Report
	if err := dec.Decode(&r); err != nil {
		t.Fatalf("stdout is not one JSON report: %v\n%s", err, stdout)
	}
	if dec.More() {
		t.Fatalf("stdout holds more than one JSON value:\n%s", stdout)
	}
	return r
}

func TestWalkCommandReportsEachRoot(t *testing.T) {
	a, b := t.TempDir(), t.TempDir()
	writeFile(t, filepath.Join(a, "cache", "blob"), 1<<20)
	writeFile(t, filepath.Join(b, "x"), 10)

	code, stdout, stderr := runProbe(t, "walk", a, b)
	if code != 0 || stderr != "" {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}
	r := decodeReport(t, stdout)
	if len(r.Roots) != 2 || r.Roots[0].Path != a || r.Roots[1].Path != b {
		t.Fatalf("roots = %+v, want %s then %s", r.Roots, a, b)
	}
	first := r.Roots[0]
	if first.Error != "" || first.Walk == nil || first.Filesystem == nil {
		t.Fatalf("first root = %+v", first)
	}
	if first.Walk.AllocatedBytes < 1<<20 {
		t.Errorf("allocated = %d, want at least 1 MiB", first.Walk.AllocatedBytes)
	}
	if len(first.Walk.Largest) != 1 || first.Walk.Largest[0].Path != filepath.Join(a, "cache") {
		t.Errorf("largest = %+v", first.Walk.Largest)
	}
	fsys := first.Filesystem
	if fsys.TotalBytes == 0 || fsys.UsedBytes > fsys.TotalBytes || fsys.FreeBytes > fsys.TotalBytes {
		t.Errorf("filesystem = %+v: totals out of order", fsys)
	}
	if fsys.UsedBytes != fsys.TotalBytes-fsys.FreeBytes {
		t.Errorf("used %d != total %d - free %d", fsys.UsedBytes, fsys.TotalBytes, fsys.FreeBytes)
	}
	if first.Walk.ElapsedMS < 0 {
		t.Errorf("elapsed = %v", first.Walk.ElapsedMS)
	}
}

func TestWalkCommandFlags(t *testing.T) {
	root := t.TempDir()
	for _, n := range []string{"a", "b", "c"} {
		writeFile(t, filepath.Join(root, n, "d", "f"), 1000)
	}
	code, stdout, stderr := runProbe(t, "walk", "-max-entries", "3", "-top", "1", "-depth", "2", root)
	if code != 0 || stderr != "" {
		t.Fatalf("a truncated walk must exit 0 quietly: exit %d, stderr %q", code, stderr)
	}
	w := decodeReport(t, stdout).Roots[0].Walk
	if !w.Truncated || w.TruncatedBy != "entries" || w.Entries != 3 {
		t.Errorf("walk = %+v, want truncated by entries at 3", w)
	}
	if len(w.Largest) > 1 {
		t.Errorf("-top 1 gave %d directories", len(w.Largest))
	}

	code, stdout, _ = runProbe(t, "walk", "-max-time", "1ns", root)
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	if w := decodeReport(t, stdout).Roots[0].Walk; !w.Truncated || w.TruncatedBy != "time" {
		t.Errorf("walk = %+v, want truncated by time", w)
	}
}

func TestWalkCommandDefaultRoots(t *testing.T) {
	code, stdout, _ := runProbe(t, "walk", "-max-entries", "50", "-max-time", "1s")
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	r := decodeReport(t, stdout)
	if len(r.Roots) != 2 || r.Roots[0].Path != "/" || r.Roots[1].Path != "/tmp" {
		t.Errorf("roots = %+v, want / and /tmp", r.Roots)
	}
}

func TestWalkCommandFailsForMissingRootButReportsTheRest(t *testing.T) {
	good := t.TempDir()
	missing := filepath.Join(good, "nope")
	code, stdout, stderr := runProbe(t, "walk", missing, good)
	if code != 1 {
		t.Errorf("exit %d, want 1 for a root that cannot be measured", code)
	}
	if !strings.Contains(stderr, missing) {
		t.Errorf("stderr %q does not name %s", stderr, missing)
	}
	r := decodeReport(t, stdout)
	if len(r.Roots) != 2 || r.Roots[0].Error == "" || r.Roots[1].Error != "" || r.Roots[1].Walk == nil {
		t.Errorf("roots = %+v: want an error for the first and a result for the second", r.Roots)
	}
}

func TestHelpGoesToStdoutAndExitsZero(t *testing.T) {
	for _, args := range [][]string{{"-h"}, {"--help"}, {"help"}, {"walk", "-h"}} {
		code, stdout, stderr := runProbe(t, args...)
		if code != 0 || stderr != "" {
			t.Errorf("%v: exit %d, stderr %q", args, code, stderr)
		}
		if !strings.Contains(stdout, "walk") {
			t.Errorf("%v: help does not mention the walk command:\n%s", args, stdout)
		}
		if args[0] == "walk" && !strings.Contains(stdout, "-max-time") {
			t.Errorf("%v: help does not list the flags:\n%s", args, stdout)
		}
	}
}

func TestUsageErrorsGoToStderrAndExitTwo(t *testing.T) {
	for _, args := range [][]string{{}, {"frobnicate"}, {"walk", "-nonsense"}, {"walk", "-depth", "0"}, {"walk", "-top", "-1"}, {"walk", "-max-time", "-1s"}} {
		code, stdout, stderr := runProbe(t, args...)
		if code != 2 {
			t.Errorf("%v: exit %d, want 2", args, code)
		}
		if stdout != "" {
			t.Errorf("%v: stdout %q, want nothing", args, stdout)
		}
		if stderr == "" {
			t.Errorf("%v: no message on stderr", args)
		}
	}
}

// The two shapes of /proc/self/status: Linux's has the high-water VmHWM,
// gVisor's (copied from a job pod on smaug) has only the current VmRSS.
func TestRSSFromStatus(t *testing.T) {
	linux := "Name:\tallmyram-probe\nVmPeak:\t  1234 kB\nVmHWM:\t  7000 kB\nVmRSS:\t  6000 kB\nThreads:\t4\n"
	gvisor := "Name:\tcat\nVmSize:\t9692 kB\nVmRSS:\t2368 kB\nVmData:\t24 kB\n"
	for _, tc := range []struct {
		name, status string
		want         uint64
	}{
		{"linux prefers the high-water mark", linux, 7000 * 1024},
		{"gvisor falls back to the current size", gvisor, 2368 * 1024},
		{"no figure", "Name:\tx\n", 0},
	} {
		if got := rssFromStatus(tc.status); got != tc.want {
			t.Errorf("%s: got %d, want %d", tc.name, got, tc.want)
		}
	}
}
