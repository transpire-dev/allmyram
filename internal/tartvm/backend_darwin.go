// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package tartvm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"allmyram.org/internal/artifacts"
	"allmyram.org/internal/warden"
	"allmyram.org/job"
)

// Backend owns one disposable clone at a time. The runner excludes Lima
// while the clone exists, including retries of a failed teardown.
type Backend struct {
	tart, root string
	// sampleEvery is how often a running job's memory is sampled; zero is
	// once a second, the runner's status poll interval. sampleLimit bounds
	// one sample; zero is memoryCallLimit.
	sampleEvery, sampleLimit time.Duration
	mu                       sync.Mutex
	current                  *run
	// currentID is current's run ID, "" with none, readable without mu,
	// which Create holds while a guest boots.
	currentID atomic.Pointer[string]
}

// setCurrent makes r the current run. b.mu must be held.
func (b *Backend) setCurrent(r *run) {
	b.current = r
	id := ""
	if r != nil {
		id = r.id
	}
	b.currentID.Store(&id)
}

type run struct {
	id       string
	guestDir string // the run's directory on the guest disk
	cancel   context.CancelFunc
	done     chan struct{}
	finished chan struct{}
	final    warden.StatusResponse
	status   warden.StatusResponse
	// stopSampling ends the job's memory sampling, and sampled is closed
	// when it has ended; both are nil until the job starts.
	stopSampling context.CancelFunc
	sampled      chan struct{}
	// memory and peak are the latest and the largest of the guest's
	// memory sums for the job, in bytes. figures guards them, not b.mu:
	// Stop holds b.mu while it waits for the sampling to end.
	figures      sync.Mutex
	memory, peak int64
}

// sample records one memory sum from the guest.
func (r *run) sample(sum int64) {
	r.figures.Lock()
	defer r.figures.Unlock()
	r.memory, r.peak = sum, max(r.peak, sum)
}

// usage is the latest and the largest memory sum so far.
func (r *run) usage() (memory, peak int64) {
	r.figures.Lock()
	defer r.figures.Unlock()
	return r.memory, r.peak
}

func (b *Backend) command(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, b.tart, args...)
	cmd.Env = append(os.Environ(), "TART_HOME="+filepath.Join(b.root, "tart"), "TART_NO_AUTO_PRUNE=1")
	return cmd
}

var runID = regexp.MustCompile("^r-[0-9a-f]{16}$")

// New reaps only run IDs in this runner's private Tart home. No clone
// may survive reconciliation, even if native jobs were just disabled.
func New(ctx context.Context, tartPath, stateDir string) (*Backend, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	if !filepath.IsAbs(stateDir) || (tartPath != "" && !filepath.IsAbs(tartPath)) {
		return nil, errors.New("Tart and state paths must be absolute")
	}
	home := filepath.Join(stateDir, "tart")
	if tartPath == "" {
		entries, err := os.ReadDir(filepath.Join(home, "vms"))
		if err != nil && !os.IsNotExist(err) {
			return nil, err
		}
		for _, entry := range entries {
			if runID.MatchString(entry.Name()) {
				return nil, errors.New("restore the tart setting to reconcile remaining macOS guests")
			}
		}
		return nil, nil
	}
	info, err := os.Lstat(home)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return nil, errors.New("Tart home must be a private directory")
	}
	b := &Backend{tart: tartPath, root: stateDir}
	guests, err := b.inventory(ctx)
	if err != nil {
		return nil, err
	}
	for name, state := range guests {
		if runID.MatchString(name) {
			if err := b.remove(ctx, name, state); err != nil {
				return nil, err
			}
		}
	}
	if guests["base"] != "stopped" {
		return nil, errors.New("prepare a stopped local VM named base in the runner's Tart home")
	}
	return b, nil
}

func (b *Backend) inventory(ctx context.Context) (map[string]string, error) {
	out, err := b.command(ctx, "list", "--format", "json").Output()
	if err != nil {
		return nil, fmt.Errorf("list Tart guests: %w", err)
	}
	var rows []struct{ Source, Name, State string }
	if err := json.Unmarshal(out, &rows); err != nil {
		return nil, err
	}
	states := map[string]string{}
	for _, r := range rows {
		if r.Source == "local" {
			states[r.Name] = r.State
		}
	}
	return states, nil
}

func (b *Backend) call(ctx context.Context, args ...string) error {
	out, err := b.command(ctx, args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("tart %s: %w: %s", args[0], err, out)
	}
	return nil
}

func (b *Backend) remove(ctx context.Context, id, state string) error {
	if state == "running" {
		if err := b.call(ctx, "stop", id, "--timeout", "10"); err != nil {
			return err
		}
	}
	return b.call(ctx, "delete", id)
}

func (b *Backend) Create(ctx context.Context, req warden.CreateRequest) (warden.CreateResponse, error) {
	var resp warden.CreateResponse
	id := req.RunID
	if !runID.MatchString(id) || req.Job.Target != job.TargetMacOS {
		return resp, errors.New("invalid native macOS request")
	}
	if err := req.Job.Validate(); err != nil {
		return resp, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.current != nil {
		return resp, errors.New("macOS guest already allocated")
	}
	boot, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	logDir := filepath.Join(b.root, "macos-logs")
	if err := os.MkdirAll(logDir, 0700); err != nil {
		return resp, err
	}
	logPath := filepath.Join(logDir, id+".log")
	f, err := os.OpenFile(logPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return resp, err
	}
	if err := f.Close(); err != nil {
		return resp, err
	}
	// Stop is called even on a failed Create and retries until teardown succeeds.
	r := &run{id: id, guestDir: newGuestDir(), status: warden.StatusResponse{State: warden.StateUnknown, LogPath: logPath}}
	b.setCurrent(r)
	if err := b.call(boot, "clone", "base", id); err != nil {
		return resp, err
	}
	if err := b.call(boot, "set", id, "--cpu", "4", "--memory", "6144"); err != nil {
		return resp, err
	}
	nic, err := newOfflineNetwork()
	if err != nil {
		return resp, err
	}
	live, end := context.WithCancel(context.Background())
	vm := b.command(live, "run", id, "--no-graphics", "--no-clipboard", "--no-audio", "--no-usb-accessories")
	vm.Stderr = os.Stderr
	if err := nic.attach(vm); err != nil {
		end()
		nic.close()
		return resp, err
	}
	if err := vm.Start(); err != nil {
		end()
		nic.close()
		return resp, err
	}
	r.cancel = end
	r.done = make(chan struct{})
	go func() {
		defer close(r.done)
		defer nic.close()
		defer end()
		if err := vm.Wait(); err != nil && live.Err() == nil {
			slog.Error("Tart guest stopped", "run_id", id, "err", err)
		}
	}()
	if err := b.ready(boot, live, id); err != nil {
		return resp, err
	}
	r.status.State = warden.StateRunning
	r.finished = make(chan struct{})
	go func() {
		defer close(r.finished)
		code, err := b.execute(live, id, r.guestDir, filepath.Join(b.root, "macos-staging", id), logPath, req.Job.Command)
		if err != nil && live.Err() == nil {
			slog.Error("native macOS job lost", "run_id", id, "err", err)
		}
		r.final = guestState(code, err, logPath)
	}()
	b.startSampling(live, r)
	return resp, nil
}

// startSampling samples the memory of r's job in the guest, every
// sampleEvery, until the job finishes, live ends or endSampling is called;
// Stop ends live and with it a call in flight. The figures are kept for Status and Stop to
// answer from, so neither waits on the guest. A sample that fails or
// outlasts sampleLimit is a missing one. r stays the current run until
// Stop has waited for the sampling to end, so every sample is r's own.
func (b *Backend) startSampling(live context.Context, r *run) {
	every := b.sampleEvery
	if every == 0 {
		every = time.Second
	}
	ctx, stop := context.WithCancel(live)
	r.stopSampling, r.sampled = stop, make(chan struct{})
	go func() {
		defer stop()
		defer close(r.sampled)
		tick := time.NewTicker(every)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-r.finished:
				return
			case <-tick.C:
			}
			if sum, ok := b.guestMemory(ctx, r.id, r.guestDir); ok {
				r.sample(sum)
			}
		}
	}()
}

// endSampling ends the sampling of r's job, a call in flight included,
// and waits for it; the figures kept so far stay. Ending the call takes at
// most memoryWaitDelay once it is killed.
func (r *run) endSampling() {
	if r.stopSampling == nil {
		return
	}
	r.stopSampling()
	<-r.sampled
}

// The guest lists the macOS share as AppleVirtIOFS.
const checkGuestMounts = `shopt -s nocasematch
 if [[ $mounts == *virtiofs* ]]; then echo "unexpected guest share" >&2; exit 1; fi`

func (b *Backend) ready(boot, live context.Context, id string) error {
	ctx, cancel := context.WithCancel(boot)
	defer cancel()
	stop := context.AfterFunc(live, cancel)
	defer stop()
	for {
		err := b.command(ctx, "exec", id, "/usr/bin/true").Run()
		if err == nil {
			break
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("Tart guest did not become ready: %w", ctx.Err())
		case <-time.After(time.Second):
		}
	}
	return b.call(ctx, "exec", id, "/bin/bash", "-ec", `
 test "$(id -un)" = "$(stat -f %Su /dev/console)"
 mounts=$(/sbin/mount)
 `+checkGuestMounts+`
 for addr in 192.0.2.1 192.168.1.1 100.64.0.1 2001:db8::1; do
   family=-inet
   [[ $addr == *:* ]] && family=-inet6
   route=$(/sbin/route -n get "$family" "$addr" 2>&1) || true
   [[ $route == *"not in table"* ]] || exit 1
 done`)
}

func guestState(exit int, err error, path string) warden.StatusResponse {
	st := warden.StatusResponse{State: warden.StateExited, ExitCode: exit, LogPath: path, Reason: "Completed"}
	if err != nil {
		st.State = warden.StateUnknown
		st.Reason = "Error"
		st.ExitCode = -1
	} else if exit != 0 {
		st.Reason = "Error"
	}
	return st
}

// Status answers for the current run from what is kept: it never calls
// into the guest. A running job's answer carries the latest and the
// largest memory sums; a finished one's the largest.
func (b *Backend) Status(_ context.Context, id string) (warden.StatusResponse, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	r := b.current
	if r == nil || r.id != id {
		return warden.StatusResponse{State: warden.StateUnknown}, nil
	}
	memory, peak := r.usage()
	select {
	case <-r.finished:
		st := r.final
		st.MemoryPeak = peak
		return st, nil
	default:
		st := r.status
		st.MemoryCurrent, st.MemoryPeak = memory, peak
		return st, nil
	}
}

// Artifacts archives the current run's artifacts directory from its guest,
// encrypted to r.Recipient, into <root>/macos-staging/<id>.artifacts.age.
// It runs before Stop, while the guest is up: the guest and its files go
// at Stop. Discard does nothing for the same reason. A run that is not the
// current one has no guest left, so its artifacts are gone with it.
//
// A cancelled or timed-out job is still running here, so the job's
// processes are stopped first: nothing then writes to the directory as it
// is read, and the job ends now, not at the end of the archive. If they
// can't be, nothing is archived. The memory sampling ends first: the job
// stop's own processes would count as the job's, and no sample is to run
// beside Artifacts' own guest calls.
func (b *Backend) Artifacts(ctx context.Context, r warden.ArtifactsRequest) (warden.ArtifactsResponse, error) {
	var resp warden.ArtifactsResponse
	if !runID.MatchString(r.RunID) {
		return resp, errors.New("invalid native run ID")
	}
	b.mu.Lock()
	cur := b.current
	b.mu.Unlock()
	if cur == nil || cur.id != r.RunID {
		return resp, &warden.Error{
			Message: fmt.Sprintf("tartvm: run %s has no guest", r.RunID),
			Detail:  warden.SandboxGoneDetail,
		}
	}
	if r.Discard {
		return resp, nil
	}
	cur.endSampling()
	tenths := strconv.Itoa(int(jobStopGrace / (100 * time.Millisecond)))
	stop := b.command(ctx, "exec", r.RunID, "/bin/bash", "-ec", stopJobScript, "stopjob", cur.guestDir, tenths)
	var said guestStderr
	stop.Stderr, stop.WaitDelay = &said, guestWaitDelay
	if err := stop.Run(); err != nil {
		// Cancelled is the runner shutting down, which settles the run
		// itself; a deadline that passed is a job that was not stopped.
		if errors.Is(ctx.Err(), context.Canceled) {
			return resp, fmt.Errorf("stop the job: %w", ctx.Err())
		}
		slog.Error("could not stop the native job to archive its artifacts", "run_id", r.RunID, "err", err, "guest_said", said.String())
		return warden.ArtifactsResponse{NotKept: artifacts.NotKeptJobNotStopped}, nil
	}
	cmd := b.command(ctx, "exec", r.RunID, "/bin/bash", "-ec", archiveScript, "archive", cur.guestDir)
	return collect(cmd, r.Recipient, filepath.Join(b.root, "macos-staging", r.RunID+job.ArtifactsArchiveSuffix))
}

// RemoveLogs deletes a finished run's log, macos-logs/<id>.log, unless its
// guest is still the current one. It does not wait for a guest that is
// booting. The runner asks only for runs it has torn down, which no
// Create makes again.
func (b *Backend) RemoveLogs(_ context.Context, id string) error {
	if !runID.MatchString(id) {
		return errors.New("invalid native run ID")
	}
	if cur := b.currentID.Load(); cur != nil && *cur == id {
		return fmt.Errorf("native run %s still has its guest", id)
	}
	if err := os.Remove(filepath.Join(b.root, "macos-logs", id+".log")); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove the native run's log: %w", err)
	}
	return nil
}

func (b *Backend) Stop(ctx context.Context, id string) (warden.StopResponse, error) {
	var resp warden.StopResponse
	if !runID.MatchString(id) {
		return resp, errors.New("invalid native run ID")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	r := b.current
	if r == nil || r.id != id {
		return resp, nil
	}
	if r.cancel != nil {
		r.cancel()
		for _, done := range []chan struct{}{r.done, r.finished, r.sampled} {
			if done != nil {
				select {
				case <-done:
				case <-ctx.Done():
					return resp, ctx.Err()
				}
			}
		}
	}
	_, resp.MemoryPeak = r.usage()
	guests, err := b.inventory(ctx)
	if err != nil {
		return resp, err
	}
	if state, found := guests[id]; found {
		if err := b.remove(ctx, id, state); err != nil {
			return resp, err
		}
	}
	b.setCurrent(nil)
	return resp, nil
}

// CheckBase runs before the installer stops a working runner. Inspect the
// owner's base without stopping or deleting any active jobs.
func CheckBase(ctx context.Context, tartPath, stateDir string) error {
	b := Backend{tart: tartPath, root: stateDir}
	guests, err := b.inventory(ctx)
	if err != nil {
		return err
	}
	if guests["base"] != "stopped" {
		return errors.New("Tart requires a stopped local VM named base")
	}
	return nil
}
