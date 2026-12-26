// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"allmyram.org/internal/skilllink"
	"allmyram.org/internal/version"
	"allmyram.org/skills"
)

func decodeSkillState(t *testing.T, out string) skilllink.State {
	t.Helper()
	var s skilllink.State
	if err := json.Unmarshal([]byte(out), &s); err != nil {
		t.Fatalf("output is not one JSON object: %v\n%s", err, out)
	}
	return s
}

// link-skill writes the skill the binary carries, every file of it, to the
// agent directory under HOME.
func TestLinkSkillJSONInstalls(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	os.Mkdir(filepath.Join(home, ".claude"), 0o755)
	code, out, errs := runCmd(t, "link-skill", "--json")
	if code != 0 || errs != "" {
		t.Fatalf("exit %d, stderr %q", code, errs)
	}
	s := decodeSkillState(t, out)
	dir := filepath.Join(home, ".claude", "skills", "using-allmyram")
	if s.Skill != "using-allmyram" || s.Version != version.Version() || len(s.Targets) != 1 ||
		s.Targets[0].Path != dir || s.Targets[0].Kind != skilllink.KindInstalled || !s.Targets[0].Changed {
		t.Fatalf("state = %+v", s)
	}
	err := fs.WalkDir(skills.UsingAllmyram(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		want, _ := fs.ReadFile(skills.UsingAllmyram(), p)
		got, err := os.ReadFile(filepath.Join(dir, p))
		if err != nil || string(got) != string(want) {
			t.Errorf("%s: not the embedded copy (%v)", p, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestLinkSkillCheckChangesNothing(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	code, out, _ := runCmd(t, "link-skill", "--check", "--json")
	s := decodeSkillState(t, out)
	if code != 0 || len(s.Targets) != 1 || s.Targets[0].Kind != skilllink.KindNone || s.Targets[0].Changed {
		t.Fatalf("exit %d, state %+v", code, s)
	}
	if es, _ := os.ReadDir(home); len(es) != 0 {
		t.Fatalf("--check made %v", es)
	}
}

func TestLinkSkillRefusalExitsOne(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	mine := filepath.Join(home, ".agents", "skills", "using-allmyram", "SKILL.md")
	os.MkdirAll(filepath.Dir(mine), 0o755)
	os.WriteFile(mine, []byte("mine"), 0o644)

	code, out, _ := runCmd(t, "link-skill", "--json")
	s := decodeSkillState(t, out)
	if code != 1 || s.Targets[0].Kind != skilllink.KindOther || s.Targets[0].Error == "" {
		t.Fatalf("exit %d, state %+v", code, s)
	}
	code, out, errs := runCmd(t, "link-skill")
	if code != 1 || !strings.Contains(out, "something else") || !strings.Contains(errs, "mv ") {
		t.Fatalf("exit %d, out %q, stderr %q", code, out, errs)
	}
	if b, _ := os.ReadFile(mine); string(b) != "mine" {
		t.Fatalf("SKILL.md now %q", b)
	}
}

func TestLinkSkillPlainOutput(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := filepath.Join(home, ".agents", "skills", "using-allmyram")
	cases := []struct{ args, want string }{
		{"--check", dir + ": not installed"},
		{"", dir + ": installed the skill from allmyram " + version.Version()},
		{"", dir + ": the skill from allmyram " + version.Version() + " is installed"},
	}
	for _, c := range cases {
		args := []string{"link-skill"}
		if c.args != "" {
			args = append(args, c.args)
		}
		code, out, errs := runCmd(t, args...)
		if code != 0 || errs != "" || strings.TrimSpace(out) != c.want {
			t.Fatalf("%v: exit %d, out %q, stderr %q; want %q", args, code, out, errs, c.want)
		}
	}
}

func TestLinkSkillPlainOutputLink(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	link := filepath.Join(home, ".claude", "skills", "using-allmyram")
	os.MkdirAll(filepath.Dir(link), 0o755)
	os.Symlink("/src/allmyram/skills/using-allmyram", link)
	code, out, _ := runCmd(t, "link-skill")
	want := link + ": a link to /src/allmyram/skills/using-allmyram, left alone"
	if code != 0 || strings.TrimSpace(out) != want {
		t.Fatalf("exit %d, out %q; want %q", code, out, want)
	}
}

func TestLinkSkillUsage(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	if code, _, _ := runCmd(t, "link-skill", "extra"); code != 2 {
		t.Fatalf("exit %d, want 2", code)
	}
}
