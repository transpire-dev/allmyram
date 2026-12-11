// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package tunnel

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"allmyram.org/internal/transport"
)

// startsFromTests is set by this package's TestMain, which makes the test
// binary a holder when it is run as "tunnel ...".
var startsFromTests bool

// loggedPaths holds the logs this process has already named under -verbose.
var loggedPaths sync.Map

// Dial opens the raw stream to the member name of the client config at
// configPath: it connects to the member's socket, first starting the holder
// (or a new one, when the config has changed under the running one) if there
// is none. The stream carries nothing but SSH bytes. logOut, when not nil,
// is told once where the holder's log is, which is where tailcat's own lines
// go.
func Dial(ctx context.Context, configPath, name string, logOut io.Writer) (net.Conn, error) {
	// A test binary that ran "tunnel ..." would run its whole test suite
	// (flag parsing stops at the word), and each of those would start another.
	// Only this package's own tests, which route "tunnel" to Main in TestMain,
	// may start one from a test binary. The check comes before anything is
	// created in the home directory.
	if testing.Testing() && !startsFromTests {
		return nil, errors.New("refusing to use a tunnel from a test binary; give the client Options.Dial")
	}
	// Checked here as well as where tailcat starts, so that a holder started
	// without the variable cannot be used to get round the refusal.
	if err := transport.RefuseDebugAddr(); err != nil {
		return nil, err
	}
	var s *Setup
	var m Member
	for attempt := 0; ; attempt++ {
		var err error
		if s, err = Load(configPath); err != nil {
			return nil, err
		}
		var ok bool
		if m, ok = s.Member(name); !ok {
			return nil, fmt.Errorf("%s names no runner or sink %q", s.ConfigPath, name)
		}
		if err := s.CheckSocketPaths(); err != nil {
			return nil, err
		}
		if err := s.EnsureDir(); err != nil {
			return nil, err
		}
		if logOut != nil {
			if _, seen := loggedPaths.LoadOrStore(s.LogPath(), true); !seen {
				fmt.Fprintf(logOut, "tunnel log: %s\n", s.LogPath())
			}
		}
		if c, err := connect(ctx, s, m); err == nil {
			return c, nil
		}
		if err := ctx.Err(); err != nil {
			return nil, err // a cancelled dial must not start or signal a holder
		}
		// No socket, or nothing listens on it: a holder is missing, or runs an
		// older config.
		reply, err := startHolder(ctx, s, m)
		if err != nil {
			return nil, err
		}
		if reply == pipeUnknownMember {
			if attempt == 0 {
				continue // the config changed since it was read; read it again
			}
			return nil, fmt.Errorf("%s names no runner or sink %q", s.ConfigPath, name)
		}
		// A starter that lost the race can report a holder ready just before
		// the winner clears a killed holder's stale socket: try again.
		var cerr error
		for try := 0; try < 5; try++ {
			var c net.Conn
			if c, cerr = connect(ctx, s, m); cerr == nil {
				return c, nil
			}
			time.Sleep(50 * time.Millisecond)
		}
		if attempt >= 2 {
			return nil, fmt.Errorf("the tunnel started but its socket does not answer: %w; its log is %s", cerr, s.LogPath())
		}
	}
}

func connect(ctx context.Context, s *Setup, m Member) (net.Conn, error) {
	var d net.Dialer
	c, err := d.DialContext(ctx, "unix", s.SocketPath(m))
	if err != nil {
		return nil, err
	}
	return &conn{Conn: c, logPath: s.LogPath()}, nil
}

// startHolder runs `allmyram tunnel`, detached from this process, and waits on
// its pipe. It returns the one line the started process wrote, "" for none.
func startHolder(ctx context.Context, s *Setup, m Member) (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	r, w, err := os.Pipe()
	if err != nil {
		return "", err
	}
	defer r.Close()
	cmd := exec.Command(exe, "tunnel", "--config", s.GivenPath, "--want", m.ID)
	cmd.ExtraFiles = []*os.File{w}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	err = cmd.Start()
	w.Close()
	if err != nil {
		return "", fmt.Errorf("start the tunnel: %w", err)
	}
	go cmd.Wait() // reaps it when it exits; it outlives this process otherwise

	// The started process gives up at startDeadline; this waits a little
	// longer for it to say so.
	ctx, cancel := context.WithTimeout(ctx, startDeadline+3*time.Second)
	defer cancel()
	stop := context.AfterFunc(ctx, func() { r.Close() })
	defer stop()
	line, err := bufio.NewReader(r).ReadString('\n')
	line = strings.TrimSuffix(line, "\n")
	switch {
	case strings.HasPrefix(line, pipeErrorPrefix):
		return "", errors.New(strings.TrimPrefix(line, pipeErrorPrefix))
	case line != "":
		return line, nil
	case ctx.Err() != nil:
		return "", fmt.Errorf("the tunnel did not start in time: %w; its log is %s", ctx.Err(), s.LogPath())
	case err != nil && !errors.Is(err, io.EOF):
		return "", err
	}
	return "", nil
}

// conn is the client's end of a socket to the holder. When the holder's dial
// to the destination fails it closes the socket, which reads as an end of
// stream before any byte; conn turns that into an error that says where to
// look.
type conn struct {
	net.Conn
	logPath string
	heard   atomic.Bool
}

func (c *conn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if n > 0 {
		c.heard.Store(true)
	}
	// Linux reports the holder's close as a reset when the holder had not read
	// what the client already wrote, such as its SSH version line.
	closed := errors.Is(err, io.EOF) || errors.Is(err, syscall.ECONNRESET)
	if closed && n == 0 && !c.heard.Load() {
		// Wraps EOF so the SSH client counts it as a lost connection, which it
		// retries, not as the runner refusing the client.
		return 0, fmt.Errorf("the tunnel could not reach the member (%w): it closed the connection before sending anything, and why is in its log, %s", io.EOF, c.logPath)
	}
	return n, err
}

// CloseWrite half-closes, which the holder passes on to the runner.
func (c *conn) CloseWrite() error { return c.Conn.(*net.UnixConn).CloseWrite() }
