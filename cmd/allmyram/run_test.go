// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"allmyram.org/internal/laptopdir"
	"allmyram.org/internal/owner"
	"allmyram.org/internal/runner"
	"allmyram.org/internal/skew"
	"allmyram.org/internal/trust"
	"allmyram.org/internal/trust/trusttest"
	"allmyram.org/internal/version"
	"allmyram.org/job"
)

func TestMain(m *testing.M) {
	// `allmyram run` starts git with this executable, the test binary, as
	// its ssh: "<self> git-ssh HOST CMD".
	// serve's tests start this executable as "<self> serve ...", to see it
	// as a viewer does: its own process, pipes and signals.
	if len(os.Args) > 1 && (os.Args[1] == "git-ssh" || os.Args[1] == "serve") {
		os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
	}
	// `allmyram run` reads the Compose files these name; the developer's
	// shell must not choose them for the tests.
	for _, k := range []string{"COMPOSE_FILE", "COMPOSE_PATH_SEPARATOR", "COMPOSE_DISABLE_ENV_FILE"} {
		os.Unsetenv(k)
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
	return laptopWithDayKeyAt(t, filepath.Join(t.TempDir(), "allmyram", "client.json"), madeAgo)
}

// laptopWithDayKeyAt is laptopWithDayKey with its config at configPath.
func laptopWithDayKeyAt(t *testing.T, configPath string, madeAgo time.Duration) (string, *trusttest.Agent) {
	t.Helper()
	agent := trusttest.StartAgent(t)
	ownerPub := agent.AddEd25519Owner(t)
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
	repoWith(t, nil)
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
	repoWith(t, nil)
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
	repoWith(t, nil)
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
	repoWith(t, nil)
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
	repoWith(t, nil)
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
		_, _, _, verbose, _, ok := runCommandFlags(name, "x", []string{"--runner", "smaug", "--verbose", "r-1"}, &stderr, 2, nil)
		if !ok || !verbose {
			t.Errorf("%s --verbose: ok=%v verbose=%v", name, ok, verbose)
		}
		_, _, _, verbose, _, ok = runCommandFlags(name, "x", []string{"--runner", "smaug", "r-1"}, &stderr, 2, nil)
		if !ok || verbose {
			t.Errorf("%s default: ok=%v verbose=%v", name, ok, verbose)
		}
	}
}

// run warns that GPU support is beta before it contacts the runner, and
// only for a GPU job. The config named does not exist (in a laptop
// directory as allmyram makes one), so each run stops right after the
// notice, saying so.
func TestRunPrintsNotices(t *testing.T) {
	repoWith(t, nil)
	dir := filepath.Join(t.TempDir(), "allmyram")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(dir, "client.json")
	for _, tc := range []struct {
		gpu  bool
		want bool
	}{{true, true}, {false, false}} {
		args := []string{"run", "--config", config, "--runner", "smaug", "--image", "alpine"}
		if tc.gpu {
			args = append(args, "--gpu")
		}
		code, _, errs := runCmd(t, append(args, "true")...)
		if code != 125 || !strings.Contains(errs, config) {
			t.Fatalf("run --gpu=%v: code=%d stderr=%q; want 125 naming the missing %s", tc.gpu, code, errs, config)
		}
		if got := strings.Contains(errs, "GPU support is beta"); got != tc.want {
			t.Errorf("run --gpu=%v: stderr %q; want the GPU notice %v", tc.gpu, errs, tc.want)
		}
	}
}

func TestParsePad(t *testing.T) {
	for name, tc := range map[string]struct {
		scope job.PadScope
		in    string
		want  padFlag
	}{
		"plain":       {job.PadRepo, "cargo:/root/.cargo", padFlag{Pad: job.Pad{Name: "cargo", Scope: job.PadRepo, Path: "/root/.cargo"}}},
		"global":      {job.PadGlobal, "uv:/cache", padFlag{Pad: job.Pad{Name: "uv", Scope: job.PadGlobal, Path: "/cache"}}},
		"ro":          {job.PadRepo, "a:/a:ro", padFlag{Pad: job.Pad{Name: "a", Scope: job.PadRepo, Path: "/a", ReadOnly: true}, SetRO: true}},
		"fresh":       {job.PadRepo, "a:/a:fresh", padFlag{Pad: job.Pad{Name: "a", Scope: job.PadRepo, Path: "/a", Fresh: true}, SetFresh: true}},
		"max":         {job.PadRepo, "a:/a:max=2G", padFlag{Pad: job.Pad{Name: "a", Scope: job.PadRepo, Path: "/a", SoftMaxBytes: 2 << 30}, SetMax: true}},
		"all options": {job.PadGlobal, "a:/a:fresh:max=512M", padFlag{Pad: job.Pad{Name: "a", Scope: job.PadGlobal, Path: "/a", Fresh: true, SoftMaxBytes: 512 << 20}, SetFresh: true, SetMax: true}},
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
	repoWith(t, nil)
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
	repoWith(t, nil)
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
	repoWith(t, nil)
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

// repoWith makes a git repo in a temporary directory holding files (slash
// paths to contents), changes into it for the rest of the test, and returns
// its top level with symlinks resolved.
func repoWith(t *testing.T, files map[string]string) string {
	t.Helper()
	repo, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// Compose loading asks git what it ignores, so the repo ignores only
	// what its own .gitignore says: not the user's global or system config,
	// nor the global ignore file git reads unconfigured. An inherited
	// GIT_DIR or GIT_WORK_TREE would pick another repo, and GIT_CONFIG
	// would send git config's write to another file.
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_SYSTEM", "/dev/null")
	for _, k := range []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_CONFIG"} {
		t.Setenv(k, "") // restores the old value after the test
		os.Unsetenv(k)
	}
	for _, args := range [][]string{{"init", "-q"}, {"config", "core.excludesFile", "/dev/null"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	for name, content := range files {
		path := filepath.Join(repo, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(repo)
	return repo
}

// transpireFiles returns transpire's docker-compose.yml and the spec's
// compose.allmyram.yaml for it, from job/compose's test data.
func transpireFiles(t *testing.T) map[string]string {
	t.Helper()
	files := map[string]string{}
	for _, name := range []string{"docker-compose.yml", "compose.allmyram.yaml"} {
		b, err := os.ReadFile(filepath.Join("..", "..", "job", "compose", "testdata", "transpire", name))
		if err != nil {
			t.Fatal(err)
		}
		files[name] = string(b)
	}
	return files
}

// parseRun runs parseRunFlags, failing the test if it refuses.
func parseRun(t *testing.T, args ...string) (job.Job, string) {
	t.Helper()
	var stderr bytes.Buffer
	opts, code, ok := parseRunFlags(args, &stderr)
	if !ok {
		t.Fatalf("parseRunFlags %q refused (%d): %s", args, code, stderr.String())
	}
	return opts.job, stderr.String()
}

// refuseRun runs parseRunFlags and expects it to refuse with code 125.
func refuseRun(t *testing.T, args ...string) string {
	t.Helper()
	var stderr bytes.Buffer
	_, code, ok := parseRunFlags(args, &stderr)
	if ok || code != 125 {
		t.Fatalf("parseRunFlags %q: ok=%v code=%d, want a refusal with 125; stderr: %s", args, ok, code, stderr.String())
	}
	return stderr.String()
}

func serviceNames(j job.Job) []string {
	var names []string
	for _, s := range j.Services {
		names = append(names, s.Name)
	}
	return names
}

func TestRunCompose(t *testing.T) {
	files := transpireFiles(t)
	// A warned field, so the test sees Compose warnings reach stderr.
	files["compose.allmyram.yaml"] = strings.Replace(files["compose.allmyram.yaml"],
		"    image: gcr.io/cloud-spanner-emulator/emulator:1.5.56\n",
		"    image: gcr.io/cloud-spanner-emulator/emulator:1.5.56\n    restart: always\n", 1)
	repoWith(t, files)
	j, stderr := parseRun(t, "--runner", "smaug", "--", "just", "check")

	if j.Image != "registry.example/transpire-dev:2026-11" {
		t.Errorf("Image = %q, want compose.allmyram.yaml's", j.Image)
	}
	if !reflect.DeepEqual(j.Command, []string{"just", "check"}) || j.Entrypoint != nil {
		t.Errorf("Entrypoint %v Command %q, want nil and [just check]", j.Entrypoint, j.Command)
	}
	if got, want := serviceNames(j), []string{"postgres", "spanner-emulator", "spanner-emulator-health"}; !reflect.DeepEqual(got, want) {
		t.Errorf("services %q, want %q", got, want)
	}
	if j.Env["UV_CACHE_DIR"] != "/cache/uv" {
		t.Errorf("Env = %v, want the job service's", j.Env)
	}
	wantPads := []job.Pad{{Name: "uv-cache", Scope: job.PadGlobal, Path: "/cache/uv", SoftMaxBytes: 10 << 30}}
	if !reflect.DeepEqual(j.Pads, wantPads) {
		t.Errorf("Pads = %+v, want %+v", j.Pads, wantPads)
	}
	if want := (job.Limits{MemoryBytes: 4 << 30, CPUMillis: 4000, Pids: 4096}); j.Limits != want {
		t.Errorf("Limits = %+v, want the flag defaults %+v", j.Limits, want)
	}
	if want := "allmyram run: Ignoring: service spanner-emulator: restart: "; !strings.HasPrefix(stderr, want) || strings.Count(stderr, "\n") != 1 {
		t.Errorf("stderr = %q, want one line starting %q", stderr, want)
	}
}

// A Compose job takes nothing from the laptop that the snapshot leaves
// out: not the shell's environment, not an ignored .env. --env is how a
// value from the laptop gets in.
func TestRunComposeLeavesLaptopEnvironmentOut(t *testing.T) {
	t.Setenv("LAPTOP_SECRET", "from-shell")
	repoWith(t, map[string]string{
		".gitignore": ".env\n",
		".env":       "DOTENV_SECRET=from-dotenv\n",
		"compose.yaml": `services:
  job:
    image: alpine
    environment: [LAPTOP_SECRET, DOTENV_SECRET, "BOTH=${LAPTOP_SECRET}${DOTENV_SECRET}"]
`,
	})
	j, stderr := parseRun(t, "--runner", "smaug", "--env", "GIVEN=by-flag", "--", "true")
	if want := map[string]string{"BOTH": "", "GIVEN": "by-flag"}; !reflect.DeepEqual(j.Env, want) {
		t.Errorf("Env = %v, want %v", j.Env, want)
	}
	if !strings.Contains(stderr, ".env is ignored by git, so allmyram does not read it") {
		t.Errorf("stderr = %q, want it to say the ignored .env was not read", stderr)
	}
}

// Compose's warnings are printed before its refusals.
func TestRunComposeRefusal(t *testing.T) {
	repoWith(t, map[string]string{"compose.yaml": `
services:
  job:
    image: alpine
    privileged: true
    depends_on: [db]
  db:
    image: postgres:18
    restart: always
    user: nobody
`})
	stderr := refuseRun(t, "--runner", "smaug", "--", "true")
	lines := strings.Split(strings.TrimSuffix(stderr, "\n"), "\n")
	if len(lines) != 3 ||
		!strings.HasPrefix(lines[0], "allmyram run: Ignoring: service db: restart: ") ||
		!strings.HasPrefix(lines[1], "allmyram run: service db: user: ") ||
		!strings.HasPrefix(lines[2], "allmyram run: service job: privileged: ") {
		t.Errorf("stderr = %q, want the warning, then each refusal on its own line", stderr)
	}
}

func TestRunFlagsOverCompose(t *testing.T) {
	t.Run("transpire", func(t *testing.T) {
		repoWith(t, transpireFiles(t))
		j, stderr := parseRun(t, "--runner", "smaug", "--image", "other:1", "--env", "UV_CACHE_DIR=/x", "--env", "NEW=1",
			"--workdir", "sub", "--memory", "12G", "--cpus", "8", "--time-limit", "1h", "--", "just", "check")
		if stderr != "" {
			t.Errorf("stderr = %q, want nothing", stderr)
		}
		if j.Image != "other:1" {
			t.Errorf("Image = %q, want --image's", j.Image)
		}
		if j.Env["UV_CACHE_DIR"] != "/x" || j.Env["NEW"] != "1" || j.Env["SPANNER_EMULATOR_HOST"] != "spanner-emulator:9010" {
			t.Errorf("Env = %v, want --env over the job service's", j.Env)
		}
		if j.WorkingDir != "sub" {
			t.Errorf("WorkingDir = %q, want sub", j.WorkingDir)
		}
		if want := (job.Limits{MemoryBytes: 12 << 30, CPUMillis: 8000, Pids: 4096}); j.Limits != want || j.TimeLimit != time.Hour {
			t.Errorf("Limits %+v TimeLimit %v, want %+v and 1h", j.Limits, j.TimeLimit, want)
		}
		if len(j.Services) != 3 {
			t.Errorf("services %q, want transpire's three", serviceNames(j))
		}
	})
	t.Run("job service's working_dir kept without --workdir", func(t *testing.T) {
		repoWith(t, map[string]string{"compose.yaml": "services:\n  job:\n    image: alpine\n    working_dir: /workspace/a\n"})
		if j, _ := parseRun(t, "--runner", "smaug", "--", "true"); j.WorkingDir != "a" {
			t.Errorf("WorkingDir = %q, want a", j.WorkingDir)
		}
	})
	t.Run("--workdir replaces a working_dir outside /workspace", func(t *testing.T) {
		repoWith(t, map[string]string{"compose.yaml": "services:\n  job:\n    image: alpine\n    working_dir: /elsewhere\n"})
		if j, _ := parseRun(t, "--runner", "smaug", "--workdir", "sub", "--", "true"); j.WorkingDir != "sub" {
			t.Errorf("WorkingDir = %q, want sub", j.WorkingDir)
		}
		if stderr := refuseRun(t, "--runner", "smaug", "--", "true"); !strings.Contains(stderr, "working_dir") {
			t.Errorf("without --workdir: stderr = %q, want the working_dir refusal", stderr)
		}
	})
	// --workdir is cleaned, so the same directory makes the same job, and
	// the top level is "" as Compose's /workspace is.
	t.Run("--workdir cleaned", func(t *testing.T) {
		repoWith(t, map[string]string{"compose.yaml": "services:\n  job:\n    image: alpine\n    working_dir: /elsewhere\n"})
		for given, want := range map[string]string{".": "", "./sub/": "sub", "sub/../other": "other", "": "", "nonexistent/..": ""} {
			if j, _ := parseRun(t, "--runner", "smaug", "--workdir", given, "--", "true"); j.WorkingDir != want {
				t.Errorf("--workdir %q: WorkingDir = %q, want %q", given, j.WorkingDir, want)
			}
		}
	})
}

func TestRunNoJobService(t *testing.T) {
	repoWith(t, map[string]string{
		"docker-compose.yml": "services:\n  db:\n    image: postgres:18\n",
		"sub/.keep":          "",
	})
	t.Chdir("sub") // the files are named from the repo's top level
	j, stderr := parseRun(t, "--runner", "smaug", "--image", "x", "--", "true")
	if want := "allmyram run: found Compose files (docker-compose.yml) but no service named \"job\"; running --image without services\n"; stderr != want {
		t.Errorf("stderr = %q, want %q", stderr, want)
	}
	if j.Image != "x" || len(j.Services) != 0 || !reflect.DeepEqual(j.Command, []string{"true"}) {
		t.Errorf("job = %+v, want --image x running true with no services", j)
	}

	for name, args := range map[string][]string{
		"--service given": {"--runner", "smaug", "--service", "job", "--image", "x", "--", "true"},
		"no --image":      {"--runner", "smaug", "--", "true"},
	} {
		stderr := refuseRun(t, args...)
		if want := "allmyram run: no service \"job\" in docker-compose.yml"; !strings.HasPrefix(stderr, want) {
			t.Errorf("%s: stderr = %q, want it to start %q", name, stderr, want)
		}
	}
	stderr = refuseRun(t, "--runner", "smaug", "--service", "web", "--image", "x", "--", "true")
	if !strings.Contains(stderr, `no service "web" in docker-compose.yml`) {
		t.Errorf("--service web: stderr = %q, want it to name web", stderr)
	}
}

// A job service defined only in an override git ignores is not read, and
// the refusal says why, not only that there is no job service.
func TestRunJobServiceInIgnoredOverride(t *testing.T) {
	repo := repoWith(t, map[string]string{
		".gitignore":           "compose.override.yml\n",
		"compose.yml":          "services:\n  db:\n    image: postgres:18\n",
		"compose.override.yml": "services:\n  job:\n    image: alpine\n    environment: {SECRET: x}\n",
	})
	stderr := refuseRun(t, "--runner", "smaug", "--", "true")
	want := "allmyram run: " + filepath.Join(repo, "compose.override.yml") + " is ignored by git, so allmyram does not read it\n" +
		`allmyram run: no service "job" in compose.yml; compose.override.yml is ignored by git, so allmyram did not read it; name one with --service, or pass --image to run without services` + "\n"
	if stderr != want {
		t.Errorf("stderr = %q, want %q", stderr, want)
	}
}

// Every service must set image:, the job service included, as with
// nerdctl; --image only replaces the job service's.
func TestRunNoImage(t *testing.T) {
	repoWith(t, map[string]string{"compose.yaml": "services:\n  job:\n    environment: {A: '1'}\n"})
	want := "allmyram run: compose: service \"job\" has no image; every service needs image: or build: (a provider: service needs neither), and every service the job runs needs image: (--image can only replace the job service's)\n"
	for _, args := range [][]string{
		{"--runner", "smaug", "--", "true"},
		{"--runner", "smaug", "--image", "alpine", "--", "true"},
	} {
		if stderr := refuseRun(t, args...); stderr != want {
			t.Errorf("%q: stderr = %q, want %q", args, stderr, want)
		}
	}
}

func TestRunNoCompose(t *testing.T) {
	repoWith(t, transpireFiles(t))
	j, stderr := parseRun(t, "--runner", "smaug", "--no-compose", "--image", "alpine", "--", "true")
	if stderr != "" || j.Image != "alpine" || len(j.Services) != 0 || len(j.Pads) != 0 || len(j.Env) != 0 {
		t.Errorf("--no-compose: job %+v stderr %q, want only the flags", j, stderr)
	}
	if stderr := refuseRun(t, "--runner", "smaug", "--no-compose", "--", "true"); !strings.Contains(stderr, "--image is required") {
		t.Errorf("--no-compose without --image: stderr = %q", stderr)
	}
	for _, flag := range [][]string{{"--compose-file", "docker-compose.yml"}, {"--service", "job"}} {
		args := append(append([]string{"--runner", "smaug", "--no-compose", "--image", "alpine"}, flag...), "--", "true")
		if stderr := refuseRun(t, args...); !strings.Contains(stderr, "--no-compose") || !strings.Contains(stderr, flag[0]) {
			t.Errorf("--no-compose with %s: stderr = %q, want both named", flag[0], stderr)
		}
	}

	repoWith(t, nil)
	if j, stderr := parseRun(t, "--runner", "smaug", "--image", "alpine", "--", "true"); stderr != "" || j.Image != "alpine" || len(j.Services) != 0 {
		t.Errorf("no Compose files: job %+v stderr %q, want only the flags", j, stderr)
	}
	if stderr := refuseRun(t, "--runner", "smaug", "--", "true"); !strings.Contains(stderr, "--image is required") {
		t.Errorf("no Compose files, no --image: stderr = %q", stderr)
	}
	if stderr := refuseRun(t, "--runner", "smaug", "--service", "tests", "--image", "alpine", "--", "true"); !strings.Contains(stderr, `--service "tests"`) || !strings.Contains(stderr, "no Compose files") {
		t.Errorf("no Compose files, --service: stderr = %q, want a refusal naming the service", stderr)
	}
}

func TestRunComposeFile(t *testing.T) {
	repoWith(t, map[string]string{
		"compose.yaml": "services:\n  job:\n    image: discovered\n",
		"ci/a.yaml":    "services:\n  job:\n    image: a\n    environment: {FROM: a}\n",
		"ci/b.yaml":    "services:\n  job:\n    image: b\n",
		"sub/.keep":    "",
	})
	t.Chdir("sub")
	j, _ := parseRun(t, "--runner", "smaug", "--compose-file", "../ci/a.yaml", "--compose-file", "../ci/b.yaml", "--", "true")
	if j.Image != "b" || j.Env["FROM"] != "a" {
		t.Errorf("job %+v, want a.yaml then b.yaml merged in order, relative to the working directory", j)
	}
}

// The ledger's service and Compose files come from the run's Compose job,
// with the files named from the repo's top level.
func TestRunComposeServiceAndFilesForTheLedger(t *testing.T) {
	repoWith(t, map[string]string{
		"compose.yaml":          "services:\n  job:\n    image: a\n  web:\n    image: w\n",
		"compose.allmyram.yaml": "services:\n  job:\n    image: b\n",
		"ci/c.yaml":             "services:\n  web:\n    image: c\n",
		"sub/.keep":             "",
	})
	t.Chdir("sub")
	parse := func(args ...string) runOptions {
		t.Helper()
		var stderr bytes.Buffer
		opts, code, ok := parseRunFlags(args, &stderr)
		if !ok {
			t.Fatalf("parseRunFlags %q refused (%d): %s", args, code, stderr.String())
		}
		return opts
	}
	for _, c := range []struct {
		args    []string
		service string
		files   []string
	}{
		{[]string{"--runner", "alpha", "--", "true"}, "job", []string{"compose.yaml", "compose.allmyram.yaml"}},
		{[]string{"--runner", "alpha", "--service=", "--", "true"}, "job", []string{"compose.yaml", "compose.allmyram.yaml"}},
		{[]string{"--runner", "alpha", "--service", "web", "--compose-file", "../ci/c.yaml", "--", "true"}, "web", []string{"ci/c.yaml"}},
		{[]string{"--runner", "alpha", "--no-compose", "--image", "alpine", "--", "true"}, "", nil},
	} {
		opts := parse(c.args...)
		if opts.service != c.service || !reflect.DeepEqual(opts.composeFiles, c.files) {
			t.Errorf("%q: service %q, Compose files %q; want %q and %q", c.args, opts.service, opts.composeFiles, c.service, c.files)
		}
	}
	// Compose files with no job service, and --image: the job is the flags'.
	repoWith(t, map[string]string{"compose.yaml": "services:\n  db:\n    image: postgres:18\n"})
	if opts := parse("--runner", "alpha", "--image", "x", "--", "true"); opts.service != "" || opts.composeFiles != nil {
		t.Errorf("no job service: service %q, Compose files %q; want neither", opts.service, opts.composeFiles)
	}
}

func TestMergePads(t *testing.T) {
	uv := job.Pad{Name: "uv-cache", Scope: job.PadGlobal, Path: "/cache/uv", SoftMaxBytes: 10 << 30}
	ro := job.Pad{Name: "ref", Scope: job.PadRepo, Path: "/ref", ReadOnly: true}
	flag := func(scope job.PadScope, s string) padFlag {
		t.Helper()
		f, err := parsePad(scope, s)
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	for name, tc := range map[string]struct {
		flags []padFlag
		want  []job.Pad
	}{
		"fresh keeps max": {[]padFlag{flag(job.PadGlobal, "uv-cache:/cache/uv:fresh")},
			[]job.Pad{{Name: "uv-cache", Scope: job.PadGlobal, Path: "/cache/uv", Fresh: true, SoftMaxBytes: 10 << 30}, ro}},
		"max replaced": {[]padFlag{flag(job.PadGlobal, "uv-cache:/cache/uv:max=1G")},
			[]job.Pad{{Name: "uv-cache", Scope: job.PadGlobal, Path: "/cache/uv", SoftMaxBytes: 1 << 30}, ro}},
		"ro kept without the option": {[]padFlag{flag(job.PadRepo, "ref:/ref")}, []job.Pad{uv, ro}},
		"flag ro": {[]padFlag{flag(job.PadGlobal, "uv-cache:/cache/uv:ro")},
			[]job.Pad{{Name: "uv-cache", Scope: job.PadGlobal, Path: "/cache/uv", ReadOnly: true, SoftMaxBytes: 10 << 30}, ro}},
		"flag path wins": {[]padFlag{flag(job.PadGlobal, "uv-cache:/uv")},
			[]job.Pad{{Name: "uv-cache", Scope: job.PadGlobal, Path: "/uv", SoftMaxBytes: 10 << 30}, ro}},
		"new name appended": {[]padFlag{flag(job.PadRepo, "cargo:/root/.cargo")},
			[]job.Pad{uv, ro, {Name: "cargo", Scope: job.PadRepo, Path: "/root/.cargo"}}},
		"no flags": {nil, []job.Pad{uv, ro}},
	} {
		fromCompose := []job.Pad{uv, ro}
		got, err := mergePads(fromCompose, tc.flags)
		if err != nil || !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: mergePads = %+v, %v; want %+v", name, got, err, tc.want)
		}
		if !reflect.DeepEqual(fromCompose, []job.Pad{uv, ro}) {
			t.Errorf("%s: mergePads changed its input to %+v", name, fromCompose)
		}
	}

	_, err := mergePads([]job.Pad{uv}, []padFlag{flag(job.PadRepo, "uv-cache:/cache/uv")})
	if err == nil || !strings.Contains(err.Error(), "scope mismatch") || !strings.Contains(err.Error(), "--pad uv-cache") {
		t.Errorf("repo flag on a global Compose pad: err = %v, want a scope mismatch naming --pad uv-cache", err)
	}
	_, err = mergePads([]job.Pad{ro}, []padFlag{flag(job.PadGlobal, "ref:/ref")})
	if err == nil || !strings.Contains(err.Error(), "scope mismatch") || !strings.Contains(err.Error(), "--global-pad ref") {
		t.Errorf("global flag on a repo Compose pad: err = %v, want a scope mismatch naming --global-pad ref", err)
	}

	// The same name twice on the command line is still a duplicate for
	// Validate to refuse.
	got, err := mergePads([]job.Pad{uv}, []padFlag{flag(job.PadGlobal, "uv-cache:/a"), flag(job.PadGlobal, "uv-cache:/b")})
	if err != nil || len(got) != 2 {
		t.Errorf("a Compose pad named twice by flags: %+v, %v; want both kept for Validate", got, err)
	}

	t.Run("through run", func(t *testing.T) {
		repoWith(t, transpireFiles(t))
		j, _ := parseRun(t, "--runner", "smaug", "--global-pad", "uv-cache:/cache/uv:fresh", "--", "true")
		want := []job.Pad{{Name: "uv-cache", Scope: job.PadGlobal, Path: "/cache/uv", Fresh: true, SoftMaxBytes: 10 << 30}}
		if !reflect.DeepEqual(j.Pads, want) {
			t.Errorf("Pads = %+v, want %+v", j.Pads, want)
		}
		if stderr := refuseRun(t, "--runner", "smaug", "--pad", "uv-cache:/cache/uv", "--", "true"); !strings.Contains(stderr, "scope mismatch") {
			t.Errorf("--pad on a global Compose pad: stderr = %q", stderr)
		}
		if stderr := refuseRun(t, "--runner", "smaug", "--global-pad", "uv-cache:/a", "--global-pad", "uv-cache:/b", "--", "true"); !strings.Contains(stderr, "duplicate") {
			t.Errorf("a pad given twice: stderr = %q", stderr)
		}
	})
}

func TestDryRun(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "no-such-config.json")
	for name, tc := range map[string]struct {
		files map[string]string
		args  []string
	}{
		"Compose":    {transpireFiles(t), []string{"--", "true"}},
		"no Compose": {nil, []string{"--image", "alpine", "--env", "A=1", "--", "true"}},
	} {
		t.Run(name, func(t *testing.T) {
			repoWith(t, tc.files)
			args := append([]string{"run", "--config", missing, "--dry-run"}, tc.args...)
			code, stdout, stderr := runCmd(t, args...)
			if code != 0 || stderr != "" {
				t.Fatalf("run --dry-run: code=%d stderr=%q, want 0 and nothing on stderr", code, stderr)
			}
			var got job.Job
			if err := json.Unmarshal([]byte(stdout), &got); err != nil {
				t.Fatalf("stdout is not a job: %v\n%s", err, stdout)
			}
			want, _ := parseRun(t, append([]string{"--dry-run"}, tc.args...)...)
			if !reflect.DeepEqual(got, want) {
				t.Errorf("printed job %+v, want %+v", got, want)
			}
		})
	}
	t.Run("still validates", func(t *testing.T) {
		repoWith(t, nil)
		if code, stdout, stderr := runCmd(t, "run", "--dry-run", "--image", "alpine", "--env", "HTTP_PROXY=x", "--", "true"); code != 125 || stdout != "" || !strings.Contains(stderr, "HTTP_PROXY") {
			t.Errorf("code=%d stdout=%q stderr=%q, want 125 refusing HTTP_PROXY", code, stdout, stderr)
		}
	})
}

func TestEntrypointKeptWithoutCompose(t *testing.T) {
	repoWith(t, map[string]string{"compose.yaml": "services:\n  job:\n    image: alpine\n    entrypoint: [/bin/sh, -c]\n"})
	j, _ := parseRun(t, "--runner", "smaug", "--no-compose", "--image", "x", "--", "cmd")
	if j.Entrypoint != nil || !reflect.DeepEqual(j.Command, []string{"cmd"}) {
		t.Errorf("--no-compose: Entrypoint %v Command %q, want nil and [cmd]", j.Entrypoint, j.Command)
	}
	j, _ = parseRun(t, "--runner", "smaug", "--image", "x", "--", "echo hi")
	if j.Entrypoint == nil || !reflect.DeepEqual(*j.Entrypoint, []string{"/bin/sh", "-c"}) || !reflect.DeepEqual(j.Command, []string{"echo hi"}) {
		t.Errorf("Compose entrypoint: Entrypoint %v Command %q, want [/bin/sh -c] kept under --image and [echo hi]", j.Entrypoint, j.Command)
	}
}

// --entrypoint replaces the entrypoint as nerdctl run --entrypoint does:
// one executable, with COMMAND as its arguments; "" runs COMMAND directly.
func TestEntrypointFlag(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "no-such-config.json")
	composeFile := map[string]string{"compose.yaml": "services:\n  job:\n    image: alpine\n    entrypoint: [/bin/sh, -c]\n"}
	for name, tc := range map[string]struct {
		files map[string]string
		args  []string
		want  *[]string
	}{
		"no Compose, an executable": {nil, []string{"--image", "alpine", "--entrypoint", "/bin/sh", "--", "-c", "echo hi"}, &[]string{"/bin/sh"}},
		"no Compose, empty":         {nil, []string{"--image", "alpine", "--entrypoint", "", "--", "echo", "hi"}, &[]string{}},
		"over a Compose entrypoint": {composeFile, []string{"--entrypoint", "/usr/bin/env", "--", "echo", "hi"}, &[]string{"/usr/bin/env"}},
		"Compose, empty":            {composeFile, []string{"--entrypoint", "", "--", "echo", "hi"}, &[]string{}},
	} {
		t.Run(name, func(t *testing.T) {
			repoWith(t, tc.files)
			j, _ := parseRun(t, append([]string{"--dry-run"}, tc.args...)...)
			if !reflect.DeepEqual(j.Entrypoint, tc.want) {
				t.Errorf("Entrypoint %v, want %v", j.Entrypoint, *tc.want)
			}
			if wantCmd := tc.args[slices.Index(tc.args, "--")+1:]; !reflect.DeepEqual(j.Command, wantCmd) {
				t.Errorf("Command %q, want %q", j.Command, wantCmd)
			}
			code, stdout, stderr := runCmd(t, append([]string{"run", "--config", missing, "--dry-run"}, tc.args...)...)
			if code != 0 || stderr != "" {
				t.Fatalf("run --dry-run: code=%d stderr=%q, want 0 and nothing on stderr", code, stderr)
			}
			var got job.Job
			if err := json.Unmarshal([]byte(stdout), &got); err != nil {
				t.Fatalf("stdout is not a job: %v\n%s", err, stdout)
			}
			if !reflect.DeepEqual(got, j) {
				t.Errorf("printed job %+v, want %+v", got, j)
			}
		})
	}
}

func TestRunVersion(t *testing.T) {
	for _, flag := range []string{"--version", "-version"} {
		code, out, errs := runCmd(t, flag)
		if code != 0 || errs != "" || out != version.Describe("allmyram") {
			t.Errorf("%s = %d, stdout %q, stderr %q; want 0, %q, empty", flag, code, out, errs, version.Describe("allmyram"))
		}
	}
	for _, args := range [][]string{{"--version", "extra"}, {"version"}} {
		if code, out, errs := runCmd(t, args...); code != 2 || out != "" || !strings.Contains(errs, "usage") {
			t.Errorf("%v = %d, stdout %q, stderr %q; want 2 with usage", args, code, out, errs)
		}
	}
}

// run, attach and status try to renew the sink's host certificate when it
// is due. A sink that cannot be reached is one warning, tried again only
// after a while, and does not change how the command ends. cancel, which
// must reach the runner without delay, and git-ssh, which runs inside run,
// leave the sink alone.
func TestRunnerCommandsRenewSink(t *testing.T) {
	configPath, agent := laptopWithDayKey(t, time.Hour)
	setSink(t, configPath, addSink(t, configPath, "collector"))
	before := agent.Signs()
	code, _, errs := runCmd(t, "status", "--config", configPath, "--runner", "smaug", "r-0123456789abcdef")
	if code != 1 || !strings.Contains(errs, "could not reach runner") {
		t.Errorf("status: code=%d stderr=%q, want 1 failing to reach the runner", code, errs)
	}
	if !strings.Contains(errs, `warning: could not renew sink "collector"'s host certificate`) || !strings.Contains(errs, "`allmyram renew --config "+laptopdir.ShellWord(configPath)+" collector`") {
		t.Errorf("status stderr %q, want a warning that the sink could not be renewed, naming renew", errs)
	}
	if got := agent.Signs() - before; got != 0 {
		t.Errorf("status asked the owner key for %d signatures, want none", got)
	}

	_, _, errs = runCmd(t, "status", "--config", configPath, "--runner", "smaug", "r-0123456789abcdef")
	if strings.Contains(errs, "collector") {
		t.Errorf("status straight after tried the sink again: %q", errs)
	}

	dir, err := laptopdir.Open(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(dir.File(laptopdir.SinkRenewTriedFile)); err != nil {
		t.Fatal(err)
	}
	_, _, errs = runCmd(t, "cancel", "--config", configPath, "--runner", "smaug", "r-0123456789abcdef")
	if strings.Contains(errs, "collector") {
		t.Errorf("cancel tried the sink: %q", errs)
	}
	t.Setenv("ALLMYRAM_RUNNER", "smaug")
	t.Setenv("ALLMYRAM_CONFIG", configPath)
	t.Setenv("ALLMYRAM_VERBOSE", "")
	_, _, errs = runCmd(t, "git-ssh", "allmyram", "git-upload-pack 'x'")
	if strings.Contains(errs, "collector") {
		t.Errorf("git-ssh tried the sink: %q", errs)
	}
}

func TestRunTargetMacOS(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.WriteFile("compose.yaml", []byte("not: [valid"), 0600); err != nil {
		t.Fatal(err)
	}
	j, stderr := parseRun(t, "--dry-run", "--target", "macos", "--time-limit", "1h", "--", "xcodebuild", "test", "--image")
	want := job.Job{Target: job.TargetMacOS, TimeLimit: time.Hour, Command: []string{"xcodebuild", "test", "--image"}}
	if stderr != "" || !reflect.DeepEqual(j, want) {
		t.Fatalf("job %+v, stderr %q", j, stderr)
	}
	for _, arg := range []string{"--image=x", "--memory=4G", "--cpus=4", "--pids=4096", "--gpu", "--entrypoint=", "--workdir=.", "--env=A=x", "--service=job", "--compose-file=x", "--pad=name:/tmp", "--global-pad=name:/tmp"} {
		errs := refuseRun(t, "--runner", "mini", "--target", "macos", arg, "--", "true")
		flag, _, _ := strings.Cut(arg, "=")
		if !strings.Contains(errs, flag) || !strings.Contains(errs, "macos") {
			t.Errorf("%s: %q", arg, errs)
		}
	}
	if errs := refuseRun(t, "--runner", "mini", "--target", "other", "--", "true"); !strings.Contains(errs, "--target") {
		t.Errorf("unknown target: %s", errs)
	}
}

func TestParseRunFlagsDetach(t *testing.T) {
	repoWith(t, nil)
	var stderr bytes.Buffer
	for _, args := range [][]string{
		{"--runner", "alpha", "--image", "alpine", "--detach", "true"},
		{"--runner", "mini", "--target", "macos", "--detach", "true"},
	} {
		opts, _, ok := parseRunFlags(args, &stderr)
		if !ok || !opts.detach {
			t.Errorf("%v: ok=%v detach=%v, stderr %q; want a detached run", args, ok, opts.detach, stderr.String())
		}
	}
	if opts, _, ok := parseRunFlags([]string{"--runner", "alpha", "--image", "alpine", "true"}, &stderr); !ok || opts.detach {
		t.Errorf("default: ok=%v detach=%v; want an attached run", ok, opts.detach)
	}
	// A detached run fetches no artifacts, and a dry run starts nothing.
	for flag, later := range map[string]string{
		"--artifacts-dir=out": "allmyram artifacts --dir",
		"--dry-run":           "--dry-run",
	} {
		errs := refuseRun(t, "--runner", "alpha", "--image", "alpine", "--detach", flag, "true")
		name, _, _ := strings.Cut(flag, "=")
		if !strings.Contains(errs, "--detach") || !strings.Contains(errs, name) || !strings.Contains(errs, later) {
			t.Errorf("%s: stderr %q; want it to name --detach, %s and %q", flag, errs, name, later)
		}
	}
}

func TestParseRunFlagsArtifactsDir(t *testing.T) {
	repo := repoWith(t, nil)
	base := []string{"--runner", "alpha", "--image", "alpine"}
	var stderr bytes.Buffer
	opts, _, ok := parseRunFlags(append(slices.Clone(base), "true"), &stderr)
	if !ok || opts.artifactsDir != "" {
		t.Errorf("default: ok=%v artifactsDir=%q, stderr %q; want \"\"", ok, opts.artifactsDir, stderr.String())
	}
	for _, target := range [][]string{base, {"--runner", "mini", "--target", "macos"}} {
		opts, _, ok = parseRunFlags(append(slices.Clone(target), "--artifacts-dir", "out/arts", "true"), &stderr)
		if want := filepath.Join(repo, "out", "arts"); !ok || opts.artifactsDir != want {
			t.Errorf("%v: ok=%v artifactsDir=%q, stderr %q; want %q", target, ok, opts.artifactsDir, stderr.String(), want)
		}
	}
}

// An artifacts directory that is the repo's top level, or holds it, would
// leave the whole tree out of the snapshot: run refuses it before
// snapshotting, as it refuses any bad usage.
func TestRunRefusesAnArtifactsDirHoldingTheRepo(t *testing.T) {
	repo := repoWith(t, nil)
	if err := os.Mkdir("sub", 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir("sub")
	for _, dir := range []string{"..", repo, filepath.Dir(repo)} {
		errs := refuseRun(t, "--runner", "alpha", "--image", "alpine", "--artifacts-dir", dir, "true")
		if !strings.Contains(errs, "--artifacts-dir") || !strings.Contains(errs, "top level") {
			t.Errorf("%s: stderr %q; want it to name --artifacts-dir and why", dir, errs)
		}
	}
}

func TestAttachArtifactsDirFlag(t *testing.T) {
	_, _, errs := runCmd(t, "attach", "-h")
	if !strings.Contains(errs, "-artifacts-dir") {
		t.Errorf("attach -h: %q; want --artifacts-dir", errs)
	}
	for _, cmd := range []string{"status", "cancel"} {
		if _, _, errs := runCmd(t, cmd, "-h"); strings.Contains(errs, "artifacts-dir") {
			t.Errorf("%s -h: %q; want no --artifacts-dir", cmd, errs)
		}
	}
	missing := ledgerConfig(t)
	code, _, errs := runCmd(t, "attach", "--config", missing, "--runner", "alpha", "--artifacts-dir", "x", "r-0123456789abcdef")
	if code != 125 || !strings.Contains(errs, missing) {
		t.Errorf("attach --artifacts-dir: code=%d stderr=%q; want the flag taken and the config missing", code, errs)
	}
}

func TestArtifactsCommandUsage(t *testing.T) {
	config := ledgerConfig(t)
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"artifacts", "--config", config}, "usage"},
		{[]string{"artifacts", "--config", config, "r-0123456789abcdef", "r-0123456789abcdee"}, "usage"},
		{[]string{"artifacts", "--config", config, "--bogus", "r-0123456789abcdef"}, "bogus"},
		{[]string{"artifacts", "--config", config, "r-0123456789abcdef"}, "--runner"},
	} {
		code, out, errs := runCmd(t, tc.args...)
		if code != 2 || out != "" || !strings.Contains(errs, tc.want) {
			t.Errorf("%v: code=%d stdout=%q stderr=%q, want 2 mentioning %q", tc.args, code, out, errs, tc.want)
		}
	}
	if code, _, errs := runCmd(t, "artifacts", "-h"); code != 0 || !strings.Contains(errs, "Use ") || !strings.Contains(errs, "-dir") {
		t.Errorf("artifacts -h: code=%d stderr=%q", code, errs)
	}
}

// Without --runner, the ledger names the run's runner.
func TestArtifactsCommandFindsTheRunnerInTheLedger(t *testing.T) {
	configPath, _ := laptopWithDayKey(t, time.Hour)
	appendLines(t, configPath,
		submitted(time.Minute, "k1", "smaug", "repo1", "make"),
		startedLine(time.Minute, "k1", "r-0123456789abcdef", "smaug"))
	t.Chdir(t.TempDir()) // where the fetch would put them
	code, out, errs := runCmd(t, "artifacts", "--config", configPath, "r-0123456789abcdef")
	if code != 1 || out != "" || !strings.Contains(errs, `could not reach runner "smaug"`) {
		t.Errorf("code=%d stdout=%q stderr=%q; want 1 failing to reach smaug", code, out, errs)
	}
}

// A run missing from a ledger that could not be read whole may be in the
// part that was not: artifacts says so, names what it could not read, and
// exits 1, as for a lookup that failed.
func TestArtifactsCommandSaysTheLedgerWasNotReadWhole(t *testing.T) {
	config := ledgerConfig(t)
	appendLines(t, config, submitted(time.Hour, "k1", "alpha", "rk", "good"))
	d, err := laptopdir.Open(config)
	if err != nil {
		t.Fatal(err)
	}
	bad := isoWeekFile(time.Now().AddDate(0, 0, -7)) + ".zst"
	if err := os.WriteFile(filepath.Join(d.File("ledger"), bad), []byte("not zstd at all"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, errs := runCmd(t, "artifacts", "--config", config, "r-0123456789abcdef")
	want := `allmyram artifacts: run "r-0123456789abcdef" is not in the part of this laptop's ledger that could be read (could not read ` + bad + "); name its runner with --runner\n"
	if code != 1 || out != "" || errs != want {
		t.Errorf("code=%d stdout=%q stderr=%q; want 1 and %q", code, out, errs, want)
	}
}

// No test launches Hoard: a command that would is told Hoard cannot start.
func init() {
	startHoard = func(context.Context) error { return errors.New("tests never launch Hoard") }
}

func TestParseRunFlagsServe(t *testing.T) {
	repoWith(t, nil)
	base := []string{"--runner", "alpha", "--image", "alpine"}
	for name, tc := range map[string]struct {
		args []string
		want *runner.Serve
	}{
		"no serve":      {nil, nil},
		"default idle":  {[]string{"--serve", "8000", "--serve", "9000"}, &runner.Serve{Ports: []int{8000, 9000}, Idle: 30 * time.Minute}},
		"given idle":    {[]string{"--serve", "8000", "--idle", "10m"}, &runner.Serve{Ports: []int{8000}, Idle: 10 * time.Minute}},
		"with detach":   {[]string{"--detach", "--serve", "8000"}, &runner.Serve{Ports: []int{8000}, Idle: 30 * time.Minute}},
		"highest ports": {[]string{"--serve", "1", "--serve", "65535", "--idle", "1m"}, &runner.Serve{Ports: []int{1, 65535}, Idle: time.Minute}},
	} {
		t.Run(name, func(t *testing.T) {
			var stderr bytes.Buffer
			opts, _, ok := parseRunFlags(append(append(slices.Clone(base), tc.args...), "true"), &stderr)
			if !ok || !reflect.DeepEqual(opts.serve, tc.want) {
				t.Errorf("ok=%v serve=%+v, stderr %q; want %+v", ok, opts.serve, stderr.String(), tc.want)
			}
		})
	}

	var nine []string
	for port := 8000; port < 8009; port++ {
		nine = append(nine, "--serve", strconv.Itoa(port))
	}
	for name, tc := range map[string]struct {
		args []string
		want []string // what stderr must say
	}{
		"idle alone":       {[]string{"--idle", "10m"}, []string{"--idle", "--serve"}},
		"not a number":     {[]string{"--serve", "abc"}, []string{"--serve", `"abc"`}},
		"port zero":        {[]string{"--serve", "0"}, []string{"--serve", "between 1 and 65535"}},
		"port twice":       {[]string{"--serve", "80", "--serve", "80"}, []string{"--serve", "twice"}},
		"nine ports":       {nine, []string{"--serve", "at most 8"}},
		"idle too short":   {[]string{"--serve", "80", "--idle", "59s"}, []string{"--idle", "at least 1m"}},
		"idle zero":        {[]string{"--serve", "80", "--idle", "0"}, []string{"--idle", "at least 1m"}},
		"idle no duration": {[]string{"--serve", "80", "--idle", "abc"}, []string{"-idle"}},
	} {
		t.Run(name, func(t *testing.T) {
			errs := refuseRun(t, append(append(slices.Clone(base), tc.args...), "true")...)
			for _, want := range tc.want {
				if !strings.Contains(errs, want) {
					t.Errorf("stderr %q, want it to say %q", errs, want)
				}
			}
		})
	}
	t.Run("macos", func(t *testing.T) {
		errs := refuseRun(t, "--runner", "mini", "--target", "macos", "--serve", "8000", "true")
		if !strings.Contains(errs, "--serve") || !strings.Contains(errs, "macos") {
			t.Errorf("stderr %q, want it to name --serve and macos", errs)
		}
	})
}

// A dry run of a serving run prints the job and the serve block beside it.
func TestDryRunServe(t *testing.T) {
	repoWith(t, nil)
	missing := filepath.Join(t.TempDir(), "no-such-config.json")
	code, stdout, stderr := runCmd(t, "run", "--config", missing, "--dry-run", "--image", "alpine", "--serve", "8000", "--", "true")
	if code != 0 || stderr != "" {
		t.Fatalf("run --dry-run: code=%d stderr=%q, want 0 and nothing on stderr", code, stderr)
	}
	var got struct {
		Job   job.Job       `json:"job"`
		Serve *runner.Serve `json:"serve"`
	}
	if err := json.Unmarshal([]byte(stdout), &got); err != nil {
		t.Fatalf("stdout: %v\n%s", err, stdout)
	}
	want, _ := parseRun(t, "--dry-run", "--image", "alpine", "--", "true")
	if !reflect.DeepEqual(got.Job, want) {
		t.Errorf("printed job %+v, want %+v", got.Job, want)
	}
	if s := (&runner.Serve{Ports: []int{8000}, Idle: 30 * time.Minute}); !reflect.DeepEqual(got.Serve, s) {
		t.Errorf("printed serve %+v, want %+v", got.Serve, s)
	}
}
