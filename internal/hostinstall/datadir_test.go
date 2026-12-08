// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package hostinstall

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckDataDir(t *testing.T) {
	root := realTempDir(t)
	mk := func(name string, files ...string) string {
		d := filepath.Join(root, name)
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		for _, f := range files {
			if err := os.MkdirAll(filepath.Join(d, f), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		return d
	}
	marked := mk("marked", "staging", "warden")
	if err := os.WriteFile(filepath.Join(marked, dataDirMarker), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(root, "file")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(mk("target"), link); err != nil {
		t.Fatal(err)
	}

	for name, tc := range map[string]struct {
		dir  string
		want string // "" for accepted
	}{
		"missing":                {filepath.Join(root, "missing", "deeper"), ""},
		"empty":                  {mk("empty"), ""},
		"only lost+found":        {mk("ext4", "lost+found"), ""},
		"made by a previous run": {marked, ""},
		"the default":            {libDir, ""},
		"holds someone's files":  {mk("theirs", "staging"), "is not empty"},
		"a file":                 {file, "not a directory"},
		"a symlink":              {link, "symlink"},
	} {
		err := CheckDataDir(tc.dir)
		if tc.want == "" && err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%s: error %v, want one containing %q", name, err, tc.want)
		}
	}
}
