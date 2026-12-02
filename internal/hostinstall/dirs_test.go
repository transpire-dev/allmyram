// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package hostinstall

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInstallDirSetsModeAndSetgid(t *testing.T) {
	p := filepath.Join(realTempDir(t), "a", "b")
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
	root := realTempDir(t)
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

// realTempDir is a temp dir whose path has no symlink in it (macOS's /var is
// one), which installDir insists on.
func realTempDir(t *testing.T) string {
	t.Helper()
	p, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// A directory the runner can write could be swapped for a link to /etc; root's
// chown and chmod must not follow it.
func TestInstallDirRefusesSymlinks(t *testing.T) {
	root := realTempDir(t)
	target := filepath.Join(root, "target")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(root, "leaf")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(root, "mid")); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{filepath.Join(root, "leaf"), filepath.Join(root, "mid", "child")} {
		if err := installDir(p, os.Getuid(), os.Getgid(), 0o755); err == nil {
			t.Errorf("installDir(%s) followed a symlink", p)
		}
	}
	if st, _ := os.Stat(target); st.Mode().Perm() != 0o700 {
		t.Errorf("the symlink's target changed to %v", st.Mode().Perm())
	}
	if _, err := os.Stat(filepath.Join(target, "child")); err == nil {
		t.Error("a directory was made through the symlink")
	}
}

// install.sh only added g+s; other special bits stay.
func TestRegroupDirsKeepsOtherModeBits(t *testing.T) {
	root := realTempDir(t)
	d := filepath.Join(root, "run1")
	if err := os.Mkdir(d, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(d, 0o750|os.ModeSticky); err != nil {
		t.Fatal(err)
	}
	if err := regroupDirs([]string{root}, os.Getgid(), os.Getgid()); err != nil {
		t.Fatal(err)
	}
	st, _ := os.Stat(d)
	if got, want := st.Mode()&(os.ModePerm|os.ModeSticky|os.ModeSetgid), 0o750|os.ModeSticky|os.ModeSetgid; got != want {
		t.Fatalf("mode = %v, want %v", got, want)
	}
}

// A directory install cannot open is an error, not one to skip: its group
// would stay the old one while install reported success.
func TestRegroupDirsFailsOnUnreadableDirectory(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root opens a mode-0 directory")
	}
	parent := realTempDir(t)
	locked := filepath.Join(parent, "run-1")
	if err := os.Mkdir(locked, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(locked, 0o755) })
	err := regroupDirs([]string{parent}, os.Getgid(), os.Getgid())
	if err == nil {
		t.Fatal("regroupDirs skipped a directory it could not open")
	}
	if !strings.Contains(err.Error(), locked) {
		t.Fatalf("error does not name %s: %v", locked, err)
	}
}
