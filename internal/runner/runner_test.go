// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package runner

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"allmyram.org/internal/artifacts"
	"allmyram.org/internal/crilog"
	"allmyram.org/internal/sshsrv"
	"allmyram.org/internal/trust"
	"allmyram.org/internal/trust/trusttest"
	"allmyram.org/internal/warden"
	"allmyram.org/job"
)

// Environment variables that turn the test binary into an SSH client for git:
// git runs GIT_SSH_COMMAND with the remote command line, and the bridge runs it
// on the test's runner over a real SSH session.
const (
	bridgeAddrEnv = "ALLMYRAM_TEST_SSH_ADDR"
	bridgeKeyEnv  = "ALLMYRAM_TEST_SSH_KEY"
	bridgeCertEnv = "ALLMYRAM_TEST_SSH_CERT"
)

func TestMain(m *testing.M) {
	if addr := os.Getenv(bridgeAddrEnv); addr != "" {
		os.Exit(sshBridge(addr))
	}
	// Isolate git subprocesses from host/user git config once for the process so
	// individual tests do not need t.Setenv and can run with t.Parallel().
	_ = os.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	_ = os.Setenv("GIT_CONFIG_SYSTEM", "/dev/null")
	os.Exit(m.Run())
}

// sshBridge is git's ssh: argv is "<host> <command line>".
func sshBridge(addr string) int {
	fail := func(err error) int {
		fmt.Fprintln(os.Stderr, "ssh bridge:", err)
		return 255
	}
	args := os.Args[1:]
	if len(args) != 2 {
		return fail(fmt.Errorf("want host and command, got %q", args))
	}
	keyPEM, err := os.ReadFile(os.Getenv(bridgeKeyEnv))
	if err != nil {
		return fail(err)
	}
	key, err := ssh.ParsePrivateKey(keyPEM)
	if err != nil {
		return fail(err)
	}
	certText, err := os.ReadFile(os.Getenv(bridgeCertEnv))
	if err != nil {
		return fail(err)
	}
	pub, _, _, _, err := ssh.ParseAuthorizedKey(certText)
	if err != nil {
		return fail(err)
	}
	signer, err := ssh.NewCertSigner(pub.(*ssh.Certificate), key)
	if err != nil {
		return fail(err)
	}
	c, err := ssh.Dial("tcp", addr, &ssh.ClientConfig{
		User:            trust.ClientPrincipal,
		Auth:            []ssh.AuthMethod{ssh.PublicKeys(signer)},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(), // the bridge only ever talks to the test's own server
		Timeout:         5 * time.Second,
	})
	if err != nil {
		return fail(err)
	}
	defer c.Close()
	sess, err := c.NewSession()
	if err != nil {
		return fail(err)
	}
	sess.Stdin, sess.Stdout, sess.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := sess.Run(args[1]); err != nil {
		var ee *ssh.ExitError
		if errors.As(err, &ee) {
			return ee.ExitStatus()
		}
		return fail(err)
	}
	return 0
}

// fakeBackend stands in for the warden. It records calls; tests choose what
// Status reports.
type fakeBackend struct {
	mu        sync.Mutex
	creates   []warden.CreateRequest
	stops     []string
	status    map[string]warden.StatusResponse // default: running
	createErr error
	// createDetail is the client-safe reason sent with createErr.
	createDetail string
	stopErr      error
	// stopUsage is the usage Stop reports, alongside stopErr if that is set,
	// as the warden's Stop does when it fails after reading the cgroup.
	stopUsage   warden.Usage
	statusCalls map[string]int
	podIP       string
	onCreate    func(warden.CreateRequest)
	// blockCreate, if set, holds Create until it is closed or Create's
	// context is cancelled; createEntered is signalled when Create starts.
	blockCreate   chan struct{}
	createEntered chan struct{}
	events        []string // "create-returned", "stop" in call order
	// stagingRoot and workspaceRoot, if set, make Create and Stop move the
	// workspace between them as the warden does. The warden is neither the
	// workspace's owner nor root: it can move the directory to a new parent
	// only through group write, and only while the directory is in the
	// staging root's group, so Stop fails as the warden's does when a job
	// has taken either away.
	stagingRoot, workspaceRoot string
	// hangStop makes Stop wait until its context ends, as a stuck warden would.
	hangStop bool
	// hangStatus does the same for Status.
	hangStatus bool
	// onStop, if set, runs as each Stop begins; a test can hold the Stop
	// under way by blocking in it.
	onStop func(runID string)
	// onStatus, if set, runs as each Status call begins; a test can hold
	// the call by blocking in it.
	onStatus func(runID string)
	// stopDelay makes each Stop take this long first.
	stopDelay time.Duration
	// stopRelease, if set, holds each Stop until closed or ctx is cancelled.
	stopRelease chan struct{}
	// createdAt is when the last Create returned.
	createdAt time.Time
	// ops lists the Start and Healthcheck calls in order, as "start NAME"
	// and "healthcheck NAME".
	ops []string
	// starts lists every Start call's request, in order.
	starts []warden.StartRequest
	// checkTimes holds when each Healthcheck call began, per service.
	checkTimes map[string][]time.Time
	// healthcheck, if set, answers the nth (from 1) Healthcheck call for a
	// service; unset, every service is healthy at once.
	healthcheck func(ctx context.Context, service string, n int) (warden.HealthcheckResponse, error)
	// startErr, if set, is what Start returns for a container.
	startErr func(container string) error
	// lostStart names a container whose Start the warden carries out but
	// whose reply never comes: the call waits until its context ends.
	lostStart string
	// unsentStart, if set, is what Start of the job's container returns
	// once its context ends: the warden never carried it out (the request
	// was never sent, or the warden refused it).
	unsentStart func(ctx context.Context) error
	// jobStarted is the fake warden's ground truth, per run with a pod:
	// whether the job's container started there. Create with the job's
	// container, and a Start of it the warden carries out, set it; a Stop
	// that works removes the pod. Stop reports it, or unknown (nil) for a
	// run with no pod or with podGone set.
	jobStarted map[string]bool
	podGone    bool
	// loseFirstStop makes the first Stop remove the run's pod and then fail
	// with no answer, as a Stop whose reply is lost does.
	loseFirstStop bool
	// probe, if set, answers each Probe call; unset, the fake warden has no
	// probe and every call is refused. probes records the calls.
	probe  func(ctx context.Context, r warden.ProbeRequest) (warden.ProbeResponse, error)
	probes []warden.ProbeRequest
	// artifacts is what each run's job wrote to its artifacts directory,
	// name to content. Artifacts archives it for real, encrypted to the
	// request's recipient, into <stagingRoot>/<runID>.artifacts.age, as
	// the warden does. A run with none archives nothing.
	artifacts map[string]map[string]string
	// artifactsErr fails every Artifacts call that is not a Discard;
	// artifactsNotKept, if set, is the answer instead of an archive.
	artifactsErr     error
	artifactsNotKept string
	// onArtifacts, if set, runs as each Artifacts call begins; an error
	// it returns is the call's.
	onArtifacts func(ctx context.Context, r warden.ArtifactsRequest) error
	// artifactsCalls lists every Artifacts call, Discards too.
	artifactsCalls []warden.ArtifactsRequest
	// logRoot is where the fake warden keeps runs' logs, one directory per
	// run, which RemoveLogs deletes for real unless removeLogsErr names
	// the run. removeLogsCalls lists RemoveLogs' run IDs in call order.
	logRoot         string
	removeLogsErr   map[string]error
	removeLogsCalls []string
	// hangRemoveLogs makes RemoveLogs wait until its context ends, as a
	// stuck warden would.
	hangRemoveLogs bool
	// dialCheckErr is what DialCheck returns; dialChecks counts its calls.
	dialCheckErr error
	dialChecks   int
	// dialCheckEntered, if set, is signalled when DialCheck starts, which
	// then waits until its context ends, as while a Mac's VM starts.
	dialCheckEntered chan struct{}
	// dial, if set, answers each Dial call; unset, the fake warden has no
	// Dial and every call is refused. dials counts the calls.
	dial  func(ctx context.Context, runID string, port int) (net.Conn, error)
	dials int
}

func (f *fakeBackend) Dial(ctx context.Context, runID string, port int) (net.Conn, error) {
	f.mu.Lock()
	f.dials++
	dial := f.dial
	f.mu.Unlock()
	if dial == nil {
		return nil, &warden.Error{Message: "fake warden: no Dial"}
	}
	return dial(ctx, runID, port)
}

func (f *fakeBackend) setDial(dial func(ctx context.Context, runID string, port int) (net.Conn, error)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.dial = dial
}

func (f *fakeBackend) dialCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.dials
}

func (f *fakeBackend) DialCheck(ctx context.Context) error {
	if f.dialCheckEntered != nil {
		f.dialCheckEntered <- struct{}{}
		<-ctx.Done()
		return ctx.Err()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.dialChecks++
	return f.dialCheckErr
}

func (f *fakeBackend) dialCheckCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.dialChecks
}

func (f *fakeBackend) RemoveLogs(ctx context.Context, runID string) error {
	f.mu.Lock()
	f.removeLogsCalls = append(f.removeLogsCalls, runID)
	err, hang := f.removeLogsErr[runID], f.hangRemoveLogs
	f.mu.Unlock()
	if hang {
		<-ctx.Done()
		return ctx.Err()
	}
	if err != nil {
		return err
	}
	if f.logRoot == "" || !runIDPattern.MatchString(runID) {
		return errors.New("fake warden: no log root, or a bad run id")
	}
	return os.RemoveAll(filepath.Join(f.logRoot, runID))
}

// removedLogs returns the runs whose logs RemoveLogs deleted, in order.
func (f *fakeBackend) removedLogs() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var ids []string
	for _, id := range f.removeLogsCalls {
		if f.removeLogsErr[id] == nil {
			ids = append(ids, id)
		}
	}
	return ids
}

// setJobStarted gives run a pod, in which the job's container started or not.
func (f *fakeBackend) setJobStarted(runID string, started bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.jobStarted == nil {
		f.jobStarted = map[string]bool{}
	}
	f.jobStarted[runID] = started
}

// stopAnswer is what the fake warden's Stop says of whether the run's job
// started. Called with f.mu held.
func (f *fakeBackend) stopAnswer(runID string) *bool {
	started, ok := f.jobStarted[runID]
	if !ok || f.podGone {
		return nil
	}
	return &started
}

func (f *fakeBackend) Start(ctx context.Context, r warden.StartRequest) error {
	f.mu.Lock()
	f.ops = append(f.ops, "start "+r.Container)
	f.starts = append(f.starts, r)
	startErr, lost, unsent := f.startErr, f.lostStart == r.Container, f.unsentStart
	f.mu.Unlock()
	if r.RunID == "" || r.Job.Validate() != nil {
		return errors.New("fake warden: bad start request")
	}
	main := r.Container == job.MainContainer
	if main && unsent != nil {
		<-ctx.Done()
		return unsent(ctx)
	}
	if startErr != nil {
		if err := startErr(r.Container); err != nil {
			return err
		}
	}
	if main {
		f.setJobStarted(r.RunID, true)
	}
	if lost {
		<-ctx.Done()
		return ctx.Err()
	}
	return nil
}

func (f *fakeBackend) Healthcheck(ctx context.Context, r warden.HealthcheckRequest) (warden.HealthcheckResponse, error) {
	f.mu.Lock()
	f.ops = append(f.ops, "healthcheck "+r.Service)
	if f.checkTimes == nil {
		f.checkTimes = map[string][]time.Time{}
	}
	f.checkTimes[r.Service] = append(f.checkTimes[r.Service], time.Now())
	n := len(f.checkTimes[r.Service])
	hc := f.healthcheck
	f.mu.Unlock()
	if r.RunID == "" || r.Job.Validate() != nil {
		return warden.HealthcheckResponse{}, errors.New("fake warden: bad healthcheck request")
	}
	if hc == nil {
		return warden.HealthcheckResponse{Healthy: true}, nil
	}
	return hc(ctx, r.Service, n)
}

func (f *fakeBackend) Probe(ctx context.Context, r warden.ProbeRequest) (warden.ProbeResponse, error) {
	f.mu.Lock()
	f.probes = append(f.probes, r)
	probe := f.probe
	f.mu.Unlock()
	if probe == nil {
		return warden.ProbeResponse{}, &warden.Error{Message: "fake warden: no probe"}
	}
	return probe(ctx, r)
}

// Artifacts records the call (as the event "artifacts", unless it is a
// Discard) and archives the run's files from f.artifacts for real.
func (f *fakeBackend) Artifacts(ctx context.Context, r warden.ArtifactsRequest) (warden.ArtifactsResponse, error) {
	f.mu.Lock()
	f.artifactsCalls = append(f.artifactsCalls, r)
	if !r.Discard {
		f.events = append(f.events, "artifacts")
	}
	hook, aerr, notKept, root := f.onArtifacts, f.artifactsErr, f.artifactsNotKept, f.stagingRoot
	files := maps.Clone(f.artifacts[r.RunID])
	f.mu.Unlock()
	if hook != nil {
		if err := hook(ctx, r); err != nil {
			return warden.ArtifactsResponse{}, err
		}
	}
	switch {
	case r.Discard:
		return warden.ArtifactsResponse{}, nil
	case aerr != nil:
		return warden.ArtifactsResponse{}, aerr
	case notKept != "":
		return warden.ArtifactsResponse{NotKept: notKept}, nil
	case len(files) == 0:
		return warden.ArtifactsResponse{}, nil
	}
	out, err := os.OpenFile(filepath.Join(root, r.RunID+job.ArtifactsArchiveSuffix), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o640)
	if err != nil {
		return warden.ArtifactsResponse{}, err
	}
	defer out.Close()
	w, err := artifacts.NewWriter(out, r.Recipient)
	if err != nil {
		return warden.ArtifactsResponse{}, err
	}
	for _, name := range slices.Sorted(maps.Keys(files)) {
		if err := w.File(name, 0o644, int64(len(files[name])), strings.NewReader(files[name])); err != nil {
			return warden.ArtifactsResponse{}, err
		}
	}
	sum, err := w.Close()
	if err != nil {
		return warden.ArtifactsResponse{}, err
	}
	return warden.ArtifactsResponse{Files: sum.Files, PlaintextBytes: sum.PlaintextBytes, Skipped: sum.Skipped}, out.Close()
}

// setArtifacts makes files what the run's job wrote to its artifacts directory.
func (f *fakeBackend) setArtifacts(runID string, files map[string]string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.artifacts == nil {
		f.artifacts = map[string]map[string]string{}
	}
	f.artifacts[runID] = files
}

// artifactsRequests returns the Artifacts calls so far, in order.
func (f *fakeBackend) artifactsRequests() []warden.ArtifactsRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]warden.ArtifactsRequest(nil), f.artifactsCalls...)
}

// lastCreateRequest returns the last Create call's request.
func (f *fakeBackend) lastCreateRequest() warden.CreateRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.creates) == 0 {
		return warden.CreateRequest{}
	}
	return f.creates[len(f.creates)-1]
}

// probeCalls returns the Probe calls so far, in order.
func (f *fakeBackend) probeCalls() []warden.ProbeRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]warden.ProbeRequest(nil), f.probes...)
}

func (f *fakeBackend) opLog() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.ops...)
}

func (f *fakeBackend) checksOf(service string) []time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]time.Time(nil), f.checkTimes[service]...)
}

func (f *fakeBackend) lastCreate() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.createdAt
}

func (f *fakeBackend) Create(ctx context.Context, r warden.CreateRequest) (warden.CreateResponse, error) {
	if f.onCreate != nil {
		f.onCreate(r)
	}
	if f.blockCreate != nil {
		f.createEntered <- struct{}{}
		select {
		case <-f.blockCreate:
		case <-ctx.Done():
			f.mu.Lock()
			defer f.mu.Unlock()
			f.creates = append(f.creates, r)
			f.events = append(f.events, "create-returned")
			return warden.CreateResponse{}, ctx.Err()
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.creates = append(f.creates, r)
	f.events = append(f.events, "create-returned")
	f.createdAt = time.Now()
	if f.workspaceRoot != "" && f.createErr == nil {
		if err := os.Rename(filepath.Join(f.stagingRoot, r.RunID), filepath.Join(f.workspaceRoot, r.RunID)); err != nil {
			return warden.CreateResponse{Error: err.Error()}, err
		}
		for _, p := range r.Job.Pads {
			if err := os.Rename(filepath.Join(f.stagingRoot, r.RunID+".pads", p.Name),
				filepath.Join(f.workspaceRoot, r.RunID+".pad-"+p.Name)); err != nil {
				return warden.CreateResponse{Error: err.Error()}, err
			}
		}
		if r.Artifacts {
			if err := os.Rename(filepath.Join(f.stagingRoot, r.RunID+job.ArtifactsStagingSuffix),
				filepath.Join(f.workspaceRoot, r.RunID+job.ArtifactsStagingSuffix)); err != nil {
				return warden.CreateResponse{Error: err.Error()}, err
			}
		}
	}
	if f.createErr != nil {
		return warden.CreateResponse{Error: f.createErr.Error(), Detail: f.createDetail}, f.createErr
	}
	if f.jobStarted == nil {
		f.jobStarted = map[string]bool{}
	}
	f.jobStarted[r.RunID] = slices.Contains(r.Job.InitialStarts(), job.MainContainer)
	return warden.CreateResponse{PodIP: f.podIP}, nil
}

func (f *fakeBackend) Stop(ctx context.Context, runID string) (warden.StopResponse, error) {
	f.mu.Lock()
	onStop := f.onStop
	f.mu.Unlock()
	if onStop != nil {
		onStop(runID)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stops = append(f.stops, runID)
	f.events = append(f.events, "stop")
	if f.stopDelay > 0 {
		delay := f.stopDelay
		f.mu.Unlock()
		select {
		case <-time.After(delay):
		case <-ctx.Done():
		}
		f.mu.Lock()
	}
	if release := f.stopRelease; release != nil {
		f.mu.Unlock()
		select {
		case <-release:
		case <-ctx.Done():
		}
		f.mu.Lock()
	}
	if f.hangStop {
		f.mu.Unlock()
		<-ctx.Done()
		f.mu.Lock()
	}
	if ctx.Err() != nil {
		return warden.StopResponse{}, ctx.Err() // as the real client fails on a cancelled context
	}
	if f.loseFirstStop {
		f.loseFirstStop = false
		delete(f.jobStarted, runID)
		return warden.StopResponse{}, errors.New("warden: read response: connection reset")
	}
	resp := warden.StopResponse{Usage: f.stopUsage, JobStarted: f.stopAnswer(runID)}
	if f.stopErr != nil {
		return resp, f.stopErr
	}
	delete(f.jobStarted, runID) // the pod goes before the workspace moves back
	if f.workspaceRoot != "" {
		return resp, f.moveBack(runID)
	}
	return resp, nil
}

// holdStop blocks Stop calls until the returned release function is called
// (or the Stop context ends). release is also registered with t.Cleanup so a
// failing test never hangs Runner.Close.
func (f *fakeBackend) holdStop(t *testing.T) func() {
	t.Helper()
	ch := make(chan struct{})
	f.mu.Lock()
	f.stopRelease = ch
	f.mu.Unlock()
	var once sync.Once
	release := func() { once.Do(func() { close(ch) }) }
	t.Cleanup(release)
	return release
}

// moveBack moves the run's workspace, artifacts directory and pads back
// to staging, as the warden's Stop does, refusing as rename(2) would
// refuse the warden.
func (f *fakeBackend) moveBack(runID string) error {
	if err := f.moveDirBack(filepath.Join(f.workspaceRoot, runID), filepath.Join(f.stagingRoot, runID)); err != nil {
		return err
	}
	name := runID + job.ArtifactsStagingSuffix
	if err := f.moveDirBack(filepath.Join(f.workspaceRoot, name), filepath.Join(f.stagingRoot, name)); err != nil {
		return err
	}
	pads, err := filepath.Glob(filepath.Join(f.workspaceRoot, runID+".pad-*"))
	if err != nil {
		return err
	}
	for _, pad := range pads {
		name := strings.TrimPrefix(filepath.Base(pad), runID+".pad-")
		if err := f.moveDirBack(pad, filepath.Join(f.stagingRoot, runID+".pads", name)); err != nil {
			return err
		}
	}
	return nil
}

func (f *fakeBackend) moveDirBack(from, to string) error {
	fi, err := os.Lstat(from)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	staging, err := os.Stat(f.stagingRoot)
	if err != nil {
		return err
	}
	if fi.Mode().Perm()&0o020 == 0 || fi.Sys().(*syscall.Stat_t).Gid != staging.Sys().(*syscall.Stat_t).Gid {
		return fmt.Errorf("warden: move workspace back: rename %s: permission denied", from)
	}
	return os.Rename(from, to)
}

func (f *fakeBackend) setStopErr(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stopErr = err
}

func (f *fakeBackend) eventLog() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.events...)
}

func (f *fakeBackend) Status(ctx context.Context, runID string) (warden.StatusResponse, error) {
	f.mu.Lock()
	onStatus, hang := f.onStatus, f.hangStatus
	f.mu.Unlock()
	if onStatus != nil {
		onStatus(runID)
	}
	if hang {
		<-ctx.Done()
		return warden.StatusResponse{}, ctx.Err()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.statusCalls == nil {
		f.statusCalls = map[string]int{}
	}
	f.statusCalls[runID]++
	if st, ok := f.status[runID]; ok {
		return st, nil
	}
	return warden.StatusResponse{State: warden.StateRunning}, nil
}

func (f *fakeBackend) setStatus(runID string, st warden.StatusResponse) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.status == nil {
		f.status = map[string]warden.StatusResponse{}
	}
	f.status[runID] = st
}

func (f *fakeBackend) statusCount(runID string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.statusCalls[runID]
}

func (f *fakeBackend) createCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.creates)
}

func (f *fakeBackend) stopped() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.stops...)
}

// testGit runs git with the developer's global and system config disabled.
func testGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

// logBuffer collects the runner's log lines so tests can check them and keep
// them out of the test output.
type logBuffer struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (l *logBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *logBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

type testRig struct {
	t       *testing.T
	cfg     Config
	backend *fakeBackend
	r       *Runner
	logs    *logBuffer
}

func newTestRig(t *testing.T) *testRig {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{
		Name:             "runner-1",
		StateDir:         filepath.Join(dir, "state"),
		RepoDir:          filepath.Join(dir, "repos"),
		StagingRoot:      filepath.Join(dir, "staging"),
		DefaultTimeLimit: 2 * time.Hour,
		// A floor of one byte, so a test never depends on how full the disk
		// holding its temporary directory is.
		DataFreeFloorBytes: 1,
	}
	if err := os.Mkdir(cfg.StagingRoot, 0o770); err != nil {
		t.Fatal(err)
	}
	fb := &fakeBackend{podIP: "10.78.0.10", stagingRoot: cfg.StagingRoot, logRoot: filepath.Join(dir, "logs")}
	r := New(cfg, fb)
	logs := &logBuffer{}
	r.log = slog.New(slog.NewTextHandler(logs, nil))
	r.localLog = r.log
	r.store.Log = r.log
	r.poll = 20 * time.Millisecond
	r.SetEgressReady(true)
	t.Cleanup(r.Close)
	return &testRig{t: t, cfg: cfg, backend: fb, r: r, logs: logs}
}

// workRepo makes a repo with one commit holding the given files. A file whose
// content starts with "->" becomes a symlink to the rest; a name ending in "*"
// becomes executable (the star is dropped).
func workRepo(t *testing.T, files map[string]string) (dir, sha string) {
	t.Helper()
	parent, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir = filepath.Join(parent, "work")
	testGit(t, parent, "init", "-q", dir)
	for name, content := range files {
		mode := os.FileMode(0o644)
		if strings.HasSuffix(name, "*") {
			name, mode = strings.TrimSuffix(name, "*"), 0o755
		}
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if target, ok := strings.CutPrefix(content, "->"); ok {
			if err := os.Symlink(target, path); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if err := os.WriteFile(path, []byte(content), mode); err != nil {
			t.Fatal(err)
		}
	}
	testGit(t, dir, "add", "-A")
	testGit(t, dir, "-c", "user.name=T", "-c", "user.email=t@example.com", "commit", "-q", "-m", "snap")
	return dir, testGit(t, dir, "rev-parse", "HEAD")
}

// seed puts a one-commit repo straight into the runner's RepoDir, as a
// git-receive-pack would, and returns its repo key and snapshot SHA.
func (g *testRig) seed(files map[string]string) (repo, snapshot string) {
	g.t.Helper()
	dir, sha := workRepo(g.t, files)
	if err := os.MkdirAll(g.cfg.RepoDir, 0o700); err != nil {
		g.t.Fatal(err)
	}
	testGit(g.t, dir, "clone", "-q", "--bare", dir, filepath.Join(g.cfg.RepoDir, sha+".git"))
	return sha, sha // one commit: the snapshot is its own root
}

func testJob() job.Job {
	return job.Job{
		Image:   "alpine",
		Command: []string{"true"},
		Limits:  job.Limits{MemoryBytes: 1 << 30, CPUMillis: 1000, Pids: 100},
	}
}

func (g *testRig) record(runID string) Record {
	g.t.Helper()
	rec, err := g.r.store.Get(runID)
	if err != nil {
		g.t.Fatal(err)
	}
	return rec
}

// waitFor polls the run's record until cond holds or 2 s pass.
func (g *testRig) waitFor(runID string, cond func(Record) bool) Record {
	g.t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		rec := g.record(runID)
		if cond(rec) {
			return rec
		}
		if time.Now().After(deadline) {
			g.t.Fatalf("run %s: condition not met within 2s; record %+v", runID, rec)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func finished(rec Record) bool { return rec.State == Exited || rec.State == Stopped }

func TestSubmitPersistsBeforeCreate(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
	var stateAtCreate State
	var workspaceAtCreate error
	g.backend.onCreate = func(r warden.CreateRequest) {
		rec, err := g.r.store.Get(r.RunID)
		if err != nil {
			t.Errorf("no record when Create was called: %v", err)
			return
		}
		stateAtCreate = rec.State
		_, workspaceAtCreate = os.Stat(filepath.Join(g.cfg.StagingRoot, r.RunID, "a.txt"))
	}
	id, err := g.r.Submit(context.Background(), SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap})
	if err != nil {
		t.Fatal(err)
	}
	if stateAtCreate != Starting {
		t.Errorf("state when Create was called = %q, want Starting", stateAtCreate)
	}
	if workspaceAtCreate != nil {
		t.Errorf("staged workspace missing when Create was called: %v", workspaceAtCreate)
	}
	if !runIDPattern.MatchString(id) {
		t.Errorf("run id %q", id)
	}
	rec := g.record(id)
	if rec.State != Running || rec.PodIP != "10.78.0.10" {
		t.Errorf("after Submit: state %q pod ip %q", rec.State, rec.PodIP)
	}
	if rec.Job.TimeLimit != 2*time.Hour {
		t.Errorf("time limit %v, want the 2h default", rec.Job.TimeLimit)
	}
	if rec.ContentHash != testJob().ContentHash(snap) || rec.Repo != repo || rec.Snapshot != snap {
		t.Errorf("record %+v", rec)
	}
	g.backend.mu.Lock()
	req := g.backend.creates[0]
	g.backend.mu.Unlock()
	if req.RunID != id || req.Job.TimeLimit != 2*time.Hour || req.Job.Image != "alpine" {
		t.Errorf("CreateRequest %+v", req)
	}
}

func TestIdempotencyKey(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
	req := SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap, IdempotencyKey: "k-1"}

	var wg sync.WaitGroup
	ids := make([]string, 2)
	errs := make([]error, 2)
	for i := range ids {
		wg.Go(func() { ids[i], errs[i] = g.r.Submit(context.Background(), req) })
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if ids[0] != ids[1] {
		t.Errorf("same key gave run ids %q and %q", ids[0], ids[1])
	}
	if n := g.backend.createCount(); n != 1 {
		t.Errorf("Create called %d times, want 1", n)
	}

	// Reusing the key for a different job is a mistake, not a duplicate.
	other := req
	other.Job.Command = []string{"false"}
	if _, err := g.r.Submit(context.Background(), other); err == nil || !strings.Contains(err.Error(), "idempotency key") {
		t.Errorf("different job under the same key: err %v", err)
	}
	// Without a key, every submit is a new run.
	req.IdempotencyKey = ""
	a, _ := g.r.Submit(context.Background(), req)
	b, _ := g.r.Submit(context.Background(), req)
	if a == b || a == ids[0] {
		t.Errorf("keyless submits share a run id: %q %q", a, b)
	}
}

func TestTimeLimit(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
	j := testJob()
	j.TimeLimit = 300 * time.Millisecond
	start := time.Now()
	id, err := g.r.Submit(context.Background(), SubmitRequest{Job: j, Repo: repo, Snapshot: snap})
	if err != nil {
		t.Fatal(err)
	}
	rec := g.waitFor(id, tornDown)
	if elapsed := time.Since(start); elapsed < 300*time.Millisecond {
		t.Errorf("stopped after %v, before the time limit", elapsed)
	}
	if rec.State != Exited || rec.Reason != "TimedOut" || rec.ExitCode != -1 {
		t.Errorf("record %+v, want Exited/TimedOut/-1", rec)
	}
	if got := g.backend.stopped(); len(got) == 0 || got[0] != id {
		t.Errorf("Stop calls %v", got)
	}
	if _, err := os.Stat(filepath.Join(g.cfg.StagingRoot, id)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("staging dir left behind: %v", err)
	}
}

func TestExitIsRecorded(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
	id, err := g.r.Submit(context.Background(), SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap})
	if err != nil {
		t.Fatal(err)
	}
	g.backend.setStatus(id, warden.StatusResponse{State: warden.StateExited, ExitCode: 3, Reason: "Error", LogPath: "/logs/main.log"})
	rec := g.waitFor(id, tornDown)
	if rec.State != Exited || rec.ExitCode != 3 || rec.Reason != "Error" || rec.LogPath != "/logs/main.log" || rec.Finished.IsZero() {
		t.Errorf("record %+v", rec)
	}
	if got := g.backend.stopped(); len(got) != 1 || got[0] != id {
		t.Errorf("Stop calls %v, want one for %s", got, id)
	}
	if _, err := os.Stat(filepath.Join(g.cfg.StagingRoot, id)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("staging dir left behind: %v", err)
	}
}

func TestReasonFromExitCode(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		st   warden.StatusResponse
		want string
	}{
		{warden.StatusResponse{ExitCode: 0, Reason: "Completed"}, "Completed"},
		{warden.StatusResponse{ExitCode: 137, Reason: "OOMKilled"}, "OOMKilled"},
		{warden.StatusResponse{ExitCode: 0, Reason: ""}, "Completed"},
		{warden.StatusResponse{ExitCode: 2, Reason: "SomethingElse"}, "Error"},
	} {
		if got := exitReason(tc.st); got != tc.want {
			t.Errorf("exitReason(%+v) = %q, want %q", tc.st, got, tc.want)
		}
	}
}

func TestLostRunIsStopped(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
	id, err := g.r.Submit(context.Background(), SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap})
	if err != nil {
		t.Fatal(err)
	}
	g.backend.setStatus(id, warden.StatusResponse{State: warden.StateUnknown})
	rec := g.waitFor(id, finished)
	if rec.State != Stopped || rec.Reason != "Error" {
		t.Errorf("record %+v, want Stopped/Error", rec)
	}
	if logs := g.logs.String(); !strings.Contains(logs, "sandbox is gone") {
		t.Errorf("a lost run is not logged: %q", logs)
	}
}

func TestCreateFailureIsStartFailed(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
	g.backend.createErr = errors.New("warden: move workspace into place: /var/lib/allmyram/secret-path")
	id, err := g.r.Submit(context.Background(), SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap})
	if err == nil {
		t.Fatal("Submit succeeded")
	}
	if !strings.HasPrefix(err.Error(), "failed to start: ") || strings.Contains(err.Error(), "/var/lib") {
		t.Errorf("error %q: want a short message without host detail", err)
	}
	if logs := g.logs.String(); !strings.Contains(logs, "create sandbox") || !strings.Contains(logs, "/var/lib/allmyram/secret-path") {
		t.Errorf("the full warden error is not in the runner's log: %q", logs)
	}
	rec := g.record(id)
	if rec.State != Stopped || rec.Reason != "StartFailed" {
		t.Errorf("record %+v, want Stopped/StartFailed", rec)
	}
	if !strings.Contains(rec.FailureDetail, "runner's log") || strings.Contains(rec.FailureDetail, "/var/lib") {
		t.Errorf("failure detail %q, want a pointer to the log and no host detail", rec.FailureDetail)
	}
	if got := g.backend.stopped(); len(got) != 1 || got[0] != id {
		t.Errorf("Stop calls %v: a failed Create is cleaned up", got)
	}
	if _, err := os.Stat(filepath.Join(g.cfg.StagingRoot, id)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("staging dir left behind: %v", err)
	}
}

func TestCancel(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
	id, err := g.r.Submit(context.Background(), SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap})
	if err != nil {
		t.Fatal(err)
	}
	if err := g.r.Cancel(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	rec := g.record(id)
	if rec.State != Stopped || rec.Reason != "Cancelled" {
		t.Errorf("record %+v, want Stopped/Cancelled", rec)
	}
	if got := g.backend.stopped(); len(got) == 0 || got[0] != id {
		t.Errorf("Stop calls %v", got)
	}
	// Cancelling a finished run changes nothing.
	if err := g.r.Cancel(context.Background(), id); err != nil {
		t.Errorf("second cancel: %v", err)
	}
	if rec2 := g.record(id); rec2.Reason != "Cancelled" {
		t.Errorf("record changed to %+v", rec2)
	}
	if err := g.r.Cancel(context.Background(), "r-0000000000000000"); err == nil {
		t.Error("cancelling an unknown run succeeded")
	}
	// The monitor sees the cancellation and cleans up the staging dir.
	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(g.cfg.StagingRoot, id)); errors.Is(err, fs.ErrNotExist) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("staging dir left behind after cancel")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestReconcileStopsOrphans(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	now := time.Now().UTC()
	recs := []Record{
		{RunID: "r-0000000000000001", State: Starting, Job: testJob(), Created: now},
		{RunID: "r-0000000000000002", State: Running, Job: testJob(), Created: now},
		{RunID: "r-0000000000000003", State: Exited, ExitCode: 0, Reason: "Completed", Job: testJob(), Created: now, Finished: now},
	}
	for _, rec := range recs {
		if err := g.r.store.Put(rec); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(filepath.Join(g.cfg.StagingRoot, rec.RunID), 0o770); err != nil {
			t.Fatal(err)
		}
	}
	if err := g.r.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	stops := map[string]bool{}
	for _, id := range g.backend.stopped() {
		stops[id] = true
	}
	for _, id := range []string{"r-0000000000000001", "r-0000000000000002"} {
		rec := g.record(id)
		if rec.State != Stopped || rec.Reason != "RunnerRestarted" || rec.Finished.IsZero() {
			t.Errorf("%s: %+v, want Stopped/RunnerRestarted", id, rec)
		}
		if !stops[id] {
			t.Errorf("%s was not stopped", id)
		}
	}
	if stops["r-0000000000000003"] {
		t.Error("an Exited run was stopped")
	}
	if got := g.record("r-0000000000000003"); got.State != Exited || got.Reason != "Completed" {
		t.Errorf("Exited record changed: %+v", got)
	}
	entries, err := os.ReadDir(g.cfg.StagingRoot)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Errorf("staging dirs left after reconcile: %v", entries)
	}
}

func TestLFSRefused(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	repo, snap := g.seed(map[string]string{
		".gitattributes": "*.bin filter=lfs diff=lfs merge=lfs -text\n",
		"big.bin":        "version https://git-lfs.github.com/spec/v1\n",
		"a.txt":          "a\n",
	})
	_, err := g.r.Submit(context.Background(), SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap})
	if err == nil || !strings.Contains(err.Error(), "big.bin") {
		t.Fatalf("err %v, want one naming big.bin", err)
	}
	if n := g.backend.createCount(); n != 0 {
		t.Errorf("Create called %d times", n)
	}
	if recs, _ := g.r.store.List(); len(recs) != 0 {
		t.Errorf("records created: %+v", recs)
	}
	if entries, _ := os.ReadDir(g.cfg.StagingRoot); len(entries) != 0 {
		t.Errorf("staging dirs created: %v", entries)
	}
}

func TestSubmitRejectsUnknownRepoAndSnapshot(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	repo, _ := g.seed(map[string]string{"a.txt": "a\n"})
	missing := strings.Repeat("ab", 20)
	for _, req := range []SubmitRequest{
		{Job: testJob(), Repo: missing, Snapshot: missing},
		{Job: testJob(), Repo: repo, Snapshot: missing},
		{Job: testJob(), Repo: "../x", Snapshot: repo},
		{Job: testJob(), Repo: repo, Snapshot: "--output=/tmp/x"},
		{Job: job.Job{}, Repo: repo, Snapshot: repo},
	} {
		if _, err := g.r.Submit(context.Background(), req); err == nil {
			t.Errorf("Submit(%+v) succeeded", req)
		}
	}
	if n := g.backend.createCount(); n != 0 {
		t.Errorf("Create called %d times", n)
	}
}

func TestSubmitRefusedUntilEgressReady(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
	g.r.SetEgressReady(false)
	_, err := g.r.Submit(context.Background(), SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap})
	if err == nil || err.Error() != "egress self-check has not passed" {
		t.Errorf("err %v", err)
	}
	if n := g.backend.createCount(); n != 0 {
		t.Errorf("Create called %d times", n)
	}
}

func TestRunIDFor(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
	id, err := g.r.Submit(context.Background(), SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap})
	if err != nil {
		t.Fatal(err)
	}
	pod := netip.MustParseAddr("10.78.0.10")
	if got := g.r.RunIDFor(pod); got != id {
		t.Errorf("RunIDFor(pod) = %q, want %q", got, id)
	}
	if got := g.r.RunIDFor(netip.MustParseAddr("10.78.0.11")); got != "" {
		t.Errorf("RunIDFor(other) = %q", got)
	}
	if err := g.r.Cancel(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for g.r.RunIDFor(pod) != "" {
		if time.Now().After(deadline) {
			t.Fatal("pod IP still mapped after the run ended")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// sshRig serves the runner's commands over real SSH on loopback.
type sshRig struct {
	*testRig
	addr      string
	client    *ssh.Client
	clientKey ssh.PublicKey // the key the client's certificate certifies
	keyPath   string
	certPath  string
	// dial connects as a new laptop: a client key of its own, certified
	// by the rig's day key.
	dial func() (*ssh.Client, ssh.PublicKey)
}

func newSSHRig(t *testing.T) *sshRig {
	t.Helper()
	g := newTestRig(t)
	agent := trusttest.StartAgent(t)
	owner, err := trust.ConnectOwner(agent.Socket, agent.AddEd25519Owner(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { owner.Close() })
	day, _, err := trust.NewDayKey(owner.Signer(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	hostSigner := newSigner(t)
	hostCert, err := day.SignHost(hostSigner.PublicKey(), "runner-1", trust.RoleRunner, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	srv, err := sshsrv.NewServer(sshsrv.Config{
		Role:        trust.RoleRunner,
		Name:        "runner-1",
		Owner:       owner.Pub,
		HostKey:     hostSigner,
		HostCert:    hostCert,
		Revocations: trust.NewRevocations(owner.Pub),
		Store:       trusttest.DiscardStore{},
		Commands:    g.r.Commands(),
	})
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	var served sync.WaitGroup
	t.Cleanup(func() {
		cancel()
		ln.Close()
		served.Wait()
	})
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			served.Go(func() { srv.ServeConn(ctx, c) })
		}
	}()

	// certify makes a client key and its certificate from the day key.
	certify := func() (ed25519.PrivateKey, ssh.Signer, *ssh.Certificate) {
		_, priv, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		clientKey, err := ssh.NewSignerFromKey(priv)
		if err != nil {
			t.Fatal(err)
		}
		approval, err := trust.SignApproval(owner.Signer(), clientKey.PublicKey())
		if err != nil {
			t.Fatal(err)
		}
		cert, err := day.SignClient(clientKey.PublicKey(), approval, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		return priv, clientKey, cert
	}
	connect := func(key ssh.Signer, cert *ssh.Certificate) *ssh.Client {
		certSigner, err := ssh.NewCertSigner(cert, key)
		if err != nil {
			t.Fatal(err)
		}
		client, err := ssh.Dial("tcp", ln.Addr().String(), &ssh.ClientConfig{
			User:            trust.ClientPrincipal,
			Auth:            []ssh.AuthMethod{ssh.PublicKeys(certSigner)},
			HostKeyCallback: ssh.InsecureIgnoreHostKey(),
			Timeout:         5 * time.Second,
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { client.Close() })
		return client
	}
	dial := func() (*ssh.Client, ssh.PublicKey) {
		_, key, cert := certify()
		return connect(key, cert), key.PublicKey()
	}

	// The first client's key and certificate are also on disk, for the git
	// bridge.
	priv, clientKey, cert := certify()
	dir := t.TempDir()
	block, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		t.Fatal(err)
	}
	keyPath, certPath := filepath.Join(dir, "client"), filepath.Join(dir, "client-cert.pub")
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(block), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(certPath, ssh.MarshalAuthorizedKey(cert), 0o644); err != nil {
		t.Fatal(err)
	}
	client := connect(clientKey, cert)
	return &sshRig{testRig: g, addr: ln.Addr().String(), client: client, clientKey: clientKey.PublicKey(), keyPath: keyPath, certPath: certPath, dial: dial}
}

func newSigner(t *testing.T) ssh.Signer {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	s, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// run executes command over SSH with stdin and returns stdout, stderr and the exit status.
func (s *sshRig) run(command, stdin string) (stdout, stderr string, status int) {
	s.t.Helper()
	return s.runOn(s.client, command, stdin)
}

// runOn is run over client, another laptop's connection.
func (s *sshRig) runOn(client *ssh.Client, command, stdin string) (stdout, stderr string, status int) {
	s.t.Helper()
	sess, err := client.NewSession()
	if err != nil {
		s.t.Fatal(err)
	}
	defer sess.Close()
	var out, errb strings.Builder
	sess.Stdin = strings.NewReader(stdin)
	sess.Stdout, sess.Stderr = &out, &errb
	err = sess.Run(command)
	var ee *ssh.ExitError
	switch {
	case err == nil:
	case errors.As(err, &ee):
		status = ee.ExitStatus()
	default:
		s.t.Fatalf("run %q: %v", command, err)
	}
	return out.String(), errb.String(), status
}

// push sends sha from dir to the runner with git send-pack over the SSH bridge,
// addressing the repo as "allmyram:<key>".
func (s *sshRig) push(dir, key, sha string) (string, error) {
	// git runs the bridge from dir, so a relative os.Args[0] (as when the
	// test binary is run as ./runner.test) would not be found.
	self, err := os.Executable()
	if err != nil {
		s.t.Fatal(err)
	}
	cmd := exec.Command("git", "send-pack", "allmyram:"+key, sha+":refs/allmyram/snapshots/"+sha)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null",
		"GIT_SSH_COMMAND="+self, "GIT_SSH_VARIANT=simple",
		bridgeAddrEnv+"="+s.addr, bridgeKeyEnv+"="+s.keyPath, bridgeCertEnv+"="+s.certPath,
	)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// Runs started together from one working tree push the same snapshot commit
// to the same ref. Every push must succeed and leave the ref at the snapshot.
func TestConcurrentPushesOfOneSnapshot(t *testing.T) {
	t.Parallel()
	s := newSSHRig(t)
	dir, sha := workRepo(t, map[string]string{"README.md": "hello\n"})
	const pushes = 8
	for round := 0; round < 5; round++ {
		// A fresh repo each round, so every push of the round creates the ref.
		if round > 0 {
			dir, sha = workRepo(t, map[string]string{"README.md": fmt.Sprintf("round %d\n", round)})
		}
		key := sha // a one-commit repo is its own root
		start := make(chan struct{})
		outs := make([]string, pushes)
		errs := make([]error, pushes)
		var wg sync.WaitGroup
		for i := 0; i < pushes; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				outs[i], errs[i] = s.push(dir, key, sha)
			}()
		}
		close(start)
		wg.Wait()
		for i := range errs {
			if errs[i] != nil {
				t.Errorf("round %d push %d: %v\n%s", round, i, errs[i], outs[i])
			}
		}
		bare := filepath.Join(s.cfg.RepoDir, key+".git")
		if got := testGit(t, bare, "rev-parse", "refs/allmyram/snapshots/"+sha); got != sha {
			t.Errorf("round %d: pushed ref = %q, want %q", round, got, sha)
		}
	}
}

func TestWorkspaceIsSnapshot(t *testing.T) {
	t.Parallel()
	s := newSSHRig(t)
	dir, sha := workRepo(t, map[string]string{
		"README.md":      "hello\n",
		"src/main.go":    "package main\n",
		"bin/run.sh*":    "#!/bin/sh\necho hi\n",
		"link-to-readme": "->README.md",
		"escape":         "->../../../etc/passwd", // a symlink's target is resolved in the sandbox, never on the host
	})
	key := sha // a one-commit repo is its own root
	if out, err := s.push(dir, key, sha); err != nil {
		t.Fatalf("push: %v\n%s", err, out)
	}
	bare := filepath.Join(s.cfg.RepoDir, key+".git")
	if got := testGit(t, bare, "rev-parse", "refs/allmyram/snapshots/"+sha); got != sha {
		t.Fatalf("pushed ref = %q", got)
	}

	runID := job.NewRunID()
	ws, err := s.r.prepareWorkspace(context.Background(), bare, sha, "main", runID)
	if err != nil {
		t.Fatal(err)
	}
	if ws != filepath.Join(s.cfg.StagingRoot, runID) {
		t.Errorf("workspace %q, want under the staging root", ws)
	}
	info, err := os.Stat(ws)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode()&os.ModeSetgid == 0 || info.Mode().Perm() != 0o770 {
		t.Errorf("workspace mode %v, want setgid 0770", info.Mode())
	}

	// Every ls-tree entry is in the workspace with its content and mode, and
	// nothing else is but the repository (.git) the runner adds.
	listing := testGit(t, bare, "ls-tree", "-r", sha)
	want := 0
	for line := range strings.SplitSeq(listing, "\n") {
		meta, path, _ := strings.Cut(line, "\t")
		f := strings.Fields(meta) // mode, type, object
		blob := testGit(t, bare, "cat-file", "blob", f[2])
		p := filepath.Join(ws, path)
		want++
		switch f[0] {
		case "120000":
			target, err := os.Readlink(p)
			if err != nil || target != blob {
				t.Errorf("%s: link %q (%v), want %q", path, target, err, blob)
			}
		case "100644", "100755":
			got, err := os.ReadFile(p)
			if err != nil || strings.TrimSpace(string(got)) != blob {
				t.Errorf("%s: content %q (%v), want %q", path, got, err, blob)
			}
			st, _ := os.Lstat(p)
			if exec := st.Mode()&0o100 != 0; exec != (f[0] == "100755") {
				t.Errorf("%s: mode %v for git mode %s", path, st.Mode(), f[0])
			}
		default:
			t.Errorf("%s: unexpected git mode %s", path, f[0])
		}
	}
	got := 0
	filepath.WalkDir(ws, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && p == filepath.Join(ws, ".git") {
			return filepath.SkipDir
		}
		if !d.IsDir() {
			got++
		}
		return nil
	})
	if got != want {
		t.Errorf("workspace has %d files, ls-tree lists %d", got, want)
	}
}

func TestPushToSHA256Repo(t *testing.T) {
	t.Parallel()
	s := newSSHRig(t)
	parent := t.TempDir()
	dir := filepath.Join(parent, "work")
	testGit(t, parent, "init", "-q", "--object-format=sha256", dir)
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	testGit(t, dir, "add", "-A")
	testGit(t, dir, "-c", "user.name=T", "-c", "user.email=t@example.com", "commit", "-q", "-m", "snap")
	sha := testGit(t, dir, "rev-parse", "HEAD")
	if len(sha) != 64 {
		t.Fatalf("sha %q is not SHA-256", sha)
	}
	if out, err := s.push(dir, sha, sha); err != nil {
		t.Fatalf("push: %v\n%s", err, out)
	}
	id, err := s.r.Submit(context.Background(), SubmitRequest{Job: testJob(), Repo: sha, Snapshot: sha})
	if err != nil {
		t.Fatal(err)
	}
	if rec := s.record(id); rec.State != Running {
		t.Errorf("record %+v", rec)
	}
}

func TestRejectsBadRepoKey(t *testing.T) {
	t.Parallel()
	s := newSSHRig(t)
	for _, repo := range []string{"../../etc", "'../../etc'", strings.Repeat("A", 40), strings.Repeat("a", 41), "/" + strings.Repeat("a", 40)} {
		_, stderr, status := s.run("git-receive-pack "+repo, "")
		if status != 1 || !strings.Contains(stderr, "repo key") {
			t.Errorf("git-receive-pack %s: status %d stderr %q", repo, status, stderr)
		}
	}
	if _, err := os.Stat(s.cfg.RepoDir); !errors.Is(err, fs.ErrNotExist) {
		entries, _ := os.ReadDir(s.cfg.RepoDir)
		if len(entries) != 0 {
			t.Errorf("repo dir has %v after refused pushes", entries)
		}
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(s.cfg.RepoDir), "etc")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("something was created outside the repo dir: %v", err)
	}
}

func TestSubmitAndStatusCommands(t *testing.T) {
	t.Parallel()
	s := newSSHRig(t)
	repo, snap := s.seed(map[string]string{"a.txt": "a\n"})
	body, err := json.Marshal(SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap, IdempotencyKey: "k"})
	if err != nil {
		t.Fatal(err)
	}
	out, stderr, status := s.run("submit", string(body))
	if status != 0 {
		t.Fatalf("submit: status %d stderr %q", status, stderr)
	}
	var resp struct {
		RunID string `json:"run_id"`
	}
	if err := json.Unmarshal([]byte(out), &resp); err != nil || !runIDPattern.MatchString(resp.RunID) {
		t.Fatalf("submit output %q: %v", out, err)
	}

	out, _, status = s.run("status "+resp.RunID, "")
	var st map[string]any
	if err := json.Unmarshal([]byte(out), &st); err != nil || status != 0 {
		t.Fatalf("status output %q (%d): %v", out, status, err)
	}
	if st["run_id"] != resp.RunID || st["state"] != "Running" {
		t.Errorf("status %v", st)
	}

	if _, stderr, status := s.run("cancel "+resp.RunID, ""); status != 0 {
		t.Fatalf("cancel: %d %q", status, stderr)
	}
	out, _, _ = s.run("status "+resp.RunID, "")
	if err := json.Unmarshal([]byte(out), &st); err != nil || st["state"] != "Stopped" || st["reason"] != "Cancelled" {
		t.Errorf("status after cancel %q", out)
	}

	// A run that failed to start says why in its status.
	s.backend.createErr = errors.New("warden: boom")
	s.backend.createDetail = "could not pull image \"x\": not found"
	failBody, _ := json.Marshal(SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap, IdempotencyKey: "k2"})
	if _, _, status := s.run("submit", string(failBody)); status == 0 {
		t.Fatal("submit with a failing Create succeeded")
	}
	recs, _ := s.r.store.List()
	var failedID string
	for _, rec := range recs {
		if rec.IdempotencyKey == "k2" {
			failedID = rec.RunID
		}
	}
	out, _, _ = s.run("status "+failedID, "")
	if err := json.Unmarshal([]byte(out), &st); err != nil || st["reason"] != "StartFailed" || !strings.Contains(fmt.Sprint(st["detail"]), "could not pull image") {
		t.Errorf("status of a failed start %q", out)
	}
	out, _, _ = s.run("attach "+failedID, "")
	if !strings.Contains(out, `"detail":"could not pull image`) {
		t.Errorf("attach of a failed start %q, want its detail in the final line", out)
	}
	s.backend.createErr = nil

	// The egress gate refuses submit with a message, not a hang.
	s.r.SetEgressReady(false)
	_, stderr, status = s.run("submit", string(body))
	if status != 1 || !strings.Contains(stderr, "egress self-check has not passed") {
		t.Errorf("submit with egress closed: %d %q", status, stderr)
	}
	// A request with a field this runner does not know names the runner's version.
	_, stderr, status = s.run("submit", `{"pads":1}`)
	if status != 1 || !strings.Contains(stderr, "can't read the request") || !strings.Contains(stderr, `json: unknown field "pads"`) {
		t.Errorf("submit with an unknown field: status %d stderr %q", status, stderr)
	}
	// Malformed input is refused.
	s.r.SetEgressReady(true)
	if _, _, status := s.run("submit", "{not json"); status != 1 {
		t.Errorf("malformed submit: status %d", status)
	}
}

func TestStatusNeedsAKnownRun(t *testing.T) {
	t.Parallel()
	s := newSSHRig(t)
	if _, stderr, status := s.run("status", ""); status != 1 {
		t.Errorf("status without a run: status %d stderr %q", status, stderr)
	}
	if _, stderr, status := s.run("status r-0000000000000001", ""); status != 1 || !strings.Contains(stderr, "no run") {
		t.Errorf("unknown run: %d %q", status, stderr)
	}
}

// status, cancel and attach refuse what is not a run ID, attach a wrong
// argument count and negative offsets, each saying which. The offsets are
// checked against a run that has ended, so an attach that let one through
// would print the run's ending and exit 0 instead of hanging.
func TestRunIDArgumentsAreChecked(t *testing.T) {
	t.Parallel()
	s := newSSHRig(t)
	repo, snap := s.seed(map[string]string{"a.txt": "a\n"})
	id, err := s.r.Submit(context.Background(), SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.r.Cancel(context.Background(), id); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	for _, tc := range []struct{ command, want string }{
		{"status nope", `"nope" is not a run ID`},
		{"cancel nope", `"nope" is not a run ID`},
		{"attach nope", `"nope" is not a run ID`},
		{"attach " + id + " 0", "usage: attach RUN"},
		{"attach " + id + " -1 0", `stdout offset "-1" must be a non-negative integer`},
		{"attach " + id + " 0 -1", `stderr offset "-1" must be a non-negative integer`},
	} {
		if out, stderr, status := s.run(tc.command, ""); status != 1 || !strings.Contains(stderr, tc.want) {
			t.Errorf("%s: status %d stdout %q stderr %q, want 1 saying %q", tc.command, status, out, stderr, tc.want)
		}
	}
}

// criLine formats one CRI log line.
func criLine(stream, tag, content string) string {
	return fmt.Sprintf("2026-11-22T10:00:00.000000000Z %s %s %s\n", stream, tag, content)
}

func TestAttach(t *testing.T) {
	t.Parallel()
	s := newSSHRig(t)
	repo, snap := s.seed(map[string]string{"a.txt": "a\n"})
	id, err := s.r.Submit(context.Background(), SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap})
	if err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(t.TempDir(), "main.log")
	content := criLine("stdout", "F", "hello") + criLine("stderr", "F", "oops") + criLine("stdout", "P", "par") + criLine("stdout", "F", "tial")
	if err := os.WriteFile(logPath, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	s.backend.setStatus(id, warden.StatusResponse{State: warden.StateRunning, LogPath: logPath})

	// Attach while running, then let the run exit with a line cut mid-write.
	sess, err := s.client.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()
	stdout, err := sess.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := sess.Start("attach " + id); err != nil {
		t.Fatal(err)
	}
	lines := bufio.NewScanner(stdout)
	var frames []crilog.Frame
	for len(frames) < 4 && lines.Scan() {
		var f crilog.Frame
		if err := json.Unmarshal(lines.Bytes(), &f); err != nil {
			t.Fatalf("frame %q: %v", lines.Text(), err)
		}
		frames = append(frames, f)
	}
	if len(frames) != 4 {
		t.Fatalf("got %d frames before the run ended, want 4: %+v", len(frames), frames)
	}
	f, err := os.OpenFile(logPath, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	io.WriteString(f, criLine("stdout", "F", "late")+"2026-11-22T10:00:00.000000000Z stdout F cut")
	f.Close()
	s.backend.setStatus(id, warden.StatusResponse{State: warden.StateExited, ExitCode: 1, Reason: "Error", LogPath: logPath})

	var rest []string
	for lines.Scan() {
		rest = append(rest, lines.Text())
	}
	if err := sess.Wait(); err != nil {
		t.Fatalf("attach: %v", err)
	}
	want := []crilog.Frame{
		{Stream: "stdout", Offset: 0, Data: []byte("hello\n")},
		{Stream: "stderr", Offset: 0, Data: []byte("oops\n")},
		{Stream: "stdout", Offset: 6, Data: []byte("par")},
		{Stream: "stdout", Offset: 9, Data: []byte("tial\n")},
	}
	for i := range want {
		if frames[i].Stream != want[i].Stream || frames[i].Offset != want[i].Offset || string(frames[i].Data) != string(want[i].Data) {
			t.Errorf("frame %d = %+v (%q), want %+v (%q)", i, frames[i], frames[i].Data, want[i], want[i].Data)
		}
	}
	if len(rest) != 2 {
		t.Fatalf("after the run ended got %q, want the late frame and the final line", rest)
	}
	var late crilog.Frame
	if err := json.Unmarshal([]byte(rest[0]), &late); err != nil || string(late.Data) != "late\n" || late.Offset != 14 {
		t.Errorf("late frame %q", rest[0])
	}
	if rest[1] != `{"state":"Exited","exit_code":1,"reason":"Error","output_truncated":true}` {
		t.Errorf("final line %s", rest[1])
	}

	// Resuming from offsets skips what was already seen.
	out, stderr, status := s.run("attach "+id+" 14 5", "")
	if status != 0 {
		t.Fatalf("attach with offsets: %d %q", status, stderr)
	}
	outLines := strings.Split(strings.TrimSpace(out), "\n")
	if len(outLines) != 2 || !strings.Contains(outLines[0], `"offset":14`) || !strings.Contains(outLines[1], `"output_truncated":true`) {
		t.Errorf("resumed attach %q", out)
	}
}

func TestAttachToRunThatNeverStarted(t *testing.T) {
	t.Parallel()
	s := newSSHRig(t)
	repo, snap := s.seed(map[string]string{"a.txt": "a\n"})
	s.backend.createErr = errors.New("boom")
	id, err := s.r.Submit(context.Background(), SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap})
	if err == nil {
		t.Fatal("Submit succeeded though Create failed")
	}
	out, stderr, status := s.run("attach "+id, "")
	if status != 0 {
		t.Fatalf("attach: %d %q", status, stderr)
	}
	var got finalLine
	var truncated struct {
		OutputTruncated *bool `json:"output_truncated"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("attach output %q: %v", out, err)
	}
	if err := json.Unmarshal([]byte(out), &truncated); err != nil || truncated.OutputTruncated == nil || *truncated.OutputTruncated {
		t.Errorf("attach output %q: want output_truncated present and false", out)
	}
	// The detail says why without naming the warden's own error, which is
	// in the runner's log.
	if got.State != Stopped || got.ExitCode != -1 || got.Reason != "StartFailed" ||
		got.Detail == "" || strings.Contains(got.Detail, "boom") {
		t.Errorf("attach's final line %+v, want a Stopped StartFailed run, exit -1, with a detail", got)
	}
}

func TestLoadConfig(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	write := func(body string) string {
		p := filepath.Join(dir, "runner.json")
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	trustPath := writeTrustFile(t, dir, validTrustFile(t))
	full := `{"name":"smaug","state_dir":"/s","repo_dir":"/r","staging_root":"/st","workspace_root":"/ws","warden_socket":"/h.sock",
		"trust_file":"` + trustPath + `","host_key":"/hk"`
	cfg, err := LoadConfig(write(full + `}`))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.DefaultTimeLimit != 2*time.Hour || cfg.ProxyListen != "10.78.0.1:3128" ||
		cfg.MaxPushBytes != 2<<30 || cfg.MaxWorkspaceBytes != 8<<30 || cfg.MaxWorkspaceEntries != 500000 {
		t.Errorf("defaults: %+v", cfg)
	}
	if cfg.OwnerReserve != 4<<30 || cfg.ZFSCacheShare != 0.5 || cfg.HeartbeatInterval != 30*time.Second ||
		cfg.TelemetrySpillCap != 64<<20 || cfg.JobsCgroup != "" || cfg.WardenCgroup != "" {
		t.Errorf("telemetry defaults: %+v", cfg)
	}
	if cfg.Name != "smaug" || cfg.StagingRoot != "/st" || cfg.WorkspaceRoot != "/ws" || cfg.HostKey != "/hk" || len(cfg.Allowed) != 1 {
		t.Errorf("config %+v", cfg)
	}
	cfg, err = LoadConfig(write(full + `,"default_time_limit":"30m","proxy_listen":"10.78.0.1:9999",
		"max_push_bytes":100,"max_workspace_bytes":200,"max_workspace_entries":300,"ntp_server":"off"}`))
	if err != nil || cfg.DefaultTimeLimit != 30*time.Minute || cfg.ProxyListen != "10.78.0.1:9999" ||
		cfg.MaxPushBytes != 100 || cfg.MaxWorkspaceBytes != 200 || cfg.MaxWorkspaceEntries != 300 || cfg.NTPServer != "off" {
		t.Errorf("overrides: %+v %v", cfg, err)
	}
	cfg, err = LoadConfig(write(full + `,"owner_reserve":0,"zfs_cache_share":0,"jobs_cgroup":"/sys/fs/cgroup/allmyram.slice",
		"warden_cgroup":"/sys/fs/cgroup/system.slice/allmyram-warden.service","heartbeat_interval":"10s","telemetry_spill_cap":2097152}`))
	if err != nil || cfg.OwnerReserve != 0 || cfg.ZFSCacheShare != 0 || cfg.JobsCgroup != "/sys/fs/cgroup/allmyram.slice" ||
		cfg.WardenCgroup != "/sys/fs/cgroup/system.slice/allmyram-warden.service" ||
		cfg.HeartbeatInterval != 10*time.Second || cfg.TelemetrySpillCap != 2<<20 {
		t.Errorf("telemetry overrides: %+v %v", cfg, err)
	}
	for name, body := range map[string]string{
		"unknown field":           full + `,"log_root":"/l"}`,
		"missing workspace root":  strings.Replace(full, `"workspace_root":"/ws",`, "", 1) + `}`,
		"bad duration":            full + `,"default_time_limit":"soon"}`,
		"negative":                full + `,"default_time_limit":"-1h"}`,
		"missing trust file":      strings.Replace(full, `"trust_file":"`+trustPath+`",`, "", 1) + `}`,
		"trust file not found":    strings.Replace(full, trustPath, trustPath+".gone", 1) + `}`,
		"bad proxy addr":          full + `,"proxy_listen":"nowhere"}`,
		"negative limit":          full + `,"max_workspace_entries":-1}`,
		"missing name":            strings.Replace(full, `"name":"smaug",`, "", 1) + `}`,
		"negative owner reserve":  full + `,"owner_reserve":-1}`,
		"zfs share above 1":       full + `,"zfs_cache_share":1.5}`,
		"negative zfs share":      full + `,"zfs_cache_share":-0.1}`,
		"bad heartbeat interval":  full + `,"heartbeat_interval":"often"}`,
		"zero heartbeat interval": full + `,"heartbeat_interval":"0s"}`,
		"negative spill cap":      full + `,"telemetry_spill_cap":-1}`,
		"spill cap under 2 MiB":   full + `,"telemetry_spill_cap":2097151}`,
	} {
		if _, err := LoadConfig(write(body)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	_, err = LoadConfig(write(full + `,"telemetry_spill_cap":1000}`))
	if err == nil || !strings.Contains(err.Error(), "telemetry_spill_cap must be at least 2097152") {
		t.Errorf("a 1000-byte spill cap: %v, want an error giving the least it may be", err)
	}
}

func TestConfigPads(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	trustPath := writeTrustFile(t, dir, validTrustFile(t))
	full := `{"name":"smaug","state_dir":"/s","repo_dir":"/r","staging_root":"/st","workspace_root":"/ws","warden_socket":"/h.sock",
		"trust_file":"` + trustPath + `","host_key":"/hk"`
	load := func(body string) (Config, error) {
		p := filepath.Join(dir, "runner.json")
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return LoadConfig(p)
	}
	cfg, err := load(full + `}`)
	if err != nil || cfg.PadsRoot != "" || cfg.PadsFreeFloorBytes != 0 {
		t.Errorf("without pads: %+v %v", cfg, err)
	}
	cfg, err = load(full + `,"pads_root":"/var/lib/allmyram/runner/pads","pads_free_floor_bytes":1000}`)
	if err != nil || cfg.PadsRoot != "/var/lib/allmyram/runner/pads" || cfg.PadsFreeFloorBytes != 1000 {
		t.Errorf("with pads: %+v %v", cfg, err)
	}
	if _, err := load(full + `,"pads_root":"/p","pads_free_floor_bytes":-1}`); err == nil {
		t.Error("a negative pads_free_floor_bytes was accepted")
	}
}

// A run that failed to start keeps the reason the client was given, so a
// client that resubmits with the same idempotency key, or attaches later,
// learns it too.
func TestStartFailureDetailIsRecorded(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		setup func(g *testRig, j *job.Job)
		want  string
	}{
		"warden refusal": {func(g *testRig, j *job.Job) {
			g.backend.createErr = errors.New(`warden: image "ghcr.io/o/x:1": registry "ghcr.io" is not in this warden's registries list`)
			g.backend.createDetail = `image "ghcr.io/o/x:1": registry "ghcr.io" is not in this warden's registries list`
		}, `registry "ghcr.io" is not in`},
		"oversize snapshot": {func(g *testRig, j *job.Job) { g.r.cfg.MaxWorkspaceBytes = 1 }, "snapshot is larger than 1 bytes"},
		"missing workdir":   {func(g *testRig, j *job.Job) { j.WorkingDir = "no/such/dir" }, `working directory "no/such/dir" is not a directory in the snapshot`},
		"workdir is a file": {func(g *testRig, j *job.Job) { j.WorkingDir = "a.txt" }, `working directory "a.txt" is not a directory in the snapshot`},
	} {
		t.Run(name, func(t *testing.T) {
			g := newTestRig(t)
			repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
			j := testJob()
			tc.setup(g, &j)
			req := SubmitRequest{Job: j, Repo: repo, Snapshot: snap, IdempotencyKey: "k"}
			id, err := g.r.Submit(context.Background(), req)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Submit err %v, want %q", err, tc.want)
			}
			rec := g.record(id)
			if rec.Reason != "StartFailed" || !strings.Contains(rec.FailureDetail, tc.want) {
				t.Errorf("record %+v, want StartFailed with detail %q", rec, tc.want)
			}
			if again, err := g.r.Submit(context.Background(), req); again != id || err != nil {
				t.Errorf("resubmit = %q, %v; want the same run", again, err)
			}
		})
	}
}

func TestMissingWorkdirNeverReachesTheWarden(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	repo, snap := g.seed(map[string]string{"src/a.txt": "a\n"})
	j := testJob()
	j.WorkingDir = "src"
	if _, err := g.r.Submit(context.Background(), SubmitRequest{Job: j, Repo: repo, Snapshot: snap}); err != nil {
		t.Fatalf("a workdir that is in the snapshot was refused: %v", err)
	}
	j.WorkingDir = "nope"
	if _, err := g.r.Submit(context.Background(), SubmitRequest{Job: j, Repo: repo, Snapshot: snap}); err == nil {
		t.Fatal("a missing workdir was accepted")
	}
	if n := g.backend.createCount(); n != 1 {
		t.Errorf("Create called %d times, want once (for the good workdir)", n)
	}
}

// limaConfig is a minimal lima runner config, without its closing brace,
// naming a valid trust file it writes in a temporary directory.
func limaConfig(t *testing.T) string {
	t.Helper()
	trustPath := writeTrustFile(t, t.TempDir(), validTrustFile(t))
	return `{"name":"mac","backend":"lima","state_dir":"/Users/me/allmyram","repo_dir":"/r",
	"limactl":"/opt/homebrew/bin/limactl","trust_file":"` + trustPath + `","host_key":"/hk"`
}

func writeConfig(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "runner.json")
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLoadConfigLima(t *testing.T) {
	t.Parallel()
	limaConfigBase := limaConfig(t)
	cfg, err := LoadConfig(writeConfig(t, limaConfigBase+`}`))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Owner == nil || len(cfg.Allowed) != 1 {
		t.Fatalf("the trust file's owner or allowed clients were not read: %+v", cfg)
	}
	want := Config{
		Name: "mac", Backend: BackendLima, StateDir: "/Users/me/allmyram", RepoDir: "/r",
		StagingRoot:  "/Users/me/allmyram/vm-share/staging",
		WardenSocket: "/Users/me/allmyram/lima/warden.sock",
		PodMapDir:    "/Users/me/allmyram/vm-share/pods",
		Limactl:      "/opt/homebrew/bin/limactl",
		VMCPUs:       4, VMMemory: "8GiB", VMIdleStop: 5 * time.Minute,
		DefaultTimeLimit: 2 * time.Hour,
		TrustFile:        cfg.TrustFile,
		Owner:            cfg.Owner,
		Allowed:          cfg.Allowed, HostKey: "/hk",
		ArtifactsRoot: "/Users/me/allmyram/artifacts",
		MaxPushBytes:  2 << 30, MaxWorkspaceBytes: 8 << 30, MaxWorkspaceEntries: 500000,
		OwnerReserve: 4 << 30, ZFSCacheShare: 0.5, HeartbeatInterval: 30 * time.Second, TelemetrySpillCap: 64 << 20,
	}
	if fmt.Sprintf("%+v", cfg) != fmt.Sprintf("%+v", want) {
		t.Errorf("config\n got %+v\nwant %+v", cfg, want)
	}
	if cfg.LimaHome() != "/Users/me/allmyram/lima" || cfg.ShareDir() != "/Users/me/allmyram/vm-share" ||
		cfg.VMBinDir() != "/Users/me/allmyram/vm-bin" {
		t.Errorf("lima home %q, share %q, vm bin %q", cfg.LimaHome(), cfg.ShareDir(), cfg.VMBinDir())
	}

	cfg, err = LoadConfig(writeConfig(t, limaConfigBase+`,"vm_cpus":2,"vm_memory":"4GiB","vm_idle_stop":"90s"}`))
	if err != nil || cfg.VMCPUs != 2 || cfg.VMMemory != "4GiB" || cfg.VMIdleStop != 90*time.Second {
		t.Errorf("overrides: %+v %v", cfg, err)
	}

	for name, tc := range map[string]struct{ body, want string }{
		"proxy_listen":       {limaConfigBase + `,"proxy_listen":"10.78.0.1:3128"}`, "proxy_listen"},
		"staging_root":       {limaConfigBase + `,"staging_root":"/st"}`, "staging_root"},
		"workspace_root":     {limaConfigBase + `,"workspace_root":"/ws"}`, "workspace_root"},
		"warden_socket":      {limaConfigBase + `,"warden_socket":"/h.sock"}`, "warden_socket"},
		"relative limactl":   {strings.Replace(limaConfigBase, `"/opt/homebrew/bin/limactl"`, `"limactl"`, 1) + `}`, "limactl"},
		"missing limactl":    {strings.Replace(limaConfigBase, `"limactl":"/opt/homebrew/bin/limactl",`, "", 1) + `}`, "limactl"},
		"vm_bin_dir":         {limaConfigBase + `,"vm_bin_dir":"/b"}`, "the runner binary carries the VM's contents"},
		"jobs_cgroup":        {limaConfigBase + `,"jobs_cgroup":"/sys/fs/cgroup/x"}`, "jobs_cgroup"},
		"warden_cgroup":      {limaConfigBase + `,"warden_cgroup":"/sys/fs/cgroup/y"}`, "warden_cgroup"},
		"pads_root":          {limaConfigBase + `,"pads_root":"/p"}`, "no scratch pads"},
		"pads_free_floor":    {limaConfigBase + `,"pads_free_floor_bytes":1}`, "no scratch pads"},
		"relative state_dir": {strings.Replace(limaConfigBase, `"/Users/me/allmyram"`, `"allmyram"`, 1) + `}`, "state_dir"},
		"negative vm_cpus":   {limaConfigBase + `,"vm_cpus":-1}`, "vm_cpus"},
		"bad vm_idle_stop":   {limaConfigBase + `,"vm_idle_stop":"soon"}`, "vm_idle_stop"},
		"zero vm_idle_stop":  {limaConfigBase + `,"vm_idle_stop":"0s"}`, "vm_idle_stop"},
		"unknown backend":    {strings.Replace(limaConfigBase, `"lima"`, `"docker"`, 1) + `}`, "backend"},
	} {
		_, err := LoadConfig(writeConfig(t, tc.body))
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err %v, want one naming %s", name, err, tc.want)
		}
	}
}

// The warden backend, the default, reads Plan 1's configs as before
// (TestLoadConfig), maps no pods to files, and refuses the lima backend's
// fields.
func TestLoadConfigWardenUnchanged(t *testing.T) {
	t.Parallel()
	trustPath := writeTrustFile(t, t.TempDir(), validTrustFile(t))
	full := `{"name":"smaug","state_dir":"/s","repo_dir":"/r","staging_root":"/st","workspace_root":"/ws","warden_socket":"/h.sock",
		"trust_file":"` + trustPath + `","host_key":"/hk"`
	for _, body := range []string{full + `}`, full + `,"backend":"warden"}`} {
		cfg, err := LoadConfig(writeConfig(t, body))
		if err != nil {
			t.Fatal(err)
		}
		if cfg.Backend != BackendWarden || cfg.PodMapDir != "" || cfg.StagingRoot != "/st" || cfg.WorkspaceRoot != "/ws" ||
			cfg.WardenSocket != "/h.sock" || cfg.ProxyListen != "10.78.0.1:3128" {
			t.Errorf("config %+v", cfg)
		}
	}
	for _, field := range []string{`"limactl":"/l"`, `"vm_cpus":2`, `"vm_memory":"4GiB"`, `"vm_idle_stop":"1m"`} {
		_, err := LoadConfig(writeConfig(t, full+","+field+`}`))
		if err == nil || !strings.Contains(err.Error(), "lima") {
			t.Errorf("%s: err %v, want a refusal naming the lima backend", field, err)
		}
	}
	if _, err := LoadConfig(writeConfig(t, full+`,"vm_bin_dir":"/b"}`)); err == nil || !strings.Contains(err.Error(), "the runner binary carries the VM's contents") {
		t.Errorf("vm_bin_dir: err %v, want a refusal saying the binary carries the VM's contents", err)
	}
}

// WriteConfig writes the JSON LoadConfig reads: only the fields set, nothing
// LoadConfig derives, and a loaded config written again loads the same.
func TestWriteConfig(t *testing.T) {
	t.Parallel()
	limaIn, err := LoadConfig(writeConfig(t, limaConfig(t)+`}`))
	if err != nil {
		t.Fatal(err)
	}
	trustPath := writeTrustFile(t, t.TempDir(), validTrustFile(t))
	wardenIn, err := LoadConfig(writeConfig(t, `{"name":"smaug","state_dir":"/s","repo_dir":"/r","staging_root":"/st",
		"workspace_root":"/ws","warden_socket":"/h.sock","proxy_listen":"10.78.0.1:9999",
		"trust_file":"`+trustPath+`","host_key":"/hk","ntp_server":"off"}`))
	if err != nil {
		t.Fatal(err)
	}
	for name, in := range map[string]Config{"lima": limaIn, "warden": wardenIn} {
		p := filepath.Join(t.TempDir(), "runner.json")
		if err := WriteConfig(p, in); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		fi, err := os.Stat(p)
		if err != nil || fi.Mode().Perm() != 0o600 {
			t.Errorf("%s: mode %v (%v), want 0600", name, fi.Mode(), err)
		}
		out, err := LoadConfig(p)
		if err != nil {
			t.Fatalf("%s: the written config does not load: %v", name, err)
		}
		if fmt.Sprintf("%+v", out) != fmt.Sprintf("%+v", in) {
			t.Errorf("%s: round trip\n got %+v\nwant %+v", name, out, in)
		}
	}

	// Only what is set is written: no empty strings, zeros or nulls standing
	// in for defaults.
	p := filepath.Join(t.TempDir(), "runner.json")
	min := Config{
		Name: "mac", Backend: BackendLima, StateDir: "/Users/me/allmyram", RepoDir: "/r",
		Limactl:   "/opt/homebrew/bin/limactl",
		TrustFile: "/Users/me/allmyram/trust.json", HostKey: "/hk",
		// From the trust file: never written.
		Allowed: []string{"nodekey:abc"},
	}
	if err := WriteConfig(p, min); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(b, &fields); err != nil {
		t.Fatalf("%s: %v", b, err)
	}
	var keys []string
	for k := range fields {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	want := []string{"backend", "host_key", "limactl", "name", "repo_dir", "state_dir", "trust_file"}
	if !slices.Equal(keys, want) {
		t.Errorf("written keys %v, want %v", keys, want)
	}
}

// waitForFile waits until whether path exists is want.
func waitForFile(t *testing.T, path string, want bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		_, err := os.Stat(path)
		if (err == nil) == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s exists: %v, want %v", path, err == nil, want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestPodMapFiles(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	g.r.cfg.PodMapDir = filepath.Join(t.TempDir(), "pods")
	if err := os.Mkdir(g.r.cfg.PodMapDir, 0o755); err != nil {
		t.Fatal(err)
	}
	repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
	id, err := g.r.Submit(context.Background(), SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap})
	if err != nil {
		t.Fatal(err)
	}
	podFile := filepath.Join(g.r.cfg.PodMapDir, "10.78.0.10")
	waitForFile(t, podFile, true)
	b, err := os.ReadFile(podFile)
	if err != nil || string(b) != id {
		t.Errorf("pod file holds %q (%v), want %q", b, err, id)
	}
	if entries, _ := os.ReadDir(g.r.cfg.PodMapDir); len(entries) != 1 {
		t.Errorf("pod map dir holds %d entries, want only the pod's file", len(entries))
	}
	if err := g.r.Cancel(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	waitForFile(t, podFile, false)
}

// A pod file left from before a restart names a run whose pod is gone; a new
// pod given the same address would be logged under the old run.
func TestReconcileClearsPodMap(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	g.r.cfg.PodMapDir = filepath.Join(t.TempDir(), "pods")
	if err := os.Mkdir(g.r.cfg.PodMapDir, 0o755); err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(g.r.cfg.PodMapDir, "10.78.0.10")
	if err := os.WriteFile(stale, []byte("r-0123456789abcdef"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := g.r.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(stale); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("stale pod file still there: %v", err)
	}
}

func TestStatusShowsPadResults(t *testing.T) {
	t.Parallel()
	s := newSSHRig(t)
	root := s.usePads()
	s.writeInPad("target", "f", "hello")
	id := s.padRunWithLog(targetPad)
	s.waitFor(id, tornDown)
	out, _, status := s.run("status "+id, "")
	if status != 0 {
		t.Fatalf("status: %d %q", status, out)
	}
	var st statusLine
	if err := json.Unmarshal([]byte(out), &st); err != nil {
		t.Fatal(err)
	}
	want := []PadResult{{Name: "target", Scope: job.PadRepo, Published: true, Bytes: 5, Copied: !canReflink(root)}}
	if !slices.Equal(st.Pads, want) {
		t.Errorf("status pads %+v, want %+v", st.Pads, want)
	}
}

func TestSetPollIntervalAndLoggerEdgeCases(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	r := New(Config{
		Name:        "runner-1",
		StateDir:    filepath.Join(dir, "state"),
		RepoDir:     filepath.Join(dir, "repos"),
		StagingRoot: filepath.Join(dir, "staging"),
	}, &fakeBackend{})
	t.Cleanup(r.Close)

	r.SetPollInterval(0)
	if r.poll != time.Second {
		t.Fatalf("SetPollInterval(0) changed poll to %v, want 1s", r.poll)
	}
	r.SetPollInterval(-time.Second)
	if r.poll != time.Second {
		t.Fatalf("SetPollInterval(-1s) changed poll to %v, want 1s", r.poll)
	}
	r.SetPollInterval(20 * time.Millisecond)
	if r.poll != 20*time.Millisecond {
		t.Fatalf("SetPollInterval(20ms) set poll to %v, want 20ms", r.poll)
	}

	r.SetLogger(nil)
	if r.log == nil || r.localLog == nil {
		t.Fatalf("SetLogger(nil) cleared loggers: log=%v localLog=%v", r.log, r.localLog)
	}
	custom := slog.New(slog.NewTextHandler(io.Discard, nil))
	r.SetLogger(custom)
	if r.log != custom || r.localLog != custom || r.store.Log != custom {
		t.Fatalf("SetLogger did not update all three loggers")
	}
}

func TestServeValidate(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		serve Serve
		want  string // in the refusal; "" when accepted
	}{
		"one port":           {Serve{Ports: []int{8000}, Idle: 30 * time.Minute}, ""},
		"every bound":        {Serve{Ports: []int{1, 2, 3, 4, 5, 6, 7, 65535}, Idle: time.Minute}, ""},
		"no ports":           {Serve{Ports: []int{}, Idle: 30 * time.Minute}, "at least one port"},
		"port zero":          {Serve{Ports: []int{0}, Idle: 30 * time.Minute}, "port 0"},
		"port over 65535":    {Serve{Ports: []int{65536}, Idle: 30 * time.Minute}, "port 65536"},
		"repeated port":      {Serve{Ports: []int{80, 80}, Idle: 30 * time.Minute}, "port 80 is given twice"},
		"nine ports":         {Serve{Ports: []int{1, 2, 3, 4, 5, 6, 7, 8, 9}, Idle: 30 * time.Minute}, "at most 8"},
		"idle under minimum": {Serve{Ports: []int{8000}, Idle: 59 * time.Second}, "at least 1m"},
	} {
		err := tc.serve.Validate()
		if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%s: Validate = %v, want %q", name, err, tc.want)
		}
	}
}

// The wire names are what makes a runner too old to know them refuse the
// submit, so they are pinned here.
func TestSubmitServeWireForm(t *testing.T) {
	t.Parallel()
	const wire = `{"ports":[8000,5432],"idle":"30m0s"}`
	want := Serve{Ports: []int{8000, 5432}, Idle: 30 * time.Minute}
	dec := json.NewDecoder(strings.NewReader(`{"serve":` + wire + `}`))
	dec.DisallowUnknownFields()
	var req SubmitRequest
	if err := dec.Decode(&req); err != nil {
		t.Fatal(err)
	}
	if req.Serve == nil || !slices.Equal(req.Serve.Ports, want.Ports) || req.Serve.Idle != want.Idle {
		t.Errorf("decoded %+v, want %+v", req.Serve, want)
	}
	if b, err := json.Marshal(want); err != nil || string(b) != wire {
		t.Errorf("encoded %s, %v; want %s", b, err, wire)
	}
	if err := json.Unmarshal([]byte(`{"serve":{"ports":[8000],"idle":"soon"}}`), &req); err == nil || !strings.Contains(err.Error(), "serve: idle") {
		t.Errorf("a malformed idle: %v, want an error naming it", err)
	}
	if b, err := json.Marshal(SubmitRequest{Job: testJob()}); err != nil || strings.Contains(string(b), "serve") {
		t.Errorf("a submit that serves nothing encodes as %s, %v", b, err)
	}
}

func TestSubmitServeRecorded(t *testing.T) {
	t.Parallel()
	s := newSSHRig(t)
	repo, snap := s.seed(map[string]string{"a.txt": "a\n"})
	submit := func(serve *Serve) string {
		t.Helper()
		body, err := json.Marshal(SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap, Serve: serve})
		if err != nil {
			t.Fatal(err)
		}
		out, stderr, status := s.run("submit", string(body))
		var resp struct {
			RunID string `json:"run_id"`
		}
		if err := json.Unmarshal([]byte(out), &resp); err != nil || status != 0 {
			t.Fatalf("submit: %d %q %q: %v", status, out, stderr, err)
		}
		return resp.RunID
	}

	id := submit(&Serve{Ports: []int{8000, 5432}, Idle: 45 * time.Minute})
	rec := s.record(id)
	if rec.Serve == nil || !slices.Equal(rec.Serve.Ports, []int{8000, 5432}) || rec.Serve.Idle != 45*time.Minute {
		t.Errorf("recorded serve %+v", rec.Serve)
	}
	if out, _, _ := s.run("status "+id, ""); !strings.Contains(out, `"serve":{"ports":[8000,5432],"idle":"45m0s"}`) {
		t.Errorf("status %q, want the ports and idle length", out)
	}
	if n := s.backend.dialCheckCount(); n != 1 {
		t.Errorf("DialCheck called %d times for a serving run, want 1", n)
	}

	// A run that serves nothing is as it was: no check, the job's own hash.
	id = submit(nil)
	if rec := s.record(id); rec.Serve != nil || rec.ContentHash != testJob().ContentHash(snap) {
		t.Errorf("a run without serve: serve %+v, hash %s", rec.Serve, rec.ContentHash)
	}
	if out, _, _ := s.run("status "+id, ""); strings.Contains(out, "serve") || strings.Contains(out, "idle") {
		t.Errorf("status of a run without serve %q", out)
	}
	if n := s.backend.dialCheckCount(); n != 1 {
		t.Errorf("a run without serve called DialCheck")
	}
}

func TestSubmitInvalidServeRefused(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
	id, err := g.r.Submit(t.Context(), SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap, Serve: &Serve{Ports: []int{0}, Idle: time.Hour}})
	if id != "" || err == nil || !strings.Contains(err.Error(), "port 0") {
		t.Errorf("Submit = %q, %v; want a refusal naming the port", id, err)
	}
}

func TestSubmitServeRefusedForNativeTarget(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	req := SubmitRequest{
		Job:   job.Job{Target: job.TargetMacOS, Command: []string{"pwd"}},
		Serve: &Serve{Ports: []int{8000}, Idle: 30 * time.Minute},
	}
	const want = "--serve is for Linux container jobs, not --target macos"
	if id, err := g.r.Submit(t.Context(), req); id != "" || err == nil || err.Error() != want {
		t.Errorf("Submit = %q, %v; want %q", id, err, want)
	}
}

func TestSubmitSameKeyDifferentServe(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
	submit := func(serve *Serve) (string, error) {
		return g.r.Submit(t.Context(), SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap, IdempotencyKey: "k", Serve: serve})
	}
	id, err := submit(&Serve{Ports: []int{8000}, Idle: 30 * time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	// A repeat is the same run, even if the warden could not dial now.
	g.backend.mu.Lock()
	g.backend.dialCheckErr = errors.New("warden: down")
	g.backend.mu.Unlock()
	if again, err := submit(&Serve{Ports: []int{8000}, Idle: 30 * time.Minute}); again != id || err != nil {
		t.Errorf("the same submit again = %q, %v; want run %s", again, err, id)
	}
	for name, serve := range map[string]*Serve{
		"other ports": {Ports: []int{9000}, Idle: 30 * time.Minute},
		"other idle":  {Ports: []int{8000}, Idle: time.Hour},
		"no serve":    nil,
	} {
		if _, err := submit(serve); err == nil || !strings.Contains(err.Error(), "idempotency key") ||
			!strings.Contains(err.Error(), "ports or idle length") || !strings.Contains(err.Error(), id) {
			t.Errorf("%s under the same key: err %v, want a refusal naming run %s", name, err, id)
		}
	}
}
