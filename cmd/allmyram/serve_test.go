// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/coder/websocket"

	"allmyram.org/internal/serve"
)

func TestServeUsage(t *testing.T) {
	code, out, errs := runCmd(t, "serve", "extra")
	if code != 2 || out != "" || !strings.Contains(errs, "unexpected arguments") {
		t.Errorf("serve extra: code %d, stdout %q, stderr %q; want 2", code, out, errs)
	}
	code, out, errs = runCmd(t, "serve", "-h")
	if code != 0 || out != "" || !strings.Contains(errs, "never prompts") || !strings.Contains(errs, "-listen") || !strings.Contains(errs, "-config") {
		t.Errorf("serve -h: code %d, stdout %q, stderr %q; want 0 saying it never prompts, with --listen and --config", code, out, errs)
	}
}

func TestUsageListsServe(t *testing.T) {
	var errOut bytes.Buffer
	run(nil, nil, &bytes.Buffer{}, &errOut)
	if want := "serve              answer the hoard's questions over HTTP on loopback, for the Mac app"; !strings.Contains(errOut.String(), want) {
		t.Errorf("usage lacks %q:\n%s", want, errOut.String())
	}
}

// An address another machine could reach is a usage error, refused before
// the laptop's files are read.
func TestServeRefusesAnAddressThatIsNotLoopback(t *testing.T) {
	for _, addr := range []string{"0.0.0.0:0", "192.0.2.1:8080", "[::]:0"} {
		code, out, errs := runCmd(t, "serve", "--config", ledgerConfig(t), "--listen", addr)
		if code != 2 || out != "" || !strings.HasPrefix(errs, "allmyram serve: ") || !strings.Contains(errs, "is not loopback") {
			t.Errorf("--listen %s: code %d, stdout %q, stderr %q; want 2 saying it is not loopback", addr, code, out, errs)
		}
	}
}

func TestServeOnAMissingConfigDirectory(t *testing.T) {
	config := filepath.Join(t.TempDir(), "absent", "client.json")
	code, out, errs := runCmd(t, "serve", "--config", config)
	if code != 1 || out != "" || !strings.HasPrefix(errs, "allmyram serve: ") {
		t.Errorf("code %d, stdout %q, stderr %q; want 1", code, out, errs)
	}
}

var (
	builtOnce sync.Once
	builtPath string
	builtErr  error
)

// builtAllmyram is this package built as a binary, once per test run, so
// that serve is tested as a viewer starts it: its own process, its own
// signals.
func builtAllmyram(t *testing.T) string {
	t.Helper()
	builtOnce.Do(func() {
		dir, err := os.MkdirTemp("", "allmyram-serve-test-")
		if err != nil {
			builtErr = err
			return
		}
		builtPath = filepath.Join(dir, "allmyram")
		out, err := exec.Command("go", "build", "-o", builtPath, ".").CombinedOutput()
		if err != nil {
			builtErr = &buildError{err: err, out: string(out)}
		}
	})
	if builtErr != nil {
		t.Fatal(builtErr)
	}
	return builtPath
}

type buildError struct {
	err error
	out string
}

func (e *buildError) Error() string { return "go build: " + e.err.Error() + "\n" + e.out }

// serveConfig is a client.json, empty, in a fresh 0700 laptop directory:
// the smallest config serve opens. It has no owner key, sink or runners.
func serveConfig(t *testing.T) string {
	t.Helper()
	config := ledgerConfig(t)
	if err := os.WriteFile(config, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return config
}

// startedServe is `allmyram serve` running as its own process.
type startedServe struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stderr *bytes.Buffer
	ready  serve.Ready
	exited chan error
}

// startServe starts the built binary on config and reads its ready line.
// The test's end kills it if it is still running.
func startServe(t *testing.T, config string) *startedServe {
	t.Helper()
	s := &startedServe{stderr: &bytes.Buffer{}, exited: make(chan error, 1)}
	s.cmd = exec.Command(builtAllmyram(t), "serve", "--config", config)
	s.cmd.Stderr = s.stderr
	var err error
	if s.stdin, err = s.cmd.StdinPipe(); err != nil {
		t.Fatal(err)
	}
	stdout, err := s.cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := s.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		s.cmd.Process.Kill()
		<-s.exited
	})
	lines := bufio.NewReader(stdout)
	line, err := lines.ReadString('\n')
	if err != nil {
		go func() { s.exited <- s.cmd.Wait() }()
		t.Fatalf("reading the ready line: %v", err)
	}
	if err := json.Unmarshal([]byte(line), &s.ready); err != nil {
		t.Fatalf("ready line %q: %v", line, err)
	}
	go func() {
		// Nothing more may come on stdout.
		rest, _ := io.ReadAll(lines)
		if len(rest) > 0 {
			t.Errorf("serve wrote more on stdout after its ready line: %q", rest)
		}
		s.exited <- s.cmd.Wait()
	}()
	return s
}

// waitExit waits up to within for serve to exit, and fails unless it
// exited 0 with nothing on stderr.
func (s *startedServe) waitExit(t *testing.T, within time.Duration) {
	t.Helper()
	select {
	case err := <-s.exited:
		s.exited <- err // the cleanup's wait sees it too
		if err != nil {
			t.Errorf("serve exited with %v; want 0; stderr %q", err, s.stderr.String())
		}
	case <-time.After(within):
		t.Fatalf("serve still running %v later", within)
	}
}

func (s *startedServe) get(t *testing.T, path string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, "http://"+s.ready.Listen+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set(serve.TokenHeader, s.ready.Token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(body)
}

// A viewer starts serve with a pipe for its stdin, asks it something, and
// closes the pipe: serve is gone within 2 seconds, with a viewer of its
// events still connected, and exits 0.
func TestServeExitsWhenItsStdinCloses(t *testing.T) {
	s := startServe(t, serveConfig(t))
	if s.ready.Token == "" || !strings.HasPrefix(s.ready.Listen, "127.0.0.1:") || s.ready.Version == "" {
		t.Errorf("ready line %+v; want a token, a 127.0.0.1 address and a version", s.ready)
	}
	code, body := s.get(t, "/v1/runs?sink=0")
	if code != http.StatusOK || !strings.HasPrefix(body, `{"runs":[]`) {
		t.Errorf("GET /v1/runs?sink=0: %d %s; want 200 and no runs", code, body)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, _, err := websocket.Dial(ctx, "ws://"+s.ready.Listen+"/v1/events", &websocket.DialOptions{
		HTTPHeader: http.Header{serve.TokenHeader: {s.ready.Token}},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseNow()
	_, first, err := c.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// The laptop has no owner key, so the sink cannot be asked.
	if !strings.HasPrefix(string(first), `{"type":"disconnected"`) {
		t.Errorf("first event %s; want a disconnected", first)
	}

	start := time.Now()
	s.stdin.Close()
	s.waitExit(t, 2*time.Second)
	t.Logf("serve exited %v after its stdin closed", time.Since(start).Round(time.Millisecond))
	if s.stderr.Len() != 0 {
		t.Errorf("stderr %q; want nothing", s.stderr.String())
	}
}

func TestServeExitsOnSIGTERM(t *testing.T) {
	s := startServe(t, serveConfig(t))
	if code, body := s.get(t, "/v1/hoard"); code != http.StatusOK {
		t.Errorf("GET /v1/hoard: %d %s; want 200", code, body)
	}
	if err := s.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	s.waitExit(t, 2*time.Second)
}
