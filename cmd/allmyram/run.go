// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"os/signal"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/term"

	"allmyram.org/internal/client"
	"allmyram.org/internal/laptopdir"
	"allmyram.org/internal/ledger"
	"allmyram.org/internal/runner"
	"allmyram.org/internal/snapshot"
	"allmyram.org/internal/trust"
	"allmyram.org/job"
	"allmyram.org/job/compose"
)

// configFlag adds --config, the client config, to fs.
func configFlag(fs *flag.FlagSet) *string {
	return fs.String("config", "", "client config file (default ~/.config/allmyram/client.json)")
}

// runnerFlag adds --runner to fs.
func runnerFlag(fs *flag.FlagSet) *string {
	return fs.String("runner", "", "the runner, by its name in the client config (required)")
}

// verboseFlag adds --verbose to fs.
func verboseFlag(fs *flag.FlagSet) *bool {
	return fs.Bool("verbose", false, "also show tailcat's connection log lines (hidden by default): run, attach, status and cancel print the path of the tunnel's log, which holds them; invite and join print them to stderr")
}

// stdinIsTerminal reports whether the command was run at a terminal, where
// the owner is present to approve an early day-key renewal. Tests replace it.
var stdinIsTerminal = func() bool { return term.IsTerminal(int(os.Stdin.Fd())) }

// loadClient makes sure of the client certificate, renewing the day key early
// when atTerminal, and loads the client for the named runner from configPath,
// or from the default config when configPath is empty. With renewSink it then
// renews the sink's host certificate if that is due (see
// owner.Laptop.RenewSinkCertIfDue); cancel leaves it off, since a cancel
// must reach the runner without waiting on the sink.
func loadClient(configPath, runner string, verbose, atTerminal, renewSink bool, stderr io.Writer) (*client.Client, error) {
	if configPath == "" {
		var err error
		if configPath, err = laptopdir.DefaultConfigPath(); err != nil {
			return nil, err
		}
	}
	opts, err := clientOptions(configPath, atTerminal, stderr)
	if err != nil {
		return nil, err
	}
	c, err := client.Load(configPath, runner, opts)
	if err != nil {
		return nil, err
	}
	if verbose {
		c.LogTailcat(stderr)
	}
	// The sink otherwise renews only when an owner command reaches it. It
	// comes after Load, which reads the client certificate: should that
	// expire while the sink is tried, the runner connection refreshes it. A
	// failure here is a warning; the runner command goes on.
	if renewSink {
		if laptop, err := openLaptop(configPath); err == nil {
			laptop.Warn = stderr
			laptop.RenewSinkCertIfDue(context.Background())
		} else {
			fmt.Fprintf(stderr, "allmyram: warning: could not check the sink's host certificate: %v\n", err)
		}
	}
	return c, nil
}

// clientOptions makes sure the laptop at configPath has a valid client
// certificate (see owner.Laptop.EnsureClientCert) and returns the client
// options that renew it the same way when a run outlives it, sign renewed
// host certificates with its day key, and warn on stderr. A command decides
// atTerminal once, when it starts.
func clientOptions(configPath string, atTerminal bool, stderr io.Writer) (client.Options, error) {
	laptop, err := openLaptop(configPath)
	if err != nil {
		return client.Options{}, err
	}
	if err := laptop.EnsureClientCert(context.Background(), atTerminal); err != nil {
		return client.Options{}, err
	}
	signHost := func(hostKey ssh.PublicKey, name string, role trust.Role) (*ssh.Certificate, error) {
		day, err := laptop.CurrentDayKey()
		if err != nil {
			return nil, err
		}
		return day.SignHost(hostKey, name, role, laptop.Now())
	}
	refresh := func(ctx context.Context) error { return laptop.EnsureClientCert(ctx, atTerminal) }
	return client.Options{SignHost: signHost, Warn: stderr, Dial: laptop.Dial, Refresh: refresh, LaptopOffset: laptop.ClockOffset}, nil
}

func runClientKey(args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("client-key", "to print this laptop's tailcat node key (nodekey:...), the identity runners meet it by. If there is none yet it creates one (0600, beside the client config unless its tailcat_key says otherwise); `allmyram init` and `allmyram invite` also create it.", stderr)
	configPath := configFlag(fs)
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	path := *configPath
	if path == "" {
		var err error
		if path, err = laptopdir.DefaultConfigPath(); err != nil {
			fmt.Fprintf(stderr, "allmyram client-key: %v\n", err)
			return 1
		}
	}
	k, err := client.ClientKey(path)
	if err != nil {
		fmt.Fprintf(stderr, "allmyram client-key: %v\n", err)
		return 1
	}
	fmt.Fprintln(stdout, k)
	return 0
}

// envFlag collects repeated --env K=V.
type envFlag map[string]string

func (e envFlag) String() string { return "" }

func (e envFlag) Set(kv string) error {
	k, v, ok := strings.Cut(kv, "=")
	if !ok || k == "" {
		return fmt.Errorf("%q is not K=V", kv)
	}
	e[k] = v
	return nil
}

// parseCPUs parses a CPU count, fractions allowed, into millicores.
func parseCPUs(s string) (int64, error) {
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(f) || f <= 0 || f > 1e6 {
		return 0, fmt.Errorf("%q is not a positive number of CPUs such as 4 or 0.5", s)
	}
	m := int64(math.Round(f * 1000))
	if m <= 0 {
		return 0, fmt.Errorf("%q is less than one millicore", s)
	}
	return m, nil
}

// padFlag is a parsed --pad or --global-pad: the pad, and which options the
// flag gave, so that it can merge onto a Compose pad of the same name.
type padFlag struct {
	Pad                     job.Pad
	SetRO, SetFresh, SetMax bool
}

// parsePad parses a --pad or --global-pad value, NAME:PATH[:OPTION...], where
// an option is ro, fresh or max=SIZE. It checks only the syntax; job.Validate
// checks the pad.
func parsePad(scope job.PadScope, s string) (padFlag, error) {
	parts := strings.Split(s, ":")
	if len(parts) < 2 || parts[0] == "" || parts[1] == "" {
		return padFlag{}, fmt.Errorf("%q is not NAME:PATH[:OPTION...]", s)
	}
	f := padFlag{Pad: job.Pad{Name: parts[0], Scope: scope, Path: parts[1]}}
	for _, opt := range parts[2:] {
		switch {
		case opt == "ro":
			f.Pad.ReadOnly, f.SetRO = true, true
		case opt == "fresh":
			f.Pad.Fresh, f.SetFresh = true, true
		case strings.HasPrefix(opt, "max="):
			n, err := job.ParseBytes(strings.TrimPrefix(opt, "max="))
			if err != nil {
				return padFlag{}, fmt.Errorf("pad option max: %w", err)
			}
			f.Pad.SoftMaxBytes, f.SetMax = n, true
		default:
			return padFlag{}, fmt.Errorf("unknown pad option %q in %q (want ro, fresh or max=SIZE; pad paths can't contain ':')", opt, s)
		}
	}
	return f, nil
}

// padFlagName is the flag that gives a pad of scope.
func padFlagName(scope job.PadScope) string {
	if scope == job.PadGlobal {
		return "--global-pad"
	}
	return "--pad"
}

// mergePads applies the pad flags to the Compose pads. A flag naming a
// Compose pad merges onto it: the flag's path and the options it gives win,
// the rest keep their Compose values, and the scopes must match. Any other
// flag adds a pad. A second flag naming a pad another flag already merged
// onto is added too, for Validate to refuse as a duplicate.
func mergePads(fromCompose []job.Pad, flags []padFlag) ([]job.Pad, error) {
	pads := slices.Clone(fromCompose)
	merged := map[string]bool{}
	for _, f := range flags {
		i := slices.IndexFunc(pads[:len(fromCompose)], func(p job.Pad) bool { return p.Name == f.Pad.Name })
		if i < 0 || merged[f.Pad.Name] {
			pads = append(pads, f.Pad)
			continue
		}
		merged[f.Pad.Name] = true
		p := &pads[i]
		if p.Scope != f.Pad.Scope {
			return nil, fmt.Errorf("%s %s: scope mismatch: the Compose pad %s has scope %s", padFlagName(f.Pad.Scope), f.Pad.Name, p.Name, p.Scope)
		}
		p.Path = f.Pad.Path
		if f.SetRO {
			p.ReadOnly = f.Pad.ReadOnly
		}
		if f.SetFresh {
			p.Fresh = f.Pad.Fresh
		}
		if f.SetMax {
			p.SoftMaxBytes = f.Pad.SoftMaxBytes
		}
	}
	return pads, nil
}

// stringsFlag collects a repeated flag's values in order.
type stringsFlag []string

func (s *stringsFlag) String() string { return strings.Join(*s, ",") }

func (s *stringsFlag) Set(v string) error {
	*s = append(*s, v)
	return nil
}

// runOptions is a parsed `allmyram run`.
type runOptions struct {
	config, runner          string
	verbose, dryRun, detach bool
	dir                     string // the working directory, where the snapshot and Compose discovery start
	job                     job.Job
	// service and composeFiles name the Compose service and files the job
	// came from, the files from the repo's top level; empty when the job
	// is the flags' alone.
	service      string
	composeFiles []string
	// artifactsDir is where the run's artifacts are fetched to, absolute;
	// "" for client.DefaultArtifactsDir in the current directory.
	artifactsDir string
	// serve is what a serving run declares; nil without --serve.
	serve *runner.Serve
}

// parseRunFlags parses `allmyram run`'s arguments and builds the job from
// the repo's Compose files and the flags. ok is false when the caller should
// return code: 0 after -h, client.ExitFailed for bad usage or a refused job
// (every other status belongs to the job).
func parseRunFlags(args []string, stderr io.Writer) (opts runOptions, code int, ok bool) {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprintf(stderr, `usage: allmyram run --runner NAME [flags] -- COMMAND [ARG...]

Use to run COMMAND on a runner against a snapshot of this git working tree
(tracked changes, plus untracked files .gitignore does not exclude). The job's
output appears on the matching local streams and survives disconnects, and
allmyram exits with the job's exit status, except: 122 the run was stopped
because nothing used a forward for its idle length; 124 the job hit its time
limit; 125 allmyram itself failed or the job never started or lost its
sandbox; 126 the runner restarted under the job or stayed unreachable for 10
minutes, or could not confirm a cancel; 130 the run was cancelled.

Ctrl-C or SIGTERM cancels the run and waits for the runner to confirm; a
second one stops waiting. A client killed outright leaves the run going, to
follow again with allmyram attach.

--detach exits 0 as soon as the runner has accepted the run, with the run ID
alone on stdout, and leaves the run going: use it when the command is
backgrounded or may be killed, as by an agent's harness. A run that has
already failed to start exits 125 instead. Until the run ID is printed,
Ctrl-C or SIGTERM cancels the run as above. Follow the run with
allmyram attach (its output, exit status and artifacts), allmyram status and
allmyram runs; fetch its artifacts with allmyram artifacts.

--serve PORT declares a TCP port the job serves, so that it may be forwarded
to this laptop; the job's server must listen on 0.0.0.0. Such a run is
stopped once nothing has used a forward for --idle, and still at its time
limit. Use it with --detach to leave the server running.

Use --target macos for an offline macOS VM on a configured Mac runner.
It runs COMMAND directly in the repository root and skips Compose. Only
--time-limit applies to this job.

By default the job comes from the repo's Compose files, found as docker compose finds
them: compose.yaml, compose.yml, docker-compose.yaml or docker-compose.yml,
looking from the current directory up to the repo's top level, with the
matching override file, then compose.allmyram.yaml (or .yml) beside them,
loaded last. --compose-file replaces that search; --no-compose skips Compose.
The job is the service --service names (default job) plus every service it
depends on, as docker compose run does: COMMAND replaces the service's
command and runs through its entrypoint (the service's, or else the
image's). --image, --entrypoint, --env, --workdir, --pad and --global-pad
apply on top of the service; a pad flag naming a Compose pad replaces its
path and the options the flag gives, and keeps the rest. --memory, --cpus,
--pids, --time-limit and --gpu are the whole job's. With Compose files but
no service named job, --image runs COMMAND alone. Without Compose, --image
is required and COMMAND runs through the image's entrypoint. --entrypoint
EXE runs COMMAND as EXE's arguments; --entrypoint "" runs COMMAND directly.
--dry-run prints the job as JSON instead of running it; with --serve it prints
an object holding the job and the serve block.

Files the job writes to the directory $ALLMYRAM_ARTIFACTS names are fetched
when it ends, decrypted, into --artifacts-dir/RUN (default
./allmyram-artifacts/RUN), and the run's snapshot leaves that directory out.

flags:
`)
		fs.PrintDefaults()
	}
	config := configFlag(fs)
	runnerName := fs.String("runner", "", "the runner, by its name in the client config (required unless --dry-run)")
	verbose := verboseFlag(fs)
	target := fs.String("target", "", "execution target: macos for a native VM (default: Linux container)")
	image := fs.String("image", "", "container image to run COMMAND in (required for container jobs without a Compose image)")
	memory := fs.String("memory", "4G", "memory limit: bytes, or a number with K, M, G or T (powers of 1024); at most 1 PiB")
	cpus := fs.String("cpus", "4", "CPU limit in CPUs, from 0.01 to 100000; fractions allowed, such as 0.5")
	pids := fs.Int64("pids", 4096, "limit on the host tasks in the job's cgroup, at most 4194304; under gVisor these are the sandbox's threads, not the job's processes one for one")
	timeLimit := fs.Duration("time-limit", 0, "stop the job after this long, such as 2h (default: the runner's, normally 2h)")
	workdir := fs.String("workdir", "", "directory to run COMMAND in, relative to the repo's top level")
	entrypoint := fs.String("entrypoint", "", "the executable to run COMMAND through, replacing the image's and the Compose job service's entrypoint; \"\" runs COMMAND directly")
	gpu := fs.Bool("gpu", false, "ask for the runner's GPU (beta)")
	env := envFlag{}
	fs.Var(env, "env", "`K=V` to set in the job's environment; repeatable")
	var composeFiles stringsFlag
	fs.Var(&composeFiles, "compose-file", "a Compose `FILE` to read instead of searching for them, relative to the current directory; repeatable, merged in order as docker compose -f does")
	noCompose := fs.Bool("no-compose", false, "ignore the repo's Compose files")
	service := fs.String("service", compose.DefaultService, "the Compose service to run COMMAND in")
	dryRun := fs.Bool("dry-run", false, "print the job as JSON on stdout instead of running it")
	detach := fs.Bool("detach", false, "submit the job, print its run ID alone on stdout, and exit 0 while it runs on; follow it with attach, status and runs, and fetch its artifacts with artifacts")
	artifactsDir := artifactsDirFlag(fs)
	var ports stringsFlag
	fs.Var(&ports, "serve", "a TCP `PORT` the job serves, which may then be forwarded to this laptop; repeatable, at most 8")
	idle := fs.Duration("idle", 30*time.Minute, "with --serve, stop the run after nothing has used a forward for this long, at least 1m")

	var pads []padFlag
	var padErr error // the first bad pad value, reported after parsing like the other run errors
	padValue := func(name string, scope job.PadScope) func(string) error {
		return func(s string) error {
			p, err := parsePad(scope, s)
			if err != nil {
				if padErr == nil {
					padErr = fmt.Errorf("--%s %q: %w", name, s, err)
				}
				return nil
			}
			pads = append(pads, p)
			return nil
		}
	}
	fs.Func("pad", "a scratch pad shared by jobs on this repo, `NAME:PATH[:OPTION...]`: PATH in the job starts as a clone of the pad and is published back when the job ends. PATH can't contain ':'. Options: ro (never publish), fresh (start empty), max=SIZE (soft size limit, such as 2G). Repeatable; at most 8 pads", padValue("pad", job.PadRepo))
	fs.Func("global-pad", "like --pad, but shared by every repo on the runner, `NAME:PATH[:OPTION...]`", padValue("global-pad", job.PadGlobal))

	// usage reports a refusal, one "allmyram run: " line per line of it,
	// since a Compose refusal lists one problem per line.
	usage := func(format string, a ...any) (runOptions, int, bool) {
		for _, line := range strings.Split(fmt.Sprintf(format, a...), "\n") {
			fmt.Fprintf(stderr, "allmyram run: %s\n", line)
		}
		return runOptions{}, client.ExitFailed, false
	}
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return runOptions{}, 0, false
		}
		return runOptions{}, client.ExitFailed, false
	}
	given := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { given[f.Name] = true })
	if padErr != nil {
		return usage("%v", padErr)
	}
	if *runnerName == "" && !*dryRun {
		return usage("--runner is required")
	}
	if *detach {
		switch {
		case *dryRun:
			return usage("--detach and --dry-run can't be used together: a dry run starts nothing")
		case given["artifacts-dir"]:
			return usage("--detach fetches no artifacts, so --artifacts-dir does not apply; once the run ends, fetch them with: allmyram artifacts --dir DIR RUN (or follow it with allmyram attach --artifacts-dir DIR)")
		}
	}
	if given["idle"] && !given["serve"] {
		return usage("--idle applies only with --serve")
	}
	if *noCompose {
		for _, name := range []string{"compose-file", "service"} {
			if given[name] {
				return usage("--no-compose and --%s can't be used together", name)
			}
		}
	}
	if fs.NArg() == 0 {
		return usage("no command to run; put it after the flags (usage: allmyram run [flags] -- COMMAND [ARG...])")
	}
	dir, err := os.Getwd()
	if err != nil {
		return usage("%v", err)
	}
	arts, err := absUnlessEmpty(*artifactsDir)
	if err != nil {
		return usage("--artifacts-dir: %v", err)
	}
	if arts != "" {
		// The snapshot leaves the artifacts directory out, which here would
		// be the whole tree. Any other failure to place it is git's, and
		// the snapshot reports it.
		if _, err := snapshot.TreePath(context.Background(), dir, arts); errors.Is(err, snapshot.ErrHoldsTree) {
			return usage("--artifacts-dir %s: %v, and the snapshot leaves it out; name a directory inside the tree or outside it", *artifactsDir, err)
		}
	}
	var serve *runner.Serve
	if given["serve"] && !given["target"] {
		if serve, err = parseServe(ports, *idle); err != nil {
			return usage("%v", err)
		}
	}
	if given["target"] {
		if *target != job.TargetMacOS {
			return usage("unknown --target %q (expected macos)", *target)
		}
		for _, name := range []string{"serve", "image", "memory", "cpus", "pids", "gpu", "entrypoint", "workdir", "env", "service", "compose-file", "pad", "global-pad"} {
			if given[name] {
				return usage("--target macos does not support --%s", name)
			}
		}
		j := job.Job{Target: *target, Command: fs.Args(), TimeLimit: *timeLimit}
		if err := j.Validate(); err != nil {
			return usage("%v", err)
		}
		return runOptions{config: *config, runner: *runnerName, verbose: *verbose, dryRun: *dryRun, detach: *detach, dir: dir, job: j, artifactsDir: arts}, 0, true
	}
	mem, err := job.ParseBytes(*memory)
	if err != nil {
		return usage("--memory: %v", err)
	}
	millis, err := parseCPUs(*cpus)
	if err != nil {
		return usage("--cpus: %v", err)
	}

	// --workdir is cleaned, so one directory makes one job, with the top
	// level as "" as Compose's /workspace is.
	var wd *string
	if given["workdir"] {
		clean := path.Clean(*workdir)
		if clean == "." {
			clean = ""
		}
		wd = &clean
	}
	var res compose.Result
	fromCompose := false
	if !*noCompose {
		res, fromCompose, err = composeJob(context.Background(), compose.Options{
			Dir: dir, Files: composeFiles, Service: *service, Command: fs.Args(), WorkingDir: wd,
		}, given["service"], given["image"], stderr)
		if err != nil {
			return usage("%v", err)
		}
	}
	j := res.Job
	if !fromCompose {
		j = job.Job{Command: fs.Args()}
	}
	if given["image"] {
		j.Image = *image
	}
	// A Compose job always has an image: compose-go refuses services
	// without one.
	if j.Image == "" {
		return usage("--image is required")
	}
	if wd != nil {
		j.WorkingDir = *wd
	}
	if given["entrypoint"] {
		ep := []string{}
		if *entrypoint != "" {
			ep = []string{*entrypoint}
		}
		j.Entrypoint = &ep
	}
	for k, v := range env {
		if j.Env == nil {
			j.Env = map[string]string{}
		}
		j.Env[k] = v
	}
	j.Limits = job.Limits{MemoryBytes: mem, CPUMillis: millis, Pids: *pids}
	j.TimeLimit = *timeLimit
	j.GPU = *gpu
	if j.Pads, err = mergePads(j.Pads, pads); err != nil {
		return usage("%v", err)
	}
	if err := j.Validate(); err != nil {
		return usage("%v", err)
	}
	opts = runOptions{config: *config, runner: *runnerName, verbose: *verbose, dryRun: *dryRun, detach: *detach, dir: dir, job: j, artifactsDir: arts, serve: serve}
	if fromCompose {
		opts.service, opts.composeFiles = res.Service, res.Files
	}
	return opts, 0, true
}

// parseServe builds the serve block from the --serve values and --idle,
// refusing what the runner would, in words that name the flag at fault.
func parseServe(ports []string, idle time.Duration) (*runner.Serve, error) {
	s := &runner.Serve{Idle: idle}
	for _, p := range ports {
		n, err := strconv.Atoi(p)
		if err != nil {
			return nil, fmt.Errorf("--serve %q is not a port number", p)
		}
		s.Ports = append(s.Ports, n)
	}
	// The ports alone first, with an idle length that always passes.
	for _, check := range []struct {
		flag string
		s    runner.Serve
	}{{"--serve", runner.Serve{Ports: s.Ports, Idle: time.Hour}}, {"--idle", *s}} {
		if err := check.s.Validate(); err != nil {
			return nil, fmt.Errorf("%s: %s", check.flag, strings.TrimPrefix(err.Error(), "serve: "))
		}
	}
	return s, nil
}

// composeJob builds the job from the Compose files opts finds or names, in
// the repo that opts.Dir is in, and prints their warnings on stderr.
// fromCompose is false when the job is to come from the flags alone: there
// are no Compose files, or they have no job service and --image (imageGiven)
// was given without --service (serviceGiven), which composeJob says on
// stderr. The result names its Compose files from the repo's top level.
func composeJob(ctx context.Context, opts compose.Options, serviceGiven, imageGiven bool, stderr io.Writer) (res compose.Result, fromCompose bool, err error) {
	if opts.RepoTop, err = snapshot.TopLevel(ctx, opts.Dir); err != nil {
		return compose.Result{}, false, err
	}
	res, err = compose.Load(ctx, opts)
	for _, w := range res.Warnings {
		fmt.Fprintf(stderr, "allmyram run: %s\n", w)
	}
	var notFound *compose.ServiceNotFoundError
	switch {
	case err == nil:
		res.Files = repoRelative(opts.RepoTop, res.Files)
		return res, true, nil
	case errors.Is(err, compose.ErrNoCompose):
		if serviceGiven {
			return compose.Result{}, false, fmt.Errorf("--service %q: no Compose files found in this repo", opts.Service)
		}
		return compose.Result{}, false, nil
	case errors.As(err, &notFound):
		files := strings.Join(repoRelative(opts.RepoTop, notFound.Files), ", ")
		// The service may be in a file skipped as ignored by git; the
		// warnings above say so too, but the error is what is read.
		var skipped string
		if len(notFound.Skipped) > 0 {
			skipped = "; " + compose.IgnoredNote(repoRelative(opts.RepoTop, notFound.Skipped))
		}
		switch {
		case serviceGiven:
			return compose.Result{}, false, fmt.Errorf("no service %q in %s%s", notFound.Service, files, skipped)
		case imageGiven:
			fmt.Fprintf(stderr, "allmyram run: found Compose files (%s) but no service named %q; running --image without services\n", files, notFound.Service)
			return compose.Result{}, false, nil
		default:
			return compose.Result{}, false, fmt.Errorf("no service %q in %s%s; name one with --service, or pass --image to run without services", notFound.Service, files, skipped)
		}
	default:
		return compose.Result{}, false, err
	}
}

// repoRelative names files by their paths from the repo's top level, as the
// user knows them; a file it can't place there keeps its path.
func repoRelative(top string, files []string) []string {
	resolve := func(p string) string {
		if real, err := filepath.EvalSymlinks(p); err == nil {
			return real
		}
		return p
	}
	top = resolve(top)
	names := make([]string, len(files))
	for i, f := range files {
		names[i] = f
		if rel, err := filepath.Rel(top, resolve(f)); err == nil && filepath.IsLocal(rel) {
			names[i] = filepath.ToSlash(rel)
		}
	}
	return names
}

func runRun(args []string, stdout, stderr io.Writer) int {
	opts, code, ok := parseRunFlags(args, stderr)
	if !ok {
		return code
	}
	if opts.dryRun {
		var out any = opts.job
		if opts.serve != nil {
			// Beside the job, as the submit request carries it.
			out = struct {
				Job   job.Job       `json:"job"`
				Serve *runner.Serve `json:"serve"`
			}{opts.job, opts.serve}
		}
		b, err := json.MarshalIndent(out, "", "  ")
		if err != nil {
			fmt.Fprintf(stderr, "allmyram run: %v\n", err)
			return client.ExitFailed
		}
		fmt.Fprintf(stdout, "%s\n", b)
		return 0
	}
	printNotices(opts.job, stderr)
	c, err := loadClient(opts.config, opts.runner, opts.verbose, stdinIsTerminal(), true, stderr)
	if err != nil {
		fmt.Fprintf(stderr, "allmyram run: %v\n", err)
		return client.ExitFailed
	}
	c.SetArtifactsDir(opts.artifactsDir)
	self, err := os.Executable()
	if err != nil {
		fmt.Fprintf(stderr, "allmyram run: find this executable for git: %v\n", err)
		return client.ExitFailed
	}
	// SIGINT or SIGTERM cancels the run; a second stops waiting for the
	// runner to confirm. A detached run is past their reach once it returns.
	intr := client.NotifyInterrupts()
	defer intr.Stop()
	c.AbortWaitOn(intr.Abort)
	if opts.detach {
		// With SIGPIPE caught, writing the run ID to a closed stdout returns
		// EPIPE where it would otherwise end the process before it could
		// name the run, which goes on, on stderr.
		pipe := make(chan os.Signal, 1)
		signal.Notify(pipe, syscall.SIGPIPE)
		defer signal.Stop(pipe)
	}
	return c.Run(intr.Cancel, client.RunRequest{
		Dir: opts.dir, Job: opts.job, Self: self, Service: opts.service, ComposeFiles: opts.composeFiles, Detach: opts.detach, Serve: opts.serve,
	}, stdout, stderr)
}

// printNotices tells the user what to know about the job before it runs.
func printNotices(j job.Job, stderr io.Writer) {
	if j.GPU {
		fmt.Fprintln(stderr, "allmyram run: GPU support is beta: it is tested only with nvidia-smi, a CUDA sample and Ollama, and the runner may pin gVisor's GPU proxy to an older NVIDIA driver interface than the host's")
	}
}

// runCommandFlags parses the flags of attach, status and cancel, which all
// take --runner and one run ID; extra, if not nil, adds a command's own
// flags. ok is false when the caller should return code: 0 after -h,
// usageCode for bad usage.
func runCommandFlags(name, when string, args []string, stderr io.Writer, usageCode int, extra func(*flag.FlagSet)) (config, runner, runID string, verbose bool, code int, ok bool) {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprintf(stderr, "usage: allmyram %s --runner NAME RUN\n\nUse %s\n\nflags:\n", name, when)
		fs.PrintDefaults()
	}
	configPath := configFlag(fs)
	runnerName := runnerFlag(fs)
	verboseOn := verboseFlag(fs)
	if extra != nil {
		extra(fs)
	}
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return "", "", "", false, 0, false
		}
		return "", "", "", false, usageCode, false
	}
	if *runnerName == "" {
		fmt.Fprintf(stderr, "allmyram %s: --runner is required\n", name)
		return "", "", "", false, usageCode, false
	}
	if fs.NArg() != 1 {
		fmt.Fprintf(stderr, "allmyram %s: want one run ID, got %q\n", name, fs.Args())
		fs.Usage()
		return "", "", "", false, usageCode, false
	}
	return *configPath, *runnerName, fs.Arg(0), *verboseOn, 0, true
}

// artifactsDirFlag adds --artifacts-dir, where run and attach fetch a run's
// artifacts to, to fs.
func artifactsDirFlag(fs *flag.FlagSet) *string {
	return fs.String("artifacts-dir", "", "fetch the artifacts the job leaves into `DIR`/RUN (default ./"+client.DefaultArtifactsDir+"/RUN)")
}

func runAttach(args []string, stdout, stderr io.Writer) int {
	var artifactsDir *string
	config, runner, runID, verbose, code, ok := runCommandFlags("attach",
		"to follow a run's output from its start, as `allmyram run` does, and exit with its exit status (122, 124, 125, 126 and 130 as for run). Ctrl-C or SIGTERM cancels the run, as for run. When the run ends, its artifacts are fetched as run fetches them.",
		args, stderr, client.ExitFailed, func(fs *flag.FlagSet) { artifactsDir = artifactsDirFlag(fs) })
	if !ok {
		return code
	}
	arts, err := absUnlessEmpty(*artifactsDir)
	if err != nil {
		fmt.Fprintf(stderr, "allmyram attach: --artifacts-dir: %v\n", err)
		return client.ExitFailed
	}
	c, err := loadClient(config, runner, verbose, stdinIsTerminal(), true, stderr)
	if err != nil {
		fmt.Fprintf(stderr, "allmyram attach: %v\n", err)
		return client.ExitFailed
	}
	c.SetArtifactsDir(arts)
	intr := client.NotifyInterrupts()
	defer intr.Stop()
	c.AbortWaitOn(intr.Abort)
	return c.Attach(intr.Cancel, runID, stdout, stderr)
}

func runStatus(args []string, stdout, stderr io.Writer) int {
	config, runner, runID, verbose, code, ok := runCommandFlags("status",
		"to print a run's state as JSON: run_id, state (Starting, WaitingForServices, Running, Exited or Stopped), exit_code, reason, detail (why a run failed to start), waiting_for (the services whose health a WaitingForServices run still waits on), created, finished, teardown_pending (the run ended but its sandbox is not stopped yet), pads (what became of its scratch pads), usage (the memory peak, CPU time, and the most /tmp held and the disk outside /workspace and pads had written, so far for a run that is going, from a runner that measures them) and artifacts (what became of the files the job left in $ALLMYRAM_ARTIFACTS, shown only to the laptop that submitted the run).",
		args, stderr, 2, nil)
	if !ok {
		return code
	}
	c, err := loadClient(config, runner, verbose, stdinIsTerminal(), true, stderr)
	if err == nil {
		err = c.Status(context.Background(), runID, stdout)
	}
	if err != nil {
		fmt.Fprintf(stderr, "allmyram status: %v\n", err)
		return 1
	}
	return 0
}

func runCancel(args []string, stdout, stderr io.Writer) int {
	config, runner, runID, verbose, code, ok := runCommandFlags("cancel",
		"to stop a run. Cancelling a run that has already ended does nothing, unless the\nrunner is still stopping its sandbox: then it says so and exits 1.",
		args, stderr, 2, nil)
	if !ok {
		return code
	}
	c, err := loadClient(config, runner, verbose, stdinIsTerminal(), false, stderr)
	if err == nil {
		err = c.Cancel(context.Background(), runID)
	}
	if err != nil {
		fmt.Fprintf(stderr, "allmyram cancel: %v\n", err)
		return 1
	}
	return 0
}

// absUnlessEmpty is path made absolute, or "" for "".
func absUnlessEmpty(path string) (string, error) {
	if path == "" {
		return "", nil
	}
	return filepath.Abs(path)
}

func runArtifacts(args []string, stdout, stderr io.Writer) int {
	fs := newFlagSetWithArgs("artifacts", "RUN", "to fetch a run's artifacts, the files its job left in $ALLMYRAM_ARTIFACTS, when run or attach did not: they go into DIR/RUN, and the runner deletes its copy. Only the laptop that submitted the run can fetch them, until they expire. Exits 0 when they were fetched, 1 when the run has none, they are gone, or the fetch failed.", stderr)
	configPath := configFlag(fs)
	runnerName := fs.String("runner", "", "the runner, by its name in the client config (default: the run's runner, from this laptop's ledger)")
	dir := fs.String("dir", "", "fetch them into `DIR`/RUN (default ./"+client.DefaultArtifactsDir+"/RUN)")
	verbose := verboseFlag(fs)
	operands, code, ok := parseFlagsWithArgs(fs, args, 1)
	if !ok {
		return code
	}
	runID := operands[0]
	arts, err := absUnlessEmpty(*dir)
	if err != nil {
		fmt.Fprintf(stderr, "allmyram artifacts: --dir: %v\n", err)
		return 2
	}
	name := *runnerName
	if name == "" {
		if name, err = ledgerRunner(*configPath, runID); err != nil {
			fmt.Fprintf(stderr, "allmyram artifacts: %v; name its runner with --runner\n", err)
			if errors.Is(err, errNotInLedger) {
				return 2
			}
			return 1
		}
	}
	c, err := loadClient(*configPath, name, *verbose, stdinIsTerminal(), true, stderr)
	if err != nil {
		fmt.Fprintf(stderr, "allmyram artifacts: %v\n", err)
		return 1
	}
	c.SetArtifactsDir(arts)
	// An interrupt ends the fetch through ctx, so that what it unpacked so
	// far is removed.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return c.Artifacts(ctx, runID, stdout, stderr)
}

// errNotInLedger: the ledger, read whole, does not hold the run.
var errNotInLedger = errors.New("is not in this laptop's ledger")

// ledgerRunner is the runner this laptop's ledger records run runID on;
// errNotInLedger when the ledger, read whole, has none.
func ledgerRunner(configPath, runID string) (string, error) {
	if configPath == "" {
		var err error
		if configPath, err = laptopdir.DefaultConfigPath(); err != nil {
			return "", err
		}
	}
	d, err := laptopdir.Open(configPath)
	if err != nil {
		return "", err
	}
	lines, skipped, unread, err := ledger.Open(d).Read(time.Time{})
	if err != nil {
		return "", fmt.Errorf("could not read the ledger: %w", err)
	}
	for _, r := range ledger.Runs(lines) {
		if r.RunID == runID && r.Runner != "" {
			return r.Runner, nil
		}
	}
	// The run may be in what could not be read.
	var missed []string
	if len(unread) > 0 {
		missed = append(missed, "could not read "+strings.Join(unread, ", "))
	}
	if skipped > 0 {
		missed = append(missed, fmt.Sprintf("skipped %d unreadable lines", skipped))
	}
	if len(missed) > 0 {
		return "", fmt.Errorf("run %q is not in the part of this laptop's ledger that could be read (%s)", runID, strings.Join(missed, "; "))
	}
	return "", fmt.Errorf("run %q %w", runID, errNotInLedger)
}
