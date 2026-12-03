// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package hostinstall

import (
	"os"
	"path/filepath"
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
