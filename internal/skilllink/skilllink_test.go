// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package skilllink

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"testing"
	"testing/fstest"
	"time"
)

var v1 = fstest.MapFS{
	"SKILL.md":     {Data: []byte("---\nname: demo\n---\nversion one\n")},
	"reference.md": {Data: []byte("reference one\n")},
	"sub/deep.md":  {Data: []byte("deep one\n")},
}

var v2 = fstest.MapFS{
	"SKILL.md":   {Data: []byte("---\nname: demo\n---\nversion two\n")},
	"extra.md":   {Data: []byte("new in two\n")},
	".hidden":    {Data: []byte("a dotfile\n")},
	"sub/x.md":   {Data: []byte("x\n")},
	"sub/y/z.md": {Data: []byte("z\n")},
}

func opts(home string, skill fs.FS, version string) Options {
	return Options{Home: home, Name: "demo", Skill: skill, Version: version}
}

func mkdir(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
}

func write(t *testing.T, path, content string) {
	t.Helper()
	mkdir(t, filepath.Dir(path))
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// listing is every path under root, relative, with a trailing / on
// directories and @ on links.
func listing(t *testing.T, root string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		switch {
		case d.Type()&fs.ModeSymlink != 0:
			rel += "@"
		case d.IsDir():
			rel += "/"
		}
		out = append(out, rel)
		return nil
	})
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	sort.Strings(out)
	return out
}

// sameFiles checks that dir holds exactly skill's files, plus the marker.
func sameFiles(t *testing.T, dir string, skill fstest.MapFS) {
	t.Helper()
	want := map[string]string{}
	for p, f := range skill {
		want[p] = string(f.Data)
	}
	got := map[string]string{}
	filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		if rel == MarkerName {
			return nil
		}
		b, _ := os.ReadFile(p)
		got[filepath.ToSlash(rel)] = string(b)
		return nil
	})
	if len(got) != len(want) {
		t.Fatalf("%s holds %v, want %v", dir, got, want)
	}
	for p, w := range want {
		if got[p] != w {
			t.Errorf("%s/%s = %q, want %q", dir, p, got[p], w)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, MarkerName)); err != nil {
		t.Errorf("no marker: %v", err)
	}
}

func one(t *testing.T, s State) Target {
	t.Helper()
	if len(s.Targets) != 1 {
		t.Fatalf("targets = %+v, want one", s.Targets)
	}
	return s.Targets[0]
}

// With neither ~/.claude nor ~/.agents, the skill goes to ~/.agents/skills,
// the directory that is not one agent's own.
func TestNoAgentDirectoryUsesAgents(t *testing.T) {
	home := t.TempDir()
	want := filepath.Join(home, ".agents", "skills", "demo")

	s := Inspect(opts(home, v1, "v1"))
	if tg := one(t, s); tg.Path != want || tg.Kind != KindNone || tg.Changed || tg.Error != "" {
		t.Fatalf("inspect = %+v", tg)
	}
	if l := listing(t, home); len(l) != 1 {
		t.Fatalf("inspect changed the home dir: %v", l)
	}

	s = Install(opts(home, v1, "v1"))
	if tg := one(t, s); tg.Path != want || tg.Kind != KindInstalled || !tg.Changed || tg.Error != "" {
		t.Fatalf("install = %+v", tg)
	}
	if s.Failed() {
		t.Fatal("Failed() after a clean install")
	}
	sameFiles(t, want, v1)
	if _, err := os.Lstat(filepath.Join(home, ".claude")); !os.IsNotExist(err) {
		t.Fatalf("made ~/.claude: %v", err)
	}
}

func TestOnlyClaudeInstalled(t *testing.T) {
	home := t.TempDir()
	mkdir(t, filepath.Join(home, ".claude"))
	s := Install(opts(home, v1, "v1"))
	tg := one(t, s)
	if tg.Path != filepath.Join(home, ".claude", "skills", "demo") || tg.Kind != KindInstalled || !tg.Changed {
		t.Fatalf("install = %+v", tg)
	}
	sameFiles(t, tg.Path, v1)
	if _, err := os.Lstat(filepath.Join(home, ".agents")); !os.IsNotExist(err) {
		t.Fatalf("made ~/.agents: %v", err)
	}
}

// A ~/.claude that is a link to a dotfiles checkout counts.
func TestClaudeDirectoryIsALink(t *testing.T) {
	home := t.TempDir()
	real := filepath.Join(home, "dotfiles", "claude")
	mkdir(t, real)
	if err := os.Symlink(real, filepath.Join(home, ".claude")); err != nil {
		t.Fatal(err)
	}
	tg := one(t, Install(opts(home, v1, "v1")))
	if tg.Kind != KindInstalled || !tg.Changed {
		t.Fatalf("install = %+v", tg)
	}
	sameFiles(t, filepath.Join(real, "skills", "demo"), v1)
}

func TestBothInstalled(t *testing.T) {
	home := t.TempDir()
	mkdir(t, filepath.Join(home, ".claude"))
	mkdir(t, filepath.Join(home, ".agents"))
	s := Install(opts(home, v1, "v1"))
	if len(s.Targets) != 2 {
		t.Fatalf("targets = %+v", s.Targets)
	}
	for i, root := range []string{".claude", ".agents"} {
		tg := s.Targets[i]
		if tg.Path != filepath.Join(home, root, "skills", "demo") || tg.Kind != KindInstalled || !tg.Changed {
			t.Fatalf("target %d = %+v", i, tg)
		}
		sameFiles(t, tg.Path, v1)
	}
}

func TestInstallAgainChangesNothing(t *testing.T) {
	home := t.TempDir()
	Install(opts(home, v1, "v1"))
	before := listing(t, home)
	tg := one(t, Install(opts(home, v1, "v1")))
	if tg.Kind != KindInstalled || tg.Changed || tg.Error != "" {
		t.Fatalf("second install = %+v", tg)
	}
	if after := listing(t, home); strings.Join(after, " ") != strings.Join(before, " ") {
		t.Fatalf("listing changed:\n%v\n%v", before, after)
	}
}

// A copy an older allmyram wrote is replaced whole: files the new skill
// does not have are gone, and nothing is left beside it.
func TestOutdatedCopyIsReplaced(t *testing.T) {
	home := t.TempDir()
	Install(opts(home, v1, "v1"))
	dir := filepath.Join(home, ".agents", "skills", "demo")

	if tg := one(t, Inspect(opts(home, v2, "v2"))); tg.Kind != KindOutdated || tg.Changed {
		t.Fatalf("inspect = %+v", tg)
	}
	sameFiles(t, dir, v1)

	tg := one(t, Install(opts(home, v2, "v2")))
	if tg.Kind != KindInstalled || !tg.Changed || tg.Error != "" {
		t.Fatalf("install = %+v", tg)
	}
	sameFiles(t, dir, v2)
	if e := entries(t, filepath.Dir(dir)); len(e) != 1 || e[0] != "demo" {
		t.Fatalf("skills dir holds %v, want only demo", e)
	}
}

func entries(t *testing.T, dir string) []string {
	t.Helper()
	es, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range es {
		names = append(names, e.Name())
	}
	return names
}

func TestFileModes(t *testing.T) {
	home := t.TempDir()
	tg := one(t, Install(opts(home, v1, "v1")))
	for _, p := range []string{"", "sub"} {
		fi, err := os.Stat(filepath.Join(tg.Path, p))
		if err != nil || fi.Mode().Perm() != 0o755 {
			t.Errorf("%q: %v, %v; want a 0755 directory", p, fi.Mode(), err)
		}
	}
	for _, p := range []string{"SKILL.md", "sub/deep.md"} {
		fi, err := os.Stat(filepath.Join(tg.Path, p))
		if err != nil || fi.Mode().Perm() != 0o644 {
			t.Errorf("%q: %v, %v; want 0644", p, fi.Mode(), err)
		}
	}
}

// A developer who linked the repository's copy keeps the link.
func TestLinkIsLeftAlone(t *testing.T) {
	home := t.TempDir()
	checkout := filepath.Join(home, "src", "allmyram", "skills", "demo")
	write(t, filepath.Join(checkout, "SKILL.md"), "from the checkout\n")
	link := filepath.Join(home, ".claude", "skills", "demo")
	mkdir(t, filepath.Dir(link))
	if err := os.Symlink(checkout, link); err != nil {
		t.Fatal(err)
	}
	before := listing(t, home)
	s := Install(opts(home, v1, "v1"))
	tg := one(t, s)
	if tg.Kind != KindLink || tg.PointsTo != checkout || tg.Changed || tg.Error != "" || s.Failed() {
		t.Fatalf("install = %+v", tg)
	}
	if after := listing(t, home); strings.Join(after, " ") != strings.Join(before, " ") {
		t.Fatalf("listing changed:\n%v\n%v", before, after)
	}
}

// Anything allmyram did not write, or that was changed since, is refused
// and left as it is, with a way forward in the error.
func TestOthersAreRefused(t *testing.T) {
	cases := map[string]func(t *testing.T, home, dir string){
		"a directory without the marker": func(t *testing.T, home, dir string) {
			write(t, filepath.Join(dir, "SKILL.md"), "someone's own\n")
		},
		"a regular file": func(t *testing.T, home, dir string) {
			write(t, dir, "a file\n")
		},
		"an edited copy": func(t *testing.T, home, dir string) {
			Install(opts(home, v1, "v1"))
			write(t, filepath.Join(dir, "SKILL.md"), "edited\n")
		},
		"a copy with a file added": func(t *testing.T, home, dir string) {
			Install(opts(home, v1, "v1"))
			write(t, filepath.Join(dir, "notes.md"), "mine\n")
		},
		"a copy with a file removed": func(t *testing.T, home, dir string) {
			Install(opts(home, v1, "v1"))
			os.Remove(filepath.Join(dir, "reference.md"))
		},
		"a copy with a link inside": func(t *testing.T, home, dir string) {
			Install(opts(home, v1, "v1"))
			os.Symlink("/etc/hosts", filepath.Join(dir, "hosts"))
		},
		"a copy with an unreadable marker": func(t *testing.T, home, dir string) {
			Install(opts(home, v1, "v1"))
			write(t, filepath.Join(dir, MarkerName), "not a marker\n")
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			dir := filepath.Join(home, ".agents", "skills", "demo")
			setup(t, home, dir)
			before := listing(t, home)
			for _, s := range []State{Inspect(opts(home, v2, "v2")), Install(opts(home, v2, "v2"))} {
				tg := one(t, s)
				if tg.Kind != KindOther || tg.Changed || !s.Failed() {
					t.Fatalf("state = %+v", tg)
				}
				if !strings.Contains(tg.Error, dir) || !strings.Contains(tg.Error, "mv ") {
					t.Fatalf("error %q does not name the path and a way forward", tg.Error)
				}
			}
			if after := listing(t, home); strings.Join(after, " ") != strings.Join(before, " ") {
				t.Fatalf("listing changed:\n%v\n%v", before, after)
			}
		})
	}
}

// One refused target does not stop the other.
func TestOneRefusedOtherInstalled(t *testing.T) {
	home := t.TempDir()
	mkdir(t, filepath.Join(home, ".agents"))
	write(t, filepath.Join(home, ".claude", "skills", "demo", "SKILL.md"), "someone's own\n")
	s := Install(opts(home, v1, "v1"))
	if len(s.Targets) != 2 || s.Targets[0].Kind != KindOther || s.Targets[1].Kind != KindInstalled || !s.Targets[1].Changed {
		t.Fatalf("targets = %+v", s.Targets)
	}
	if !s.Failed() {
		t.Fatal("Failed() is false with a refusal")
	}
}

func TestSkillsDirIsAFile(t *testing.T) {
	home := t.TempDir()
	write(t, filepath.Join(home, ".agents", "skills"), "not a dir\n")
	tg := one(t, Install(opts(home, v1, "v1")))
	if tg.Error == "" || tg.Changed {
		t.Fatalf("install = %+v", tg)
	}
}

// A marker that is a named pipe is refused without being opened, which
// would block.
func TestMarkerThatIsAPipeIsRefused(t *testing.T) {
	home := t.TempDir()
	Install(opts(home, v1, "v1"))
	dir := filepath.Join(home, ".agents", "skills", "demo")
	os.Remove(filepath.Join(dir, MarkerName))
	if err := syscall.Mkfifo(filepath.Join(dir, MarkerName), 0o644); err != nil {
		t.Fatal(err)
	}
	done := make(chan Target, 1)
	go func() { done <- one(t, Inspect(opts(home, v1, "v1"))) }()
	select {
	case tg := <-done:
		if tg.Kind != KindOther || tg.Error == "" {
			t.Fatalf("inspect = %+v", tg)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("inspect blocked on the pipe")
	}
}

// An empty directory the owner added is a change, so the copy is not
// replaced.
func TestAddedEmptyDirectoryIsAChange(t *testing.T) {
	home := t.TempDir()
	Install(opts(home, v1, "v1"))
	dir := filepath.Join(home, ".agents", "skills", "demo")
	mkdir(t, filepath.Join(dir, "notes"))
	if tg := one(t, Install(opts(home, v2, "v2"))); tg.Kind != KindOther || tg.Changed {
		t.Fatalf("install = %+v", tg)
	}
	if _, err := os.Stat(filepath.Join(dir, "notes")); err != nil {
		t.Fatal(err)
	}
}

// An agent directory that cannot be looked at is reported, not taken for
// absent, and the ~/.agents fallback is not used.
func TestUnreadableAgentDirectoryIsReported(t *testing.T) {
	home := t.TempDir()
	locked := filepath.Join(home, "locked")
	mkdir(t, filepath.Join(locked, "claude"))
	if err := os.Symlink(filepath.Join(locked, "claude"), filepath.Join(home, ".claude")); err != nil {
		t.Fatal(err)
	}
	skipAsRoot(t)
	if err := os.Chmod(locked, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(locked, 0o755) })
	s := Install(opts(home, v1, "v1"))
	tg := one(t, s)
	if tg.Path != filepath.Join(home, ".claude", "skills", "demo") || tg.Error == "" || tg.Changed || !s.Failed() {
		t.Fatalf("install = %+v", tg)
	}
	if _, err := os.Lstat(filepath.Join(home, ".agents")); !os.IsNotExist(err) {
		t.Fatalf("made ~/.agents: %v", err)
	}
}

// The place to move a refused target to is free, so the suggested mv
// neither clobbers an earlier backup nor moves into it, and the command is
// quoted for a home with a space.
func TestMoveToIsFreeAndQuoted(t *testing.T) {
	home := filepath.Join(t.TempDir(), "some one")
	dir := filepath.Join(home, ".agents", "skills", "demo")
	write(t, dir, "a file\n")
	write(t, dir+".old", "an earlier backup\n")
	tg := one(t, Inspect(opts(home, v1, "v1")))
	if tg.Kind != KindOther || tg.MoveTo != dir+".old-2" {
		t.Fatalf("inspect = %+v", tg)
	}
	if want := "mv '" + dir + "' '" + dir + ".old-2'"; !strings.Contains(tg.Error, want) {
		t.Fatalf("error %q lacks %q", tg.Error, want)
	}
	if tg := one(t, Install(opts(home, v1, "v1"))); tg.MoveTo != dir+".old-2" {
		t.Fatalf("install = %+v", tg)
	}
	if b, _ := os.ReadFile(dir + ".old"); string(b) != "an earlier backup\n" {
		t.Fatalf("backup now %q", b)
	}
}

func TestShellQuote(t *testing.T) {
	for in, want := range map[string]string{
		"/Users/a/.claude/skills/x": "/Users/a/.claude/skills/x",
		"/Users/some one/x":         "'/Users/some one/x'",
		"/it's":                     `'/it'\''s'`,
	} {
		if got := shellQuote(in); got != want {
			t.Errorf("shellQuote(%q) = %q, want %q", in, got, want)
		}
	}
}

// A copy changed between the look and the replace is moved back, not
// deleted.
func TestCopyChangedBeforeReplaceIsKept(t *testing.T) {
	home := t.TempDir()
	o := opts(home, v1, "v1")
	Install(o)
	dir := filepath.Join(home, ".agents", "skills", "demo")
	inspected, why := ourCopy(dir)
	if why != "" {
		t.Fatal(why)
	}
	write(t, filepath.Join(dir, "SKILL.md"), "edited meanwhile\n")

	want, _ := sums(v2)
	published, err := opts(home, v2, "v2").write(dir, want, inspected)
	if published || err == nil || !strings.Contains(err.Error(), "changed") {
		t.Fatalf("write = %v, %v", published, err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "SKILL.md")); string(b) != "edited meanwhile\n" {
		t.Fatalf("SKILL.md now %q", b)
	}
	if e := entries(t, filepath.Dir(dir)); len(e) != 1 {
		t.Fatalf("skills dir holds %v", e)
	}
}

// When the new copy is in place but the old one cannot be removed, the
// target is installed and the error names what is left.
func TestOldCopyThatCannotBeRemoved(t *testing.T) {
	home := t.TempDir()
	Install(opts(home, v1, "v1"))
	dir := filepath.Join(home, ".agents", "skills", "demo")
	skipAsRoot(t)
	if err := os.Chmod(filepath.Join(dir, "sub"), 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		filepath.WalkDir(filepath.Dir(dir), func(p string, d fs.DirEntry, err error) error {
			if err == nil && d.IsDir() {
				os.Chmod(p, 0o755)
			}
			return nil
		})
	})
	tg := one(t, Install(opts(home, v2, "v2")))
	if tg.Kind != KindInstalled || !tg.Changed || !strings.Contains(tg.Error, ".demo.old-") {
		t.Fatalf("install = %+v", tg)
	}
	sameFiles(t, dir, v2)
}

// skipAsRoot skips a test that needs permissions to deny root, who
// bypasses them.
func skipAsRoot(t *testing.T) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("runs as root, which file modes do not stop")
	}
}

// A ~/.claude that is a link to something gone is reported, and ~/.agents
// is not used in its place.
func TestDanglingAgentLinkIsReported(t *testing.T) {
	home := t.TempDir()
	if err := os.Symlink(filepath.Join(home, "gone"), filepath.Join(home, ".claude")); err != nil {
		t.Fatal(err)
	}
	s := Install(opts(home, v1, "v1"))
	tg := one(t, s)
	if tg.Path != filepath.Join(home, ".claude", "skills", "demo") || tg.Kind != KindOther || tg.Error == "" || !s.Failed() {
		t.Fatalf("install = %+v", tg)
	}
	if _, err := os.Lstat(filepath.Join(home, ".agents")); !os.IsNotExist(err) {
		t.Fatalf("made ~/.agents: %v", err)
	}
}

// With no free path to suggest, the error suggests no mv.
func TestNoFreeMoveTo(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, ".agents", "skills", "demo")
	write(t, dir, "a file\n")
	write(t, dir+".old", "x")
	for n := 2; n < 1000; n++ {
		write(t, fmt.Sprintf("%s.old-%d", dir, n), "x")
	}
	// The thousandth name is still tried.
	if tg := one(t, Inspect(opts(home, v1, "v1"))); tg.MoveTo != dir+".old-1000" {
		t.Fatalf("inspect = %+v, want .old-1000", tg)
	}
	write(t, dir+".old-1000", "x")
	tg := one(t, Inspect(opts(home, v1, "v1")))
	if tg.Kind != KindOther || tg.MoveTo != "" || strings.Contains(tg.Error, "mv ") || tg.Error == "" {
		t.Fatalf("inspect = %+v", tg)
	}
}

// An outdated copy edited while the new one was built is reported as it
// now is, so nobody is told Install would replace it.
func TestInstallReinspectsAfterAConcurrentChange(t *testing.T) {
	home := t.TempDir()
	Install(opts(home, v1, "v1"))
	dir := filepath.Join(home, ".agents", "skills", "demo")
	o := opts(home, v2, "v2")
	o.beforeReplace = func() { write(t, filepath.Join(dir, "SKILL.md"), "edited meanwhile\n") }
	tg := one(t, Install(o))
	if tg.Kind != KindOther || tg.Changed || !strings.Contains(tg.Error, "changed while") || tg.MoveTo == "" ||
		!strings.Contains(tg.Error, "mv ") {
		t.Fatalf("install = %+v", tg)
	}
}
