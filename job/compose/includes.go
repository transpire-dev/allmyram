// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package compose

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"go.yaml.in/yaml/v4"

	"allmyram.org/internal/snapshot"
)

// checkReferences refuses any file the Compose files would pull in through
// include (its files, env_file and project_directory) or extends.file, or
// any .env compose-go reads unasked, that lies outside the repo after
// following symlinks, following those
// references through every file they name. compose-go doesn't report the
// files it reads this way, so this reads the raw YAML before compose-go
// does. Interpolation isn't applied here, so a reference that uses it is
// refused: allmyram can't tell where it leads. Any of files, or a Compose
// file an include or extends names, or an include's env_file or .env, that
// git ignores is refused too: the snapshot leaves it out, so its values
// would reach the job only by being read here on the laptop. The project's
// own .env, and Compose files discovery finds, are Load's to skip when git
// ignores them.
func checkReferences(ctx context.Context, files []string, discovered bool, repoTop, top string) error {
	c := referenceChecker{ctx: ctx, repoTop: repoTop, top: top, discovered: discovered, seen: map[string]bool{}}
	for _, f := range files {
		if err := c.file("", "", f, nil); err != nil {
			return err
		}
	}
	// compose-go reads the project's .env, beside the first file, unasked.
	return c.dotEnv(files[0], filepath.Dir(files[0]))
}

type referenceChecker struct {
	ctx          context.Context
	repoTop, top string
	discovered   bool // files came from discovery, and Load has already checked them
	seen         map[string]bool
}

// file refuses the Compose file f when git ignores it, and checks the
// references in it. from is the file naming f, and kind the reference, ""
// for one the user named. Relative references in f resolve from its
// directory, or, for a file included with a project_directory, possibly
// from that; both are checked.
func (c *referenceChecker) file(from, kind, f string, extraBases []string) error {
	real := resolvePath(f)
	if c.seen[real] {
		return nil
	}
	c.seen[real] = true
	if from != "" || !c.discovered {
		if err := c.notIgnored(from, kind, f); err != nil {
			return err
		}
	}
	data, err := os.ReadFile(f)
	if errors.Is(err, os.ErrNotExist) {
		return nil // compose-go reports it
	}
	if err != nil {
		return fmt.Errorf("compose: %w", err)
	}
	var model map[string]any
	if yaml.Unmarshal(data, &model) != nil {
		return nil // compose-go reports the syntax error
	}
	bases := append([]string{filepath.Dir(f)}, extraBases...)

	includes, _ := model["include"].([]any)
	for _, inc := range includes {
		var paths, envFiles []string
		var projectDir string
		switch v := inc.(type) {
		case string:
			paths = []string{v}
		case map[string]any:
			paths = stringList(v["path"])
			envFiles = stringList(v["env_file"])
			projectDir, _ = v["project_directory"].(string)
		}
		var nestedBases []string
		if projectDir != "" {
			dirs, err := c.resolve(f, "include project_directory", projectDir, bases)
			if err != nil {
				return err
			}
			nestedBases = dirs
		}
		for _, e := range envFiles {
			targets, err := c.resolve(f, "include env_file", e, bases)
			if err != nil {
				return err
			}
			for _, t := range targets {
				if err := c.notIgnored(f, "include env_file", t); err != nil {
					return err
				}
			}
		}
		// An include that names no env_file reads the .env in its project
		// directory: project_directory, or else its first file's directory.
		projectDirs := nestedBases
		for i, p := range paths {
			targets, err := c.resolve(f, "include", p, bases)
			if err != nil {
				return err
			}
			for _, t := range targets {
				if err := c.file(f, "include", t, nestedBases); err != nil {
					return err
				}
				if i == 0 && projectDir == "" {
					projectDirs = append(projectDirs, filepath.Dir(t))
				}
			}
		}
		if len(envFiles) == 0 {
			for _, dir := range projectDirs {
				if err := c.dotEnv(f, dir); err != nil {
					return err
				}
				if err := c.notIgnored(f, "include .env", filepath.Join(dir, ".env")); err != nil {
					return err
				}
			}
		}
	}

	for _, section := range []string{"services", "jobs"} {
		services, _ := model[section].(map[string]any)
		for _, name := range sortedKeys(services) {
			svc, _ := services[name].(map[string]any)
			ext, _ := svc["extends"].(map[string]any)
			ref, ok := ext["file"].(string)
			if !ok {
				continue
			}
			targets, err := c.resolve(f, "extends", ref, bases)
			if err != nil {
				return err
			}
			for _, t := range targets {
				if err := c.file(f, "extends", t, nil); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// dotEnv refuses the .env in dir, which compose-go reads without being
// asked, when it leads outside the repo. from is the file that makes
// compose-go read it, for the message. compose-go skips a .env that doesn't
// exist or isn't a file, and so does this.
func (c *referenceChecker) dotEnv(from, dir string) error {
	f := filepath.Join(dir, ".env")
	if !fileExists(f) || inside(c.top, resolvePath(f)) {
		return nil
	}
	return fmt.Errorf("compose: %s: .env %s is outside the repository %s", from, f, c.repoTop)
}

// notIgnored refuses the file p, which compose-go reads, when git ignores
// it. from is the file that makes compose-go read it and kind names the
// reference, for the message; from is "" for a file the user named. A file
// that doesn't exist sends nothing and is skipped.
func (c *referenceChecker) notIgnored(from, kind, p string) error {
	if !fileExists(p) {
		return nil
	}
	what := p
	if from != "" {
		what = from + ": " + kind + " " + p
	}
	ignored, err := snapshot.Ignored(c.ctx, c.top, p)
	if err != nil {
		return fmt.Errorf("compose: %s: %w", what, err)
	}
	if ignored {
		return fmt.Errorf("compose: %s is ignored by git, so it is not in the snapshot and allmyram won't send its values", what)
	}
	return nil
}

// resolve returns ref resolved from each of bases, refusing it when it
// uses interpolation or any resolution lies outside the repo. from is the
// file declaring it and kind names the reference, for the message.
func (c *referenceChecker) resolve(from, kind, ref string, bases []string) ([]string, error) {
	if strings.Contains(ref, "$") {
		return nil, fmt.Errorf("compose: %s: %s %q uses interpolation, so allmyram can't check it is inside the repository",
			from, kind, ref)
	}
	var out []string
	for _, base := range bases {
		p := ref
		if !filepath.IsAbs(p) {
			p = filepath.Join(base, p)
		}
		p = filepath.Clean(p)
		if !inside(c.top, resolvePath(p)) {
			return nil, fmt.Errorf("compose: %s: %s %s is outside the repository %s", from, kind, p, c.repoTop)
		}
		out = append(out, p)
	}
	return out, nil
}

// stringList reads a YAML value that is a string or a list of strings.
func stringList(v any) []string {
	switch v := v.(type) {
	case string:
		return []string{v}
	case []any:
		var out []string
		for _, s := range v {
			if s, ok := s.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}
