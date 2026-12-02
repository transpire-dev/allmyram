// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package hostinstall

import (
	"os"
	"path/filepath"
	"testing"
)

func TestInstallDirSetsModeAndSetgid(t *testing.T) {
	p := filepath.Join(t.TempDir(), "a", "b")
	if err := installDir(p, os.Getuid(), os.Getgid(), 0o770|os.ModeSetgid); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode()&(os.ModePerm|os.ModeSetgid) != 0o770|os.ModeSetgid {
		t.Fatalf("mode = %v, want setgid 0770", st.Mode())
	}
	// A rerun resets a drifted mode.
	if err := os.Chmod(p, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := installDir(p, os.Getuid(), os.Getgid(), 0o711); err != nil {
		t.Fatal(err)
	}
	st, _ = os.Stat(p)
	if st.Mode().Perm() != 0o711 || st.Mode()&os.ModeSetgid != 0 {
		t.Fatalf("mode = %v, want 0711", st.Mode())
	}
}

func TestRegroupDirsOnlyMatchingDirectories(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "run1"), 0o770); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "file"), nil, 0o660); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	if err := os.Chmod(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	// Moving from our own group to our own group is the case a test can run
	// unprivileged: it still shows which entries get g+s.
	if err := regroupDirs([]string{root, filepath.Join(root, "missing")}, os.Getgid(), os.Getgid()); err != nil {
		t.Fatal(err)
	}
	if st, _ := os.Stat(filepath.Join(root, "run1")); st.Mode()&os.ModeSetgid == 0 {
		t.Error("run1 did not get setgid")
	}
	if st, _ := os.Stat(filepath.Join(root, "file")); st.Mode()&os.ModeSetgid != 0 {
		t.Error("a file got setgid")
	}
	if st, _ := os.Stat(outside); st.Mode()&os.ModeSetgid != 0 {
		t.Error("a symlink's target got setgid")
	}
	// A different source group leaves the directory alone.
	other := filepath.Join(root, "run2")
	if err := os.Mkdir(other, 0o770); err != nil {
		t.Fatal(err)
	}
	if err := regroupDirs([]string{root}, os.Getgid()+12345, os.Getgid()); err != nil {
		t.Fatal(err)
	}
	if st, _ := os.Stat(other); st.Mode()&os.ModeSetgid != 0 {
		t.Error("run2 changed though its group did not match")
	}
}
