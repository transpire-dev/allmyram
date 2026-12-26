// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

// Package compose builds a job.Job from a repo's Compose files: the job
// service, run with the caller's command, plus every service it depends on,
// as `docker compose run SERVICE CMD` does. It loads the files with
// compose-go, the library and version nerdctl compose uses, so discovery,
// override merging, profiles and interpolation match nerdctl, except that
// nothing on the laptop the snapshot leaves out is read: not the process
// environment, and not a Compose file, .env or env_file that git ignores.
package compose

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/compose-spec/compose-go/v2/cli"
	"github.com/compose-spec/compose-go/v2/consts"
	"github.com/compose-spec/compose-go/v2/errdefs"
	"github.com/compose-spec/compose-go/v2/types"
	"github.com/sirupsen/logrus"

	"allmyram.org/internal/snapshot"
	"allmyram.org/job"
)

// DefaultService is the job service's name when Options.Service is empty.
const DefaultService = "job"

// allmyramFileNames are the allmyram override files, loaded last when they
// sit beside discovered Compose files, in order of preference.
var allmyramFileNames = []string{"compose.allmyram.yaml", "compose.allmyram.yml"}

// Options says where to find the Compose files and which service to run.
type Options struct {
	Dir, RepoTop string   // discovery starts at Dir and stops at RepoTop
	Files        []string // replaces discovery when set; relative paths are from Dir
	Service      string   // "" means "job"
	Command      []string // replaces the job service's command
	WorkingDir   *string  // replaces the job service's working_dir: clean, relative to RepoTop, "" for the top; nil keeps Compose's
	// Env is the interpolation environment, which the project's .env fills
	// in. nil means an empty one, but for COMPOSE_FILE and
	// COMPOSE_PATH_SEPARATOR, which choose the files and come from the
	// process environment. The rest of the process environment is never
	// read: it is the laptop's, and holds its secrets.
	Env map[string]string
}

// Result is the job Load built, the service it came from, the Compose files
// it read in load order, and the warnings to show the user.
type Result struct {
	Job      job.Job
	Service  string // Options.Service, or DefaultService when that is empty
	Files    []string
	Warnings []string
}

// ErrNoCompose means no Compose files were found inside the repo.
var ErrNoCompose = errors.New("compose: no Compose files found")

// ServiceNotFoundError means the Compose files have no service by the
// requested name.
type ServiceNotFoundError struct {
	Service string
	Files   []string
	Skipped []string // discovered files left out because git ignores them
}

func (e *ServiceNotFoundError) Error() string {
	msg := fmt.Sprintf("compose: no service %q in %s", e.Service, strings.Join(e.Files, ", "))
	if len(e.Skipped) > 0 {
		msg += "; " + IgnoredNote(e.Skipped)
	}
	return msg
}

// IgnoredNote says that git ignores files, so allmyram did not read them,
// naming them as given.
func IgnoredNote(files []string) string {
	if len(files) == 1 {
		return files[0] + " is ignored by git, so allmyram did not read it"
	}
	return strings.Join(files, ", ") + " are ignored by git, so allmyram did not read them"
}

// Problem is one reason a service can't run as Compose describes it.
type Problem struct {
	Service, Field, Reason string
}

func (p Problem) String() string {
	return fmt.Sprintf("service %s: %s: %s", p.Service, p.Field, p.Reason)
}

// RefusalError lists every problem found in the selected services, so the
// caller sees all of them at once.
type RefusalError struct {
	Problems []Problem
}

func (e *RefusalError) Error() string {
	lines := make([]string, len(e.Problems))
	for i, p := range e.Problems {
		lines[i] = p.String()
	}
	return strings.Join(lines, "\n")
}

// Load builds the job from the Compose files opts finds or names. It
// refuses what job.Validate would refuse in what the Compose files supply,
// but the job is not validated: its Image may be empty and its Limits are
// zero, for the caller to fill in before calling Validate, and the job
// service's image and entrypoint are left to Validate, since flags can
// replace them.
//
// compose-go's own warnings (it logs them through logrus) are gathered into
// Result.Warnings instead of reaching stderr. On an error, including a
// *RefusalError, Load still returns the Files and Warnings it gathered
// before stopping, so the caller can show the warnings beside the error;
// the Result's Job is then zero.
func Load(ctx context.Context, opts Options) (res Result, err error) {
	if opts.RepoTop == "" {
		return Result{}, errors.New("compose: RepoTop is required")
	}

	top := resolvePath(opts.RepoTop)
	files, discovered, err := composeFiles(opts, top, &res.Warnings)
	if err != nil {
		return res, err
	}
	// A Compose file git ignores is not in the snapshot, so its values
	// would reach the job only by being read here. One that discovery
	// finds is skipped, as the project's .env is; one that is named is
	// refused, by checkReferences, as an ignored env_file is.
	var skipped []string
	if discovered {
		for _, f := range files {
			ignored, err := snapshot.Ignored(ctx, top, f)
			if err != nil {
				return res, fmt.Errorf("compose: %s: %w", f, err)
			}
			if ignored {
				skipped = append(skipped, f)
				res.Warnings = append(res.Warnings, f+" is ignored by git, so allmyram does not read it")
				continue
			}
			res.Files = append(res.Files, f)
		}
		if len(res.Files) == 0 {
			return res, fmt.Errorf("compose: no Compose file to read: %s", IgnoredNote(skipped))
		}
	} else {
		res.Files = files
	}

	if err := checkReferences(ctx, res.Files, discovered, opts.RepoTop, top); err != nil {
		return res, err
	}
	// compose-go reads the .env beside the first file unasked; one git
	// ignores is skipped, as the snapshot skips it. The one checked here is
	// named to compose-go, so it looks for no other.
	dotEnv := filepath.Join(filepath.Dir(res.Files[0]), ".env")
	info, err := os.Stat(dotEnv)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return res, fmt.Errorf("compose: %w", err)
	}
	if err == nil && !info.IsDir() {
		ignored, err := snapshot.Ignored(ctx, top, dotEnv)
		if err != nil {
			return res, fmt.Errorf("compose: %s: %w", dotEnv, err)
		}
		if ignored {
			res.Warnings = append(res.Warnings, dotEnv+" is ignored by git, so allmyram does not read it")
			dotEnv = ""
		}
	} else {
		dotEnv = ""
	}
	var project *types.Project
	withCapturedLogs(&res.Warnings, func() {
		project, err = loadProject(ctx, res.Files, opts.Env, dotEnv)
	})
	if err != nil {
		return res, err
	}

	name := opts.Service
	if name == "" {
		name = DefaultService
	}
	if _, ok := project.Services[name]; !ok {
		return res, &ServiceNotFoundError{Service: name, Files: res.Files, Skipped: skipped}
	}
	// Only the selected services run, so only their env_files are read,
	// and only once each is known to be inside the repo.
	withCapturedLogs(&res.Warnings, func() {
		project, err = project.WithSelectedServices([]string{name})
	})
	if err != nil {
		return res, fmt.Errorf("compose: %w", err)
	}
	services, err := selectServices(project, name)
	if err != nil {
		return res, err
	}
	var problems []Problem
	for _, svc := range services {
		found, err := checkEnvFiles(ctx, svc, top)
		if err != nil {
			return res, err
		}
		problems = append(problems, found...)
	}
	if len(problems) == 0 {
		withCapturedLogs(&res.Warnings, func() {
			project, err = project.WithServicesEnvironmentResolved(false)
		})
		if err != nil {
			return res, fmt.Errorf("compose: %w", err)
		}
		if services, err = selectServices(project, name); err != nil {
			return res, err
		}
	}

	pads, padProblems := mapVolumes(project.Volumes, services, name)
	for _, svc := range services {
		sc := fieldScope{isJob: svc.Name == name}
		if sc.isJob {
			sc.pads = pads
		}
		warnings, found := checkFields(svc, sc)
		res.Warnings = append(res.Warnings, warnings...)
		problems = append(problems, found...)
	}
	problems = append(problems, checkPorts(services)...)
	problems = append(problems, padProblems...)
	j, found := translate(services, name, opts.Command, opts.WorkingDir)
	problems = append(problems, found...)
	problems = append(problems, checkJob(services, name, pads)...)
	if len(problems) > 0 {
		return res, &RefusalError{Problems: problems}
	}
	j.Pads = pads
	res.Job, res.Service = j, name
	return res, nil
}

// logMu serializes Loads' use of logrus's standard logger, which is global.
var logMu sync.Mutex

// warningHook gathers the warnings and errors logged through logrus.
type warningHook struct{ warnings *[]string }

func (h warningHook) Levels() []logrus.Level {
	return []logrus.Level{logrus.ErrorLevel, logrus.WarnLevel}
}

func (h warningHook) Fire(e *logrus.Entry) error {
	*h.warnings = append(*h.warnings, e.Message)
	return nil
}

// captureLogs sends what compose-go logs through logrus's standard logger
// into warnings instead of its output (stderr, unless changed), and returns
// the function that puts the logger back as it was. Anything else logging
// through the standard logger meanwhile is captured too.
func captureLogs(warnings *[]string) (restore func()) {
	logMu.Lock()
	logger := logrus.StandardLogger()
	out := logger.Out
	hooks := logger.ReplaceHooks(logrus.LevelHooks{})
	logger.AddHook(warningHook{warnings})
	logger.SetOutput(io.Discard)
	return func() {
		logger.SetOutput(out)
		logger.ReplaceHooks(hooks)
		logMu.Unlock()
	}
}

// withCapturedLogs runs fn while captureLogs redirects logrus's standard
// logger into warnings, holding logMu only for the duration of fn.
func withCapturedLogs(warnings *[]string, fn func()) {
	restore := captureLogs(warnings)
	defer restore()
	fn()
}

// composeFiles returns the absolute paths of the Compose files to load, in
// load order: opts.Files when set; otherwise the files COMPOSE_FILE names,
// as nerdctl and Docker honour it; otherwise what compose-go's discovery
// finds from opts.Dir plus an allmyram override beside them; discovered
// says it was the last. Every file, after following symlinks, must be
// inside the repo.
func composeFiles(opts Options, top string, warnings *[]string) (files []string, discovered bool, err error) {
	if len(opts.Files) > 0 {
		for _, f := range opts.Files {
			if !filepath.IsAbs(f) {
				f = filepath.Join(opts.Dir, f)
			}
			files = append(files, filepath.Clean(f))
		}
		return files, false, checkInside(files, opts.RepoTop, top)
	}

	// compose-go reads COMPOSE_FILE from the interpolation environment;
	// with it unset, its discovery walks up from Dir to the root, only
	// looking at file names.
	var po *cli.ProjectOptions
	withCapturedLogs(warnings, func() {
		po, err = cli.NewProjectOptions(nil,
			cli.WithWorkingDirectory(opts.Dir),
			envOption(discoveryEnv(opts.Env)),
			cli.WithConfigFileEnv,
			cli.WithDefaultConfigPath,
		)
	})
	if err != nil {
		return nil, false, fmt.Errorf("compose: %w", err)
	}
	files = po.ConfigPaths
	if _, fromEnv := po.Environment[consts.ComposeFilePath]; fromEnv {
		if slices.Contains(files, "-") {
			return nil, false, errors.New("compose: COMPOSE_FILE names standard input, which allmyram doesn't read")
		}
		return files, false, checkInside(files, opts.RepoTop, top)
	}

	// Whatever discovery finds above RepoTop belongs to another project,
	// and finding it means the repo itself has none. Where a file sits is
	// its directory's place, before the file's own symlink is followed.
	if len(files) == 0 || !inside(top, resolvePath(filepath.Dir(files[0]))) {
		return nil, false, ErrNoCompose
	}
	dir := filepath.Dir(files[0])
	for _, name := range allmyramFileNames {
		f := filepath.Join(dir, name)
		if fileExists(f) {
			files = append(files, f)
			break
		}
	}
	return files, true, checkInside(files, opts.RepoTop, top)
}

// checkInside refuses any of files that, after following symlinks, is not
// inside the repo: its contents would be sent with the job. repoTop is the
// repo's top level as given, for the message, and top is it resolved.
func checkInside(files []string, repoTop, top string) error {
	for _, f := range files {
		if !inside(top, resolvePath(f)) {
			return fmt.Errorf("compose: %s is outside the repository %s", f, repoTop)
		}
	}
	return nil
}

// discoveryEnv is the environment that chooses the Compose files: env, or
// when that is nil the variables that choose them in the process
// environment.
func discoveryEnv(env map[string]string) map[string]string {
	if env != nil {
		return env
	}
	env = map[string]string{}
	for _, k := range []string{consts.ComposeFilePath, consts.ComposePathSeparator} {
		if v, ok := os.LookupEnv(k); ok {
			env[k] = v
		}
	}
	return env
}

// envOption gives compose-go env as its environment; nil is an empty one.
func envOption(env map[string]string) cli.ProjectOptionsFn {
	pairs := make([]string, 0, len(env))
	for k, v := range env {
		pairs = append(pairs, k+"="+v)
	}
	return cli.WithEnv(pairs)
}

// loadProject loads files as nerdctl compose does, with every profile
// enabled so that selection follows only depends_on. env is the
// interpolation environment; nil means an empty one. dotEnv, unless "",
// is the project's .env, which fills in what env lacks. Services'
// environments are left unresolved, for Load to resolve only those it
// selects, and label_file is never read: allmyram ignores labels.
func loadProject(ctx context.Context, files []string, env map[string]string, dotEnv string) (*types.Project, error) {
	opts := []cli.ProjectOptionsFn{envOption(env)}
	if dotEnv != "" {
		opts = append(opts, cli.WithEnvFiles(dotEnv), cli.WithDotEnv)
	}
	opts = append(opts,
		cli.WithProfiles([]string{"*"}),
		cli.WithoutEnvironmentResolution,
		cli.WithoutLabelsResolution,
	)
	po, err := cli.NewProjectOptions(files, opts...)
	if err != nil {
		return nil, fmt.Errorf("compose: %w", err)
	}
	project, err := po.LoadProject(ctx)
	if err != nil {
		if m := noImage.FindStringSubmatch(err.Error()); m != nil && errors.Is(err, errdefs.ErrInvalid) {
			return nil, fmt.Errorf("compose: service %s has no image; every service needs image: or build: (a provider: service needs neither), and every service the job runs needs image: (--image can only replace the job service's)", m[1])
		}
		return nil, fmt.Errorf("compose: %w", err)
	}
	return project, nil
}

// noImage matches compose-go's refusal of a service with neither an image
// nor a build (loader/validate.go in v2.17.0), capturing the quoted service
// name. compose-go returns it only as text wrapping errdefs.ErrInvalid.
var noImage = regexp.MustCompile(`^service ("(?:[^"\\]|\\.)*") has neither an image nor a build context specified`)

// checkEnvFiles refuses env_file entries outside the repo or ignored by
// git: their contents would be sent with the job, though the snapshot
// leaves them out. It runs before compose-go reads them. An env_file that
// doesn't exist sends nothing (compose-go refuses it when it resolves the
// environment, unless it is optional), so it is skipped: resolvePath could
// not resolve its symlinks to compare with top.
func checkEnvFiles(ctx context.Context, svc types.ServiceConfig, top string) ([]Problem, error) {
	var problems []Problem
	for _, f := range svc.EnvFiles {
		if _, err := os.Stat(f.Path); errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if !inside(top, resolvePath(f.Path)) {
			problems = append(problems, Problem{Service: svc.Name, Field: "env_file",
				Reason: f.Path + " is outside the repository"})
			continue
		}
		ignored, err := snapshot.Ignored(ctx, top, f.Path)
		if err != nil {
			return nil, fmt.Errorf("compose: service %s: env_file %s: %w", svc.Name, f.Path, err)
		}
		if ignored {
			problems = append(problems, Problem{Service: svc.Name, Field: "env_file",
				Reason: f.Path + " is ignored by git, so it is not in the snapshot and allmyram won't send its values"})
		}
	}
	return problems, nil
}

// resolvePath returns p absolute, with symlinks resolved when it exists, so
// that paths reached through different links compare equal.
func resolvePath(p string) string {
	if abs, err := filepath.Abs(p); err == nil {
		p = abs
	}
	if real, err := filepath.EvalSymlinks(p); err == nil {
		return real
	}
	return filepath.Clean(p)
}

// inside reports whether p is top or beneath it. Both are resolved paths.
func inside(top, p string) bool {
	rel, err := filepath.Rel(top, p)
	return err == nil && filepath.IsLocal(rel)
}

// fileExists reports whether f exists and is not a directory.
func fileExists(f string) bool {
	info, err := os.Stat(f)
	return err == nil && !info.IsDir()
}
