// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package hostinstall

import (
	"reflect"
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
	rules := labelRules("/var/lib/allmyram/bin/bbbb")
	if rules[0] != (equivalence{"/usr/bin", "/var/lib/allmyram/bin/bbbb"}) {
		t.Fatalf("first rule = %v", rules[0])
	}
	if len(rules) != 4 {
		t.Fatalf("got %d rules, want 4", len(rules))
	}
}

func TestDiffEquivalencesIsIdempotent(t *testing.T) {
	want := labelRules("/var/lib/allmyram/bin/aaaa")
	have := parseEquivalences(semanageLocal)
	add, replace := diffEquivalences(want, have)
	if len(add) != 2 || len(replace) != 0 {
		t.Fatalf("add=%v replace=%v, want the 2 missing rules", add, replace)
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
		if got := isAllmyramPath(p); got != want {
			t.Errorf("isAllmyramPath(%q) = %v, want %v", p, got, want)
		}
	}
}
