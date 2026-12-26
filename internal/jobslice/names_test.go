// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package jobslice

import (
	"math"
	"testing"

	godbus "github.com/godbus/dbus/v5"

	"allmyram.org/job"
)

const testRunID = "r-0123456789abcdef"

func TestName(t *testing.T) {
	got := Name("allmyram-jobs.slice", testRunID)
	if want := "allmyram-jobs-r_0123456789abcdef.slice"; got != want {
		t.Errorf("Name = %q, want %q", got, want)
	}
}

func TestDir(t *testing.T) {
	for _, c := range []struct{ parent, want string }{
		{"allmyram-jobs.slice", "/sys/fs/cgroup/allmyram.slice/allmyram-jobs.slice/allmyram-jobs-r_0123456789abcdef.slice"},
		{"a-b.slice", "/sys/fs/cgroup/a.slice/a-b.slice/a-b-r_0123456789abcdef.slice"},
		{"a.slice", "/sys/fs/cgroup/a.slice/a-r_0123456789abcdef.slice"},
	} {
		if got := Dir(c.parent, testRunID); got != c.want {
			t.Errorf("Dir(%q) = %q, want %q", c.parent, got, c.want)
		}
	}
}

func TestValidParent(t *testing.T) {
	for _, p := range []string{"allmyram-jobs.slice", "a.slice", "a-b-c.slice", "x1-y2.slice"} {
		if err := ValidParent(p); err != nil {
			t.Errorf("ValidParent(%q) = %v, want nil", p, err)
		}
	}
	for _, p := range []string{"", "allmyram-jobs", "-x.slice", "a/b.slice", "a--b.slice", "a-.slice", ".slice", "A.slice", "a.slice\n"} {
		if err := ValidParent(p); err == nil {
			t.Errorf("ValidParent(%q) = nil, want an error", p)
		}
	}
}

func TestProperties(t *testing.T) {
	props, err := Properties(testRunID, job.Limits{MemoryBytes: 268435456, CPUMillis: 500, Pids: 128})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]godbus.Variant{}
	for _, p := range props {
		got[p.Name] = p.Value
	}
	if len(got) != len(props) {
		t.Errorf("duplicate property names in %v", props)
	}
	if want := godbus.MakeVariant("allmyram job " + testRunID); got["Description"] != want {
		t.Errorf("Description = %v, want %v", got["Description"], want)
	}
	for name, v := range map[string]uint64{
		"MemoryMax":          268435456,
		"MemorySwapMax":      0,
		"CPUQuotaPerSecUSec": 500000,
		"CPUWeight":          0,
		"TasksMax":           128,
	} {
		if want := godbus.MakeVariant(v); got[name] != want {
			t.Errorf("%s = %v, want %v", name, got[name], want)
		}
	}
	if len(props) != 6 {
		t.Errorf("%d properties, want 6", len(props))
	}
}

// At the job package's maximums every value systemd gets is exact, and one
// past a maximum is refused rather than wrapped or clamped.
func TestPropertiesBounds(t *testing.T) {
	max := job.Limits{MemoryBytes: job.MaxMemoryBytes, CPUMillis: job.MaxCPUMillis, Pids: job.MaxPids}
	props, err := Properties(testRunID, max)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]godbus.Variant{}
	for _, p := range props {
		got[p.Name] = p.Value
	}
	for name, v := range map[string]uint64{
		"MemoryMax":          1 << 50,
		"CPUQuotaPerSecUSec": 100_000_000_000,
		"TasksMax":           4194304,
	} {
		if want := godbus.MakeVariant(v); got[name] != want {
			t.Errorf("%s = %v, want %v", name, got[name], want)
		}
	}
	for name, l := range map[string]job.Limits{
		"memory":          {MemoryBytes: job.MaxMemoryBytes + 1, CPUMillis: 500, Pids: 128},
		"cpu":             {MemoryBytes: 1 << 20, CPUMillis: job.MaxCPUMillis + 1, Pids: 128},
		"cpu overflow":    {MemoryBytes: 1 << 20, CPUMillis: math.MaxInt64/1000 + 1, Pids: 128},
		"pids":            {MemoryBytes: 1 << 20, CPUMillis: 500, Pids: job.MaxPids + 1},
		"negative memory": {MemoryBytes: -1, CPUMillis: 500, Pids: 128},
	} {
		if _, err := Properties(testRunID, l); err == nil {
			t.Errorf("%s: Properties(%+v) = nil error, want a refusal", name, l)
		}
	}
}

func TestCheckRunID(t *testing.T) {
	if err := checkRunID(testRunID); err != nil {
		t.Errorf("checkRunID(%q) = %v", testRunID, err)
	}
	for _, id := range []string{"", "../x", "r-1", "r-0123456789ABCDEF", "r-0123456789abcdef/..", "r-0123456789abcdef\n", "x-0123456789abcdef"} {
		if err := checkRunID(id); err == nil {
			t.Errorf("checkRunID(%q) = nil, want an error", id)
		}
	}
}
