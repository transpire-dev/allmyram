// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

// Package skills carries the skills for coding agents in this directory
// inside the allmyram binary, so `allmyram link-skill` can install them
// from a release that has no checkout. go:embed reaches only files at or
// below its package's directory, hence this package here.
package skills

import (
	"embed"
	"io/fs"
)

// UsingAllmyramName is the skill's directory name, which is also the name
// an agent knows it by.
const UsingAllmyramName = "using-allmyram"

// all: keeps files whose names start with . or _, which go:embed otherwise
// leaves out.
//
//go:embed all:using-allmyram
var files embed.FS

// UsingAllmyram is the using-allmyram skill's files, rooted at its
// directory.
func UsingAllmyram() fs.FS {
	sub, err := fs.Sub(files, UsingAllmyramName)
	if err != nil {
		panic(err) // the embed directive guarantees the directory
	}
	return sub
}
