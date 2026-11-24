package main

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"allmyram/internal/job"
)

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
	missing := t.TempDir() + "/client.json"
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
	if code, _, errs := runCmd(t, "client-key", "-h"); code != 0 || !strings.Contains(errs, "Use ") {
		t.Errorf("-h: code=%d stderr=%q", code, errs)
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
