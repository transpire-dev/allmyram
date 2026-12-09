// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package hostinstall

import (
	"reflect"
	"slices"
	"testing"
)

const semanageLocal = `SELinux Local fcontext Equivalence

/var/lib/allmyram/bin/aaaa = /usr/bin
/var/lib/allmyram/containerd = /var/lib/containerd
/srv/other = /var/lib/other

SELinux Local fcontext

/srv/web(/.*)?    all files    system_u:object_r:httpd_sys_content_t:s0
`

func TestParseEquivalences(t *testing.T) {
	got := parseEquivalences(semanageLocal)
	want := map[string]string{
		"/var/lib/allmyram/bin/aaaa":   "/usr/bin",
		"/var/lib/allmyram/containerd": "/var/lib/containerd",
		"/srv/other":                   "/var/lib/other",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestLabelRulesGiveEveryBinDirItsOwnRule(t *testing.T) {
	rules := labelRules("/var/lib/allmyram/bin/bbbb", libDir)
	if rules[0] != (equivalence{"/usr/bin", "/var/lib/allmyram/bin/bbbb"}) {
		t.Fatalf("first rule = %v", rules[0])
	}
	if len(rules) != 5 {
		t.Fatalf("got %d rules, want 5: %v", len(rules), rules)
	}
}

// The directory gVisor makes the root overlay files in is labelled as
// containerd's own store, and a data directory elsewhere as /var/lib/allmyram
// is, wherever it is.
func TestLabelRulesForADataDir(t *testing.T) {
	rules := labelRules("/var/lib/allmyram/bin/aaaa", "/tank/allmyram")
	for _, want := range []equivalence{
		{libDir, "/tank/allmyram"},
		{"/var/lib/containerd", "/tank/allmyram/warden/overlay"},
	} {
		if !slices.Contains(rules, want) {
			t.Errorf("no rule %v in %v", want, rules)
		}
	}
	if !slices.Contains(labelRules("/var/lib/allmyram/bin/aaaa", libDir), equivalence{"/var/lib/containerd", libDir + "/warden/overlay"}) {
		t.Error("the default data directory's overlay directory has no rule")
	}
	for _, r := range labelRules("/var/lib/allmyram/bin/aaaa", libDir) {
		if r.Path == libDir {
			t.Errorf("the default data directory is made equivalent to itself: %v", r)
		}
	}
}

func TestDiffEquivalencesIsIdempotent(t *testing.T) {
	want := labelRules("/var/lib/allmyram/bin/aaaa", libDir)
	have := parseEquivalences(semanageLocal)
	add, replace := diffEquivalences(want, have)
	if len(add) != 3 || len(replace) != 0 {
		t.Fatalf("add=%v replace=%v, want the 3 missing rules", add, replace)
	}
	for _, r := range add {
		have[r.Path] = r.Target
	}
	add, replace = diffEquivalences(want, have)
	if len(add) != 0 || len(replace) != 0 {
		t.Fatalf("second pass add=%v replace=%v, want nothing", add, replace)
	}
	have["/var/lib/allmyram/cni"] = "/somewhere/else"
	_, replace = diffEquivalences(want, have)
	if len(replace) != 1 || replace[0].Path != "/var/lib/allmyram/cni" {
		t.Fatalf("replace = %v, want the cni rule", replace)
	}
}

func TestIsAllmyramPath(t *testing.T) {
	for p, want := range map[string]bool{
		"/var/lib/allmyram":          true,
		"/var/lib/allmyram/bin/aaaa": true,
		"/run/allmyram/containerd":   true,
		"/var/lib/allmyram-sink":     false,
		"/srv/other":                 false,
		"/var/lib/allmyramx/bin":     false,
	} {
		if got := isAllmyramPath(p, ""); got != want {
			t.Errorf("isAllmyramPath(%q) = %v, want %v", p, got, want)
		}
	}
	// A data directory elsewhere is allmyram's too, and only it.
	for p, want := range map[string]bool{
		"/tank/allmyram":                true,
		"/tank/allmyram/warden/overlay": true,
		"/tank/allmyramx":               false,
		"/tank":                         false,
	} {
		if got := isAllmyramPath(p, "/tank/allmyram"); got != want {
			t.Errorf("with a data directory, isAllmyramPath(%q) = %v, want %v", p, got, want)
		}
	}
}
