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
	fifoDir := mk("fifo", "staging")
	if err := os.Mkdir(filepath.Join(fifoDir, dataDirMarker), 0o755); err != nil {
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
		"missing":                      {filepath.Join(root, "missing", "deeper"), ""},
		"empty":                        {mk("empty"), ""},
		"only lost+found":              {mk("ext4", "lost+found"), ""},
		"made by a previous run":       {marked, ""},
		"the default":                  {libDir, ""},
		"holds someone's files":        {mk("theirs", "staging"), "is not empty"},
		"a marker that is a directory": {fifoDir, "is not empty"},
		"a file":                       {file, "not a directory"},
		"a symlink":                    {link, "symlink"},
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

func TestHasDataDirMarker(t *testing.T) {
	root := realTempDir(t)
	if hasDataDirMarker(root) {
		t.Error("an empty directory has no marker")
	}
	if err := os.Mkdir(filepath.Join(root, dataDirMarker), 0o755); err != nil {
		t.Fatal(err)
	}
	if hasDataDirMarker(root) {
		t.Error("a directory named like the marker is not one")
	}
	other := realTempDir(t)
	if err := os.WriteFile(filepath.Join(other, dataDirMarker), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if !hasDataDirMarker(other) {
		t.Error("a regular marker file was not found")
	}
}
