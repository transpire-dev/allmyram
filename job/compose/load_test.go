// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package compose

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sirupsen/logrus"

	"allmyram.org/job"
)

// testdata returns the absolute path of a case directory under testdata.
func testdata(t *testing.T, elem ...string) string {
	t.Helper()
	p, err := filepath.Abs(filepath.Join(append([]string{"testdata"}, elem...)...))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// testRepo copies the case directory testdata/elem[0] to a new directory
// and makes elem, joined, below it a git repo of its own, as newGitRepo
// does, returning its path. Load asks git whether each Compose file is
// ignored, so a case needs a repo, and not the source tree's: that may be
// a copy with no .git, as on a test host, and the user's ignore rules
// apply in it.
func testRepo(t *testing.T, elem ...string) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), elem[0])
	if err := os.CopyFS(root, os.DirFS(testdata(t, elem[0]))); err != nil {
		t.Fatal(err)
	}
	return initGitRepo(t, filepath.Join(root, filepath.Join(elem[1:]...)))
}

// composeEnvVars are the process environment variables compose-go reads
// whatever the interpolation environment says, or reads from the process
// environment when Options.Env is nil.
var composeEnvVars = []string{"COMPOSE_FILE", "COMPOSE_PATH_SEPARATOR", "COMPOSE_DISABLE_ENV_FILE"}

func TestMain(m *testing.M) {
	// Isolate git and compose-go process environment once so tests can call
	// t.Parallel() without per-test t.Setenv. Tests that deliberately set
	// any of these variables via t.Setenv stay sequential.
	os.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	os.Setenv("GIT_CONFIG_SYSTEM", "/dev/null")
	for _, k := range []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_CONFIG"} {
		os.Unsetenv(k)
	}
	for _, k := range composeEnvVars {
		os.Unsetenv(k)
	}
	os.Exit(m.Run())
}

// load runs Load with an empty interpolation environment, so the test doesn't
// depend on the developer's. Process-level compose-go variables are cleared
// once in TestMain.
func load(t *testing.T, opts Options) (Result, error) {
	t.Helper()
	if opts.Env == nil {
		opts.Env = map[string]string{}
	}
	return Load(context.Background(), opts)
}

func mustLoad(t *testing.T, opts Options) Result {
	t.Helper()
	res, err := load(t, opts)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	return res
}

func serviceNames(j job.Job) []string {
	var names []string
	for _, s := range j.Services {
		names = append(names, s.Name)
	}
	return names
}

func findService(t *testing.T, j job.Job, name string) job.Service {
	t.Helper()
	for _, s := range j.Services {
		if s.Name == name {
			return s
		}
	}
	t.Fatalf("service %q not in job; have %v", name, serviceNames(j))
	return job.Service{}
}

func TestDiscovery(t *testing.T) {
	t.Parallel()
	t.Run("found from a subdirectory, with override and allmyram file", func(t *testing.T) {
		top := testRepo(t, "discovery")
		res := mustLoad(t, Options{Dir: filepath.Join(top, "sub"), RepoTop: top, Command: []string{"true"}})
		want := []string{
			filepath.Join(top, "docker-compose.yml"),
			filepath.Join(top, "compose.override.yaml"),
			filepath.Join(top, "compose.allmyram.yaml"),
		}
		if !slices.Equal(res.Files, want) {
			t.Errorf("Files = %v, want %v", res.Files, want)
		}
		if res.Job.Image != "allmyram:1" {
			t.Errorf("Image = %q, want the allmyram file's", res.Job.Image)
		}
		wantEnv := map[string]string{"FROM_BASE": "yes", "FROM_OVERRIDE": "yes"}
		if !reflect.DeepEqual(res.Job.Env, wantEnv) {
			t.Errorf("Env = %v, want %v", res.Job.Env, wantEnv)
		}
	})

	t.Run("nothing above RepoTop", func(t *testing.T) {
		top := testRepo(t, "above", "repo")
		_, err := load(t, Options{Dir: filepath.Join(top, "sub"), RepoTop: top, Command: []string{"true"}})
		if !errors.Is(err, ErrNoCompose) {
			t.Errorf("err = %v, want ErrNoCompose", err)
		}
	})

	t.Run("no files", func(t *testing.T) {
		top := testRepo(t, "empty")
		_, err := load(t, Options{Dir: top, RepoTop: top, Command: []string{"true"}})
		if !errors.Is(err, ErrNoCompose) {
			t.Errorf("err = %v, want ErrNoCompose", err)
		}
	})

	t.Run("Files replaces discovery, in order", func(t *testing.T) {
		top := testRepo(t, "explicit")
		res := mustLoad(t, Options{Dir: top, RepoTop: top, Files: []string{"first.yaml", "second.yaml"},
			Command: []string{"true"}})
		want := []string{filepath.Join(top, "first.yaml"), filepath.Join(top, "second.yaml")}
		if !slices.Equal(res.Files, want) {
			t.Errorf("Files = %v, want %v", res.Files, want)
		}
		if res.Job.Image != "second:1" {
			t.Errorf("Image = %q, want second:1 (the last file wins, and compose.allmyram.yaml is not read)", res.Job.Image)
		}
		if res.Job.Env["FROM_FIRST"] != "yes" {
			t.Errorf("Env = %v, want FROM_FIRST from the first file", res.Job.Env)
		}
	})
}

func TestPathsOutsideRepo(t *testing.T) {
	t.Parallel()
	top := testRepo(t, "outside", "repo")
	t.Run("Compose file", func(t *testing.T) {
		_, err := load(t, Options{Dir: top, RepoTop: top, Files: []string{"../other.yaml"}, Command: []string{"true"}})
		if err == nil || !strings.Contains(err.Error(), "outside the repository") {
			t.Fatalf("err = %v, want a Compose file outside the repository refused", err)
		}
	})
	t.Run("env_file", func(t *testing.T) {
		_, err := load(t, Options{Dir: top, RepoTop: top, Command: []string{"true"}})
		var refusal *RefusalError
		if !errors.As(err, &refusal) {
			t.Fatalf("err = %v, want *RefusalError", err)
		}
		want := []Problem{{Service: "job", Field: "env_file",
			Reason: filepath.Join(filepath.Dir(top), "shared.env") + " is outside the repository"}}
		if !reflect.DeepEqual(refusal.Problems, want) {
			t.Errorf("Problems = %+v, want %+v", refusal.Problems, want)
		}
	})
}

func TestSelection(t *testing.T) {
	t.Parallel()
	top := testRepo(t, "transpire")
	res := mustLoad(t, Options{Dir: top, RepoTop: top, Command: []string{"just", "check"}})
	j := res.Job

	got := serviceNames(j)
	if want := []string{"postgres", "spanner-emulator", "spanner-emulator-health"}; !slices.Equal(got, want) {
		t.Fatalf("services = %v, want %v", got, want)
	}
	// Each service comes after everything it depends on.
	pos := map[string]int{}
	for i, s := range j.Services {
		for _, d := range s.DependsOn {
			if _, ok := pos[d.Service]; !ok {
				t.Errorf("service %q comes before its dependency %q", s.Name, d.Service)
			}
		}
		pos[s.Name] = i
	}

	if j.Image != "registry.example/transpire-dev:2026-11" {
		t.Errorf("Image = %q", j.Image)
	}
	wantDeps := []job.Dependency{
		{Service: "postgres", Condition: job.ServiceHealthy},
		{Service: "spanner-emulator-health", Condition: job.ServiceHealthy},
	}
	if !reflect.DeepEqual(j.DependsOn, wantDeps) {
		t.Errorf("DependsOn = %+v, want %+v", j.DependsOn, wantDeps)
	}

	health := findService(t, j, "spanner-emulator-health")
	if want := []job.Dependency{{Service: "spanner-emulator", Condition: job.ServiceStarted}}; !reflect.DeepEqual(health.DependsOn, want) {
		t.Errorf("spanner-emulator-health DependsOn = %+v, want %+v", health.DependsOn, want)
	}
	wantCheck := &job.Healthcheck{
		Test:          []string{"CMD", "curl", "-fsS", "-o", "/dev/null", "http://spanner-emulator:9020/v1/projects/liveness-probe/instances"},
		Interval:      10 * time.Second,
		Timeout:       5 * time.Second,
		Retries:       5,
		StartPeriod:   20 * time.Second,
		StartInterval: 5 * time.Second,
	}
	if !reflect.DeepEqual(health.Healthcheck, wantCheck) {
		t.Errorf("spanner-emulator-health Healthcheck = %+v, want %+v", health.Healthcheck, wantCheck)
	}
	if health.Command == nil || !slices.Equal(*health.Command, []string{"sleep", "infinity"}) {
		t.Errorf("spanner-emulator-health Command = %v", health.Command)
	}
	// container_name equals the service name, so it adds no alias.
	if len(health.Aliases) != 0 {
		t.Errorf("spanner-emulator-health Aliases = %v, want none", health.Aliases)
	}

	emulator := findService(t, j, "spanner-emulator")
	if emulator.Image != "gcr.io/cloud-spanner-emulator/emulator:1.5.56" {
		t.Errorf("spanner-emulator Image = %q, want the override's", emulator.Image)
	}
	if emulator.Healthcheck != nil {
		t.Errorf("spanner-emulator Healthcheck = %+v, want nil", emulator.Healthcheck)
	}

	postgres := findService(t, j, "postgres")
	if !slices.Equal(postgres.Aliases, []string{"transpire-postgres"}) {
		t.Errorf("postgres Aliases = %v, want its container_name", postgres.Aliases)
	}
	wantEnv := map[string]string{"POSTGRES_USER": "transpire", "POSTGRES_PASSWORD": "transpire"}
	if !reflect.DeepEqual(postgres.Env, wantEnv) {
		t.Errorf("postgres Env = %v, want %v", postgres.Env, wantEnv)
	}
}

func TestMissingService(t *testing.T) {
	t.Parallel()
	top := testRepo(t, "transpire")
	_, err := load(t, Options{Dir: top, RepoTop: top, Service: "nope", Command: []string{"true"}})
	var notFound *ServiceNotFoundError
	if !errors.As(err, &notFound) {
		t.Fatalf("err = %v, want *ServiceNotFoundError", err)
	}
	want := ServiceNotFoundError{Service: "nope", Files: []string{
		filepath.Join(top, "docker-compose.yml"),
		filepath.Join(top, "compose.allmyram.yaml"),
	}}
	if !reflect.DeepEqual(*notFound, want) {
		t.Errorf("err = %+v, want %+v", *notFound, want)
	}
	for _, f := range want.Files {
		if !strings.Contains(err.Error(), f) {
			t.Errorf("message %q does not name %s", err, f)
		}
	}
}

func TestInterpolation(t *testing.T) {
	top := testRepo(t, "interp")
	t.Run("Env wins over .env", func(t *testing.T) {
		res := mustLoad(t, Options{Dir: top, RepoTop: top, Env: map[string]string{"TAG": "from-env"},
			Command: []string{"true"}})
		if res.Job.Image != "busybox:from-env" {
			t.Errorf("Image = %q, want busybox:from-env", res.Job.Image)
		}
		want := map[string]string{"FROM_DOTENV": "dotenv-value", "FROM_ENV_FILE": "env-file-value"}
		if !reflect.DeepEqual(res.Job.Env, want) {
			t.Errorf("Env = %v, want %v", res.Job.Env, want)
		}
	})
	t.Run(".env fills what Env lacks", func(t *testing.T) {
		res := mustLoad(t, Options{Dir: top, RepoTop: top, Command: []string{"true"}})
		if res.Job.Image != "busybox:from-dotenv" {
			t.Errorf("Image = %q, want busybox:from-dotenv", res.Job.Image)
		}
	})
	t.Run("COMPOSE_DISABLE_ENV_FILE in the process environment changes nothing", func(t *testing.T) {
		t.Setenv("COMPOSE_DISABLE_ENV_FILE", "true")
		res, err := Load(context.Background(), Options{Dir: top, RepoTop: top, Command: []string{"true"}})
		if err != nil {
			t.Fatal(err)
		}
		if res.Job.Image != "busybox:from-dotenv" {
			t.Errorf("Image = %q, want busybox:from-dotenv", res.Job.Image)
		}
	})
	t.Run("nil Env doesn't read the process environment", func(t *testing.T) {
		t.Setenv("TAG", "from-process")
		res, err := Load(context.Background(), Options{Dir: top, RepoTop: top, Command: []string{"true"}})
		if err != nil {
			t.Fatal(err)
		}
		if res.Job.Image != "busybox:from-dotenv" {
			t.Errorf("Image = %q, want busybox:from-dotenv", res.Job.Image)
		}
	})
}

// newGitRepo makes an empty git repo in a new directory and returns the
// directory, as Load is given in production. It ignores only what its own
// .gitignore says: git's global and system config are left out, and so is
// the global ignore file git reads without being configured to. A
// GIT_DIR or GIT_WORK_TREE the tests inherit, as from a git hook, is
// unset, so the repo is the directory's own, and so is GIT_CONFIG, which
// would send git config's writes to another file.
func newGitRepo(t *testing.T) string {
	t.Helper()
	return initGitRepo(t, t.TempDir())
}

// initGitRepo makes dir, which may exist, an empty git repo as newGitRepo
// does, and returns it. Git environment variables are isolated once in
// TestMain.
func initGitRepo(t *testing.T, dir string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"init", "-q"}, {"config", "core.excludesFile", "/dev/null"}} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	return dir
}

// Nothing from the laptop reaches the job unless the snapshot carries it
// or a flag sets it: the process environment is not read for interpolation
// or for a variable listed without a value, and neither is a .env that git
// ignores.
func TestLaptopEnvironmentNotRead(t *testing.T) {
	t.Setenv("LAPTOP_SECRET", "from-process")
	dir := newGitRepo(t)
	writeFile(t, filepath.Join(dir, ".gitignore"), ".env\n")
	writeFile(t, filepath.Join(dir, "compose.yaml"), `services:
  job:
    image: busybox:${TAG:-default}
    environment:
      - LAPTOP_SECRET
      - DOTENV_SECRET
      - INTERPOLATED=${LAPTOP_SECRET}-${DOTENV_SECRET}
`)
	writeFile(t, filepath.Join(dir, ".env"), "TAG=from-dotenv\nDOTENV_SECRET=from-dotenv\n")
	res, err := Load(context.Background(), Options{Dir: dir, RepoTop: dir, Command: []string{"true"}})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if res.Job.Image != "busybox:default" {
		t.Errorf("Image = %q, want busybox:default", res.Job.Image)
	}
	want := map[string]string{"INTERPOLATED": "-"}
	if !reflect.DeepEqual(res.Job.Env, want) {
		t.Errorf("Env = %v, want %v", res.Job.Env, want)
	}
	if !slices.ContainsFunc(res.Warnings, func(w string) bool { return strings.Contains(w, ".env") && strings.Contains(w, "ignore") }) {
		t.Errorf("Warnings = %q, want one saying the ignored .env was not read", res.Warnings)
	}
}

// A project .env that can't be looked at is an error, not taken for
// absent: interpolation would quietly go on without it.
func TestUnreadableDotEnvReported(t *testing.T) {
	t.Parallel()
	dir := newGitRepo(t)
	writeFile(t, filepath.Join(dir, "compose.yaml"), "services: {job: {image: a:1}}\n")
	locked := filepath.Join(dir, "locked")
	writeFile(t, filepath.Join(locked, "vars"), "TAG=1\n")
	if err := os.Symlink(filepath.Join(locked, "vars"), filepath.Join(dir, ".env")); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(locked, 0o755) })
	if _, err := os.Stat(filepath.Join(dir, ".env")); !errors.Is(err, fs.ErrPermission) {
		t.Skipf("a mode 0 directory doesn't stop this user (stat: %v)", err)
	}
	_, err := Load(context.Background(), Options{Dir: dir, RepoTop: dir, Command: []string{"true"}})
	if err == nil || !strings.Contains(err.Error(), ".env") {
		t.Errorf("err = %v, want the .env that can't be looked at reported", err)
	}
}

// An env_file that git ignores is not in the snapshot, so reading it on the
// laptop would send what the snapshot leaves out: Load refuses it, for a
// service and for an include.
func TestIgnoredEnvFileRefused(t *testing.T) {
	t.Parallel()
	for name, files := range map[string]map[string]string{
		"service env_file": {
			"compose.yaml": "services: {job: {image: a:1, env_file: [vars.secret.env]}}\n",
		},
		"include env_file": {
			"compose.yaml": "include: [{path: inc.yaml, env_file: vars.secret.env}]\nservices: {job: {image: a:1}}\n",
			"inc.yaml":     "services: {extra: {image: extra:1}}\n",
		},
		"include .env": {
			"compose.yaml": "include: [sub/inc.yaml]\nservices: {job: {image: a:1}}\n",
			"sub/inc.yaml": "services: {extra: {image: extra:1}}\n",
			"sub/.env":     "SECRET=from-dotenv\n",
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := newGitRepo(t)
			writeFile(t, filepath.Join(dir, ".gitignore"), ".env\n*.secret.env\n")
			writeFile(t, filepath.Join(dir, "vars.secret.env"), "SECRET=from-env-file\n")
			for f, content := range files {
				writeFile(t, filepath.Join(dir, f), content)
			}
			_, err := Load(context.Background(), Options{Dir: dir, RepoTop: dir, Command: []string{"true"}})
			if err == nil || !strings.Contains(err.Error(), "ignored by git") {
				t.Errorf("err = %v, want the env file refused as ignored by git", err)
			}
		})
	}
	t.Run("tracked despite .gitignore", func(t *testing.T) {
		// A tracked file is in the snapshot whatever .gitignore says.
		dir := newGitRepo(t)
		writeFile(t, filepath.Join(dir, ".gitignore"), "*.secret.env\n")
		writeFile(t, filepath.Join(dir, "compose.yaml"), "services: {job: {image: a:1, env_file: [vars.secret.env]}}\n")
		writeFile(t, filepath.Join(dir, "vars.secret.env"), "SECRET=tracked\n")
		if out, err := exec.Command("git", "-C", dir, "add", "-f", "vars.secret.env").CombinedOutput(); err != nil {
			t.Fatalf("git add: %v\n%s", err, out)
		}
		res, err := Load(context.Background(), Options{Dir: dir, RepoTop: dir, Command: []string{"true"}})
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		if res.Job.Env["SECRET"] != "tracked" {
			t.Errorf("Env = %v, want SECRET=tracked", res.Job.Env)
		}
	})
}

// gitAdd stages files in the repo at dir, even ones .gitignore matches.
func gitAdd(t *testing.T, dir string, files ...string) {
	t.Helper()
	args := append([]string{"-C", dir, "add", "-f", "--"}, files...)
	if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
		t.Fatalf("git add: %v\n%s", err, out)
	}
}

// A Compose file that git ignores is not in the snapshot, so its inline
// values would reach the job only by being read on the laptop. One that
// discovery finds is skipped with a warning, as the project's .env is; one
// the user or a Compose file names is refused, as an ignored env_file is.
func TestIgnoredComposeFile(t *testing.T) {
	const base = "services: {job: {image: a:1, environment: {FROM_BASE: 'yes'}}}\n"
	const secret = "services: {job: {environment: {SECRET: from-ignored-file}}}\n"
	// repo makes a repo that ignores *.local.yaml and the override and
	// allmyram file names, holding files.
	repo := func(t *testing.T, files map[string]string) string {
		t.Helper()
		dir := newGitRepo(t)
		writeFile(t, filepath.Join(dir, ".gitignore"),
			"*.local.yaml\ncompose.override.yaml\ncompose.allmyram.yaml\nignored/\n")
		for f, content := range files {
			writeFile(t, filepath.Join(dir, f), content)
		}
		return dir
	}
	wantSkipped := func(t *testing.T, res Result, file string) {
		t.Helper()
		if _, ok := res.Job.Env["SECRET"]; ok {
			t.Errorf("Env = %v, want nothing from the ignored %s", res.Job.Env, file)
		}
		if slices.Contains(res.Files, file) {
			t.Errorf("Files = %v, want %s left out", res.Files, file)
		}
		want := file + " is ignored by git, so allmyram does not read it"
		if !slices.Contains(res.Warnings, want) {
			t.Errorf("Warnings = %q, want %q", res.Warnings, want)
		}
	}
	wantRefused := func(t *testing.T, err error, file string) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), file+" is ignored by git") {
			t.Errorf("err = %v, want %s refused as ignored by git", err, file)
		}
	}

	for _, name := range []string{"compose.override.yaml", "compose.allmyram.yaml"} {
		t.Run("discovered "+name+" skipped", func(t *testing.T) {
			dir := repo(t, map[string]string{"compose.yaml": base, name: secret})
			res, err := Load(context.Background(), Options{Dir: dir, RepoTop: dir, Command: []string{"true"}})
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			wantSkipped(t, res, filepath.Join(dir, name))
			if res.Job.Env["FROM_BASE"] != "yes" {
				t.Errorf("Env = %v, want compose.yaml still read", res.Job.Env)
			}
		})
	}
	t.Run("only discovered file ignored", func(t *testing.T) {
		dir := repo(t, map[string]string{"compose.yaml": base})
		writeFile(t, filepath.Join(dir, ".gitignore"), "compose.yaml\n")
		_, err := Load(context.Background(), Options{Dir: dir, RepoTop: dir, Command: []string{"true"}})
		if errors.Is(err, ErrNoCompose) {
			t.Errorf("err = %v, want something other than ErrNoCompose, which lets --image run without services", err)
		}
		if err == nil || !strings.Contains(err.Error(), filepath.Join(dir, "compose.yaml")+" is ignored by git") {
			t.Errorf("err = %v, want it to say compose.yaml was skipped as ignored by git", err)
		}
	})
	t.Run("job service only in a skipped file", func(t *testing.T) {
		dir := repo(t, map[string]string{
			"compose.yaml":          "services: {db: {image: db:1}}\n",
			"compose.override.yaml": "services: {job: {image: a:1}}\n",
		})
		_, err := Load(context.Background(), Options{Dir: dir, RepoTop: dir, Command: []string{"true"}})
		var notFound *ServiceNotFoundError
		if !errors.As(err, &notFound) {
			t.Fatalf("err = %v, want *ServiceNotFoundError", err)
		}
		override := filepath.Join(dir, "compose.override.yaml")
		if !slices.Equal(notFound.Skipped, []string{override}) {
			t.Errorf("Skipped = %v, want %v", notFound.Skipped, []string{override})
		}
		if !strings.Contains(err.Error(), override) || !strings.Contains(err.Error(), "ignored by git") {
			t.Errorf("message %q doesn't say %s was skipped as ignored by git", err, override)
		}
	})
	t.Run("named with Files refused", func(t *testing.T) {
		dir := repo(t, map[string]string{"compose.yaml": base, "secret.local.yaml": secret})
		_, err := Load(context.Background(), Options{Dir: dir, RepoTop: dir,
			Files: []string{"compose.yaml", "secret.local.yaml"}, Command: []string{"true"}})
		wantRefused(t, err, filepath.Join(dir, "secret.local.yaml"))
	})
	t.Run("named with COMPOSE_FILE refused", func(t *testing.T) {
		dir := repo(t, map[string]string{"compose.yaml": base, "secret.local.yaml": secret})
		t.Setenv("COMPOSE_FILE", filepath.Join(dir, "compose.yaml")+":"+filepath.Join(dir, "secret.local.yaml"))
		_, err := Load(context.Background(), Options{Dir: dir, RepoTop: dir, Command: []string{"true"}})
		wantRefused(t, err, filepath.Join(dir, "secret.local.yaml"))
	})
	t.Run("include refused", func(t *testing.T) {
		dir := repo(t, map[string]string{
			"compose.yaml":     "include: [ignored/inc.yaml]\n" + base,
			"ignored/inc.yaml": "services: {extra: {image: extra:1, environment: {SECRET: x}}}\n",
		})
		_, err := Load(context.Background(), Options{Dir: dir, RepoTop: dir, Command: []string{"true"}})
		wantRefused(t, err, filepath.Join(dir, "ignored", "inc.yaml"))
	})
	t.Run("extends refused", func(t *testing.T) {
		dir := repo(t, map[string]string{
			"compose.yaml":      "services: {job: {extends: {file: common.local.yaml, service: base}}}\n",
			"common.local.yaml": "services: {base: {image: a:1, environment: {SECRET: x}}}\n",
		})
		_, err := Load(context.Background(), Options{Dir: dir, RepoTop: dir, Command: []string{"true"}})
		wantRefused(t, err, filepath.Join(dir, "common.local.yaml"))
	})
	t.Run("tracked despite .gitignore", func(t *testing.T) {
		dir := repo(t, map[string]string{"compose.yaml": base, "compose.override.yaml": secret})
		gitAdd(t, dir, "compose.override.yaml")
		res, err := Load(context.Background(), Options{Dir: dir, RepoTop: dir, Command: []string{"true"}})
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		if res.Job.Env["SECRET"] != "from-ignored-file" {
			t.Errorf("Env = %v, want the tracked override read", res.Job.Env)
		}
	})
	t.Run("untracked and not ignored", func(t *testing.T) {
		// Take puts untracked files that git doesn't ignore in the snapshot.
		dir := repo(t, map[string]string{"compose.yaml": base, "compose.override.yml": secret})
		res, err := Load(context.Background(), Options{Dir: dir, RepoTop: dir, Command: []string{"true"}})
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		if res.Job.Env["SECRET"] != "from-ignored-file" {
			t.Errorf("Env = %v, want the untracked override read", res.Job.Env)
		}
	})
}

func TestJobService(t *testing.T) {
	t.Parallel()
	top := testRepo(t, "jobsvc")
	t.Run("job", func(t *testing.T) {
		res := mustLoad(t, Options{Dir: top, RepoTop: top, Command: []string{"go", "test", "./..."}})
		j := res.Job
		if !slices.Equal(j.Command, []string{"go", "test", "./..."}) {
			t.Errorf("Command = %v, want the given command", j.Command)
		}
		if j.Entrypoint == nil || !slices.Equal(*j.Entrypoint, []string{"/usr/bin/tini", "--"}) {
			t.Errorf("Entrypoint = %v, want the service's", j.Entrypoint)
		}
		if j.WorkingDir != "sub" {
			t.Errorf("WorkingDir = %q, want sub", j.WorkingDir)
		}
		if !slices.Contains(j.Aliases, "job") {
			t.Errorf("Aliases = %v, want the service name job among them", j.Aliases)
		}
		if len(j.Services) != 0 {
			t.Errorf("Services = %v, want none", serviceNames(j))
		}
	})
	t.Run("plain", func(t *testing.T) {
		res := mustLoad(t, Options{Dir: top, RepoTop: top, Service: "plain", Command: []string{"make"}})
		if res.Job.Entrypoint != nil {
			t.Errorf("Entrypoint = %v, want nil (the image's)", *res.Job.Entrypoint)
		}
		if res.Job.WorkingDir != "" {
			t.Errorf("WorkingDir = %q, want empty for /workspace", res.Job.WorkingDir)
		}
		// The service name, container_name, default-network aliases and
		// hostname, without repeats.
		if want := []string{"plain", "plain-box", "builder", "plainhost"}; !slices.Equal(res.Job.Aliases, want) {
			t.Errorf("Aliases = %v, want %v", res.Job.Aliases, want)
		}
	})
	t.Run("working_dir outside /workspace", func(t *testing.T) {
		_, err := load(t, Options{Dir: top, RepoTop: top, Service: "elsewhere", Command: []string{"true"}})
		var refusal *RefusalError
		if !errors.As(err, &refusal) {
			t.Fatalf("err = %v, want *RefusalError", err)
		}
		want := []Problem{{Service: "elsewhere", Field: "working_dir",
			Reason: `"/elsewhere" is not /workspace or under it`}}
		if !reflect.DeepEqual(refusal.Problems, want) {
			t.Errorf("Problems = %+v, want %+v", refusal.Problems, want)
		}
	})
	t.Run("Options.WorkingDir replaces working_dir unchecked", func(t *testing.T) {
		for _, wd := range []string{"sub", ""} {
			res := mustLoad(t, Options{Dir: top, RepoTop: top, Service: "elsewhere", WorkingDir: &wd, Command: []string{"true"}})
			if res.Job.WorkingDir != wd {
				t.Errorf("WorkingDir = %q, want %q", res.Job.WorkingDir, wd)
			}
		}
	})
}

func TestRefusalErrorListsEveryProblem(t *testing.T) {
	t.Parallel()
	err := &RefusalError{Problems: []Problem{
		{Service: "a", Field: "user", Reason: "the process would run as a different user"},
		{Service: "b", Field: "privileged", Reason: "the process expects powers it won't have"},
	}}
	want := "service a: user: the process would run as a different user\n" +
		"service b: privileged: the process expects powers it won't have"
	if err.Error() != want {
		t.Errorf("Error() = %q, want %q", err.Error(), want)
	}
}

func TestHealthcheckDefaults(t *testing.T) {
	t.Parallel()
	top := testRepo(t, "health")
	j := mustLoad(t, Options{Dir: top, RepoTop: top, Command: []string{"true"}}).Job

	want := &job.Healthcheck{Test: []string{"CMD", "true"}, Interval: 30 * time.Second,
		Timeout: 30 * time.Second, Retries: 3, StartPeriod: 0, StartInterval: 5 * time.Second}
	if got := findService(t, j, "defaults").Healthcheck; !reflect.DeepEqual(got, want) {
		t.Errorf("defaults Healthcheck = %+v, want %+v", got, want)
	}
	// Docker and nerdctl take a zero timing or retries to mean the default.
	if got := findService(t, j, "zeroed").Healthcheck; !reflect.DeepEqual(got, want) {
		t.Errorf("zeroed Healthcheck = %+v, want the defaults %+v", got, want)
	}
	want = &job.Healthcheck{Test: []string{"CMD-SHELL", "exit 0"}, Interval: 2 * time.Second,
		Timeout: time.Second, Retries: 7, StartPeriod: 4 * time.Second, StartInterval: 500 * time.Millisecond}
	if got := findService(t, j, "timed").Healthcheck; !reflect.DeepEqual(got, want) {
		t.Errorf("timed Healthcheck = %+v, want %+v", got, want)
	}
	for _, name := range []string{"none", "disabled"} {
		if got := findService(t, j, name).Healthcheck; got != nil {
			t.Errorf("%s Healthcheck = %+v, want nil", name, got)
		}
	}
}

func TestEntrypointForms(t *testing.T) {
	t.Parallel()
	top := testRepo(t, "entry")
	j := mustLoad(t, Options{Dir: top, RepoTop: top, Command: []string{"/bin/run"}}).Job
	if j.Entrypoint == nil || len(*j.Entrypoint) != 0 {
		t.Errorf("job Entrypoint = %v, want &[]string{} for entrypoint: []", j.Entrypoint)
	}
	cleared := findService(t, j, "cleared")
	if cleared.Command == nil || len(*cleared.Command) != 0 {
		t.Errorf("cleared Command = %v, want &[]string{} for command: []", cleared.Command)
	}
	if cleared.Entrypoint == nil || !slices.Equal(*cleared.Entrypoint, []string{"/bin/server"}) {
		t.Errorf("cleared Entrypoint = %v", cleared.Entrypoint)
	}

	unset := mustLoad(t, Options{Dir: top, RepoTop: top, Service: "unset", Command: []string{"true"}}).Job
	if unset.Entrypoint != nil {
		t.Errorf("unset Entrypoint = %v, want nil", *unset.Entrypoint)
	}
}

func TestSelectionOrder(t *testing.T) {
	t.Parallel()
	top := testRepo(t, "order")
	for range 20 { // the dependency walk visits siblings in map order
		j := mustLoad(t, Options{Dir: top, RepoTop: top, Command: []string{"true"}}).Job
		// By name, except that each service follows its dependencies.
		if got, want := serviceNames(j), []string{"cache", "zdb", "app"}; !slices.Equal(got, want) {
			t.Fatalf("services = %v, want %v", got, want)
		}
	}
}

func TestComposeFileEnv(t *testing.T) {
	dir := newGitRepo(t)
	writeFile(t, filepath.Join(dir, "compose.yaml"), "services: {job: {image: discovered:1}}\n")
	writeFile(t, filepath.Join(dir, "compose.allmyram.yaml"), "services: {job: {image: allmyram:1}}\n")
	named := filepath.Join(dir, "ci", "named.yaml")
	writeFile(t, named, "services: {job: {image: named:1}}\n")

	t.Run("COMPOSE_FILE replaces discovery", func(t *testing.T) {
		res := mustLoad(t, Options{Dir: dir, RepoTop: dir, Command: []string{"true"},
			Env: map[string]string{"COMPOSE_FILE": named}})
		if !slices.Equal(res.Files, []string{named}) {
			t.Errorf("Files = %v, want only %s", res.Files, named)
		}
		if res.Job.Image != "named:1" {
			t.Errorf("Image = %q, want named:1", res.Job.Image)
		}
	})
	t.Run("from the process environment when Env is nil", func(t *testing.T) {
		t.Setenv("COMPOSE_FILE", named)
		res, err := Load(context.Background(), Options{Dir: dir, RepoTop: dir, Command: []string{"true"}})
		if err != nil {
			t.Fatal(err)
		}
		if res.Job.Image != "named:1" {
			t.Errorf("Image = %q, want named:1", res.Job.Image)
		}
	})
	t.Run("Files wins over COMPOSE_FILE", func(t *testing.T) {
		res := mustLoad(t, Options{Dir: dir, RepoTop: dir, Files: []string{"compose.yaml"}, Command: []string{"true"},
			Env: map[string]string{"COMPOSE_FILE": named}})
		if res.Job.Image != "discovered:1" {
			t.Errorf("Image = %q, want discovered:1", res.Job.Image)
		}
	})
	t.Run("COMPOSE_FILE set but empty", func(t *testing.T) {
		// compose-go v2.17.0 takes the empty entry as the current
		// directory and refuses it, so Load gets an error and never an
		// empty file list.
		empty := newGitRepo(t)
		_, err := load(t, Options{Dir: empty, RepoTop: empty, Command: []string{"true"},
			Env: map[string]string{"COMPOSE_FILE": ""}})
		if err == nil || !strings.Contains(err.Error(), "COMPOSE_FILE") {
			t.Errorf("err = %v, want COMPOSE_FILE's empty entry refused", err)
		}
	})
	t.Run("COMPOSE_FILE outside the repo", func(t *testing.T) {
		other := filepath.Join(t.TempDir(), "other.yaml")
		writeFile(t, other, "services: {job: {image: other:1}}\n")
		_, err := load(t, Options{Dir: dir, RepoTop: dir, Command: []string{"true"},
			Env: map[string]string{"COMPOSE_FILE": other}})
		if err == nil || !strings.Contains(err.Error(), "outside the repository") {
			t.Errorf("err = %v, want the file outside the repository refused", err)
		}
	})
}

func TestComposeGoWarnings(t *testing.T) {
	dir := newGitRepo(t)
	writeFile(t, filepath.Join(dir, "compose.yaml"), "services: {job: {image: a:1}}\n")
	writeFile(t, filepath.Join(dir, "docker-compose.yml"), "services: {job: {image: b:1}}\n")

	// compose-go logs through logrus, whose output is the process's stderr
	// by default. Point it at a buffer to see what would have reached
	// stderr.
	var stderr bytes.Buffer
	logger := logrus.StandardLogger()
	saved := logger.Out
	logger.SetOutput(&stderr)
	defer logger.SetOutput(saved)

	res := mustLoad(t, Options{Dir: dir, RepoTop: dir, Command: []string{"true"}})
	if !slices.ContainsFunc(res.Warnings, func(w string) bool {
		return strings.HasPrefix(w, "Found multiple config files with supported names: ")
	}) {
		t.Errorf("Warnings = %q, want compose-go's multiple-files warning", res.Warnings)
	}
	if stderr.Len() != 0 {
		t.Errorf("logrus wrote %q, want nothing", stderr.String())
	}
	if logger.Out != &stderr {
		t.Errorf("logrus output not restored after Load")
	}
	logrus.Warn("after")
	if !strings.Contains(stderr.String(), "after") {
		t.Errorf("logrus output after Load = %q, want logging to work as before", stderr.String())
	}
}

func TestServiceWorkingDirCleaned(t *testing.T) {
	t.Parallel()
	res, err := loadCompose(t, fieldCase{lines: "working_dir: /srv/\n"}.compose())
	if err != nil {
		t.Fatal(err)
	}
	if wd := findService(t, res.Job, "db").WorkingDir; wd != "/srv" {
		t.Errorf("db WorkingDir = %q, want /srv", wd)
	}
}

func TestSymlinkedFilesOutsideRepo(t *testing.T) {
	t.Parallel()
	outside := filepath.Join(t.TempDir(), "elsewhere.yaml")
	writeFile(t, outside, "services: {job: {image: elsewhere:1}}\n")
	for _, name := range []string{"compose.yaml", "compose.override.yaml", "compose.allmyram.yaml"} {
		t.Run(name, func(t *testing.T) {
			dir := newGitRepo(t)
			if name != "compose.yaml" {
				writeFile(t, filepath.Join(dir, "compose.yaml"), "services: {job: {image: a:1}}\n")
			}
			if err := os.Symlink(outside, filepath.Join(dir, name)); err != nil {
				t.Fatal(err)
			}
			_, err := load(t, Options{Dir: dir, RepoTop: dir, Command: []string{"true"}})
			if err == nil || errors.Is(err, ErrNoCompose) || !strings.Contains(err.Error(), "outside the repository") {
				t.Errorf("err = %v, want %s refused as outside the repository", err, name)
			}
		})
	}
}

// A checkout reached through a symlink (on a Mac, anything under /tmp or
// /var) keeps its optional env_files that don't exist: nothing of theirs is
// sent, so they are not outside the repository.
func TestMissingOptionalEnvFileInSymlinkedCheckout(t *testing.T) {
	t.Parallel()
	real := newGitRepo(t)
	link := filepath.Join(t.TempDir(), "checkout")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(real, "compose.yaml"), `services:
  job:
    image: a:1
    env_file:
      - path: .env
      - path: .env.local
        required: false
`)
	writeFile(t, filepath.Join(real, ".env"), "FROM_ENV_FILE=1\n")
	res := mustLoad(t, Options{Dir: link, RepoTop: link, Command: []string{"true"}})
	if got := res.Job.Env["FROM_ENV_FILE"]; got != "1" {
		t.Errorf("FROM_ENV_FILE = %q, want 1 from .env", got)
	}
}

func TestReferencedFilesOutsideRepo(t *testing.T) {
	t.Parallel()
	outsideDir := t.TempDir()
	outside := filepath.Join(outsideDir, "base.yaml")
	writeFile(t, outside, "services: {base: {image: base:1}, extra: {image: extra:1}}\n")
	writeFile(t, filepath.Join(outsideDir, "outside.env"), "X=1\n")

	cases := []struct {
		name  string
		files map[string]string // relative to the repo; "LINK" content makes a symlink to outside
		ok    bool
	}{
		{"include inside", map[string]string{
			"compose.yaml": "include: [sub/inc.yaml]\nservices: {job: {image: a:1}}\n",
			"sub/inc.yaml": "services: {extra: {image: extra:1}}\n",
		}, true},
		{"include outside", map[string]string{
			"compose.yaml": "include: [" + outside + "]\nservices: {job: {image: a:1}}\n",
		}, false},
		{"include long form outside", map[string]string{
			"compose.yaml": "include: [{path: [" + outside + "]}]\nservices: {job: {image: a:1}}\n",
		}, false},
		{"include env_file outside", map[string]string{
			"compose.yaml": "include: [{path: inc.yaml, env_file: " + filepath.Join(outsideDir, "outside.env") + "}]\nservices: {job: {image: a:1}}\n",
			"inc.yaml":     "services: {extra: {image: extra:1}}\n",
		}, false},
		{"include project_directory outside", map[string]string{
			"compose.yaml": "include: [{path: inc.yaml, project_directory: " + outsideDir + "}]\nservices: {job: {image: a:1}}\n",
			"inc.yaml":     "services: {extra: {image: extra:1}}\n",
		}, false},
		{"include symlinked outside", map[string]string{
			"compose.yaml": "include: [inc.yaml]\nservices: {job: {image: a:1}}\n",
			"inc.yaml":     "LINK",
		}, false},
		{"nested include outside", map[string]string{
			"compose.yaml": "include: [sub/inc.yaml]\nservices: {job: {image: a:1}}\n",
			"sub/inc.yaml": "include: [../../" + filepath.Base(outsideDir) + "/base.yaml]\nservices: {other: {image: o:1}}\n",
		}, false},
		{"interpolated include", map[string]string{
			"compose.yaml": "include: [\"${DIR}/inc.yaml\"]\nservices: {job: {image: a:1}}\n",
		}, false},
		{"extends inside", map[string]string{
			"compose.yaml": "services: {job: {extends: {file: common.yaml, service: base}}}\n",
			"common.yaml":  "services: {base: {image: base:1}}\n",
		}, true},
		{"extends outside", map[string]string{
			"compose.yaml": "services: {job: {extends: {file: " + outside + ", service: base}}}\n",
		}, false},
		{"extends from an extended file outside", map[string]string{
			"compose.yaml": "services: {job: {extends: {file: common.yaml, service: base}}}\n",
			"common.yaml":  "services: {base: {extends: {file: " + outside + ", service: base}}}\n",
		}, false},
		{"extends in an included file outside", map[string]string{
			"compose.yaml": "include: [inc.yaml]\nservices: {job: {image: a:1}}\n",
			"inc.yaml":     "services: {extra: {extends: {file: " + outside + ", service: extra}}}\n",
		}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			// The repo sits beside outsideDir, so ../../<outsideDir> from
			// sub/ leaves it.
			dir := filepath.Join(filepath.Dir(outsideDir), "repo-"+strings.ReplaceAll(c.name, " ", "-"))
			t.Cleanup(func() { os.RemoveAll(dir) })
			initGitRepo(t, dir)
			for name, content := range c.files {
				p := filepath.Join(dir, name)
				if content == "LINK" {
					if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
						t.Fatal(err)
					}
					if err := os.Symlink(outside, p); err != nil {
						t.Fatal(err)
					}
					continue
				}
				writeFile(t, p, content)
			}
			_, err := load(t, Options{Dir: dir, RepoTop: dir, Command: []string{"true"}})
			switch {
			case c.ok && err != nil:
				t.Errorf("Load: %v, want success", err)
			case !c.ok && (err == nil || !strings.Contains(err.Error(), "outside the repository") &&
				!strings.Contains(err.Error(), "interpolation")):
				t.Errorf("err = %v, want the reference refused", err)
			}
		})
	}
}

func TestComposeFileInDotEnvIgnored(t *testing.T) {
	t.Parallel()
	// nerdctl reads COMPOSE_FILE before it loads .env, so a COMPOSE_FILE
	// set only in .env doesn't change which files are read.
	dir := newGitRepo(t)
	writeFile(t, filepath.Join(dir, "compose.yaml"), "services: {job: {image: discovered:1}}\n")
	writeFile(t, filepath.Join(dir, "custom.yaml"), "services: {job: {image: custom:1}}\n")
	writeFile(t, filepath.Join(dir, ".env"), "COMPOSE_FILE=custom.yaml\n")
	res := mustLoad(t, Options{Dir: dir, RepoTop: dir, Command: []string{"true"}})
	if res.Job.Image != "discovered:1" {
		t.Errorf("Image = %q, want discovered:1 (COMPOSE_FILE in .env is not read)", res.Job.Image)
	}
}

// compose-go refuses a service with neither an image nor a build; Load
// names the service and says --image can't stand in, as with nerdctl.
func TestServiceWithoutImage(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ content, service string }{
		"job service": {"services:\n  job:\n    environment: {A: '1'}\n", "job"},
		"dependency":  {"services:\n  job:\n    image: alpine\n    depends_on: [db]\n  db:\n    environment: {A: '1'}\n", "db"},
		"beside an unselected provider": {"services:\n  job:\n    environment: {A: '1'}\n" +
			"  llm:\n    provider: {type: model, options: {model: ai/smollm2}}\n", "job"},
	} {
		_, err := loadCompose(t, tc.content)
		// The diagnostic names the service and mentions --image; its
		// wording is free to change.
		if err == nil || !strings.Contains(err.Error(), `service "`+tc.service+`" has no image`) || !strings.Contains(err.Error(), "--image") {
			t.Errorf("%s: err = %v, want one saying service %q has no image and naming --image", name, err, tc.service)
		}
	}
}

// The .env files compose-go reads without being asked (the project's, and
// an include's when it names no env_file) would send their values with the
// job, so one that leads outside the repo is refused, as an env_file is.
func TestImplicitDotEnvOutsideRepo(t *testing.T) {
	t.Parallel()
	outsideDir := t.TempDir()
	outside := filepath.Join(outsideDir, "secrets.env")
	writeFile(t, outside, "SECRET=1\n")
	for name, files := range map[string]map[string]string{
		"project .env": {
			"compose.yaml": "services: {job: {image: a:1}}\n",
			".env":         "LINK",
		},
		"include .env": {
			"compose.yaml": "include: [sub/inc.yaml]\nservices: {job: {image: a:1}}\n",
			"sub/inc.yaml": "services: {extra: {image: extra:1}}\n",
			"sub/.env":     "LINK",
		},
		"include project_directory .env": {
			"compose.yaml": "include: [{path: inc.yaml, project_directory: proj}]\nservices: {job: {image: a:1}}\n",
			"inc.yaml":     "services: {extra: {image: extra:1}}\n",
			"proj/.env":    "LINK",
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := newGitRepo(t)
			for f, content := range files {
				p := filepath.Join(dir, f)
				if content == "LINK" {
					if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
						t.Fatal(err)
					}
					if err := os.Symlink(outside, p); err != nil {
						t.Fatal(err)
					}
					continue
				}
				writeFile(t, p, content)
			}
			_, err := load(t, Options{Dir: dir, RepoTop: dir, Command: []string{"true"}})
			if err == nil || !strings.Contains(err.Error(), "outside the repository") {
				t.Errorf("err = %v, want the .env refused as outside the repository", err)
			}
		})
	}
	t.Run("include with env_file", func(t *testing.T) {
		// An include that names its env_file doesn't read its .env.
		dir := newGitRepo(t)
		writeFile(t, filepath.Join(dir, "compose.yaml"), "include: [{path: sub/inc.yaml, env_file: sub/inc.env}]\nservices: {job: {image: a:1}}\n")
		writeFile(t, filepath.Join(dir, "sub", "inc.yaml"), "services: {extra: {image: extra:1}}\n")
		writeFile(t, filepath.Join(dir, "sub", "inc.env"), "X=1\n")
		if err := os.Symlink(outside, filepath.Join(dir, "sub", ".env")); err != nil {
			t.Fatal(err)
		}
		if _, err := load(t, Options{Dir: dir, RepoTop: dir, Command: []string{"true"}}); err != nil {
			t.Errorf("Load: %v, want success", err)
		}
	})
}

// allmyram ignores labels, so a service's label_file is never read: one
// that doesn't exist, or lies outside the repo, changes nothing.
func TestLabelFileNotRead(t *testing.T) {
	t.Parallel()
	res, err := loadCompose(t, "services:\n  job:\n    image: a:1\n    label_file: missing.labels\n")
	if err != nil {
		t.Fatalf("Load: %v, want the label_file left unread", err)
	}
	if res.Job.Image != "a:1" {
		t.Errorf("Image = %q", res.Job.Image)
	}
}

// Only the selected services' environments are resolved, as only they
// run: a service the job doesn't depend on may name an env_file that this
// checkout lacks.
func TestUnselectedServiceEnvFileNotRead(t *testing.T) {
	t.Parallel()
	const other = "  other:\n    image: o:1\n    env_file: .env.local\n"
	t.Run("job service", func(t *testing.T) {
		res, err := loadCompose(t, "services:\n  job:\n    image: a:1\n    environment: {A: '1'}\n"+other)
		if err != nil {
			t.Fatalf("Load: %v, want the unselected service's env_file left unread", err)
		}
		if res.Job.Env["A"] != "1" || len(res.Job.Services) != 0 {
			t.Errorf("job %+v, want A=1 and no services", res.Job)
		}
	})
	t.Run("no job service", func(t *testing.T) {
		_, err := loadCompose(t, "services:\n"+other)
		var notFound *ServiceNotFoundError
		if !errors.As(err, &notFound) {
			t.Errorf("err = %v, want *ServiceNotFoundError so that --image can run without services", err)
		}
	})
	t.Run("selected service still read", func(t *testing.T) {
		_, err := loadCompose(t, "services:\n  job:\n    image: a:1\n    depends_on: [other]\n"+other)
		if err == nil || !strings.Contains(err.Error(), ".env.local") {
			t.Errorf("err = %v, want the dependency's missing env_file reported", err)
		}
	})
}

// The result names the service the job came from, the default included.
func TestResultNamesTheService(t *testing.T) {
	t.Parallel()
	top := testRepo(t, "transpire")
	for _, given := range []string{"", DefaultService} {
		res := mustLoad(t, Options{Dir: top, RepoTop: top, Service: given, Command: []string{"true"}})
		if res.Service != DefaultService {
			t.Errorf("Service %q given: result names %q, want %q", given, res.Service, DefaultService)
		}
	}
}
