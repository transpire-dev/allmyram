// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package tunnel

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"
)

// startDeadline is how long the started process has, from its start, to
// become the holder, find a ready one, or give up. One deadline covers
// watching an old holder, its shutdown and the new one's binding.
var startDeadline = 12 * time.Second

// The started process reports to the client that started it on an inherited
// pipe, one line: "ready" (it is the holder and its sockets listen),
// "unknown-member" (the config no longer has the member the client wanted),
// "error TEXT", or none (a holder was already ready, or it died).
const (
	pipeReady         = "ready"
	pipeUnknownMember = "unknown-member"
	pipeErrorPrefix   = "error "
)

// pipeFD is where Dial passes the pipe: the first extra file.
const pipeFD = 3

// Main is the hidden `allmyram tunnel --config PATH --want ID` command, run by
// Dial and not by hand. It becomes the holder for the config's client key
// when no holder is running, and otherwise brings an existing holder in line
// with the config (see start). It returns the exit status.
func Main(args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("tunnel", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", "", "the client config whose key this tunnel serves")
	keyPath := fs.String("key", "", "the client's tailcat key file, when the config does not name it beside itself")
	want := fs.String("want", "", "the socket id of the member the starting client needs")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	pipe := os.NewFile(pipeFD, "pipe")
	say := func(line string) { pipe.WriteString(line + "\n") }
	fail := func(err error) int {
		fmt.Fprintf(stderr, "allmyram tunnel: %v\n", err)
		say(pipeErrorPrefix + err.Error())
		return 1
	}
	if *configPath == "" || *want == "" {
		return fail(errors.New("usage: allmyram tunnel --config PATH --want ID (Dial runs this; it is not for direct use)"))
	}
	s, err := LoadWithKey(*configPath, *keyPath)
	if err != nil {
		return fail(err)
	}
	if _, ok := s.ByID(*want); !ok {
		say(pipeUnknownMember)
		return 1
	}
	if err := s.CheckSocketPaths(); err != nil {
		return fail(err)
	}
	if err := s.EnsureDir(); err != nil {
		return fail(err)
	}
	lock, err := openLock(s.LockPath())
	if err != nil {
		return fail(err)
	}
	// The lock is released last, by the process exiting or this close.
	defer lock.close()

	deadline := time.Now().Add(startDeadline)
	signalled := false
	for {
		got, err := lock.tryLock()
		if err != nil {
			return fail(err)
		}
		if got {
			return becomeHolder(s, lock, pipe, stderr)
		}
		pid, err := lockOwner(s.LockPath())
		if err != nil {
			return fail(err)
		}
		if pid == 0 {
			continue // the holder went between the two calls
		}
		if time.Now().After(deadline) {
			return fail(fmt.Errorf("the tunnel holder (pid %d) neither served this member nor exited when asked to; it is wedged, so kill it (kill -9 %d) and run the command again; its log is %s", pid, pid, s.LogPath()))
		}
		held, err := os.ReadFile(s.ConfigFile())
		switch {
		case errors.Is(err, os.ErrNotExist):
			// A holder that has the lock and not yet its config file is
			// still starting.
		case err != nil:
			return fail(err)
		case string(held) != s.ConfigPath:
			return fail(fmt.Errorf("the same client key is in use by the config %s, whose tunnel is running; one key has one tunnel, so use that config, or give this one its own key", held))
		case socketExists(s.SocketPath(mustMember(s, *want))):
			// Another starter's holder serves the member: nothing to do.
			return 0
		case !signalled:
			// A holder of an older config. Ask who holds the lock twice, so
			// the pid is not one a holder that just exited has freed.
			if again, _ := lockOwner(s.LockPath()); again == pid {
				syscall.Kill(pid, syscall.SIGTERM)
				signalled = true
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func mustMember(s *Setup, id string) Member {
	m, _ := s.ByID(id)
	return m
}

func socketExists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// becomeHolder runs this process as the holder. It holds the lock, so every
// socket and file in the directory is stale or its own.
func becomeHolder(s *Setup, lock *fileLock, pipe *os.File, stderr io.Writer) int {
	fail := func(err error) int {
		fmt.Fprintf(stderr, "allmyram tunnel: %v\n", err)
		pipe.WriteString(pipeErrorPrefix + err.Error() + "\n")
		return 1
	}
	removeStale(s.Dir)
	logFile, err := openLog(s.LogPath())
	if err != nil {
		return fail(err)
	}
	defer logFile.Close()
	h := &holder{s: s, lock: lock, log: log.New(logFile, "", log.Ltime|log.Lmicroseconds), dests: map[string]*dest{}}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	// Detached from the client that started it: its stdio is /dev/null, so a
	// log line must never go there.
	err = h.serve(ctx, func() {
		pipe.WriteString(pipeReady + "\n")
		pipe.Close()
	})
	if err != nil {
		h.log.Printf("failed: %v", err)
		return fail(err)
	}
	return 0
}
