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
	path := filepath.Join(o.Dir, Name)
	s := State{Path: path, Self: o.Self, ShadowedBy: []Shadow{}}

	fi, err := os.Lstat(path)
	switch {
	case err == nil:
	case errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR):
		s.Installed.Kind = "none"
	default:
		s.Installed.Kind = "none"
		return s, fmt.Errorf("look at %s: %w", path, err)
	}
	if err == nil {
		if fi.Mode()&os.ModeSymlink != 0 {
			s.Installed.PointsTo, _ = os.Readlink(path)
			if _, serr := os.Stat(path); serr != nil {
				s.Installed.Kind = "broken"
			} else {
				s.Installed.Kind = "link"
				s.Installed.Version = o.Version(path)
				s.LinksHere = sameFile(path, o.Self)
			}
		} else {
			s.Installed.Kind = "file"
			s.Installed.Version = o.Version(path)
		}
	}

	if o.PATH == "" {
		s.PathUnknownReason = o.PATHErr
		return s, nil
	}
	s.OnPath, s.ShadowedBy = scanPATH(o)
	return s, nil
}

// Link makes Path a link to Self and reports the state afterwards. It
// replaces a link to anything else, but a regular file only when replace is
// set. On a refusal the state still describes what is there.
func Link(o Options, replace bool) (State, error) {
	s, err := Inspect(o)
	if err != nil {
		return s, err
	}
	if strings.Contains(o.Self, "/AppTranslocation/") {
		return s, ErrTranslocated
	}
	if s.Installed.Kind == "file" && !replace {
		return s, fmt.Errorf("%s: %w", s.Path, ErrRegularFile)
	}
	if s.Installed.Kind == "link" && s.Installed.PointsTo == o.Self {
		return s, nil
	}
	if err := os.MkdirAll(o.Dir, 0o755); err != nil {
		return s, fmt.Errorf("make the directory %s: %w", o.Dir, err)
	}
	tmp := filepath.Join(o.Dir, fmt.Sprintf(".%s.%d.tmp", Name, os.Getpid()))
	os.Remove(tmp)
	if err := os.Symlink(o.Self, tmp); err != nil {
		return s, fmt.Errorf("link %s: %w", s.Path, err)
	}
	if err := os.Rename(tmp, s.Path); err != nil {
		os.Remove(tmp)
		return s, fmt.Errorf("link %s: %w", s.Path, err)
	}
	after, err := Inspect(o)
	after.Changed = true
	return after, err
}

// scanPATH says whether Dir is on PATH and lists the other allmyram
// commands in earlier entries.
func scanPATH(o Options) (*bool, []Shadow) {
	dir := filepath.Clean(o.Dir)
	shadows := []Shadow{}
	seen := map[string]bool{}
	for _, e := range filepath.SplitList(o.PATH) {
		if e == "" {
			continue
		}
		e = filepath.Clean(e)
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
		shadows = append(shadows, Shadow{Path: p, Version: o.Version(p)})
	}
	f := false
	return &f, []Shadow{}
}

// sameFile reports whether a and b resolve to the same path.
func sameFile(a, b string) bool {
	ra, err := filepath.EvalSymlinks(a)
	if err != nil {
		return false
	}
	rb, err := filepath.EvalSymlinks(b)
	if err != nil {
		return false
	}
	return ra == rb
}
