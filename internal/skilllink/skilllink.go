// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

// Package skilllink installs a skill for coding agents, carried in the
// allmyram binary, into the owner's agent skill directories:
// ~/.claude/skills (Claude Code) and ~/.agents/skills (the directory that is
// not one agent's own). It writes the files out, since a release has no
// checkout to link to, with a marker recording what it wrote. It replaces
// only a copy that marker shows it wrote and that nobody changed since;
// anything else, a symlink included, it leaves alone.
package skilllink

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// MarkerName is the file in an installed copy that lists what link-skill
// wrote there: a first line naming the writer, then one line for each file,
// its SHA-256 in hex, two spaces and its slash path, as sha256sum prints.
const MarkerName = ".allmyram-skill"

// markerHeader begins the marker's first line.
const markerHeader = "allmyram link-skill"

// What a target holds.
const (
	KindNone      = "none"      // nothing
	KindInstalled = "installed" // this binary's copy
	KindOutdated  = "outdated"  // a copy another allmyram wrote, unchanged since
	KindLink      = "link"      // a symlink, left alone
	KindOther     = "other"     // anything else, left alone
)

// Options says which skill to install, and where home is.
type Options struct {
	Home    string
	Name    string // the skill's directory name
	Skill   fs.FS  // its files, rooted at its directory
	Version string // the version of allmyram that carries it
}

// State is what link-skill found, and did, at each target.
type State struct {
	Skill   string   `json:"skill"`
	Version string   `json:"version"`
	Targets []Target `json:"targets"`
}

// Target is one place the skill goes.
type Target struct {
	Path     string `json:"path"`
	Kind     string `json:"kind"`
	PointsTo string `json:"points_to,omitempty"`
	Changed  bool   `json:"changed"`
	Error    string `json:"error"`
}

// Failed reports whether any target was refused or failed.
func (s State) Failed() bool {
	for _, t := range s.Targets {
		if t.Error != "" {
			return true
		}
	}
	return false
}

// Inspect reports what is at each target, changing nothing.
func Inspect(o Options) State {
	return o.each(func(t *Target, want map[string]string) {})
}

// Install writes the skill to each target that holds nothing or an
// outdated copy, and reports each.
func Install(o Options) State {
	return o.each(func(t *Target, want map[string]string) {
		if t.Kind != KindNone && t.Kind != KindOutdated {
			return
		}
		if err := o.write(t.Path, want); err != nil {
			t.Error = fmt.Sprintf("install %s: %v", t.Path, err)
			return
		}
		t.Kind, t.Changed = KindInstalled, true
	})
}

// each inspects every target, then calls act on those inspected without
// error.
func (o Options) each(act func(t *Target, want map[string]string)) State {
	s := State{Skill: o.Name, Version: o.Version, Targets: []Target{}}
	want, err := sums(o.Skill)
	for _, path := range o.targets() {
		t := Target{Path: path}
		if err != nil {
			t.Error = fmt.Sprintf("read the skill inside allmyram: %v", err)
		} else {
			o.inspect(&t, want)
		}
		if t.Error == "" {
			act(&t, want)
		}
		s.Targets = append(s.Targets, t)
	}
	return s
}

// targets is ~/.claude/skills/NAME and ~/.agents/skills/NAME, each when its
// agent directory exists, or ~/.agents/skills/NAME alone when neither does.
func (o Options) targets() []string {
	var out []string
	for _, agent := range []string{".claude", ".agents"} {
		if fi, err := os.Stat(filepath.Join(o.Home, agent)); err == nil && fi.IsDir() {
			out = append(out, filepath.Join(o.Home, agent, "skills", o.Name))
		}
	}
	if len(out) == 0 {
		out = append(out, filepath.Join(o.Home, ".agents", "skills", o.Name))
	}
	return out
}

// inspect sets t's kind from what is at its path.
func (o Options) inspect(t *Target, want map[string]string) {
	fi, err := os.Lstat(t.Path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		t.Kind = KindNone
		return
	case err != nil:
		t.Kind, t.Error = KindOther, err.Error()
		return
	case fi.Mode()&fs.ModeSymlink != 0:
		t.Kind = KindLink
		t.PointsTo, _ = os.Readlink(t.Path)
		return
	}
	written, why := ourCopy(t.Path, fi)
	switch {
	case why != "":
		t.Kind = KindOther
		t.Error = fmt.Sprintf("%s %s, so link-skill leaves it alone; move it aside (mv %s %s.old) and run link-skill again",
			t.Path, why, t.Path, t.Path)
	case maps.Equal(written, want):
		t.Kind = KindInstalled
	default:
		t.Kind = KindOutdated
	}
}

// ourCopy returns what the marker in dir says link-skill wrote, when dir
// holds exactly that, unchanged; otherwise it says why dir is not ours.
func ourCopy(dir string, fi fs.FileInfo) (map[string]string, string) {
	if !fi.IsDir() {
		return nil, "is not a directory"
	}
	marker, err := os.ReadFile(filepath.Join(dir, MarkerName))
	if err != nil {
		return nil, "was not written by link-skill"
	}
	written, ok := parseMarker(marker)
	if !ok {
		return nil, "has a " + MarkerName + " that link-skill cannot read"
	}
	found, err := sums(os.DirFS(dir))
	if err != nil {
		return nil, "holds something other than plain files"
	}
	delete(found, MarkerName)
	if !maps.Equal(found, written) {
		return nil, "was changed after link-skill wrote it"
	}
	return written, ""
}

// sums is the SHA-256 of every file under root, by slash path. It fails on
// anything that is neither a directory nor a regular file.
func sums(root fs.FS) (map[string]string, error) {
	out := map[string]string{}
	err := fs.WalkDir(root, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("%s is not a regular file", p)
		}
		b, err := fs.ReadFile(root, p)
		if err != nil {
			return err
		}
		h := sha256.Sum256(b)
		out[p] = hex.EncodeToString(h[:])
		return nil
	})
	return out, err
}

func marker(version string, files map[string]string) []byte {
	var b bytes.Buffer
	fmt.Fprintf(&b, "%s %s\n", markerHeader, version)
	for _, p := range slices.Sorted(maps.Keys(files)) {
		fmt.Fprintf(&b, "%s  %s\n", files[p], p)
	}
	return b.Bytes()
}

func parseMarker(b []byte) (map[string]string, bool) {
	sc := bufio.NewScanner(bytes.NewReader(b))
	if !sc.Scan() || !strings.HasPrefix(sc.Text(), markerHeader+" ") {
		return nil, false
	}
	out := map[string]string{}
	for sc.Scan() {
		sum, p, ok := strings.Cut(sc.Text(), "  ")
		if !ok || len(sum) != sha256.Size*2 || p == "" {
			return nil, false
		}
		out[p] = sum
	}
	return out, sc.Err() == nil
}

// write puts the skill at path: built in a hidden directory beside it,
// then renamed into place, so an agent never reads half a skill. An
// outdated copy at path is renamed aside first and removed after.
func (o Options) write(path string, files map[string]string) (err error) {
	parent := filepath.Dir(path)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp(parent, "."+o.Name+".new-")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			os.RemoveAll(tmp)
		}
	}()
	if err := os.CopyFS(tmp, o.Skill); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(tmp, MarkerName), marker(o.Version, files), 0o644); err != nil {
		return err
	}
	// MkdirTemp makes 0700, CopyFS writes what the embedded FS reports
	// (0444); a skill directory is the owner's ordinary files.
	if err := filepath.WalkDir(tmp, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return os.Chmod(p, 0o755)
		}
		return os.Chmod(p, 0o644)
	}); err != nil {
		return err
	}

	// An outdated copy moves into a fresh hidden directory of its own, so
	// the name it moves to is free (APFS will not rename over even an
	// empty directory).
	holder := ""
	if _, err := os.Lstat(path); err == nil {
		if holder, err = os.MkdirTemp(parent, "."+o.Name+".old-"); err != nil {
			return err
		}
		if err := os.Rename(path, filepath.Join(holder, o.Name)); err != nil {
			os.Remove(holder)
			return err
		}
	}
	if err := os.Rename(tmp, path); err != nil {
		if holder != "" {
			os.Rename(filepath.Join(holder, o.Name), path)
			os.Remove(holder)
		}
		return err
	}
	if holder != "" {
		return os.RemoveAll(holder)
	}
	return nil
}
