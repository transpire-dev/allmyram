// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"

	"allmyram.org/internal/skilllink"
	"allmyram.org/internal/version"
	"allmyram.org/skills"
)

// runLinkSkill writes the using-allmyram skill this binary carries into
// ~/.claude/skills and ~/.agents/skills, or with --check only reports what
// is there.
func runLinkSkill(args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("link-skill", "to install the using-allmyram skill for coding agents, carried in this binary, into ~/.claude/skills and ~/.agents/skills. It replaces only a copy it wrote itself; a link or anything else there is left alone.", stderr)
	check := fs.Bool("check", false, "only report; change nothing")
	asJSON := fs.Bool("json", false, "print one JSON object (see docs/reference/link-skill.md)")
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	home, err := os.UserHomeDir()
	if err != nil {
		fmt.Fprintf(stderr, "allmyram link-skill: %v\n", err)
		return 1
	}
	o := skilllink.Options{Home: home, Name: skills.UsingAllmyramName, Skill: skills.UsingAllmyram(), Version: version.Version()}
	var s skilllink.State
	if *check {
		s = skilllink.Inspect(o)
	} else {
		s = skilllink.Install(o)
	}

	if *asJSON {
		if err := json.NewEncoder(stdout).Encode(s); err != nil {
			fmt.Fprintf(stderr, "allmyram link-skill: %v\n", err)
			return 1
		}
	} else {
		for _, t := range s.Targets {
			fmt.Fprintf(stdout, "%s: %s\n", t.Path, describeSkillTarget(s, t))
			if t.Error != "" {
				fmt.Fprintf(stderr, "allmyram link-skill: %s\n", t.Error)
			}
		}
	}
	if s.Failed() {
		return 1
	}
	return 0
}

// describeSkillTarget is the plain line for one target.
func describeSkillTarget(s skilllink.State, t skilllink.Target) string {
	switch {
	case t.Kind == skilllink.KindInstalled && t.Changed:
		return "installed the skill from allmyram " + s.Version
	case t.Kind == skilllink.KindInstalled:
		return "the skill from allmyram " + s.Version + " is installed"
	case t.Kind == skilllink.KindNone && t.Error == "":
		return "not installed"
	case t.Kind == skilllink.KindNone:
		return "not installed, and could not install it"
	case t.Kind == skilllink.KindOutdated && t.Error == "":
		return "a copy from another allmyram, which link-skill replaces"
	case t.Kind == skilllink.KindOutdated:
		return "a copy from another allmyram, which could not be replaced"
	case t.Kind == skilllink.KindLink:
		return "a link to " + t.PointsTo + ", left alone"
	default:
		return "something else, left alone"
	}
}
