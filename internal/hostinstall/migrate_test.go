// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package hostinstall

import (
	"strings"
	"testing"

	"allmyram.org/deploy"
)

// legacyRendered is install.sh's containerd config as its sed wrote it for
// the given gid.
func legacyRendered(t *testing.T, gid string) []byte {
	t.Helper()
	tmpl, err := deploy.Linux.ReadFile("linux/legacy/containerd-cri-1.7.toml")
	if err != nil {
		t.Fatal(err)
	}
	return []byte(strings.ReplaceAll(string(tmpl), "@ALLMYRAM_WARDEN_GID@", gid))
}

func TestLegacyConfigUnchanged(t *testing.T) {
	rendered := legacyRendered(t, "997")
	if !legacyConfigUnchanged(rendered, 997) {
		t.Error("install.sh's config rendered with 997 does not count as unchanged")
	}
	edited := append([]byte("# the owner's own note\n"), rendered...)
	if legacyConfigUnchanged(edited, 997) {
		t.Error("the config with a comment line added counts as unchanged")
	}
	if legacyConfigUnchanged(legacyRendered(t, "998"), 997) {
		t.Error("the config rendered with gid 998 counts as unchanged for gid 997")
	}
	if legacyConfigUnchanged(nil, 997) {
		t.Error("no config counts as unchanged")
	}
}

func TestDecideSystemConfig(t *testing.T) {
	legacy := legacyRendered(t, "997")
	debian := []byte("version = 2\n")
	edited := append(append([]byte{}, legacy...), "# the owner's own line\n"...)
	for _, c := range []struct {
		name           string
		current        []byte
		exists, backup bool
		want           systemConfigAction
	}{
		{"install.sh's config, with the one before it kept", legacy, true, true, putBackConfig},
		{"install.sh's config, with none before it", legacy, true, false, removeConfig},
		{"edited since install.sh wrote it, backup kept", edited, true, true, leaveConfig},
		{"edited since install.sh wrote it, no backup", edited, true, false, leaveConfig},
		{"another config, the backup still there", debian, true, true, leaveConfig},
		{"install.sh's config for another gid", legacyRendered(t, "998"), true, true, leaveConfig},
		{"put back by an earlier run", debian, true, false, configRestored},
		{"removed by an earlier run", nil, false, false, configRestored},
		{"removed, but a backup appeared", nil, false, true, leaveConfig},
		{"edited, its first comment gone, still naming allmyram's runsc settings",
			[]byte(strings.SplitN(string(legacy), "\n", 4)[3]), true, false, leaveConfig},
	} {
		if got := decideSystemConfig(c.current, c.exists, c.backup, 997); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}
