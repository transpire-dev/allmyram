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
	"syscall"
	"testing"
	"time"

	"github.com/coder/websocket"

	"allmyram.org/internal/serve"
)

func TestServeUsage(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
	var errOut bytes.Buffer
	run(nil, nil, &bytes.Buffer{}, &errOut)
	if want := "serve              answer the hoard's questions over HTTP on loopback, for the Mac app"; !strings.Contains(errOut.String(), want) {
		t.Errorf("usage lacks %q:\n%s", want, errOut.String())
	}
}

// An address another machine could reach is a usage error, refused before
// the laptop's files are read.
func TestServeRefusesAnAddressThatIsNotLoopback(t *testing.T) {
	t.Parallel()
	for _, addr := range []string{"0.0.0.0:0", "192.0.2.1:8080", "[::]:0"} {
		code, out, errs := runCmd(t, "serve", "--config", ledgerConfig(t), "--listen", addr)
		if code != 2 || out != "" || !strings.HasPrefix(errs, "allmyram serve: ") || !strings.Contains(errs, "is not loopback") {
			t.Errorf("--listen %s: code %d, stdout %q, stderr %q; want 2 saying it is not loopback", addr, code, out, errs)
		}
	}
}

func TestServeOnAMissingConfigDirectory(t *testing.T) {
	t.Parallel()
	config := filepath.Join(t.TempDir(), "absent", "client.json")
	code, out, errs := runCmd(t, "serve", "--config", config)
	if code != 1 || out != "" || !strings.HasPrefix(errs, "allmyram serve: ") {
		t.Errorf("code %d, stdout %q, stderr %q; want 1", code, out, errs)
	}
}

// serveConfig is a client.json, empty, in a fresh 0700 laptop directory:
// the smallest config serve opens. It names no sink or runner, and the
// laptop has no owner key.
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
	stderr *syncBuffer // read while the child may still write it
	ready  serve.Ready
	exited chan error
}

// startServe starts `allmyram serve` on config as its own process (this
// test binary, which TestMain turns into allmyram) and reads its ready
// line. The test's end kills it if it is still running.
func startServe(t *testing.T, config string) *startedServe {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	s := &startedServe{stderr: &syncBuffer{}, exited: make(chan error, 1)}
	s.cmd = exec.Command(self, "serve", "--config", config)
	s.cmd.Stderr = s.stderr
	// A binary built with -race sleeps a second as it exits, unless told
	// not to; serve's own time to exit is what is measured.
	s.cmd.Env = append(os.Environ(), "GORACE=atexit_sleep_ms=0")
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
	// One goroutine reads stdout to its end and reaps the process, on
	// every path; the ready line comes to the test through readyLine.
	type firstLine struct {
		text string
		err  error // set when stdout ended before a whole line
	}
	readyLine := make(chan firstLine, 1)
	var extra []byte
	go func() {
		lines := bufio.NewReader(stdout)
		text, err := lines.ReadString('\n')
		readyLine <- firstLine{text, err}
		extra, _ = io.ReadAll(lines)
		s.exited <- s.cmd.Wait()
	}()
	t.Cleanup(func() {
		s.cmd.Process.Kill()
		err := <-s.exited
		s.exited <- err
		if len(extra) > 0 { // written before Wait returned
			t.Errorf("serve wrote more on stdout after its ready line: %q", extra)
		}
	})
	select {
	case l := <-readyLine:
		if l.err != nil {
			t.Fatalf("no whole ready line: stdout %q, %v; stderr %q", l.text, l.err, s.stderr.String())
		}
		if err := json.Unmarshal([]byte(l.text), &s.ready); err != nil {
			t.Fatalf("ready line %q: %v; stderr %q", l.text, err, s.stderr.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no ready line within 10s")
	}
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
		t.Fatalf("serve still running %v later; stderr so far %q", within, s.stderr.String())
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
	t.Parallel()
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
	// client.json names no sink, so there is none to ask, though the laptop
	// has no owner key either.
	if !strings.HasPrefix(string(first), `{"type":"disconnected"`) || !strings.Contains(string(first), `"error":"the laptop has no sink"`) {
		t.Errorf("first event %s; want disconnected: the laptop has no sink", first)
	}

	start := time.Now()
	s.stdin.Close()
	s.waitExit(t, 2*time.Second)
	t.Logf("serve exited %v after its stdin closed", time.Since(start).Round(time.Millisecond))
	if s.stderr.String() != "" {
		t.Errorf("stderr %q; want nothing", s.stderr.String())
	}
}

func TestServeExitsOnSIGTERM(t *testing.T) {
	t.Parallel()
	s := startServe(t, serveConfig(t))
	if code, body := s.get(t, "/v1/hoard"); code != http.StatusOK || !strings.Contains(body, `"sink":{"asked":false,"answered":false,"day_key_busy":false,"skipped":"the laptop has no sink",`) {
		t.Errorf("GET /v1/hoard: %d %s; want 200 with no sink, not asked", code, body)
	}
	if err := s.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	s.waitExit(t, 2*time.Second)
}
