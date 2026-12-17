// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

// Package clilink makes ~/.local/bin/allmyram a link to the running binary
// and reports what is there, so the Mac app can offer to install its bundled
// command line tool and say whether the owner's shell will find it.
package clilink

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// Name is the command's file name.
const Name = "allmyram"

// ErrTranslocated is returned when the running binary is inside an app that
// macOS is running from a temporary read-only copy; a link to it would break
// on the next launch.
var ErrTranslocated = errors.New("Hoard is running from a temporary location macOS made because it was opened from Downloads or a disk image; move Hoard to Applications first, then open it from there")

// ErrRegularFile is returned when a regular file, not a link, is already
// where the link would go.
var ErrRegularFile = errors.New("a file that is not a link is already there; use --replace to replace it")

// Options say where to look and what to link to.
type Options struct {
	Dir     string                   // where the link goes; ~/.local/bin by default
	Self    string                   // the running binary, symlinks resolved
	PATH    string                   // the login shell's PATH; "" when unknown
	PATHErr string                   // why PATH is unknown, when it is
	Version func(path string) string // "v0.1.3", or "unknown"; 5 s limit in the real one
	// RereadPATH reads the login shell's PATH again. Link calls it after
	// making Dir, since a shell's profile often adds a directory to PATH
	// only when it exists. nil keeps PATH as given.
	RereadPATH func() (path, reason string)
}

// Installed is what is at Path.
type Installed struct {
	Kind     string `json:"kind"` // none, link, broken or file
	PointsTo string `json:"points_to,omitempty"`
	Version  string `json:"version,omitempty"`
}

// Shadow is another allmyram earlier on PATH than Dir.
type Shadow struct {
	Path    string `json:"path"`
	Version string `json:"version"`
}

// State is what link-cli found or made. The command fills SelfVersion and
// Error, which the package does not know.
type State struct {
	Path              string    `json:"path"`
	Self              string    `json:"self"`
	SelfVersion       string    `json:"self_version"`
	Installed         Installed `json:"installed"`
	LinksHere         bool      `json:"links_here"`
	OnPath            *bool     `json:"on_path,omitempty"`
	PathUnknownReason string    `json:"path_unknown_reason"`
	ShadowedBy        []Shadow  `json:"shadowed_by"`
	Changed           bool      `json:"changed"`
	Error             string    `json:"error"`
}

// Inspect reports the state without changing anything.
func Inspect(o Options) (State, error) {
	o = absoluteDir(o)
	s, err := readInstalled(o)
	if err != nil {
		return s, err
	}
	scan(o, &s)
	return s, nil
}

// readInstalled reports what is at the link path, without looking at PATH.
func readInstalled(o Options) (State, error) {
	path := filepath.Join(o.Dir, Name)
	s := State{Path: path, Self: o.Self, ShadowedBy: []Shadow{}}

	fi, err := os.Lstat(path)
	switch {
	case err == nil:
	case errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR):
		s.Installed.Kind = "none"
		return s, nil
	default:
		s.Installed.Kind = "none"
		return s, fmt.Errorf("look at %s: %w", path, err)
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		s.Installed.PointsTo, _ = os.Readlink(path)
		if _, serr := os.Stat(path); serr != nil {
			s.Installed.Kind = "broken"
			return s, nil
		}
		s.Installed.Kind = "link"
	} else {
		s.Installed.Kind = "file"
	}
	s.Installed.Version = o.Version(path)
	// A file can be the running binary itself, when allmyram was copied to
	// the link path and run from there.
	s.LinksHere = sameFile(path, o.Self)
	return s, nil
}

// scan fills in what PATH says: whether Dir is on it and what comes first.
func scan(o Options, s *State) {
	if o.PATH == "" {
		s.PathUnknownReason = o.PATHErr
		return
	}
	s.OnPath, s.ShadowedBy = scanPATH(o)
}

// Link makes Path a link to Self and reports the state afterwards. It
// replaces a link to anything else, but a regular file only when replace is
// set. When Path is the running binary itself it changes nothing. On a
// refusal the state still describes what is there. PATH is scanned once, so
// each shadowing command is asked its version once.
func Link(o Options, replace bool) (State, error) {
	o = absoluteDir(o)
	s, err := readInstalled(o)
	if err != nil {
		return s, err
	}
	refuse := func(err error) (State, error) {
		scan(o, &s)
		return s, err
	}
	if strings.Contains(o.Self, "/AppTranslocation/") {
		return refuse(ErrTranslocated)
	}
	if s.Installed.Kind == "file" && s.LinksHere {
		return refuse(nil)
	}
	if s.Installed.Kind == "file" && !replace {
		return refuse(fmt.Errorf("%s: %w", s.Path, ErrRegularFile))
	}
	if s.Installed.Kind == "link" && s.Installed.PointsTo == o.Self {
		return refuse(nil)
	}
	if resolved(o.Self) == filepath.Join(resolved(o.Dir), Name) {
		return refuse(fmt.Errorf("%s: will not make a link to itself", s.Path))
	}
	_, statErr := os.Stat(o.Dir)
	madeDir := errors.Is(statErr, fs.ErrNotExist)
	if err := os.MkdirAll(o.Dir, 0o755); err != nil {
		return refuse(fmt.Errorf("make the directory %s: %w", o.Dir, err))
	}
	tmp := filepath.Join(o.Dir, fmt.Sprintf(".%s.%d.tmp", Name, os.Getpid()))
	os.Remove(tmp)
	if err := os.Symlink(o.Self, tmp); err != nil {
		return refuse(fmt.Errorf("link %s: %w", s.Path, err))
	}
	if err := os.Rename(tmp, s.Path); err != nil {
		os.Remove(tmp)
		return refuse(fmt.Errorf("link %s: %w", s.Path, err))
	}
	if madeDir && o.RereadPATH != nil {
		o.PATH, o.PATHErr = o.RereadPATH()
	}
	after, err := readInstalled(o)
	after.Changed = true
	scan(o, &after)
	return after, err
}

// absoluteDir makes Dir absolute, so the link path compares rightly with
// Self, which is absolute: a relative Dir such as "." can name Self's own
// directory.
func absoluteDir(o Options) Options {
	if d, err := filepath.Abs(o.Dir); err == nil {
		o.Dir = d
	}
	return o
}

// scanPATH says whether Dir is on PATH and lists the other allmyram
// commands in earlier entries.
func scanPATH(o Options) (*bool, []Shadow) {
	dir := filepath.Clean(o.Dir)
	shadows := []Shadow{}
	seen := map[string]bool{}
	// Two entries can be one directory, one through a symlink; its command
	// is asked its version once.
	versions := map[string]string{}
	for _, e := range filepath.SplitList(o.PATH) {
		if e == "" {
			continue
		}
		// A relative entry is relative to the working directory, which the
		// login shell that printed it shared.
		if a, err := filepath.Abs(e); err == nil {
			e = a
		}
		if e == dir {
			t := true
			return &t, shadows
		}
		p := filepath.Join(e, Name)
		if seen[p] {
			continue
		}
		seen[p] = true
		fi, err := os.Stat(p)
		if err != nil || !fi.Mode().IsRegular() || fi.Mode()&0o111 == 0 || sameFile(p, o.Self) {
			continue
		}
		// Keyed by directory, not by the command's target: commands in two
		// directories that link to one launcher may answer differently.
		key := filepath.Join(resolved(e), Name)
		v, ok := versions[key]
		if !ok {
			v = o.Version(p)
			versions[key] = v
		}
		shadows = append(shadows, Shadow{Path: p, Version: v})
	}
	f := false
	return &f, []Shadow{}
}

// resolved is p with symlinks resolved. Where p does not exist, its
// nearest existing parent is resolved and the rest kept as it is.
func resolved(p string) string {
	p = filepath.Clean(p)
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	parent := filepath.Dir(p)
	if parent == p {
		return p
	}
	return filepath.Join(resolved(parent), filepath.Base(p))
}

// sameFile reports whether a and b are the same file, by device and inode,
// so paths that differ only in case on a case-insensitive volume, or that
// reach the file through links, still match.
func sameFile(a, b string) bool {
	fa, err := os.Stat(a)
	if err != nil {
		return false
	}
	fb, err := os.Stat(b)
	if err != nil {
		return false
	}
	return os.SameFile(fa, fb)
}
