// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package hostinstall

import (
	"strings"
	"testing"
)

func TestOSFamily(t *testing.T) {
	for _, tc := range []struct{ name, osRelease, want string }{
		{"debian", "PRETTY_NAME=\"Debian GNU/Linux 13\"\nID=debian\n", "debian"},
		{"ubuntu", "ID=ubuntu\nID_LIKE=debian\n", "debian"},
		{"fedora", "ID=fedora\n", "fedora"},
		{"bazzite", "ID=bazzite\nID_LIKE=\"fedora\"\nVARIANT_ID=bazzite-dx-nvidia\n", "fedora"},
		{"rhel-like", "ID=\"almalinux\"\nID_LIKE=\"rhel centos fedora\"\n", "fedora"},
		{"unknown", "ID=arch\n", ""},
		{"empty", "", ""},
	} {
		if got := osFamily(tc.osRelease); got != tc.want {
			t.Errorf("%s: osFamily = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestMissingToolsHintsTheLookup(t *testing.T) {
	for _, tc := range []struct{ family, want string }{
		{"fedora", "find their packages with: dnf provides '*/bin/nft' '*/bin/setfacl'"},
		{"debian", "find their packages with: apt-file search bin/nft; apt-file search bin/setfacl (from the apt-file package)"},
	} {
		msg := missingTools([]string{"nft", "setfacl"}, tc.family).Error()
		if !strings.HasPrefix(msg, "missing commands: nft, setfacl") || !strings.Contains(msg, tc.want) {
			t.Errorf("%s: %q, want the commands and %q", tc.family, msg, tc.want)
		}
	}
	if msg := missingTools([]string{"nft"}, "").Error(); msg != "missing commands: nft; install them and rerun" {
		t.Errorf("unknown OS: %q", msg)
	}
}
