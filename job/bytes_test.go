// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package job

import "testing"

func TestParseBytes(t *testing.T) {
	for in, want := range map[string]int64{"4G": 4 << 30, "512m": 512 << 20, "1T": 1 << 40, "64K": 64 << 10, "1000": 1000} {
		if got, err := ParseBytes(in); err != nil || got != want {
			t.Errorf("ParseBytes(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, in := range []string{"", "x", "G", "-1G", "0", "1.5G", "4GB", "99999999999T"} {
		if got, err := ParseBytes(in); err == nil {
			t.Errorf("ParseBytes(%q) = %d, want an error", in, got)
		}
	}
}
