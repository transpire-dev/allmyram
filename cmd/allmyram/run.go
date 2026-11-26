package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"strconv"
	"strings"

	"golang.org/x/crypto/ssh"
	"golang.org/x/term"

	"allmyram/internal/client"
	"allmyram/internal/job"
	"allmyram/internal/laptopdir"
	"allmyram/internal/owner"
	"allmyram/internal/trust"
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
	return fs.Bool("verbose", false, "also print tailcat's connection log lines to stderr (hidden by default)")
}

// stdinIsTerminal reports whether the command was run at a terminal, where
// the owner is present to approve an early day-key renewal. Tests replace it.
var stdinIsTerminal = func() bool { return term.IsTerminal(int(os.Stdin.Fd())) }

// loadClient makes sure of the client certificate, renewing the day key early
// when atTerminal, and loads the client for the named runner from configPath,
// or from the default config when configPath is empty.
func loadClient(configPath, runner string, verbose, atTerminal bool, stderr io.Writer) (*client.Client, error) {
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
	if err == nil && verbose {
		c.LogTailcat(stderr)
	}
	return c, err
}

// clientOptions makes sure the laptop at configPath has a valid client
// certificate (see owner.Laptop.EnsureClientCert) and returns the client
// options that renew it the same way when a run outlives it, sign renewed
// host certificates with its day key, and warn on stderr. A command decides
// atTerminal once, when it starts.
func clientOptions(configPath string, atTerminal bool, stderr io.Writer) (client.Options, error) {
	laptop, err := owner.Open(configPath)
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

// parseMemory parses a byte count, optionally with a K, M, G or T suffix
// (powers of 1024, either case).
func parseMemory(s string) (int64, error) {
	num, shift := s, 0
	if s != "" {
		if i := strings.IndexByte("KMGT", byte(strings.ToUpper(s[len(s)-1:])[0])); i >= 0 {
			num, shift = s[:len(s)-1], 10*(i+1)
		}
	}
	n, err := strconv.ParseInt(num, 10, 64)
	if err != nil || n <= 0 || n > math.MaxInt64>>shift {
		return 0, fmt.Errorf("%q is not a positive byte count such as 4G, 512M or 1000000", s)
	}
	return n << shift, nil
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

// parsePad parses a --pad or --global-pad value, NAME:PATH[:OPTION...], where
// an option is ro, fresh or max=SIZE. It checks only the syntax; job.Validate
// checks the pad.
func parsePad(scope job.PadScope, s string) (job.Pad, error) {
	parts := strings.Split(s, ":")
	if len(parts) < 2 || parts[0] == "" || parts[1] == "" {
		return job.Pad{}, fmt.Errorf("%q is not NAME:PATH[:OPTION...]", s)
	}
	p := job.Pad{Name: parts[0], Scope: scope, Path: parts[1]}
	for _, opt := range parts[2:] {
		switch {
		case opt == "ro":
			p.ReadOnly = true
		case opt == "fresh":
			p.Fresh = true
		case strings.HasPrefix(opt, "max="):
			n, err := parseMemory(strings.TrimPrefix(opt, "max="))
			if err != nil {
				return job.Pad{}, fmt.Errorf("pad option max: %w", err)
			}
			p.SoftMaxBytes = n
		default:
			return job.Pad{}, fmt.Errorf("unknown pad option %q in %q (want ro, fresh or max=SIZE; pad paths can't contain ':')", opt, s)
		}
	}
	return p, nil
}

// runOptions is a parsed `allmyram run`.
type runOptions struct {
	config, runner string
	verbose        bool
	job            job.Job
}

// parseRunFlags parses `allmyram run`'s arguments. ok is false when the
// caller should return code: 0 after -h, client.ExitFailed for bad usage
// (every other status belongs to the job).
func parseRunFlags(args []string, stderr io.Writer) (opts runOptions, code int, ok bool) {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprintf(stderr, `usage: allmyram run --runner NAME --image IMAGE [flags] -- COMMAND [ARG...]

Use to run COMMAND on a runner against a snapshot of this git working tree
(tracked changes, plus untracked files .gitignore does not exclude). The job's
output appears on the matching local streams and survives disconnects, and
allmyram exits with the job's exit status, except: 124 the job hit its time
limit; 125 allmyram itself failed or the job never started or lost its
sandbox; 126 the runner restarted under the job or stayed unreachable for 10
minutes, or could not confirm a cancel; 130 the run was cancelled.

Ctrl-C or SIGTERM cancels the run and waits for the runner to confirm; a
second one stops waiting. A client killed outright leaves the run going, to
follow again with allmyram attach.

flags:
`)
		fs.PrintDefaults()
	}
	config := configFlag(fs)
	runner := runnerFlag(fs)
	verbose := verboseFlag(fs)
	image := fs.String("image", "", "container image to run COMMAND in (required)")
	memory := fs.String("memory", "4G", "memory limit: bytes, or a number with K, M, G or T (powers of 1024)")
	cpus := fs.String("cpus", "4", "CPU limit in CPUs; fractions allowed, such as 0.5")
	pids := fs.Int64("pids", 4096, "limit on the job's processes and threads")
	timeLimit := fs.Duration("time-limit", 0, "stop the job after this long, such as 2h (default: the runner's, normally 2h)")
	workdir := fs.String("workdir", "", "directory to run COMMAND in, relative to the repo's top level")
	gpu := fs.Bool("gpu", false, "ask for the runner's GPU (beta)")
	env := envFlag{}
	fs.Var(env, "env", "`K=V` to set in the job's environment; repeatable")

	var pads []job.Pad
	var padErr error // the first bad pad value, reported after parsing like the other run errors
	padFlag := func(name string, scope job.PadScope) func(string) error {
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
	fs.Func("pad", "a scratch pad shared by jobs on this repo, `NAME:PATH[:OPTION...]`: PATH in the job starts as a clone of the pad and is published back when the job ends. PATH can't contain ':'. Options: ro (never publish), fresh (start empty), max=SIZE (soft size limit, such as 2G). Repeatable; at most 8 pads", padFlag("pad", job.PadRepo))
	fs.Func("global-pad", "like --pad, but shared by every repo on the runner, `NAME:PATH[:OPTION...]`", padFlag("global-pad", job.PadGlobal))

	usage := func(format string, a ...any) (runOptions, int, bool) {
		fmt.Fprintf(stderr, "allmyram run: "+format+"\n", a...)
		return runOptions{}, client.ExitFailed, false
	}
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return runOptions{}, 0, false
		}
		return runOptions{}, client.ExitFailed, false
	}
	if padErr != nil {
		return usage("%v", padErr)
	}
	if *runner == "" {
		return usage("--runner is required")
	}
	if *image == "" {
		return usage("--image is required")
	}
	if fs.NArg() == 0 {
		return usage("no command to run; put it after the flags (usage: allmyram run [flags] -- COMMAND [ARG...])")
	}
	mem, err := parseMemory(*memory)
	if err != nil {
		return usage("--memory: %v", err)
	}
	millis, err := parseCPUs(*cpus)
	if err != nil {
		return usage("--cpus: %v", err)
	}
	j := job.Job{
		Image:      *image,
		Command:    fs.Args(),
		WorkingDir: *workdir,
		Limits:     job.Limits{MemoryBytes: mem, CPUMillis: millis, Pids: *pids},
		TimeLimit:  *timeLimit,
		GPU:        *gpu,
	}
	if len(env) > 0 {
		j.Env = env
	}
	j.Pads = pads
	if err := j.Validate(); err != nil {
		return usage("%v", err)
	}
	return runOptions{config: *config, runner: *runner, verbose: *verbose, job: j}, 0, true
}

func runRun(args []string, stdout, stderr io.Writer) int {
	opts, code, ok := parseRunFlags(args, stderr)
	if !ok {
		return code
	}
	printNotices(opts.job, stderr)
	c, err := loadClient(opts.config, opts.runner, opts.verbose, stdinIsTerminal(), stderr)
	if err != nil {
		fmt.Fprintf(stderr, "allmyram run: %v\n", err)
		return client.ExitFailed
	}
	self, err := os.Executable()
	if err != nil {
		fmt.Fprintf(stderr, "allmyram run: find this executable for git: %v\n", err)
		return client.ExitFailed
	}
	dir, err := os.Getwd()
	if err != nil {
		fmt.Fprintf(stderr, "allmyram run: %v\n", err)
		return client.ExitFailed
	}
	// SIGINT or SIGTERM cancels the run; a second stops waiting for the
	// runner to confirm.
	intr := client.NotifyInterrupts()
	defer intr.Stop()
	c.AbortWaitOn(intr.Abort)
	return c.Run(intr.Cancel, client.RunRequest{Dir: dir, Job: opts.job, Self: self}, stdout, stderr)
}

// printNotices tells the user what to know about the job before it runs.
func printNotices(j job.Job, stderr io.Writer) {
	if j.GPU {
		fmt.Fprintln(stderr, "allmyram run: GPU support is beta: it is tested only with nvidia-smi, a CUDA sample and Ollama, and the runner may pin gVisor's GPU proxy to an older NVIDIA driver interface than the host's")
	}
}

// runCommandFlags parses the flags of attach, status and cancel, which all
// take --runner and one run ID. ok is false when the caller should return
// code: 0 after -h, usageCode for bad usage.
func runCommandFlags(name, when string, args []string, stderr io.Writer, usageCode int) (config, runner, runID string, verbose bool, code int, ok bool) {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprintf(stderr, "usage: allmyram %s --runner NAME RUN\n\nUse %s\n\nflags:\n", name, when)
		fs.PrintDefaults()
	}
	configPath := configFlag(fs)
	runnerName := runnerFlag(fs)
	verboseOn := verboseFlag(fs)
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

func runAttach(args []string, stdout, stderr io.Writer) int {
	config, runner, runID, verbose, code, ok := runCommandFlags("attach",
		"to follow a run's output from its start, as `allmyram run` does, and exit with its exit status (124, 125, 126 and 130 as for run). Ctrl-C or SIGTERM cancels the run, as for run.",
		args, stderr, client.ExitFailed)
	if !ok {
		return code
	}
	c, err := loadClient(config, runner, verbose, stdinIsTerminal(), stderr)
	if err != nil {
		fmt.Fprintf(stderr, "allmyram attach: %v\n", err)
		return client.ExitFailed
	}
	intr := client.NotifyInterrupts()
	defer intr.Stop()
	c.AbortWaitOn(intr.Abort)
	return c.Attach(intr.Cancel, runID, stdout, stderr)
}

func runStatus(args []string, stdout, stderr io.Writer) int {
	config, runner, runID, verbose, code, ok := runCommandFlags("status",
		"to print a run's state as JSON: run_id, state (Starting, Running, Exited or Stopped), exit_code, reason, detail (why a run failed to start), created, finished, teardown_pending (the run ended but its sandbox is not stopped yet) and pads (what became of its scratch pads).",
		args, stderr, 2)
	if !ok {
		return code
	}
	c, err := loadClient(config, runner, verbose, stdinIsTerminal(), stderr)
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
		args, stderr, 2)
	if !ok {
		return code
	}
	c, err := loadClient(config, runner, verbose, stdinIsTerminal(), stderr)
	if err == nil {
		err = c.Cancel(context.Background(), runID)
	}
	if err != nil {
		fmt.Fprintf(stderr, "allmyram cancel: %v\n", err)
		return 1
	}
	return 0
}
