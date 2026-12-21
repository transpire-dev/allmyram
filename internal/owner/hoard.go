// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package owner

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"

	"allmyram.org/internal/laptopdir"
	"allmyram.org/internal/trust"
)

// HoardStarter launches the Hoard app, and gives up when ctx ends. It returns
// once the launch has been asked for, not once Hoard's ssh-agent answers.
type HoardStarter func(ctx context.Context) error

// HoardStartWait is how long a command waits for Hoard's ssh-agent to answer
// after launching Hoard.
const HoardStartWait = 10 * time.Second

// ErrHoardNotRunning is reachHoard's error when Hoard's ssh-agent does not
// answer and Hoard could not be started.
var ErrHoardNotRunning = errors.New("Hoard holds the owner key and isn't running; open Hoard and try again")

// ErrHoardAgentSilent is reachHoard's error when the launch of Hoard worked
// but its ssh-agent did not answer in time: the agent may have failed to
// start, which Hoard's Settings shows, Hoard may have quit since, or nobody
// may be logged in at the screen for it to run in.
var ErrHoardAgentSilent = errors.New("Hoard was opened, but its ssh-agent did not answer; Hoard runs only with someone logged in at the Mac's screen, and its Settings says why if its agent could not start")

// ErrHoardCanNotUseKey is the error when Hoard's ssh-agent refuses to list
// its keys: it has the owner key's file but could not use the key just now.
// The Secure Enclave refuses its keys while the Mac is locked.
var ErrHoardCanNotUseKey = errors.New("Hoard could not use the owner key just now; the Mac may be locked: unlock it and try again (Hoard's Settings says why)")

// hoardRefused is err, or ErrHoardCanNotUseKey when socket is Hoard's and its
// agent refused to list its keys.
func hoardRefused(hoardSocket, socket string, err error) error {
	if isHoardSocket(hoardSocket, socket) && errors.Is(err, trust.ErrAgentRefusedList) {
		return ErrHoardCanNotUseKey
	}
	return err
}

// hoardBundleID is Hoard's bundle identifier, which `open -b` finds it by.
const hoardBundleID = "org.allmyram.hoard"

// hoardHelperSuffix ends the path of the allmyram binary inside Hoard.app.
const hoardHelperSuffix = "/Contents/Helpers/allmyram"

// hoardPollEvery is how often reachHoard asks whether the agent answers.
const hoardPollEvery = 100 * time.Millisecond

// hoardSocketFor is where Hoard's ssh-agent listens for the user whose home
// is home on this OS: Hoard is a Mac app, so elsewhere there is none ("").
func hoardSocketFor(home string) string {
	if runtime.GOOS != "darwin" || home == "" {
		return ""
	}
	return laptopdir.HoardAgentSocket(home)
}

// StartHoard launches Hoard without bringing it to the front. When this
// binary is the one inside Hoard.app it opens that app, so the Hoard that
// shipped with this allmyram is the one that starts; otherwise it opens
// whichever Hoard macOS finds by bundle identifier.
func StartHoard(ctx context.Context) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	args := hoardLaunchArgs(exe)
	if out, err := exec.CommandContext(ctx, args[0], args[1:]...).CombinedOutput(); err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		return fmt.Errorf("%s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}

// hoardLaunchArgs is the command that launches Hoard, given the path of the
// running allmyram binary with symlinks resolved.
func hoardLaunchArgs(exe string) []string {
	if app, ok := strings.CutSuffix(exe, hoardHelperSuffix); ok && strings.HasSuffix(app, ".app") {
		return []string{"/usr/bin/open", "-g", app}
	}
	return []string{"/usr/bin/open", "-g", "-b", hoardBundleID}
}

// hoardAnswers reports whether something accepts connections at socket.
func hoardAnswers(ctx context.Context, socket string) bool {
	d := net.Dialer{Timeout: time.Second}
	conn, err := d.DialContext(ctx, "unix", socket)
	if err != nil {
		return false
	}
	conn.Close()
	return true
}

// reachHoard makes sure that, when socket is Hoard's (hoardSocket), Hoard's
// ssh-agent answers: if it does not, it runs start and polls for up to wait.
// Any other agent is none of its business and gets nil at once. It fails with
// ErrHoardNotRunning wrapping start's error when start fails (as
// "<ErrHoardNotRunning>: <start's error>"), with ErrHoardAgentSilent when
// start worked and the agent still did not answer, and with ctx's error,
// without launching anything, when ctx has ended.
func reachHoard(ctx context.Context, socket, hoardSocket string, start HoardStarter, wait time.Duration) error {
	if !isHoardSocket(hoardSocket, socket) || hoardAnswers(ctx, socket) {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := start(ctx); err != nil {
		// The caller's own cancellation is not a failure to start Hoard.
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		return fmt.Errorf("%w: %w", ErrHoardNotRunning, err)
	}
	deadline := time.NewTimer(wait)
	defer deadline.Stop()
	tick := time.NewTicker(hoardPollEvery)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline.C:
			// Hoard may have come up since the last poll.
			if hoardAnswers(ctx, socket) {
				return nil
			}
			return ErrHoardAgentSilent
		case <-tick.C:
			if hoardAnswers(ctx, socket) {
				return nil
			}
		}
	}
}

// reachHoard is the package function with this laptop's Hoard socket,
// starter and wait, defaulting to the real ones.
func (l *Laptop) reachHoard(ctx context.Context, socket string) error {
	start, wait := l.StartHoard, l.HoardWait
	if start == nil {
		start = StartHoard
	}
	if wait == 0 {
		wait = HoardStartWait
	}
	return reachHoard(ctx, socket, l.HoardSocket, start, wait)
}

// hoardListWait is how long Hoard may take to list its keys.
func (l *Laptop) hoardListWait() time.Duration {
	if l.HoardListWait > 0 {
		return l.HoardListWait
	}
	return hoardListTimeout
}

// hoardDidNotAnswer is err, a timeout in listing Hoard's keys, in words.
func hoardDidNotAnswer(socket string, err error) error {
	return fmt.Errorf("Hoard did not answer at %s: %w; quit Hoard, open it again and retry", socket, err)
}

// hoardWayForward says what to do when Hoard has no key to offer. Hoard
// shows Set Up only until the laptop is set up; after that a new owner key
// is made in its Settings.
func hoardWayForward(setUp bool) string {
	if setUp {
		return "open Hoard and make a new owner key in its Settings, or pass --owner-key"
	}
	return "open Hoard and choose Set Up, or pass --owner-key"
}

// isHoard reports whether socket is Hoard's ssh-agent.
func (l *Laptop) isHoard(socket string) bool {
	return isHoardSocket(l.HoardSocket, socket)
}

// isHoardSocket reports whether socket names hoardSocket, Hoard's ssh-agent;
// an empty hoardSocket is no Hoard. client.json keeps a socket as it was
// typed, so both are cleaned first, as Hoard does with its own.
func isHoardSocket(hoardSocket, socket string) bool {
	return hoardSocket != "" && socket != "" && filepath.Clean(socket) == filepath.Clean(hoardSocket)
}

// SetupState is what the laptop's files say about its setup. Hoard reads it
// as JSON (`allmyram setup-state`).
type SetupState struct {
	// SetUp says client.json exists.
	SetUp bool `json:"set_up"`
	// OwnerFingerprint is owner.pub's; empty when not set up.
	OwnerFingerprint string `json:"owner_fingerprint"`
	// OwnerAgentSocket is client.json's owner_agent_socket as written; empty
	// when unset (the agent is then $SSH_AUTH_SOCK's) or not set up.
	OwnerAgentSocket string `json:"owner_agent_socket"`
	// Runners and Sinks are the names in client.json, sorted; never nil.
	Runners []string `json:"runners"`
	Sinks   []string `json:"sinks"`
}

// ReadSetupState reads the SetupState of the laptop whose config is
// configPath. It reads files only and never contacts an agent. A laptop with
// no client.json is not set up, which is not an error.
func ReadSetupState(configPath string) (SetupState, error) {
	cfg, err := laptopdir.ReadConfig(configPath)
	if errors.Is(err, fs.ErrNotExist) {
		return SetupState{Runners: []string{}, Sinks: []string{}}, nil
	}
	if err != nil {
		return SetupState{}, err
	}
	dir, err := laptopdir.Open(configPath)
	if err != nil {
		return SetupState{}, err
	}
	pub, err := dir.OwnerPub()
	if err != nil {
		return SetupState{}, err
	}
	return SetupState{
		SetUp:            true,
		OwnerFingerprint: ssh.FingerprintSHA256(pub),
		OwnerAgentSocket: cfg.OwnerAgentSocket,
		Runners:          append([]string{}, slices.Sorted(maps.Keys(cfg.Runners))...),
		Sinks:            append([]string{}, slices.Sorted(maps.Keys(cfg.Sinks))...),
	}, nil
}
