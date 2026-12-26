// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package runner

import (
	"path/filepath"
	"testing"
)

func TestTartConfig(t *testing.T) {
	t.Parallel()
	base := limaConfig(t)
	if _, err := LoadConfig(writeConfig(t, base+`,"tart":"relative"}`)); err == nil {
		t.Fatal("accepted relative Tart path")
	}
	cfg, err := LoadConfig(writeConfig(t, base+`,"tart":"/opt/bin/tart"}`))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Tart != "/opt/bin/tart" {
		t.Fatal(cfg.Tart)
	}
	path := filepath.Join(t.TempDir(), "runner.json")
	if err := WriteConfig(path, cfg); err != nil {
		t.Fatal(err)
	}
	got, err := LoadConfig(path)
	if err != nil || got.Tart != cfg.Tart {
		t.Fatalf("round trip Tart %q: %v", got.Tart, err)
	}
}
