package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"allmyram/internal/job"
	"allmyram/internal/laptopdir"
	"allmyram/internal/owner"
	"allmyram/internal/skew"
	"allmyram/internal/trust"
	"allmyram/internal/trust/trusttest"
)

func TestMain(m *testing.M) {
	// `allmyram run` starts git with this executable, the test binary, as
	// its ssh: "<self> git-ssh HOST CMD".
	if len(os.Args) > 1 && os.Args[1] == "git-ssh" {
		os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
	}
	os.Exit(m.Run())
}

func runCmd(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	return runCmdIn(t, "", args...)
}

// runCmdIn runs allmyram with stdin as its standard input.
func runCmdIn(t *testing.T, stdin string, args ...string) (int, string, string) {
	t.Helper()
	var out, errb bytes.Buffer
	code := run(args, strings.NewReader(stdin), &out, &errb)
	return code, out.String(), errb.String()
}

func mustRun(t *testing.T, args ...string) string {
	t.Helper()
	code, out, errs := runCmd(t, args...)
	if code != 0 {
		t.Fatalf("run %v = %d, stderr: %s", args, code, errs)
	}
	return out
}

func parsePub(t *testing.T, path string) ssh.PublicKey {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	k, _, _, _, err := ssh.ParseAuthorizedKey(b)
	if err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	return k
}

// unreachable is a runner address that fails to parse, so dialling it fails
// at once without touching the network.
const unreachable = "not-a-tailcat-address"

// laptopWithDayKey sets up a laptop from an in-process agent's owner key,
// replaces its day key with one made madeAgo, and names one runner, smaug,
// at an unreachable address. It returns the config's path and the agent.
func laptopWithDayKey(t *testing.T, madeAgo time.Duration) (string, *trusttest.Agent) {
	t.Helper()
	agent := trusttest.StartAgent(t)
	ownerPub := agent.AddEd25519Owner(t)
	configPath := filepath.Join(t.TempDir(), "allmyram", "client.json")
	_, err := owner.Init(context.Background(), owner.InitOptions{
		ConfigPath: configPath, AgentSocket: agent.Socket, OwnerFingerprint: ssh.FingerprintSHA256(ownerPub),
	})
	if err != nil {
		t.Fatal(err)
	}
	setDayKey(t, configPath, agent, madeAgo)
	dir, err := laptopdir.Open(configPath)
	if err != nil {
		t.Fatal(err)
	}
	hostKey := trusttest.Ed25519Signer(t).PublicKey()
	err = dir.UpdateConfig(func(c *laptopdir.Config) error {
		c.Runners["smaug"] = laptopdir.RunnerEntry{
			Address: unreachable,
			HostKey: strings.TrimSpace(string(ssh.MarshalAuthorizedKey(hostKey))),
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return configPath, agent
}

// setDayKey replaces the laptop's day key with one the agent's owner key
// certified madeAgo.
func setDayKey(t *testing.T, configPath string, agent *trusttest.Agent, madeAgo time.Duration) {
	t.Helper()
	dir, err := laptopdir.Open(configPath)
	if err != nil {
		t.Fatal(err)
	}
	ownerPub, err := dir.OwnerPub()
	if err != nil {
		t.Fatal(err)
	}
	o, err := trust.ConnectOwner(agent.Socket, ownerPub)
	if err != nil {
		t.Fatal(err)
	}
	defer o.Close()
	day, keyPEM, err := trust.NewDayKey(o.Signer(), time.Now().Add(-madeAgo))
	if err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string][]byte{laptopdir.DayKeyFile: keyPEM, laptopdir.DayCertFile: ssh.MarshalAuthorizedKey(day.Cert)} {
		if err := os.WriteFile(dir.File(name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// A run or attach that outlives its day key renews it through the client's
// Refresh, early only when the command started at a terminal.
func TestClientOptionsRefreshRenews(t *testing.T) {
	for _, atTerminal := range []bool{false, true} {
		t.Run(fmt.Sprintf("atTerminal=%v", atTerminal), func(t *testing.T) {
			configPath, agent := laptopWithDayKey(t, time.Hour)
			opts, err := clientOptions(configPath, atTerminal, io.Discard)
			if err != nil {
				t.Fatal(err)
			}
			if opts.Refresh == nil {
				t.Fatal("clientOptions sets no Refresh")
			}
			for _, step := range []struct {
				madeAgo time.Duration
				signs   int
			}{
				{17 * time.Hour, map[bool]int{false: 0, true: 1}[atTerminal]}, // 7h left
				{25 * time.Hour, 1}, // expired
			} {
				setDayKey(t, configPath, agent, step.madeAgo)
				before := agent.Signs()
				if err := opts.Refresh(context.Background()); err != nil {
					t.Fatal(err)
				}
				if got := agent.Signs() - before; got != step.signs {
					t.Errorf("refresh with a day key made %v ago asked for %d signatures, want %d", step.madeAgo, got, step.signs)
				}
			}
		})
	}
}

// The client options measure the laptop's clock through the laptop's own
// hourly cache.
func TestClientOptionsLaptopOffset(t *testing.T) {
	configPath, _ := laptopWithDayKey(t, time.Hour)
	dir, err := laptopdir.Open(configPath)
	if err != nil {
		t.Fatal(err)
	}
	skew.LaptopOffset(dir.File(laptopdir.ClockOffsetFile), skew.DefaultNTPServer,
		func(string) (time.Duration, error) { return 3 * time.Minute, nil }, time.Now())
	opts, err := clientOptions(configPath, false, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if opts.LaptopOffset == nil {
		t.Fatal("clientOptions sets no LaptopOffset")
	}
	if got := opts.LaptopOffset(); got.Kind != skew.Measured || got.Fast != 3*time.Minute {
		t.Errorf("LaptopOffset = %+v, want the cached 3m fast", got)
	}
}

// claimTerminal makes commands believe they run at a terminal until the test
// ends.
func claimTerminal(t *testing.T) {
	prev := stdinIsTerminal
	stdinIsTerminal = func() bool { return true }
	t.Cleanup(func() { stdinIsTerminal = prev })
}

func TestGitSSHNeverRenewsEarly(t *testing.T) {
	t.Setenv("ALLMYRAM_RUNNER", "smaug")
	t.Setenv("ALLMYRAM_VERBOSE", "")
	claimTerminal(t)
	for _, tc := range []struct {
		name    string
		madeAgo time.Duration
		signs   int
	}{
		{"7h left", 17 * time.Hour, 0},
		// git-ssh does make sure of the client certificate: an expired
		// day key is renewed.
		{"expired", 25 * time.Hour, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			configPath, agent := laptopWithDayKey(t, tc.madeAgo)
			t.Setenv("ALLMYRAM_CONFIG", configPath)
			before := agent.Signs()
			code, _, errs := runCmd(t, "git-ssh", "allmyram", "git-upload-pack 'x'")
			if code != 255 || !strings.Contains(errs, "could not reach runner") {
				t.Errorf("git-ssh: code=%d stderr=%q, want 255 failing to reach the runner", code, errs)
			}
			if got := agent.Signs() - before; got != tc.signs {
				t.Errorf("git-ssh asked the owner key for %d signatures, want %d", got, tc.signs)
			}
		})
	}
}

func TestTerminalCommandRenewsEarly(t *testing.T) {
	claimTerminal(t)
	configPath, agent := laptopWithDayKey(t, 17*time.Hour) // 7h left
	before := agent.Signs()
	code, _, errs := runCmd(t, "status", "--config", configPath, "--runner", "smaug", "r-0123456789abcdef")
	if code != 1 || !strings.Contains(errs, "could not reach runner") {
		t.Errorf("status: code=%d stderr=%q, want 1 failing to reach the runner", code, errs)
	}
	if got := agent.Signs() - before; got != 1 {
		t.Errorf("status at a terminal asked the owner key for %d signatures, want 1", got)
	}
}

func TestRunRenewsAtStartOnly(t *testing.T) {
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_SYSTEM", "/dev/null")
	configPath, agent := laptopWithDayKey(t, 25*time.Hour) // expired
	repo := t.TempDir()
	for _, args := range [][]string{
		{"init", "-q"},
		{"-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "--allow-empty", "-m", "first"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	t.Chdir(repo)
	before := agent.Signs()
	code, _, errs := runCmd(t, "run", "--config", configPath, "--runner", "smaug", "--image", "alpine", "true")
	// The push runs git-ssh, which fails to reach the runner.
	if code != 125 || !strings.Contains(errs, "git-ssh") || !strings.Contains(errs, "could not reach runner") {
		t.Errorf("run: code=%d stderr=%q, want 125 with git-ssh failing to reach the runner", code, errs)
	}
	if got := agent.Signs() - before; got != 1 {
		t.Errorf("run, including its git-ssh, asked the owner key for %d signatures, want 1", got)
	}
}

func TestParseRunFlags(t *testing.T) {
	var stderr bytes.Buffer
	opts, code, ok := parseRunFlags([]string{
		"--runner", "smaug", "--image", "ghcr.io/x/y:1", "--memory", "2G", "--cpus", "0.5",
		"--pids", "10", "--time-limit", "90m", "--workdir", "meristem",
		"--env", "A=1", "--env", "B=x=y", "--gpu", "--", "uv", "run", "--flag",
	}, &stderr)
	if !ok {
		t.Fatalf("parse failed (%d): %s", code, stderr.String())
	}
	want := job.Job{
		Image:      "ghcr.io/x/y:1",
		Command:    []string{"uv", "run", "--flag"},
		Env:        map[string]string{"A": "1", "B": "x=y"},
		WorkingDir: "meristem",
		Limits:     job.Limits{MemoryBytes: 2 << 30, CPUMillis: 500, Pids: 10},
		TimeLimit:  90 * time.Minute,
		GPU:        true,
	}
	if opts.runner != "smaug" || !reflect.DeepEqual(opts.job, want) {
		t.Errorf("got runner %q job %+v, want smaug %+v", opts.runner, opts.job, want)
	}
}

func TestParseRunFlagsDefaults(t *testing.T) {
	var stderr bytes.Buffer
	opts, _, ok := parseRunFlags([]string{"--runner", "smaug", "--image", "alpine", "true"}, &stderr)
	if !ok {
		t.Fatalf("parse failed: %s", stderr.String())
	}
	want := job.Limits{MemoryBytes: 4 << 30, CPUMillis: 4000, Pids: 4096}
	if opts.job.Limits != want || opts.job.TimeLimit != 0 || opts.job.GPU || !reflect.DeepEqual(opts.job.Command, []string{"true"}) {
		t.Errorf("defaults: %+v", opts.job)
	}
}

func TestParseRunFlagsRefusals(t *testing.T) {
	base := []string{"--runner", "smaug", "--image", "alpine"}
	for name, tc := range map[string]struct {
		args []string
		want string
	}{
		"no runner":   {[]string{"--image", "alpine", "true"}, "--runner"},
		"no image":    {[]string{"--runner", "smaug", "true"}, "--image"},
		"no command":  {base, "command"},
		"bad memory":  {append(append([]string{}, base...), "--memory", "4X", "true"), "--memory"},
		"zero cpus":   {append(append([]string{}, base...), "--cpus", "0", "true"), "--cpus"},
		"bad env":     {append(append([]string{}, base...), "--env", "NOEQUALS", "true"), "K=V"},
		"empty env":   {append(append([]string{}, base...), "--env", "=v", "true"), "K=V"},
		"tiny cpus":   {append(append([]string{}, base...), "--cpus", "0.001", "true"), "cpu"},
		"unknown":     {append(append([]string{}, base...), "--bogus", "true"), "bogus"},
		"proxy env":   {append(append([]string{}, base...), "--env", "HTTP_PROXY=x", "true"), "HTTP_PROXY"},
		"escape cwd":  {append(append([]string{}, base...), "--workdir", "../x", "true"), "working_dir"},
		"neg timeout": {append(append([]string{}, base...), "--time-limit", "-1h", "true"), "time_limit"},
	} {
		var stderr bytes.Buffer
		_, code, ok := parseRunFlags(tc.args, &stderr)
		if ok || code != 125 || !strings.Contains(stderr.String(), tc.want) {
			t.Errorf("%s: ok=%v code=%d stderr=%q, want 125 mentioning %q", name, ok, code, stderr.String(), tc.want)
		}
	}
}

func TestParseMemory(t *testing.T) {
	for in, want := range map[string]int64{"4G": 4 << 30, "512m": 512 << 20, "1T": 1 << 40, "64K": 64 << 10, "1000": 1000} {
		if got, err := parseMemory(in); err != nil || got != want {
			t.Errorf("parseMemory(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, in := range []string{"", "G", "-1G", "0", "1.5G", "4GB", "99999999999T"} {
		if got, err := parseMemory(in); err == nil {
			t.Errorf("parseMemory(%q) = %d, want an error", in, got)
		}
	}
}

func TestClientCommandUsage(t *testing.T) {
	for _, tc := range []struct {
		args []string
		code int
	}{
		{[]string{"run"}, 125},
		{[]string{"attach", "--runner", "smaug"}, 125},
		{[]string{"attach", "r-0123456789abcdef"}, 125},
		{[]string{"status", "--runner", "smaug"}, 2},
		{[]string{"status", "--runner", "smaug", "a", "b"}, 2},
		{[]string{"cancel", "r-0123456789abcdef"}, 2},
	} {
		code, _, errs := runCmd(t, tc.args...)
		if code != tc.code || !strings.Contains(errs, "usage") && !strings.Contains(errs, "required") {
			t.Errorf("%v: code=%d stderr=%q, want %d with usage", tc.args, code, errs, tc.code)
		}
	}
	for _, cmd := range []string{"run", "attach", "status", "cancel"} {
		code, _, errs := runCmd(t, cmd, "-h")
		if code != 0 || !strings.Contains(errs, "Use ") {
			t.Errorf("%s -h: code=%d stderr=%q", cmd, code, errs)
		}
	}
}

func TestClientCommandsReportMissingConfig(t *testing.T) {
	// A laptop directory as allmyram makes one (0700), with no config in it.
	dir := filepath.Join(t.TempDir(), "allmyram")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(dir, "client.json")
	for _, tc := range []struct {
		args []string
		code int
	}{
		{[]string{"run", "--config", missing, "--runner", "smaug", "--image", "alpine", "true"}, 125},
		{[]string{"attach", "--config", missing, "--runner", "smaug", "r-0123456789abcdef"}, 125},
		{[]string{"status", "--config", missing, "--runner", "smaug", "r-0123456789abcdef"}, 1},
		{[]string{"cancel", "--config", missing, "--runner", "smaug", "r-0123456789abcdef"}, 1},
	} {
		code, _, errs := runCmd(t, tc.args...)
		if code != tc.code || !strings.Contains(errs, missing) {
			t.Errorf("%v: code=%d stderr=%q", tc.args, code, errs)
		}
	}
}

func TestGitSSHUsage(t *testing.T) {
	code, _, errs := runCmd(t, "git-ssh")
	if code != 255 || !strings.Contains(errs, "usage") {
		t.Errorf("code=%d stderr=%q", code, errs)
	}
	t.Setenv("ALLMYRAM_RUNNER", "")
	code, _, errs = runCmd(t, "git-ssh", "allmyram", "git-receive-pack 'x'")
	if code != 255 || !strings.Contains(errs, "ALLMYRAM_RUNNER") {
		t.Errorf("without ALLMYRAM_RUNNER: code=%d stderr=%q", code, errs)
	}
}

func TestClientKeyCommand(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "client.json")
	out := mustRun(t, "client-key", "--config", cfg)
	if !regexp.MustCompile(`^nodekey:[0-9a-f]{64}\n$`).MatchString(out) {
		t.Errorf("output %q is not one nodekey:<64 hex> line", out)
	}
	if info, err := os.Stat(filepath.Join(dir, "tailcat.json")); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("identity file: %v %v", info, err)
	}
	if again := mustRun(t, "client-key", "--config", cfg); again != out {
		t.Errorf("second run printed %q, want the same key %q", again, out)
	}
	if code, _, errs := runCmd(t, "client-key", "extra"); code != 2 || !strings.Contains(errs, "usage") {
		t.Errorf("extra argument: code=%d stderr=%q", code, errs)
	}
	if code, _, errs := runCmd(t, "client-key", "-h"); code != 0 || !strings.Contains(errs, "Use ") || !strings.Contains(errs, "tailcat node key") || strings.Contains(errs, "allowed list") {
		t.Errorf("-h: code=%d stderr=%q, want help naming the tailcat node key and no allowed lists", code, errs)
	}
}

func TestVerboseFlag(t *testing.T) {
	var stderr bytes.Buffer
	opts, _, ok := parseRunFlags([]string{"--runner", "smaug", "--image", "alpine", "--verbose", "true"}, &stderr)
	if !ok || !opts.verbose {
		t.Errorf("run --verbose: ok=%v verbose=%v %s", ok, opts.verbose, stderr.String())
	}
	opts, _, _ = parseRunFlags([]string{"--runner", "smaug", "--image", "alpine", "true"}, &stderr)
	if opts.verbose {
		t.Error("run is verbose by default")
	}
	for _, name := range []string{"attach", "status", "cancel"} {
		_, _, _, verbose, _, ok := runCommandFlags(name, "x", []string{"--runner", "smaug", "--verbose", "r-1"}, &stderr, 2)
		if !ok || !verbose {
			t.Errorf("%s --verbose: ok=%v verbose=%v", name, ok, verbose)
		}
		_, _, _, verbose, _, ok = runCommandFlags(name, "x", []string{"--runner", "smaug", "r-1"}, &stderr, 2)
		if !ok || verbose {
			t.Errorf("%s default: ok=%v verbose=%v", name, ok, verbose)
		}
	}
}

func TestPrintNotices(t *testing.T) {
	var stderr bytes.Buffer
	printNotices(job.Job{GPU: true}, &stderr)
	want := "allmyram run: GPU support is beta: it is tested only with nvidia-smi, a CUDA sample and Ollama, and the runner may pin gVisor's GPU proxy to an older NVIDIA driver interface than the host's\n"
	if stderr.String() != want {
		t.Errorf("GPU job notice %q, want %q", stderr.String(), want)
	}
	stderr.Reset()
	printNotices(job.Job{}, &stderr)
	if stderr.Len() != 0 {
		t.Errorf("non-GPU job printed %q", stderr.String())
	}
}

func TestParsePad(t *testing.T) {
	for name, tc := range map[string]struct {
		scope job.PadScope
		in    string
		want  job.Pad
	}{
		"plain":       {job.PadRepo, "cargo:/root/.cargo", job.Pad{Name: "cargo", Scope: job.PadRepo, Path: "/root/.cargo"}},
		"global":      {job.PadGlobal, "uv:/cache", job.Pad{Name: "uv", Scope: job.PadGlobal, Path: "/cache"}},
		"ro":          {job.PadRepo, "a:/a:ro", job.Pad{Name: "a", Scope: job.PadRepo, Path: "/a", ReadOnly: true}},
		"fresh":       {job.PadRepo, "a:/a:fresh", job.Pad{Name: "a", Scope: job.PadRepo, Path: "/a", Fresh: true}},
		"max":         {job.PadRepo, "a:/a:max=2G", job.Pad{Name: "a", Scope: job.PadRepo, Path: "/a", SoftMaxBytes: 2 << 30}},
		"all options": {job.PadGlobal, "a:/a:fresh:max=512M", job.Pad{Name: "a", Scope: job.PadGlobal, Path: "/a", Fresh: true, SoftMaxBytes: 512 << 20}},
	} {
		got, err := parsePad(tc.scope, tc.in)
		if err != nil || got != tc.want {
			t.Errorf("%s: parsePad(%q) = %+v, %v; want %+v", name, tc.in, got, err, tc.want)
		}
	}
	for name, tc := range map[string]struct{ in, want string }{
		"unknown option": {"a:/a:rw", `"rw"`},
		"colon in path":  {"a:/x:y", `(want ro, fresh or max=SIZE; pad paths can't contain ':')`},
		"missing path":   {"a", "NAME:PATH"},
		"empty path":     {"a:", "NAME:PATH"},
		"empty name":     {":/a", "NAME:PATH"},
		"bad size":       {"a:/a:max=lots", "max"},
		"empty option":   {"a:/a:", `""`},
	} {
		if _, err := parsePad(job.PadRepo, tc.in); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: parsePad(%q) error = %v, want one mentioning %q", name, tc.in, err, tc.want)
		}
	}
}

func TestParseRunFlagsPads(t *testing.T) {
	var stderr bytes.Buffer
	opts, code, ok := parseRunFlags([]string{
		"--runner", "smaug", "--image", "alpine",
		"--pad", "cargo:/root/.cargo", "--global-pad", "uv:/cache:ro", "--pad", "target:/work/target:fresh", "--", "true",
	}, &stderr)
	if !ok {
		t.Fatalf("parse failed (%d): %s", code, stderr.String())
	}
	want := []job.Pad{
		{Name: "cargo", Scope: job.PadRepo, Path: "/root/.cargo"},
		{Name: "uv", Scope: job.PadGlobal, Path: "/cache", ReadOnly: true},
		{Name: "target", Scope: job.PadRepo, Path: "/work/target", Fresh: true},
	}
	if !reflect.DeepEqual(opts.job.Pads, want) {
		t.Errorf("pads = %+v, want %+v", opts.job.Pads, want)
	}
}

func TestParseRunFlagsPadRefusals(t *testing.T) {
	base := []string{"--runner", "smaug", "--image", "alpine"}
	for name, tc := range map[string]struct {
		pads []string
		want string
	}{
		"fresh and ro":   {[]string{"--pad", "a:/a:fresh:ro"}, "fresh"},
		"duplicate name": {[]string{"--pad", "a:/a", "--global-pad", "a:/b"}, "duplicate"},
		"bad name":       {[]string{"--pad", "A_B:/a"}, "DNS label"},
		"relative path":  {[]string{"--pad", "a:rel"}, "absolute"},
		"bad option":     {[]string{"--pad", "a:/a:nope"}, "nope"},
		"nine pads": {[]string{"--pad", "a:/a", "--pad", "b:/b", "--pad", "c:/c", "--pad", "d:/d", "--pad", "e:/e",
			"--pad", "f:/f", "--pad", "g:/g", "--pad", "h:/h", "--pad", "i:/i"}, "limit"},
	} {
		var stderr bytes.Buffer
		args := append(append(append([]string{}, base...), tc.pads...), "true")
		_, code, ok := parseRunFlags(args, &stderr)
		if ok || code != 125 || !strings.Contains(stderr.String(), tc.want) {
			t.Errorf("%s: ok=%v code=%d stderr=%q, want 125 mentioning %q", name, ok, code, stderr.String(), tc.want)
		}
	}
}

func TestParseRunFlagsPadErrorsUseRunPrefix(t *testing.T) {
	base := []string{"--runner", "smaug", "--image", "alpine"}
	for name, tc := range map[string]struct {
		args []string
		want string
	}{
		"pad":        {[]string{"--pad", "a:/x:y"}, `allmyram run: --pad "a:/x:y": unknown pad option "y"`},
		"global pad": {[]string{"--global-pad", "nocolon"}, `allmyram run: --global-pad "nocolon": "nocolon" is not NAME:PATH`},
	} {
		var stderr bytes.Buffer
		args := append(append(append([]string{}, base...), tc.args...), "true")
		_, code, ok := parseRunFlags(args, &stderr)
		if ok || code != 125 || !strings.HasPrefix(stderr.String(), tc.want) || strings.Contains(stderr.String(), "invalid value") {
			t.Errorf("%s: ok=%v code=%d stderr=%q, want 125 starting %q", name, ok, code, stderr.String(), tc.want)
		}
	}
}
