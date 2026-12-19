// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

// Package version reports the version a binary was built as. The version is
// the module version Go records when it builds: the tag at a clean tagged
// commit, otherwise a pseudo-version naming the commit (ending in +dirty
// when the tree was modified).
package version

import (
	"fmt"
	"regexp"
	"runtime"
	"runtime/debug"
	"strings"
)

// Version returns the module version this binary was built as, "(devel)"
// when the build recorded none, or "unknown" when it has no build info.
func Version() string {
	info, ok := debug.ReadBuildInfo()
	return fromBuildInfo(info, ok)
}

func fromBuildInfo(info *debug.BuildInfo, ok bool) string {
	if !ok || info == nil {
		return "unknown"
	}
	if info.Main.Version == "" {
		return "(devel)"
	}
	return info.Main.Version
}

// Line returns program and its version on one line, as the install summary
// names the version it installed.
func Line(program string) string {
	info, ok := debug.ReadBuildInfo()
	return line(program, info, ok)
}

func line(program string, info *debug.BuildInfo, ok bool) string {
	return program + " " + fromBuildInfo(info, ok)
}

// Describe returns the text of a program's --version: its version, the
// commit it was built from (when the build recorded one, marked when the
// tree was modified) and Go's version, one per line.
func Describe(program string) string {
	info, ok := debug.ReadBuildInfo()
	return describe(program, info, ok)
}

// Summary returns what Describe does, without the program, on one line:
// v0.1.3 (commit 7e5ca91a, go1.27.4).
func Summary() string {
	info, ok := debug.ReadBuildInfo()
	return summary(info, ok)
}

func summary(info *debug.BuildInfo, ok bool) string {
	lines := strings.Split(strings.TrimSpace(describe("", info, ok)), "\n")
	return lines[0] + " (" + strings.Join(lines[1:], ", ") + ")"
}

func describe(program string, info *debug.BuildInfo, ok bool) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s %s\n", program, fromBuildInfo(info, ok))
	goVersion := runtime.Version()
	if ok && info != nil {
		goVersion = info.GoVersion
		var revision string
		var modified bool
		for _, s := range info.Settings {
			switch s.Key {
			case "vcs.revision":
				revision = s.Value
			case "vcs.modified":
				modified = s.Value == "true"
			}
		}
		if revision != "" {
			fmt.Fprintf(&b, "commit %s", revision)
			if modified {
				b.WriteString(" (modified)")
			}
			b.WriteString("\n")
		}
	}
	fmt.Fprintf(&b, "%s\n", goVersion)
	return b.String()
}

// cantReadFormat is the message CantRead builds, and cantReadPattern finds
// it again in a message from a remote machine. Matching the program name and
// version keeps other "can't read" messages (a runner's unreadable run
// records, say) from getting advice to upgrade.
const cantReadFormat = "allmyram %s can't read %s: %w"

var cantReadPattern = regexp.MustCompile(`allmyram \S+ can't read `)

// CantRead is the error a receiver returns when it cannot decode a message
// from another machine: it names this binary's version and what it could not
// read, such as "the request", so the user knows which side to upgrade.
func CantRead(what string, err error) error {
	return fmt.Errorf(cantReadFormat, Version(), what, err)
}

// AddLocal adds this binary's version to a remote machine's CantRead message
// the laptop is about to show, so both versions are in front of the user.
// Any other message is returned unchanged.
func AddLocal(msg string) string {
	if !cantReadPattern.MatchString(msg) {
		return msg
	}
	return msg + "; this laptop runs allmyram " + Version() + ", so upgrade whichever is older"
}
