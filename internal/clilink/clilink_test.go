// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package clilink

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func fakeVersion(path string) string {
	b, err := os.ReadFile(path)
	if err != nil || !strings.HasPrefix(string(b), "v") {
		return "unknown"
	}
	return strings.TrimSpace(string(b))
}

// setup makes a temp dir holding a "self" binary and returns options whose
// Dir is a not yet existing subdirectory.
func setup(t *testing.T) (Options, string) {
	t.Helper()
	root := t.TempDir()
	self := filepath.Join(root, "self", "allmyram")
	writeExe(t, self, "v0.1.3")
	return Options{Dir: filepath.Join(root, "bin"), Self: self, Version: fakeVersion}, root
}

func writeExe(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}
}

func mkdir(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestInspectNone(t *testing.T) {
	o, _ := setup(t)
	s, err := Inspect(o)
	if err != nil {
		t.Fatal(err)
	}
	if s.Installed.Kind != "none" || s.LinksHere {
		t.Fatalf("state = %+v", s)
	}
}

func TestLinkFresh(t *testing.T) {
	o, _ := setup(t)
	s, err := Link(o, false)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := os.Readlink(s.Path); got != o.Self {
		t.Fatalf("link target = %q, want %q", got, o.Self)
	}
	if !s.Changed || s.Installed.Kind != "link" || !s.LinksHere || s.Installed.Version != "v0.1.3" {
		t.Fatalf("state = %+v", s)
	}
	again, err := Link(o, false)
	if err != nil || again.Changed {
		t.Fatalf("second Link = %+v, %v; want unchanged", again, err)
	}
}

func TestLinkReplacesOtherLink(t *testing.T) {
	o, root := setup(t)
	other := filepath.Join(root, "other")
	writeExe(t, other, "v0.0.1")
	mkdir(t, o.Dir)
	if err := os.Symlink(other, filepath.Join(o.Dir, Name)); err != nil {
		t.Fatal(err)
	}
	s, err := Link(o, false)
	if err != nil {
		t.Fatal(err)
	}
	if !s.Changed || !s.LinksHere || s.Installed.PointsTo != o.Self {
		t.Fatalf("state = %+v", s)
	}
}

func TestLinkRefusesRegularFile(t *testing.T) {
	o, _ := setup(t)
	path := filepath.Join(o.Dir, Name)
	writeExe(t, path, "v0.0.9")
	s, err := Link(o, false)
	if !errors.Is(err, ErrRegularFile) {
		t.Fatalf("err = %v, want ErrRegularFile", err)
	}
	if b, _ := os.ReadFile(path); string(b) != "v0.0.9" {
		t.Fatalf("file changed to %q", b)
	}
	if s.Installed.Kind != "file" || s.Changed {
		t.Fatalf("state = %+v", s)
	}
	s, err = Link(o, true)
	if err != nil || !s.LinksHere || !s.Changed {
		t.Fatalf("Link replace = %+v, %v", s, err)
	}
}

func TestLinkCreatesDir(t *testing.T) {
	o, _ := setup(t)
	if _, err := Link(o, false); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(o.Dir)
	if err != nil || !fi.IsDir() || fi.Mode().Perm() != 0o755 {
		t.Fatalf("dir = %v, %v", fi, err)
	}
}

func TestLinkDirIsAFile(t *testing.T) {
	o, _ := setup(t)
	writeExe(t, o.Dir, "not a dir")
	_, err := Link(o, false)
	if err == nil || !strings.Contains(err.Error(), o.Dir) {
		t.Fatalf("err = %v, want one naming %s", err, o.Dir)
	}
}

func TestInspectBrokenLink(t *testing.T) {
	o, root := setup(t)
	gone := filepath.Join(root, "gone")
	writeExe(t, gone, "v0.1.0")
	mkdir(t, o.Dir)
	if err := os.Symlink(gone, filepath.Join(o.Dir, Name)); err != nil {
		t.Fatal(err)
	}
	os.Remove(gone)
	s, err := Inspect(o)
	if err != nil {
		t.Fatal(err)
	}
	if s.Installed.Kind != "broken" || s.Installed.PointsTo != gone || s.LinksHere {
		t.Fatalf("state = %+v", s)
	}
}

func TestLinkRefusesTranslocatedApp(t *testing.T) {
	o, _ := setup(t)
	o.Self = "/private/var/folders/x/AppTranslocation/ABC/d/Hoard.app/Contents/Helpers/allmyram"
	_, err := Link(o, false)
	if !errors.Is(err, ErrTranslocated) || !strings.Contains(err.Error(), "move Hoard to Applications first") {
		t.Fatalf("err = %v", err)
	}
	if _, serr := os.Lstat(o.Dir); !os.IsNotExist(serr) {
		t.Fatalf("directory was made: %v", serr)
	}
}

func TestInspectShadowing(t *testing.T) {
	o, root := setup(t)
	dirA, dirB := filepath.Join(root, "a"), filepath.Join(root, "b")
	writeExe(t, filepath.Join(dirA, Name), "v0.1.2")
	writeExe(t, filepath.Join(dirB, Name), "v0.0.5")
	mkdir(t, o.Dir)
	o.PATH = strings.Join([]string{dirA, o.Dir, dirB}, ":")
	s, err := Inspect(o)
	if err != nil {
		t.Fatal(err)
	}
	want := []Shadow{{Path: filepath.Join(dirA, Name), Version: "v0.1.2"}}
	if s.OnPath == nil || !*s.OnPath || !reflect.DeepEqual(s.ShadowedBy, want) {
		t.Fatalf("state = %+v", s)
	}
}

func TestInspectShadowSkipsSelf(t *testing.T) {
	o, root := setup(t)
	dirA := filepath.Join(root, "a")
	mkdir(t, dirA)
	if err := os.Symlink(o.Self, filepath.Join(dirA, Name)); err != nil {
		t.Fatal(err)
	}
	o.PATH = dirA + ":" + o.Dir
	s, _ := Inspect(o)
	if len(s.ShadowedBy) != 0 {
		t.Fatalf("shadowed_by = %+v", s.ShadowedBy)
	}
}

func TestInspectShadowWithoutVersion(t *testing.T) {
	o, root := setup(t)
	dirA := filepath.Join(root, "a")
	writeExe(t, filepath.Join(dirA, Name), "garbage")
	o.PATH = dirA + ":" + o.Dir
	s, _ := Inspect(o)
	if len(s.ShadowedBy) != 1 || s.ShadowedBy[0].Version != "unknown" {
		t.Fatalf("shadowed_by = %+v", s.ShadowedBy)
	}
}

func TestInspectNotOnPath(t *testing.T) {
	o, root := setup(t)
	o.PATH = filepath.Join(root, "a")
	s, _ := Inspect(o)
	if s.OnPath == nil || *s.OnPath {
		t.Fatalf("on_path = %v, want false", s.OnPath)
	}
}

func TestInspectPATHUnknown(t *testing.T) {
	o, root := setup(t)
	writeExe(t, filepath.Join(root, "a", Name), "v0.1.2")
	o.PATH, o.PATHErr = "", "the login shell took longer than 5 s"
	s, _ := Inspect(o)
	if s.OnPath != nil || s.PathUnknownReason != o.PATHErr || len(s.ShadowedBy) != 0 {
		t.Fatalf("state = %+v", s)
	}
}

// listing records every entry under root with its link target, if any.
func listing(t *testing.T, root string) []string {
	t.Helper()
	var out []string
	filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			t.Fatal(err)
		}
		target, _ := os.Readlink(p)
		out = append(out, p+" -> "+target)
		return nil
	})
	return out
}

func TestCheckChangesNothing(t *testing.T) {
	setups := map[string]func(o Options, root string){
		"none": func(Options, string) {},
		"link": func(o Options, root string) {
			mkdir(t, o.Dir)
			os.Symlink(o.Self, filepath.Join(o.Dir, Name))
		},
		"broken": func(o Options, root string) {
			mkdir(t, o.Dir)
			os.Symlink(filepath.Join(root, "gone"), filepath.Join(o.Dir, Name))
		},
		"file": func(o Options, root string) { writeExe(t, filepath.Join(o.Dir, Name), "v0.0.9") },
	}
	for name, setupState := range setups {
		t.Run(name, func(t *testing.T) {
			o, root := setup(t)
			setupState(o, root)
			o.PATH = o.Dir
			before := listing(t, root)
			if _, err := Inspect(o); err != nil {
				t.Fatal(err)
			}
			if after := listing(t, root); !reflect.DeepEqual(before, after) {
				t.Fatalf("Inspect changed the tree:\nbefore %v\nafter  %v", before, after)
			}
		})
	}
}
