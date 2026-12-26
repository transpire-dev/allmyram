// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package skills

import (
	"bytes"
	"io/fs"
	"os"
	"testing"
)

// tree is every file under root, by slash path, with its bytes.
func tree(t *testing.T, root fs.FS) map[string][]byte {
	t.Helper()
	files := map[string][]byte{}
	err := fs.WalkDir(root, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := fs.ReadFile(root, p)
		files[p] = b
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// The binary carries every file of the skill, dotfiles included, as it is
// in the repository.
func TestUsingAllmyramIsTheDirectoryOnDisk(t *testing.T) {
	embedded := tree(t, UsingAllmyram())
	onDisk := tree(t, os.DirFS(UsingAllmyramName))
	if _, ok := embedded["SKILL.md"]; !ok {
		t.Fatalf("no SKILL.md embedded: %v", keys(embedded))
	}
	if len(embedded) != len(onDisk) {
		t.Fatalf("embedded %v, on disk %v", keys(embedded), keys(onDisk))
	}
	for p, b := range onDisk {
		if !bytes.Equal(embedded[p], b) {
			t.Errorf("%s: embedded copy differs from the one on disk", p)
		}
	}
}

func keys(m map[string][]byte) []string {
	var ks []string
	for k := range m {
		ks = append(ks, k)
	}
	return ks
}
