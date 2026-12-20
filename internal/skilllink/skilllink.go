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

	// beforeReplace, when set, runs after the new copy is built and before
	// anything at the target moves, so a test can change it meanwhile.
	beforeReplace func()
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
	// MoveTo is a free path to move an `other` target to, so the skill can
	// be installed; empty when there is none to suggest.
	MoveTo  string `json:"move_to,omitempty"`
	Changed bool   `json:"changed"`
	Error   string `json:"error"`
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
	return o.each(func(t *Target, want, inspected map[string]string) {})
}

// Install writes the skill to each target that holds nothing or an
// outdated copy, and reports each.
func Install(o Options) State {
	return o.each(func(t *Target, want, inspected map[string]string) {
		if t.Kind != KindNone && t.Kind != KindOutdated {
			return
		}
		published, err := o.write(t.Path, want, inspected)
		switch {
		case published:
			t.Kind, t.Changed = KindInstalled, true
		case err != nil:
			// Something changed while the new copy was built: say what
			// is there now, so nobody is told Install would replace it.
			now := Target{Path: t.Path}
			inspect(&now, want)
			*t = now
		}
		if err != nil {
			// Keep inspect's guidance, such as the mv to move it aside.
			msg := fmt.Sprintf("install %s: %v", t.Path, err)
			if t.Error != "" {
				msg += "; " + t.Error
			}
			t.Error = msg
		}
	})
}

// each inspects every target, then calls act on those inspected without
// error, with the skill's files and what the target's marker lists.
func (o Options) each(act func(t *Target, want, inspected map[string]string)) State {
	s := State{Skill: o.Name, Version: o.Version, Targets: []Target{}}
	want, err := sums(o.Skill)
	for _, t := range o.targets() {
		var inspected map[string]string
		switch {
		case t.Error != "":
		case err != nil:
			t.Error = fmt.Sprintf("read the skill inside allmyram: %v", err)
		default:
			inspected = inspect(&t, want)
		}
		if t.Error == "" {
			act(&t, want, inspected)
		}
		s.Targets = append(s.Targets, t)
	}
	return s
}

// targets is ~/.claude/skills/NAME and ~/.agents/skills/NAME, each when its
// agent directory exists, or ~/.agents/skills/NAME alone when neither does.
// An agent directory that cannot be looked at gives a target with the error.
func (o Options) targets() []Target {
	var out []Target
	for _, agent := range []string{".claude", ".agents"} {
		path := filepath.Join(o.Home, agent, "skills", o.Name)
		fi, err := os.Stat(filepath.Join(o.Home, agent))
		switch {
		case err == nil && fi.IsDir():
			out = append(out, Target{Path: path})
		case err != nil && !errors.Is(err, fs.ErrNotExist):
			out = append(out, Target{Path: path, Kind: KindOther, Error: err.Error()})
		case err != nil:
			// A link to something gone is the owner's set-up, broken.
			if _, lerr := os.Lstat(filepath.Join(o.Home, agent)); lerr == nil {
				out = append(out, Target{Path: path, Kind: KindOther,
					Error: fmt.Sprintf("%s is a link to something that is gone", filepath.Join(o.Home, agent))})
			}
		}
	}
	if len(out) == 0 {
		out = append(out, Target{Path: filepath.Join(o.Home, ".agents", "skills", o.Name)})
	}
	return out
}

// inspect sets t's kind from what is at its path, and returns what the
// marker of a copy link-skill wrote lists.
func inspect(t *Target, want map[string]string) map[string]string {
	fi, err := os.Lstat(t.Path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		t.Kind = KindNone
		return nil
	case err != nil:
		t.Kind, t.Error = KindOther, err.Error()
		return nil
	case fi.Mode()&fs.ModeSymlink != 0:
		t.Kind = KindLink
		t.PointsTo, _ = os.Readlink(t.Path)
		return nil
	}
	written, why := ourCopy(t.Path)
	switch {
	case why != "":
		t.Kind = KindOther
		t.MoveTo = freePath(t.Path + ".old")
		if t.MoveTo == "" {
			t.Error = fmt.Sprintf("%s %s, so link-skill leaves it alone; move it aside and run link-skill again", t.Path, why)
		} else {
			t.Error = fmt.Sprintf("%s %s, so link-skill leaves it alone; move it aside (mv %s %s) and run link-skill again",
				t.Path, why, shellQuote(t.Path), shellQuote(t.MoveTo))
		}
	case maps.Equal(written, want):
		t.Kind = KindInstalled
	default:
		t.Kind = KindOutdated
	}
	return written
}

// ourCopy returns what the marker in dir says link-skill wrote, when dir
// holds exactly that, unchanged; otherwise it says why dir is not ours.
func ourCopy(dir string) (map[string]string, string) {
	if fi, err := os.Lstat(dir); err != nil || !fi.IsDir() {
		return nil, "is not a directory"
	}
	// Only a regular file is read: a named pipe would block.
	markerPath := filepath.Join(dir, MarkerName)
	if fi, err := os.Lstat(markerPath); err != nil || !fi.Mode().IsRegular() {
		return nil, "was not written by link-skill"
	}
	marker, err := os.ReadFile(markerPath)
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
	if !maps.Equal(found, written) || hasOtherDirectory(dir, written) {
		return nil, "was changed after link-skill wrote it"
	}
	return written, ""
}

// hasOtherDirectory reports whether dir holds a directory that no file in
// written is under, such as an empty one the owner added.
func hasOtherDirectory(dir string, written map[string]string) bool {
	other := false
	fs.WalkDir(os.DirFS(dir), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.IsDir() || p == "." {
			return err
		}
		for f := range written {
			if strings.HasPrefix(f, p+"/") {
				return nil
			}
		}
		other = true
		return fs.SkipAll
	})
	return other
}

// freePath is path, or path-2, path-3 and so on, the first that is free.
func freePath(path string) string {
	for n := 1; n <= 1000; n++ {
		p := path
		if n > 1 {
			p = fmt.Sprintf("%s-%d", path, n)
		}
		if _, err := os.Lstat(p); errors.Is(err, fs.ErrNotExist) {
			return p
		}
	}
	return ""
}

// shellQuote is s as one shell word: as it is when it is only letters,
// digits and /._-, otherwise in single quotes.
func shellQuote(s string) string {
	plain := s != "" && strings.IndexFunc(s, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("/._-", r))
	}) < 0
	if plain {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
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
// outdated copy, whose marker listed inspected, is renamed aside first,
// checked again, and removed once the new copy is in place. published
// says whether the new copy is in place, which it can be with an error
// when the old one could not be removed.
func (o Options) write(path string, files, inspected map[string]string) (published bool, err error) {
	parent := filepath.Dir(path)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return false, err
	}
	tmp, err := os.MkdirTemp(parent, "."+o.Name+".new-")
	if err != nil {
		return false, err
	}
	defer func() {
		if !published {
			os.RemoveAll(tmp)
		}
	}()
	if err := os.CopyFS(tmp, o.Skill); err != nil {
		return false, err
	}
	if err := os.WriteFile(filepath.Join(tmp, MarkerName), marker(o.Version, files), 0o644); err != nil {
		return false, err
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
		return false, err
	}

	// An outdated copy moves into a fresh hidden directory of its own, so
	// the name it moves to is free (APFS will not rename over even an
	// empty directory). There it is checked again, since it was inspected
	// before the new copy was built: one changed meanwhile goes back.
	if o.beforeReplace != nil {
		o.beforeReplace()
	}
	holder := ""
	if inspected != nil {
		if holder, err = os.MkdirTemp(parent, "."+o.Name+".old-"); err != nil {
			return false, err
		}
		old := filepath.Join(holder, o.Name)
		if err := os.Rename(path, old); err != nil {
			os.Remove(holder)
			return false, err
		}
		if now, why := ourCopy(old); why != "" || !maps.Equal(now, inspected) {
			if err := os.Rename(old, path); err != nil {
				return false, fmt.Errorf("it changed while link-skill ran, and could not be moved back from %s: %w", old, err)
			}
			os.Remove(holder)
			return false, errors.New("it changed while link-skill ran, so it was left alone")
		}
	} else if _, err := os.Lstat(path); err == nil {
		return false, errors.New("something appeared there while link-skill ran, so it was left alone")
	}
	if err := os.Rename(tmp, path); err != nil {
		if holder != "" {
			old := filepath.Join(holder, o.Name)
			if rerr := os.Rename(old, path); rerr != nil {
				return false, fmt.Errorf("%w; the old copy could not be moved back from %s: %v", err, old, rerr)
			}
			os.Remove(holder)
		}
		return false, err
	}
	if holder != "" {
		if err := os.RemoveAll(holder); err != nil {
			return true, fmt.Errorf("installed, but the old copy is left in %s: %w", holder, err)
		}
	}
	return true, nil
}
