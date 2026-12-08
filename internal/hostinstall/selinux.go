// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package hostinstall

import "strings"

// equivalence says that Path is labelled as Target is (semanage fcontext -a
// -e Target Path), so the host's container-selinux policy for containerd's
// own paths applies to allmyram's private ones. An equivalence takes literal
// path prefixes only, so each version's bin directory has its own.
type equivalence struct{ Target, Path string }

// labelRules are the equivalences allmyram needs for binDir and a data
// directory. The paths are experiment 31's. Where the data directory is not
// /var/lib/allmyram it is labelled as that is, and the directory gVisor
// makes its root overlay files in as containerd's own store, which is the
// kind of file containerd's domain already manages.
func labelRules(binDir, dataDir string) []equivalence {
	rules := []equivalence{
		{"/usr/bin", binDir},
		{"/var/lib/containerd", libDir + "/containerd"},
		{"/run/containerd", "/run/allmyram/containerd"},
		{"/var/lib/cni", libDir + "/cni"},
	}
	if dataDir != libDir {
		rules = append(rules, equivalence{libDir, dataDir})
	}
	return append(rules, equivalence{"/var/lib/containerd", dataDir + "/warden/overlay"})
}

// parseEquivalences reads the equivalences out of `semanage fcontext -l -C`:
// lines of the form "<path> = <target>". It returns path to target.
func parseEquivalences(out string) map[string]string {
	have := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		path, target, ok := strings.Cut(line, " = ")
		if ok {
			have[strings.TrimSpace(path)] = strings.TrimSpace(target)
		}
	}
	return have
}

// diffEquivalences splits want into the rules the host lacks and the ones it
// has with another target (which must be removed before adding).
func diffEquivalences(want []equivalence, have map[string]string) (add, replace []equivalence) {
	for _, r := range want {
		target, ok := have[r.Path]
		switch {
		case !ok:
			add = append(add, r)
		case target != r.Target:
			replace = append(replace, r)
		}
	}
	return add, replace
}

// isAllmyramPath reports whether p is one of allmyram's own directories or
// below one, which is what removeLabels may touch. dataDir is the data
// directory the install record names, which may be elsewhere.
func isAllmyramPath(p, dataDir string) bool {
	for _, root := range []string{libDir, "/run/allmyram", "/etc/allmyram", dataDir} {
		if root == "" {
			continue
		}
		if p == root || strings.HasPrefix(p, root+"/") {
			return true
		}
	}
	return false
}
