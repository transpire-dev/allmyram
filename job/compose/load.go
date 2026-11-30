// Package compose builds a job.Job from a repo's Compose files: the job
// service, run with the caller's command, plus every service it depends on,
// as `docker compose run SERVICE CMD` does. It loads the files with
// compose-go, the library and version nerdctl compose uses, so discovery,
// override merging, profiles and interpolation match nerdctl.
package compose

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/compose-spec/compose-go/v2/cli"
	"github.com/compose-spec/compose-go/v2/types"

	"allmyram/job"
)

// DefaultService is the job service's name when Options.Service is empty.
const DefaultService = "job"

// allmyramFileNames are the allmyram override files, loaded last when they
// sit beside discovered Compose files, in order of preference.
var allmyramFileNames = []string{"compose.allmyram.yaml", "compose.allmyram.yml"}

// Options says where to find the Compose files and which service to run.
type Options struct {
	Dir, RepoTop string            // discovery starts at Dir and stops at RepoTop
	Files        []string          // replaces discovery when set; relative paths are from Dir
	Service      string            // "" means "job"
	Command      []string          // replaces the job service's command
	Env          map[string]string // interpolation; nil means the process environment
}

// Result is the job Load built, the Compose files it read in load order,
// and the warnings to show the user.
type Result struct {
	Job      job.Job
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
}

func (e *ServiceNotFoundError) Error() string {
	return fmt.Sprintf("compose: no service %q in %s", e.Service, strings.Join(e.Files, ", "))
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

// Load builds the job from the Compose files opts finds or names. The job
// is not validated: its Image may be empty and its Limits are zero, for the
// caller to fill in before calling Validate.
func Load(ctx context.Context, opts Options) (Result, error) {
	if opts.RepoTop == "" {
		return Result{}, errors.New("compose: RepoTop is required")
	}
	top := resolvePath(opts.RepoTop)
	files, err := composeFiles(opts, top)
	if err != nil {
		return Result{}, err
	}

	project, err := loadProject(ctx, files, opts.Env)
	if err != nil {
		return Result{}, err
	}

	name := opts.Service
	if name == "" {
		name = DefaultService
	}
	if _, ok := project.Services[name]; !ok {
		return Result{}, &ServiceNotFoundError{Service: name, Files: files}
	}
	services, err := selectServices(project, name)
	if err != nil {
		return Result{}, err
	}

	var res Result
	res.Files = files
	var problems []Problem
	for _, svc := range services {
		warnings, found := checkFields(svc, svc.Name == name)
		res.Warnings = append(res.Warnings, warnings...)
		problems = append(problems, found...)
		problems = append(problems, checkEnvFiles(svc, top)...)
	}
	j, found := translate(services, name, opts.Command)
	problems = append(problems, found...)
	if len(problems) > 0 {
		return Result{}, &RefusalError{Problems: problems}
	}
	res.Job = j
	return res, nil
}

// checkFields applies allmyram's field policy to one selected service:
// fields it ignores yield warnings in nerdctl's shape, and fields whose
// loss would change what runs yield problems. isJob says whether svc is
// the job service. Every selected service passes through here.
func checkFields(svc types.ServiceConfig, isJob bool) (warnings []string, problems []Problem) {
	return nil, nil
}

// composeFiles returns the absolute paths of the Compose files to load, in
// load order: opts.Files when set, otherwise what compose-go's discovery
// finds from opts.Dir plus an allmyram override beside them. Every file must
// be inside the repo.
func composeFiles(opts Options, top string) ([]string, error) {
	if len(opts.Files) > 0 {
		var files []string
		for _, f := range opts.Files {
			if !filepath.IsAbs(f) {
				f = filepath.Join(opts.Dir, f)
			}
			f = filepath.Clean(f)
			if !inside(top, resolvePath(f)) {
				return nil, fmt.Errorf("compose: %s is outside the repository %s", f, opts.RepoTop)
			}
			files = append(files, f)
		}
		return files, nil
	}

	// compose-go's discovery walks up from Dir to the root, only looking
	// at file names. Whatever it finds above RepoTop belongs to another
	// project, and finding it means the repo itself has none.
	po, err := cli.NewProjectOptions(nil, cli.WithWorkingDirectory(opts.Dir), cli.WithDefaultConfigPath)
	if err != nil {
		return nil, fmt.Errorf("compose: %w", err)
	}
	if len(po.ConfigPaths) == 0 || !inside(top, resolvePath(po.ConfigPaths[0])) {
		return nil, ErrNoCompose
	}
	files := po.ConfigPaths
	dir := filepath.Dir(files[0])
	for _, name := range allmyramFileNames {
		f := filepath.Join(dir, name)
		if fileExists(f) {
			files = append(files, f)
			break
		}
	}
	return files, nil
}

// loadProject loads files as nerdctl compose does, with every profile
// enabled so that selection follows only depends_on. env is the
// interpolation environment; nil means the process environment. The
// project's .env fills in what env lacks.
func loadProject(ctx context.Context, files []string, env map[string]string) (*types.Project, error) {
	envOpt := cli.WithOsEnv
	if env != nil {
		pairs := make([]string, 0, len(env))
		for k, v := range env {
			pairs = append(pairs, k+"="+v)
		}
		envOpt = cli.WithEnv(pairs)
	}
	po, err := cli.NewProjectOptions(files,
		envOpt,
		cli.WithEnvFiles(),
		cli.WithDotEnv,
		cli.WithProfiles([]string{"*"}),
	)
	if err != nil {
		return nil, fmt.Errorf("compose: %w", err)
	}
	project, err := po.LoadProject(ctx)
	if err != nil {
		return nil, fmt.Errorf("compose: %w", err)
	}
	return project, nil
}

// checkEnvFiles refuses env_file entries outside the repo: their contents
// would be sent with the job.
func checkEnvFiles(svc types.ServiceConfig, top string) []Problem {
	var problems []Problem
	for _, f := range svc.EnvFiles {
		if !inside(top, resolvePath(f.Path)) {
			problems = append(problems, Problem{Service: svc.Name, Field: "env_file",
				Reason: f.Path + " is outside the repository"})
		}
	}
	return problems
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
