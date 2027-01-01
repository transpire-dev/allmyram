// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package client

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"allmyram.org/internal/artifacts"
	"allmyram.org/internal/crilog"
	"allmyram.org/internal/laptopdir"
	"allmyram.org/internal/ledger"
	"allmyram.org/internal/runner"
	"allmyram.org/internal/skew"
	"allmyram.org/internal/sshsrv"
	"allmyram.org/internal/transport"
	"allmyram.org/internal/trust"
	"allmyram.org/internal/trust/trusttest"
	"allmyram.org/internal/warden"
	"allmyram.org/job"
)

// runnerLogs collects the in-process runners' log lines, keeping them out of
// the test output; a failing test prints them.
var runnerLogs = &lockedBuffer{}

// tcpDial stands in for tailcat: every test runner listens on loopback TCP,
// and its "address" in client.json is host:port.
func tcpDial(ctx context.Context, addr, _ string, _ io.Writer) (net.Conn, error) {
	var d net.Dialer
	return d.DialContext(ctx, "tcp", addr)
}

func TestMain(m *testing.M) {
	dialRunner = tcpDial
	// git runs the test binary as its ssh: "<self> git-ssh HOST CMD".
	if len(os.Args) > 1 && os.Args[1] == "git-ssh" {
		os.Exit(GitSSH(os.Args[2:], os.Stdin, os.Stdout, os.Stderr, nil))
	}
	// Isolate git subprocesses once per test process so tests using newRig can
	// call t.Parallel() without per-test t.Setenv.
	_ = os.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	_ = os.Setenv("GIT_CONFIG_SYSTEM", "/dev/null")
	slog.SetDefault(slog.New(slog.NewTextHandler(runnerLogs, nil)))
	os.Exit(m.Run())
}

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// fakeBackend stands in for the warden. Every run reports the same status,
// which the test sets; nothing is created for real.
type fakeBackend struct {
	mu        sync.Mutex
	status    warden.StatusResponse
	creates   []string
	createErr error
	// dial, if set, answers Dial.
	dial func(ctx context.Context, runID string, pod netip.AddrPort) (runner.PodConn, error)
	// createDetail is the client-safe reason the warden gives with createErr.
	createDetail string
	stopErr      error
	// onStop, if set, runs at the start of each Stop, as a job that writes
	// while it is being stopped.
	onStop func()
	// artifacts, if set, is what every run's job writes to its artifacts
	// directory: Artifacts archives it to the run's client key, as the warden
	// does, into stagingRoot. artifactsNotKept, if set, is the warden keeping
	// none. artifactsSkipped is how many entries the archive leaves out.
	// onArtifacts, if set, runs first, as an archive that takes time.
	artifacts        map[string]string
	artifactsNotKept string
	artifactsSkipped int
	onArtifacts      func(ctx context.Context) error
	stagingRoot      string
}

func (f *fakeBackend) Create(ctx context.Context, r warden.CreateRequest) (warden.CreateResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.creates = append(f.creates, r.RunID)
	if f.createErr != nil {
		return warden.CreateResponse{Error: f.createErr.Error(), Detail: f.createDetail}, f.createErr
	}
	return warden.CreateResponse{PodIP: "10.78.0.10"}, nil
}

func (f *fakeBackend) Stop(ctx context.Context, runID string) (warden.StopResponse, error) {
	f.mu.Lock()
	onStop := f.onStop
	f.mu.Unlock()
	if onStop != nil {
		onStop()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return warden.StopResponse{}, f.stopErr
}

func (f *fakeBackend) Status(ctx context.Context, runID string) (warden.StatusResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.status, nil
}

// Start and Healthcheck are never called: no test job here has services.
func (f *fakeBackend) Start(ctx context.Context, r warden.StartRequest) error {
	return errors.New("fake warden: no Start")
}

func (f *fakeBackend) Healthcheck(ctx context.Context, r warden.HealthcheckRequest) (warden.HealthcheckResponse, error) {
	return warden.HealthcheckResponse{}, errors.New("fake warden: no Healthcheck")
}

func (f *fakeBackend) Probe(ctx context.Context, r warden.ProbeRequest) (warden.ProbeResponse, error) {
	return warden.ProbeResponse{}, errors.New("fake warden: no Probe")
}

func (f *fakeBackend) Dial(ctx context.Context, runID string, pod netip.AddrPort) (runner.PodConn, error) {
	if dial := f.dialFunc(); dial != nil {
		return dial(ctx, runID, pod)
	}
	return nil, errors.New("fake backend: no pod to dial")
}

func (f *fakeBackend) dialFunc() func(context.Context, string, netip.AddrPort) (runner.PodConn, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.dial
}

func (f *fakeBackend) setDial(dial func(context.Context, string, netip.AddrPort) (runner.PodConn, error)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.dial = dial
}

func (f *fakeBackend) Artifacts(ctx context.Context, r warden.ArtifactsRequest) (warden.ArtifactsResponse, error) {
	f.mu.Lock()
	files, notKept, skipped, hook, root := maps.Clone(f.artifacts), f.artifactsNotKept, f.artifactsSkipped, f.onArtifacts, f.stagingRoot
	f.mu.Unlock()
	if r.Discard {
		return warden.ArtifactsResponse{}, nil
	}
	if hook != nil {
		if err := hook(ctx); err != nil {
			return warden.ArtifactsResponse{}, err
		}
	}
	switch {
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
	for range skipped {
		w.Skip()
	}
	sum, err := w.Close()
	if err != nil {
		return warden.ArtifactsResponse{}, err
	}
	return warden.ArtifactsResponse{Files: sum.Files, PlaintextBytes: sum.PlaintextBytes, Skipped: sum.Skipped}, out.Close()
}

// setArtifacts makes files what every run's job writes to its artifacts
// directory.
func (f *fakeBackend) setArtifacts(files map[string]string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.artifacts = files
}

func (f *fakeBackend) setStatus(st warden.StatusResponse) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.status = st
}

func (f *fakeBackend) runIDs() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.creates...)
}

const runnerName = "smaug"

// rig is an in-process runner served over SSH on loopback, and a client
// config that names it.
type rig struct {
	t         *testing.T
	runnerCfg runner.Config
	backend   *fakeBackend
	// owner (owner.pub on the laptop) certified day, which signed the
	// laptop's client certificate and the runner's host certificate.
	owner    ssh.Signer
	day      trust.DayKey
	srvOwner ssh.PublicKey // the owner the runner checks against
	hostKey  ssh.Signer    // pinned in client.json
	hostCert *ssh.Certificate
	// srvRevocations is the set the runner starts with; store sees what it
	// saves.
	srvRevocations []trust.Revocation
	store          *recordingStore
	// srvSinkRecord is the sink record the runner starts with; with
	// srvNoSinkRecord set it does not take sink records at all.
	srvSinkRecord   *trust.SinkRecord
	srvNoSinkRecord bool
	srvNow          func() time.Time   // the runner's clock; nil is time.Now
	srvOffset       func() skew.Offset // what the runner knows of its clock; nil is unknown
	clientKey       ssh.PublicKey      // the laptop's client key
	// plainHostKey, if set, makes start serve SSH presenting this plain
	// key instead of a runner.
	plainHostKey ssh.Signer
	ln           net.Listener
	configPath   string
	logPath      string // the job's CRI log
	logs         *lockedBuffer

	mu  sync.Mutex
	r   *runner.Runner
	srv interface {
		ServeConn(context.Context, net.Conn)
	}
	// wrapCommands, if set before start, may replace the runner's handlers.
	wrapCommands func(map[string]sshsrv.Handler)
	srvContext   context.Context
	srvCancel    context.CancelFunc
	served       sync.WaitGroup

	dials      atomic.Int32
	failDials  atomic.Int32 // fail this many dials before letting them through
	tailcatLog io.Writer    // the log writer the last dial was given, under connMu
	connMu     sync.Mutex
	conns      []*testConn
}

func newRig(t *testing.T) *rig {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	g := &rig{
		t: t,
		runnerCfg: runner.Config{
			Name:             runnerName,
			StateDir:         filepath.Join(dir, "state"),
			RepoDir:          filepath.Join(dir, "repos"),
			StagingRoot:      filepath.Join(dir, "staging"),
			PadsRoot:         filepath.Join(dir, "pads"), // beside staging: the same filesystem
			ArtifactsRoot:    filepath.Join(dir, "artifacts"),
			DefaultTimeLimit: 2 * time.Hour,
		},
		backend: &fakeBackend{stagingRoot: filepath.Join(dir, "staging")},
		logPath: filepath.Join(dir, "main.log"),
		logs:    &lockedBuffer{},
		store:   &recordingStore{},
	}
	if err := os.Mkdir(g.runnerCfg.StagingRoot, 0o770); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(g.runnerCfg.PadsRoot, 0o770); err != nil {
		t.Fatal(err)
	}
	g.owner, g.day = newOwnerAndDayKey(t)
	g.srvOwner = g.owner.PublicKey()
	g.hostKey, g.hostCert = newHostCert(t, g.day, runnerName)

	g.ln, err = net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	g.start(g.newRunner(g.backend))
	go func() {
		for {
			c, err := g.ln.Accept()
			if err != nil {
				return
			}
			g.mu.Lock()
			srv, ctx := g.srv, g.srvContext
			g.served.Add(1)
			g.mu.Unlock()
			go func() {
				defer g.served.Done()
				srv.ServeConn(ctx, c)
			}()
		}
	}()
	t.Cleanup(func() {
		g.ln.Close()
		g.mu.Lock()
		g.srvCancel()
		r := g.r
		g.mu.Unlock()
		g.served.Wait()
		r.Close()
		if t.Failed() {
			t.Logf("runner logs:\n%s", g.logs.String())
		}
	})

	g.configPath = g.writeClientConfig(dir, nil)
	return g
}

// dial is the rig's Options.Dial: loopback TCP, counted, and failing the
// first failDials attempts.
func (g *rig) dial(ctx context.Context, addr, keyFile string, tailcatLog io.Writer) (net.Conn, error) {
	g.connMu.Lock()
	g.tailcatLog = tailcatLog
	g.connMu.Unlock()
	g.dials.Add(1)
	if g.failDials.Load() > 0 {
		g.failDials.Add(-1)
		return nil, fmt.Errorf("test: dial refused")
	}
	c, err := tcpDial(ctx, addr, keyFile, tailcatLog)
	if err != nil {
		return nil, err
	}
	tc := newTestConn(c)
	g.connMu.Lock()
	g.conns = append(g.conns, tc)
	g.connMu.Unlock()
	return tc, nil
}

// newRunner builds a Runner configured for this rig's fast poll interval and
// isolated log buffer, before Reconcile or Serve runs.
func (g *rig) newRunner(b runner.Backend) *runner.Runner {
	r := runner.New(g.runnerCfg, b)
	r.SetPollInterval(20 * time.Millisecond)
	r.SetLogger(slog.New(slog.NewTextHandler(g.logs, nil)))
	return r
}

// start serves r's commands; connections made from now on reach it.
func (g *rig) start(r *runner.Runner) {
	r.SetEgressReady(true)
	ctx, cancel := context.WithCancel(context.Background())
	commands := r.Commands()
	if g.wrapCommands != nil {
		g.wrapCommands(commands)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.plainHostKey != nil {
		g.r, g.srv, g.srvContext, g.srvCancel = r, plainHostKeyServer{g.plainHostKey}, ctx, cancel
		return
	}
	revs := trust.NewRevocations(g.srvOwner)
	if _, err := revs.Merge(g.srvRevocations); err != nil {
		g.t.Fatal(err)
	}
	cfg := sshsrv.Config{
		Role:        trust.RoleRunner,
		Name:        runnerName,
		Owner:       g.srvOwner,
		HostKey:     g.hostKey,
		HostCert:    g.hostCert,
		Revocations: revs,
		Store:       g.store,
		Commands:    commands,
		Now:         g.srvNow,
		ClockOffset: g.srvOffset,
		OnRevoked:   r.DropArtifactsOf,
	}
	if !g.srvNoSinkRecord {
		cfg.SinkRecord = g.srvSinkRecord
		cfg.OnSinkRecord = func(trust.SinkRecord) {}
	}
	srv, err := sshsrv.NewServer(cfg)
	if err != nil {
		g.t.Fatal(err)
	}
	g.r, g.srv, g.srvContext, g.srvCancel = r, srv, ctx, cancel
}

// recordingStore is an sshsrv.Store that keeps what the runner saved in
// memory, for tests to look at.
type recordingStore struct {
	mu          sync.Mutex
	revocations *trust.Revocations // a copy of the last set saved
	hostCerts   []*ssh.Certificate
	sinkRecords []trust.SinkRecord
}

func (s *recordingStore) SaveRevocations(r *trust.Revocations) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	cp, err := trust.ParseRevocations(r.Owner(), r.Marshal())
	if err != nil {
		return err
	}
	s.revocations = cp
	return nil
}

func (s *recordingStore) SaveHostCert(c *ssh.Certificate) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hostCerts = append(s.hostCerts, c)
	return nil
}

func (s *recordingStore) SaveSinkRecord(r trust.SinkRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sinkRecords = append(s.sinkRecords, r)
	return nil
}

func (s *recordingStore) savedSinkRecords() []trust.SinkRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]trust.SinkRecord(nil), s.sinkRecords...)
}

func (s *recordingStore) savedHostCerts() []*ssh.Certificate {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]*ssh.Certificate(nil), s.hostCerts...)
}

// savedRevocations is the set the runner last saved, or nil.
func (s *recordingStore) savedRevocations() *trust.Revocations {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.revocations
}

// restartSSH serves the same runner again after change has altered the rig's
// SSH settings (host certificate, owner, revocations).
func (g *rig) restartSSH(change func()) {
	g.mu.Lock()
	change()
	r := g.r
	g.mu.Unlock()
	g.start(r)
}

// plainHostKeyServer completes SSH handshakes presenting a plain host key,
// which the client must refuse before authenticating.
type plainHostKeyServer struct{ key ssh.Signer }

func (p plainHostKeyServer) ServeConn(ctx context.Context, c net.Conn) {
	defer c.Close()
	stop := context.AfterFunc(ctx, func() { c.Close() })
	defer stop()
	cfg := &ssh.ServerConfig{NoClientAuth: true}
	cfg.AddHostKey(p.key)
	if sc, _, _, err := ssh.NewServerConn(c, cfg); err == nil {
		sc.Close()
	}
}

// newOwnerAndDayKey makes an owner key in an in-process agent and a day key
// it certified.
func newOwnerAndDayKey(t *testing.T) (ssh.Signer, trust.DayKey) {
	t.Helper()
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
	return owner.Signer(), day
}

// replyLostSession hides a command's output from the client.
type replyLostSession struct{ sshsrv.Session }

func (replyLostSession) Stdout() io.Writer { return io.Discard }

// restart simulates the runner process restarting: open connections drop, the
// old runner stops, and a new one over the same state reconciles and serves.
func (g *rig) restart() {
	g.mu.Lock()
	g.srvCancel()
	old := g.r
	g.mu.Unlock()
	old.Close()
	r := g.newRunner(g.backend)
	if err := r.Reconcile(context.Background()); err != nil {
		g.t.Errorf("reconcile: %v", err)
	}
	g.start(r)
}

// restartWithHostKey serves the same runner presenting host as its host key.
func (g *rig) restartWithHostKey(host ssh.Signer) {
	g.mu.Lock()
	g.plainHostKey = host
	r := g.r
	g.mu.Unlock()
	g.start(r)
}

// stop takes the runner off the network for good.
func (g *rig) stop() {
	g.ln.Close()
	g.mu.Lock()
	g.srvCancel()
	g.mu.Unlock()
}

// drop closes every client connection made so far, as a network change would.
func (g *rig) drop() {
	g.connMu.Lock()
	defer g.connMu.Unlock()
	for _, c := range g.conns {
		c.Close()
	}
}

// freeze makes every client connection made so far go silent without closing,
// as a laptop going to sleep does: reads block and writes vanish.
func (g *rig) freeze() {
	g.connMu.Lock()
	defer g.connMu.Unlock()
	for _, c := range g.conns {
		c.freeze()
	}
}

// newHostCert makes a host key and a certificate for it from day.
func newHostCert(t *testing.T, day trust.DayKey, principal string) (ssh.Signer, *ssh.Certificate) {
	t.Helper()
	return newHostCertFor(t, day, newSigner(t), principal)
}

// newHostCertFor certifies hostKey under principal with day, now.
func newHostCertFor(t *testing.T, day trust.DayKey, hostKey ssh.Signer, principal string) (ssh.Signer, *ssh.Certificate) {
	t.Helper()
	cert, err := day.SignHost(hostKey.PublicKey(), principal, trust.RoleRunner, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return hostKey, cert
}

// writeClientConfig writes a client key, its approval and certificate from
// the rig's owner and day key, owner.pub, and a client.json naming the rig's
// runner (and extraRunners, whose host_key defaults to the rig's), and
// returns the config's path.
// cfg is " --config PATH" for the rig's client config, which is not the
// default config, as the hints name it.
func (g *rig) cfg() string { return " --config " + laptopdir.ShellWord(g.configPath) }

func (g *rig) writeClientConfig(dir string, extraRunners map[string]map[string]string) string {
	g.t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		g.t.Fatal(err)
	}
	return g.writeClientConfigWithKey(dir, extraRunners, priv)
}

func (g *rig) writeClientConfigWithKey(dir string, extraRunners map[string]map[string]string, priv crypto.PrivateKey) string {
	g.t.Helper()
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		g.t.Fatal(err)
	}
	approval, err := trust.SignApproval(g.owner, signer.PublicKey())
	if err != nil {
		g.t.Fatal(err)
	}
	cert, err := g.day.SignClient(signer.PublicKey(), approval, time.Now())
	if err != nil {
		g.t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		g.t.Fatal(err)
	}
	cfgDir := filepath.Join(dir, "client")
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		g.t.Fatal(err)
	}
	write := func(name string, data []byte, mode os.FileMode) {
		if err := os.WriteFile(filepath.Join(cfgDir, name), data, mode); err != nil {
			g.t.Fatal(err)
		}
	}
	write("client", pem.EncodeToMemory(block), 0o600)
	write("client-cert.pub", ssh.MarshalAuthorizedKey(cert), 0o644)
	write("owner.pub", ssh.MarshalAuthorizedKey(g.owner.PublicKey()), 0o644)
	g.clientKey = signer.PublicKey()
	// A real client tailcat identity (created 0600), though tests dial TCP.
	if _, err := transport.ClientPublicKey(filepath.Join(cfgDir, "tailcat.json")); err != nil {
		g.t.Fatal(err)
	}
	hostKey := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(g.hostKey.PublicKey())))
	runners := map[string]map[string]string{runnerName: {"address": g.ln.Addr().String(), "host_key": hostKey}}
	for k, v := range extraRunners {
		if _, ok := v["host_key"]; !ok {
			v["host_key"] = hostKey
		}
		runners[k] = v
	}
	cfg, err := json.Marshal(map[string]any{"runners": runners})
	if err != nil {
		g.t.Fatal(err)
	}
	write("client.json", cfg, 0o600)
	return filepath.Join(cfgDir, "client.json")
}

func (g *rig) client(name string) *Client {
	g.t.Helper()
	return g.clientWith(name, Options{})
}

// clientWith loads a client with opts, dialling through the rig unless
// opts.Dial is set.
func (g *rig) clientWith(name string, opts Options) *Client {
	g.t.Helper()
	if opts.Dial == nil {
		opts.Dial = g.dial
	}
	c, err := Load(g.configPath, name, opts)
	if err != nil {
		g.t.Fatal(err)
	}
	c.retryMin, c.retryMax = 10*time.Millisecond, 50*time.Millisecond
	return c
}

// writeLog sets the job's CRI log to lines.
func (g *rig) writeLog(lines ...string) {
	g.t.Helper()
	if err := os.WriteFile(g.logPath, []byte(strings.Join(lines, "")), 0o644); err != nil {
		g.t.Fatal(err)
	}
}

func (g *rig) appendLog(lines ...string) {
	g.t.Helper()
	f, err := os.OpenFile(g.logPath, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		g.t.Fatal(err)
	}
	defer f.Close()
	if _, err := io.WriteString(f, strings.Join(lines, "")); err != nil {
		g.t.Fatal(err)
	}
}

func (g *rig) running() {
	g.backend.setStatus(warden.StatusResponse{State: warden.StateRunning, LogPath: g.logPath})
}

func (g *rig) exited(code int) {
	reason := "Completed"
	if code != 0 {
		reason = "Error"
	}
	g.backend.setStatus(warden.StatusResponse{State: warden.StateExited, ExitCode: code, Reason: reason, LogPath: g.logPath})
}

// waitDials waits until the client has dialled n times.
func (g *rig) waitDials(n int32) {
	g.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for g.dials.Load() < n {
		if time.Now().After(deadline) {
			g.t.Fatalf("client dialled %d times, want %d", g.dials.Load(), n)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// testConn is a client connection the test can freeze.
type testConn struct {
	net.Conn
	once   sync.Once
	closed chan struct{}
	frozen atomic.Bool
}

func newTestConn(c net.Conn) *testConn { return &testConn{Conn: c, closed: make(chan struct{})} }

func (c *testConn) freeze() { c.frozen.Store(true) }

func (c *testConn) Read(p []byte) (int, error) {
	if c.frozen.Load() {
		<-c.closed
		return 0, net.ErrClosed
	}
	n, err := c.Conn.Read(p)
	if c.frozen.Load() {
		// Data that arrived just as the connection froze never reaches anyone.
		<-c.closed
		return 0, net.ErrClosed
	}
	return n, err
}

func (c *testConn) Write(p []byte) (int, error) {
	if c.frozen.Load() {
		return len(p), nil
	}
	return c.Conn.Write(p)
}

func (c *testConn) Close() error {
	c.once.Do(func() { close(c.closed) })
	return c.Conn.Close()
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

// testGit runs git in dir with the developer's config disabled.
func testGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

// workRepo makes a client repo with one commit holding files.
func workRepo(t *testing.T, files map[string]string) string {
	t.Helper()
	parent, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(parent, "work")
	testGit(t, parent, "init", "-q", dir)
	for name, content := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	testGit(t, dir, "add", "-A")
	testGit(t, dir, "-c", "user.name=T", "-c", "user.email=t@example.com", "commit", "-q", "-m", "first")
	return dir
}

func criLine(stream, tag, content string) string {
	return fmt.Sprintf("2026-11-22T10:00:00.000000000Z %s %s %s\n", stream, tag, content)
}

func testJob() job.Job {
	return job.Job{
		Image:   "docker.io/library/alpine:3.20",
		Command: []string{"sh", "-c", "echo out; echo err >&2; exit 3"},
		Limits:  job.Limits{MemoryBytes: 1 << 30, CPUMillis: 1000, Pids: 100},
	}
}

// streamWriter collects one local stream. Every Write counts toward a total
// shared with its sibling; onWrite sees that count after each write.
type streamWriter struct {
	mu      *sync.Mutex
	buf     bytes.Buffer
	writes  *int
	onWrite func(n int)
}

func newStreams(onWrite func(n int)) (stdout, stderr *streamWriter) {
	mu, n := &sync.Mutex{}, new(int)
	return &streamWriter{mu: mu, writes: n, onWrite: onWrite}, &streamWriter{mu: mu, writes: n, onWrite: onWrite}
}

func (w *streamWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	w.buf.Write(p)
	*w.writes++
	n := *w.writes
	w.mu.Unlock()
	if w.onWrite != nil {
		w.onWrite(n)
	}
	return len(p), nil
}

func (w *streamWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

// jobStderr is stderr without allmyram's own notices.
func jobStderr(s string) string {
	var b strings.Builder
	for _, line := range strings.SplitAfter(s, "\n") {
		if !strings.HasPrefix(line, "allmyram") {
			b.WriteString(line)
		}
	}
	return b.String()
}

func TestRunStreamsAndExits(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	dir := workRepo(t, map[string]string{"a.txt": "a\n"})
	g.writeLog(criLine("stdout", "F", "out"), criLine("stderr", "F", "err"))
	g.exited(3)

	var stdout, stderr bytes.Buffer
	code := g.client(runnerName).Run(context.Background(), RunRequest{Dir: dir, Job: testJob(), Self: os.Args[0]}, &stdout, &stderr)
	if code != 3 {
		t.Errorf("exit code %d, want 3; stderr %q", code, stderr.String())
	}
	if stdout.String() != "out\n" {
		t.Errorf("stdout %q, want %q", stdout.String(), "out\n")
	}
	if stderr.String() != "err\n" {
		t.Errorf("stderr %q, want %q", stderr.String(), "err\n")
	}

	// The runner got the snapshot of the working tree and ran the job on it.
	ids := g.backend.runIDs()
	if len(ids) != 1 {
		t.Fatalf("runner created %d runs, want 1", len(ids))
	}
	var status bytes.Buffer
	if err := g.client(runnerName).Status(context.Background(), ids[0], &status); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(status.String(), `"state":"Exited"`) || !strings.Contains(status.String(), `"exit_code":3`) {
		t.Errorf("status %q", status.String())
	}
}

func TestSnapshotIncludesUncommittedWork(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	dir := workRepo(t, map[string]string{"a.txt": "a\n"})
	if err := os.WriteFile(filepath.Join(dir, "new.txt"), []byte("new\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	g.writeLog()
	g.exited(0)

	var stdout, stderr bytes.Buffer
	if code := g.client(runnerName).Run(context.Background(), RunRequest{Dir: dir, Job: testJob(), Self: os.Args[0]}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	key := testGit(t, dir, "rev-list", "--max-parents=0", "HEAD")
	repo := filepath.Join(g.runnerCfg.RepoDir, key+".git")
	refs := testGit(t, repo, "for-each-ref", "--format=%(refname) %(objectname)", "refs/allmyram/")
	fields := strings.Fields(refs)
	if len(fields) != 2 || fields[0] != "refs/allmyram/"+fields[1] {
		t.Fatalf("runner refs %q, want one refs/allmyram/<snapshot sha>", refs)
	}
	if got := testGit(t, repo, "show", fields[1]+":new.txt"); got != "new" {
		t.Errorf("snapshot's new.txt = %q", got)
	}
	if status := testGit(t, dir, "status", "--porcelain"); status != "?? new.txt" {
		t.Errorf("client repo status %q: the snapshot must not touch the index", status)
	}
}

func TestResumeAfterDisconnect(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	dir := workRepo(t, map[string]string{"a.txt": "a\n"})
	g.writeLog(
		criLine("stdout", "F", "one"),
		criLine("stderr", "F", "uno"),
		criLine("stdout", "P", "tw"),
		criLine("stdout", "F", "o"),
		criLine("stderr", "F", "dos"),
		criLine("stdout", "F", "three"),
	)
	g.running()

	var dropped atomic.Bool
	stdout, stderr := newStreams(func(n int) {
		if n == 3 && dropped.CompareAndSwap(false, true) {
			g.drop()
		}
	})
	done := make(chan int)
	go func() {
		done <- g.client(runnerName).Run(context.Background(), RunRequest{Dir: dir, Job: testJob(), Self: os.Args[0]}, stdout, stderr)
	}()
	// Dials: submit, attach, then the reattach after the drop.
	g.waitDials(3)
	g.appendLog(criLine("stderr", "F", "tres"), criLine("stdout", "F", "four"))
	g.exited(0)

	if code := <-done; code != 0 {
		t.Fatalf("exit code %d, want 0; stderr %q", code, stderr.String())
	}
	if !dropped.Load() {
		t.Fatal("the connection was never dropped")
	}
	if got, want := stdout.String(), "one\ntwo\nthree\nfour\n"; got != want {
		t.Errorf("stdout %q, want %q", got, want)
	}
	if got, want := jobStderr(stderr.String()), "uno\ndos\ntres\n"; got != want {
		t.Errorf("job stderr %q, want %q (all stderr %q)", got, want, stderr.String())
	}
	if !strings.Contains(stderr.String(), "reconnecting") {
		t.Errorf("stderr %q does not say the client is reconnecting", stderr.String())
	}
	// The tunnel holder cuts a stream the same way when it closes a dead
	// tailcat Client under it: a lost connection never cancels the run.
	if strings.Contains(stderr.String(), "cancel") {
		t.Errorf("stderr %q: a dropped connection made the client cancel the run", stderr.String())
	}
}

func TestResumeAfterSleep(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	dir := workRepo(t, map[string]string{"a.txt": "a\n"})
	g.writeLog(criLine("stdout", "F", "before"), criLine("stderr", "F", "e"), criLine("stdout", "F", "after"))
	g.exited(0)

	var frozen atomic.Bool
	stdout, stderr := newStreams(func(n int) {
		if n == 1 && frozen.CompareAndSwap(false, true) {
			g.freeze()
		}
	})
	c := g.client(runnerName)
	c.keepaliveEvery, c.keepaliveTimeout = 20*time.Millisecond, 50*time.Millisecond
	code := c.Run(context.Background(), RunRequest{Dir: dir, Job: testJob(), Self: os.Args[0]}, stdout, stderr)
	if code != 0 {
		t.Fatalf("exit code %d, want 0; stderr %q", code, stderr.String())
	}
	if got, want := stdout.String(), "before\nafter\n"; got != want {
		t.Errorf("stdout %q, want %q", got, want)
	}
	if got, want := jobStderr(stderr.String()), "e\n"; got != want {
		t.Errorf("job stderr %q, want %q", got, want)
	}
}

func TestRunnerGoneExit(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	dir := workRepo(t, map[string]string{"a.txt": "a\n"})
	g.writeLog(criLine("stdout", "F", "working"))
	g.running()

	var restarted atomic.Bool
	stdout, stderr := newStreams(func(n int) {
		if n == 1 && restarted.CompareAndSwap(false, true) {
			g.restart()
		}
	})
	code := g.client(runnerName).Run(context.Background(), RunRequest{Dir: dir, Job: testJob(), Self: os.Args[0]}, stdout, stderr)
	if code != 126 {
		t.Fatalf("exit code %d, want 126; stderr %q", code, stderr.String())
	}
	msg := stderr.String()
	if !strings.Contains(msg, `"smaug"`) || !strings.Contains(msg, "restarted") || !strings.Contains(msg, "last heard from it at") {
		t.Errorf("stderr %q should say runner \"smaug\" restarted and when it was last heard from", msg)
	}
	if stdout.String() != "working\n" {
		t.Errorf("stdout %q", stdout.String())
	}
}

func TestGivesUpOnUnreachableRunner(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	dir := workRepo(t, map[string]string{"a.txt": "a\n"})
	g.writeLog(criLine("stdout", "F", "working"))
	g.running()

	var stopped atomic.Bool
	stdout, stderr := newStreams(func(n int) {
		if n == 1 && stopped.CompareAndSwap(false, true) {
			g.stop()
			g.drop()
		}
	})
	c := g.client(runnerName)
	c.giveUp = 300 * time.Millisecond
	code := c.Run(context.Background(), RunRequest{Dir: dir, Job: testJob(), Self: os.Args[0]}, stdout, stderr)
	if code != 126 {
		t.Fatalf("exit code %d, want 126; stderr %q", code, stderr.String())
	}
	ids := g.backend.runIDs()
	msg := stderr.String()
	if len(ids) != 1 || !strings.Contains(msg, `"smaug"`) || !strings.Contains(msg, ids[0]) || !strings.Contains(msg, "allmyram attach"+g.cfg()+" --runner smaug "+ids[0]) {
		t.Errorf("stderr %q should name the runner, the run and how to reattach", msg)
	}
	if !strings.Contains(msg, "last heard from it at") {
		t.Errorf("stderr %q should say when the runner was last heard from", msg)
	}
}

func TestRetriesFailedDials(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	dir := workRepo(t, map[string]string{"a.txt": "a\n"})
	g.writeLog(criLine("stdout", "F", "ok"))
	g.exited(0)
	g.failDials.Store(2) // the submit's first two dials

	var stdout, stderr bytes.Buffer
	code := g.client(runnerName).Run(context.Background(), RunRequest{Dir: dir, Job: testJob(), Self: os.Args[0]}, &stdout, &stderr)
	if code != 0 || stdout.String() != "ok\n" {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, stdout.String(), stderr.String())
	}
	if n := len(g.backend.runIDs()); n != 1 {
		t.Errorf("runner created %d runs, want 1", n)
	}
}

func TestSendPackUsesNoHooks(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	dir := workRepo(t, map[string]string{"a.txt": "a\n"})
	marker := filepath.Join(t.TempDir(), "hook-ran")
	hook := "#!/bin/sh\ntouch '" + marker + "'\n"
	for _, name := range []string{"pre-push", "reference-transaction", "post-update"} {
		if err := os.WriteFile(filepath.Join(dir, ".git", "hooks", name), []byte(hook), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	g.writeLog()
	g.exited(0)

	var stdout, stderr bytes.Buffer
	if code := g.client(runnerName).Run(context.Background(), RunRequest{Dir: dir, Job: testJob(), Self: os.Args[0]}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("a hook in the client repo ran during the snapshot transfer")
	}
}

func TestLFSPathsRefused(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	dir := workRepo(t, map[string]string{".gitattributes": "*.bin filter=lfs\n", "a.bin": "x", "b.txt": "b"})
	var stdout, stderr bytes.Buffer
	code := g.client(runnerName).Run(context.Background(), RunRequest{Dir: dir, Job: testJob(), Self: os.Args[0]}, &stdout, &stderr)
	if code != 125 {
		t.Fatalf("exit %d, want 125", code)
	}
	if !strings.Contains(stderr.String(), "a.bin") || strings.Contains(stderr.String(), "b.txt") {
		t.Errorf("stderr %q should list exactly the LFS paths", stderr.String())
	}
	if _, err := os.Stat(g.runnerCfg.RepoDir); err == nil {
		t.Error("the snapshot was sent to the runner anyway")
	}
	if g.dials.Load() != 0 {
		t.Error("the client contacted the runner anyway")
	}
}

func TestOutputTruncatedWarns(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	dir := workRepo(t, map[string]string{"a.txt": "a\n"})
	g.writeLog(criLine("stdout", "F", "whole"), "2026-11-22T10:00:00.000000000Z stdout F cut")
	g.exited(0)
	var stdout, stderr bytes.Buffer
	if code := g.client(runnerName).Run(context.Background(), RunRequest{Dir: dir, Job: testJob(), Self: os.Args[0]}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	if stdout.String() != "whole\n" {
		t.Errorf("stdout %q", stdout.String())
	}
	if !strings.Contains(stderr.String(), "warning") || !strings.Contains(stderr.String(), "mid-line") {
		t.Errorf("stderr %q has no truncation warning", stderr.String())
	}
}

func TestAttachReplaysFinishedRun(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	dir := workRepo(t, map[string]string{"a.txt": "a\n"})
	g.writeLog(criLine("stdout", "F", "out"), criLine("stderr", "F", "err"))
	g.exited(3)
	var stdout, stderr bytes.Buffer
	if code := g.client(runnerName).Run(context.Background(), RunRequest{Dir: dir, Job: testJob(), Self: os.Args[0]}, &stdout, &stderr); code != 3 {
		t.Fatalf("run exit %d: %s", code, stderr.String())
	}
	stdout.Reset()
	stderr.Reset()
	code := g.client(runnerName).Attach(context.Background(), g.backend.runIDs()[0], &stdout, &stderr)
	if code != 3 || stdout.String() != "out\n" || stderr.String() != "err\n" {
		t.Errorf("attach: exit %d, stdout %q, stderr %q", code, stdout.String(), stderr.String())
	}
}

func TestAttachUnknownRun(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	var stdout, stderr bytes.Buffer
	code := g.client(runnerName).Attach(context.Background(), "r-0123456789abcdef", &stdout, &stderr)
	if code != 125 || !strings.Contains(stderr.String(), "no run r-0123456789abcdef") {
		t.Errorf("exit %d, stderr %q", code, stderr.String())
	}
	if g.dials.Load() != 2 {
		t.Errorf("dialled %d times; a refusal is retried once on a fresh connection, then final", g.dials.Load())
	}
}

func TestCancel(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	dir := workRepo(t, map[string]string{"a.txt": "a\n"})
	g.writeLog(criLine("stdout", "F", "working"))
	g.running()

	cancelErr := make(chan error, 1)
	canceller := g.client(runnerName)
	stdout, stderr := newStreams(func(n int) {
		if n == 1 {
			go func() {
				cancelErr <- canceller.Cancel(t.Context(), g.backend.runIDs()[0])
			}()
		}
	})
	code := g.client(runnerName).Run(context.Background(), RunRequest{Dir: dir, Job: testJob(), Self: os.Args[0]}, stdout, stderr)
	if code != 130 {
		t.Errorf("exit %d, want 130", code)
	}
	// Run can observe the cancelled state before Cancel gets its reply.
	select {
	case err := <-cancelErr:
		if err != nil {
			t.Errorf("cancel: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Cancel did not return")
	}
	if !strings.Contains(stderr.String(), "cancelled") {
		t.Errorf("stderr %q should say the run was cancelled", stderr.String())
	}
}

// A detached run returns once the runner has answered the submit, with the
// run ID alone on stdout, and leaves the run going: nothing the client does
// afterwards, an interrupt included, stops it. attach later follows it to
// its end and records that end in the ledger.
func TestRunDetachLeavesTheRunGoing(t *testing.T) {
	g := newRig(t)
	dir := workRepo(t, map[string]string{"a.txt": "a\n"})
	g.writeLog(criLine("stdout", "F", "working"))
	g.running()
	var stops atomic.Int32
	g.backend.onStop = func() { stops.Add(1) }

	// Signals go through NotifyInterrupts, as in the binary; a SIGTERM that
	// comes after the detached run returned, as from an agent harness
	// cleaning up, finds nothing to cancel.
	intr := NotifyInterrupts()
	t.Cleanup(intr.Stop)
	c := g.client(runnerName)
	c.AbortWaitOn(intr.Abort)
	var stdout, stderr lockedBuffer
	code := c.Run(intr.Cancel, RunRequest{Dir: dir, Job: testJob(), Self: os.Args[0], Detach: true}, &stdout, &stderr)
	signalSelf(t, syscall.SIGTERM)
	<-intr.Cancel.Done()
	if code != 0 {
		t.Fatalf("exit %d, want 0; stderr %q", code, stderr.String())
	}
	ids := g.backend.runIDs()
	if len(ids) != 1 {
		t.Fatalf("runner created %d runs, want 1", len(ids))
	}
	runID := ids[0]
	if got := stdout.String(); got != runID+"\n" {
		t.Errorf("stdout %q, want the run ID alone, %q", got, runID+"\n")
	}
	if want := "allmyram attach" + g.cfg() + " --runner smaug " + runID; !strings.Contains(stderr.String(), want) {
		t.Errorf("stderr %q should say how to follow the run: %s", stderr.String(), want)
	}
	if n := g.dials.Load(); n != 2 {
		t.Errorf("dialled %d times, want 2: the submit and the check that the run did not fail to start, and no attach", n)
	}

	var status bytes.Buffer
	if err := g.client(runnerName).Status(context.Background(), runID, &status); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(status.String(), `"state":"Running"`) {
		t.Errorf("status after detaching %q, want Running", status.String())
	}
	if n := stops.Load(); n != 0 {
		t.Errorf("the runner was asked to stop the run %d times, want none", n)
	}
	lines, _ := g.readLedger()
	if len(lines) != 2 || lines[0].Kind != ledger.KindSubmit || lines[1].Kind != ledger.KindStarted || lines[1].RunID != runID {
		t.Fatalf("ledger after detaching %+v, want a submit and a started line naming %s", lines, runID)
	}

	g.exited(0)
	var aout, aerr bytes.Buffer
	if code := g.client(runnerName).Attach(context.Background(), runID, &aout, &aerr); code != 0 || aout.String() != "working\n" {
		t.Fatalf("attach: exit %d, stdout %q, stderr %q", code, aout.String(), aerr.String())
	}
	lines, _ = g.readLedger()
	runs := ledger.Runs(lines)
	if len(runs) != 1 || runs[0].State != ledger.StateEnded || runs[0].Key != lines[0].Key {
		t.Errorf("ledger runs %+v, want the one run, ended", runs)
	}
}

// A run that has already failed to start, as the retried submit after a
// refusal finds it, is no run to detach from: run --detach reports it as an
// attached run would, with no run ID on stdout.
func TestRunDetachReportsAStartFailure(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	dir := workRepo(t, map[string]string{"a.txt": "a\n"})
	g.writeLog()
	g.backend.createErr = fmt.Errorf("boom")
	var stdout, stderr bytes.Buffer
	code := g.client(runnerName).Run(context.Background(), RunRequest{Dir: dir, Job: testJob(), Self: os.Args[0], Detach: true}, &stdout, &stderr)
	if code != ExitFailed || !strings.Contains(stderr.String(), `failed to start on runner "smaug"`) {
		t.Errorf("exit %d, stderr %q; want 125 and the start failure", code, stderr.String())
	}
	if stdout.String() != "" {
		t.Errorf("stdout %q, want no run ID", stdout.String())
	}
	lines, _ := g.readLedger()
	if runs := ledger.Runs(lines); len(runs) != 1 || runs[0].State != ledger.StateEnded || runs[0].End.Reason != "StartFailed" {
		t.Errorf("ledger runs %+v, want the run ended StartFailed", runs)
	}
}

// failingWriter fails every write, as a stdout on a full disk.
type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("no space left on device") }

// A run ID that could not be written is a failure, but the run goes on, and
// stderr names it so the caller need not submit again.
func TestRunDetachReportsAnUnwritableRunID(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	dir := workRepo(t, map[string]string{"a.txt": "a\n"})
	g.writeLog()
	g.running()
	var stderr lockedBuffer
	code := g.client(runnerName).Run(context.Background(), RunRequest{Dir: dir, Job: testJob(), Self: os.Args[0], Detach: true}, failingWriter{}, &stderr)
	ids := g.backend.runIDs()
	if len(ids) != 1 {
		t.Fatalf("runner created %d runs, want 1", len(ids))
	}
	if want := "allmyram attach" + g.cfg() + " --runner smaug " + ids[0]; code != ExitFailed || !strings.Contains(stderr.String(), "no space left") || !strings.Contains(stderr.String(), want) {
		t.Errorf("exit %d, stderr %q; want 125, the write error and %s", code, stderr.String(), want)
	}
	var status bytes.Buffer
	if err := g.client(runnerName).Status(context.Background(), ids[0], &status); err != nil || !strings.Contains(status.String(), `"state":"Running"`) {
		t.Errorf("status %q, %v; want the run still Running", status.String(), err)
	}
}

func TestStatusUnknownRun(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	var out bytes.Buffer
	err := g.client(runnerName).Status(context.Background(), "r-0123456789abcdef", &out)
	if err == nil || !strings.Contains(err.Error(), "no run r-0123456789abcdef") {
		t.Errorf("status of an unknown run: %v", err)
	}
}

func TestTailcatLogIsQuietUnlessAsked(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	lastLog := func() io.Writer {
		g.connMu.Lock()
		defer g.connMu.Unlock()
		return g.tailcatLog
	}
	c := g.client(runnerName)
	_ = c.Status(context.Background(), "r-0123456789abcdef", io.Discard)
	if w := lastLog(); w != nil {
		t.Errorf("dialled with log writer %v; tailcat should be discarded by default", w)
	}
	var log bytes.Buffer
	c.LogTailcat(&log)
	_ = c.Status(context.Background(), "r-0123456789abcdef", io.Discard)
	if lastLog() != io.Writer(&log) {
		t.Error("after LogTailcat the dial did not get the writer")
	}
}

func TestSendPackEnvSetsVerboseExplicitly(t *testing.T) {
	t.Parallel()
	inherited := []string{"PATH=/bin", VerboseEnv + "=1", "GIT_SSH_VARIANT=ssh"}
	c := &Client{name: "smaug", configPath: "/c.json"}
	count := func(env []string, kv string) (n int) {
		for _, e := range env {
			if e == kv {
				n++
			}
		}
		return n
	}
	quiet := c.sendPackEnv(inherited, "/bin/allmyram")
	if count(quiet, VerboseEnv+"=0") != 1 || count(quiet, VerboseEnv+"=1") != 0 {
		t.Errorf("quiet env %v: want one %s=0 and no inherited =1", quiet, VerboseEnv)
	}
	if count(quiet, "GIT_SSH_VARIANT=simple") != 1 || count(quiet, "GIT_SSH_VARIANT=ssh") != 0 || count(quiet, "PATH=/bin") != 1 {
		t.Errorf("env %v: want own settings replacing inherited ones, others kept", quiet)
	}
	c.LogTailcat(io.Discard)
	loud := c.sendPackEnv(inherited, "/bin/allmyram")
	if count(loud, VerboseEnv+"=1") != 1 || count(loud, VerboseEnv+"=0") != 0 {
		t.Errorf("verbose env %v: want one %s=1", loud, VerboseEnv)
	}
}

func TestRunCapturingOutputIsRaceFree(t *testing.T) {
	t.Parallel()
	// A real subprocess writing to stdout and stderr at once; run with -race.
	script := `i=0; while [ $i -lt 300 ]; do echo "out $i"; echo "err $i" >&2; i=$((i+1)); done; exit 3`
	var live bytes.Buffer
	out, err := runCapturingOutput(exec.Command("sh", "-c", script), &live)
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 3 {
		t.Fatalf("err = %v, want exit status 3", err)
	}
	if n := strings.Count(out, "out ") + strings.Count(out, "err "); n != 600 {
		t.Errorf("captured %d lines, want 600", n)
	}
	if strings.Contains(live.String(), "out ") || strings.Count(live.String(), "err ") != 300 {
		t.Errorf("live got %d stderr lines and stdout=%v; want only the 300 stderr lines", strings.Count(live.String(), "err "), strings.Contains(live.String(), "out "))
	}
	out, err = runCapturingOutput(exec.Command("sh", "-c", "echo a; echo b >&2"), nil)
	if err != nil || !strings.Contains(out, "a") || !strings.Contains(out, "b") {
		t.Errorf("without live: %q, %v", out, err)
	}
}

func TestRefusesUncertifiedRunner(t *testing.T) {
	t.Parallel()
	t.Run("wrong principal", func(t *testing.T) {
		g := newRig(t)
		// "impostor" is the same address, but the host certificate names smaug.
		g.configPath = g.writeClientConfig(t.TempDir(), map[string]map[string]string{
			"impostor": {"address": g.ln.Addr().String()},
		})
		err := g.client("impostor").Status(context.Background(), "r-0123456789abcdef", io.Discard)
		if err == nil || !strings.Contains(err.Error(), "host") {
			t.Errorf("status against a runner certified for another name: %v", err)
		}
		if g.dials.Load() != 1 {
			t.Errorf("dialled %d times; a bad host certificate must not be retried", g.dials.Load())
		}
	})
	t.Run("other CA", func(t *testing.T) {
		g := newRig(t)
		other, otherDay := newOwnerAndDayKey(t)
		g.restartSSH(func() {
			g.srvOwner = other.PublicKey()
			_, g.hostCert = newHostCertFor(t, otherDay, g.hostKey, runnerName)
		})
		err := g.client(runnerName).Status(context.Background(), "r-0123456789abcdef", io.Discard)
		if err == nil || !strings.Contains(err.Error(), "host") {
			t.Errorf("status against a runner certified by another CA: %v", err)
		}
	})
	t.Run("plain host key", func(t *testing.T) {
		g := newRig(t)
		g.restartWithHostKey(newSigner(t))
		var stdout, stderr bytes.Buffer
		code := g.client(runnerName).Attach(context.Background(), "r-0123456789abcdef", &stdout, &stderr)
		if code != 125 || !strings.Contains(stderr.String(), "host") {
			t.Errorf("attach to a runner with a plain host key: exit %d, stderr %q", code, stderr.String())
		}
		if g.dials.Load() != 1 {
			t.Errorf("dialled %d times; a bad host key must not be retried", g.dials.Load())
		}
	})
}

func TestHandshakeHonoursCancel(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	// A peer that accepts and then never speaks SSH.
	silent, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer silent.Close()
	var held []net.Conn
	var heldMu sync.Mutex
	go func() {
		for {
			c, err := silent.Accept()
			if err != nil {
				return
			}
			heldMu.Lock()
			held = append(held, c)
			heldMu.Unlock()
		}
	}()
	defer func() {
		heldMu.Lock()
		defer heldMu.Unlock()
		for _, c := range held {
			c.Close()
		}
	}()
	g.configPath = g.writeClientConfig(t.TempDir(), map[string]map[string]string{
		"silent": {"address": silent.Addr().String()},
	})
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	err = g.client("silent").Status(ctx, "r-0123456789abcdef", io.Discard)
	if err == nil || time.Since(start) > 5*time.Second {
		t.Errorf("status against a silent peer returned %v after %v; cancelling must end the handshake", err, time.Since(start))
	}
}

func TestReattachAfterOneRefusal(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	dir := workRepo(t, map[string]string{"a.txt": "a\n"})
	g.writeLog(criLine("stdout", "F", "out"), criLine("stderr", "F", "err"))
	g.exited(3)
	// A runner shutting down ends attach with exit status 1; the next
	// connection must be tried before calling that a refusal.
	var attaches atomic.Int32
	g.wrapCommands = func(cmds map[string]sshsrv.Handler) {
		attach := cmds["attach"]
		cmds["attach"] = func(ctx context.Context, s sshsrv.Session) error {
			if attaches.Add(1) == 1 {
				return fmt.Errorf("context canceled")
			}
			return attach(ctx, s)
		}
	}
	g.mu.Lock()
	r := g.r
	g.mu.Unlock()
	g.start(r)

	var stdout, stderr bytes.Buffer
	code := g.client(runnerName).Run(context.Background(), RunRequest{Dir: dir, Job: testJob(), Self: os.Args[0]}, &stdout, &stderr)
	if code != 3 || stdout.String() != "out\n" || stderr.String() != "err\n" {
		t.Errorf("exit %d, stdout %q, stderr %q; want 3, out, err", code, stdout.String(), stderr.String())
	}
	if n := attaches.Load(); n != 2 {
		t.Errorf("runner saw %d attaches, want 2", n)
	}
}

func TestPrintSkipsWhatWasPrinted(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		have    int64 // stdout bytes already printed
		frame   crilog.Frame
		printed string
		offset  int64
		wantErr string
	}{
		"next":        {3, crilog.Frame{Stream: "stdout", Offset: 3, Data: []byte("def")}, "def", 6, ""},
		"overlapping": {3, crilog.Frame{Stream: "stdout", Offset: 1, Data: []byte("bcde")}, "de", 5, ""},
		"duplicate":   {3, crilog.Frame{Stream: "stdout", Offset: 0, Data: []byte("abc")}, "", 3, ""},
		"gap":         {3, crilog.Frame{Stream: "stdout", Offset: 5, Data: []byte("fg")}, "", 3, "skipped"},
		"unknown":     {3, crilog.Frame{Stream: "stdin", Offset: 0, Data: []byte("x")}, "", 3, "unknown stream"},
	} {
		t.Run(name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			f := &follower{c: &Client{name: runnerName}, runID: "r-0123456789abcdef", stdout: &stdout, stderr: &stderr, offsets: map[string]int64{"stdout": tc.have}}
			err := f.print(tc.frame)
			if (tc.wantErr == "" && err != nil) || (tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr))) {
				t.Errorf("err %v, want %q", err, tc.wantErr)
			}
			if stdout.String() != tc.printed || stderr.Len() != 0 || f.offsets["stdout"] != tc.offset {
				t.Errorf("printed %q (stderr %q), offset %d; want %q, offset %d", stdout.String(), stderr.String(), f.offsets["stdout"], tc.printed, tc.offset)
			}
		})
	}
}

func TestLoad(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	if _, err := Load(g.configPath, "nope", Options{}); err == nil || !strings.Contains(err.Error(), `"nope"`) {
		t.Errorf("unknown runner: %v", err)
	}
	if err := os.Chmod(g.configPath, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(g.configPath, runnerName, Options{}); err == nil || !strings.Contains(err.Error(), "0600") {
		t.Errorf("world-readable config: %v", err)
	}
	if err := os.Chmod(g.configPath, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(g.configPath, []byte(`{"runners":{},"surprise":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(g.configPath, runnerName, Options{}); err == nil || !strings.Contains(err.Error(), "surprise") {
		t.Errorf("unknown field: %v", err)
	}
}

func TestLoadRefusesExposedOrMissingSecrets(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	dir := filepath.Dir(g.configPath)
	key, tailcatKey := filepath.Join(dir, "client"), filepath.Join(dir, "tailcat.json")
	for _, tc := range []struct {
		name  string
		spoil func() error
		fix   func() error
		want  []string
	}{
		{"readable SSH key", func() error { return os.Chmod(key, 0o644) }, func() error { return os.Chmod(key, 0o600) }, []string{key, "0600"}},
		{"readable tailcat key", func() error { return os.Chmod(tailcatKey, 0o640) }, func() error { return os.Chmod(tailcatKey, 0o600) }, []string{tailcatKey, "0600"}},
		{"missing tailcat key", func() error { return os.Rename(tailcatKey, tailcatKey+".away") }, func() error { return os.Rename(tailcatKey+".away", tailcatKey) }, []string{tailcatKey, "allmyram invite --config " + laptopdir.ShellWord(g.configPath)}},
	} {
		if err := tc.spoil(); err != nil {
			t.Fatal(err)
		}
		_, err := Load(g.configPath, runnerName, Options{})
		for _, w := range tc.want {
			if err == nil || !strings.Contains(err.Error(), w) {
				t.Errorf("%s: Load = %v, want an error mentioning %q", tc.name, err, w)
			}
		}
		if _, err := os.Stat(tailcatKey + ".away"); err == nil {
			if _, err := os.Stat(tailcatKey); err == nil {
				t.Errorf("%s: Load created a new tailcat identity", tc.name)
			}
		}
		if err := tc.fix(); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := Load(g.configPath, runnerName, Options{}); err != nil {
		t.Errorf("after fixing: %v", err)
	}
}

func TestMissingTailcatKeyFailsAtOnce(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	c := g.client(runnerName)
	tailcatKey := filepath.Join(filepath.Dir(g.configPath), "tailcat.json")
	if err := os.Remove(tailcatKey); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	code := c.Attach(context.Background(), "r-0123456789abcdef", &stdout, &stderr)
	if code != 125 || !strings.Contains(stderr.String(), "allmyram invite") || !strings.Contains(stderr.String(), "--join") {
		t.Errorf("exit %d, stderr %q; want 125 and how to rejoin, which creates the identity", code, stderr.String())
	}
	if strings.Contains(stderr.String(), "allowed list") || strings.Contains(stderr.String(), "client-key") {
		t.Errorf("stderr %q points at runners' allowed lists, which no longer exist", stderr.String())
	}
	if g.dials.Load() != 0 {
		t.Errorf("dialled %d times with no client identity", g.dials.Load())
	}
	if _, err := os.Stat(tailcatKey); err == nil {
		t.Error("a new tailcat identity was created behind the user's back")
	}
}

func TestClientKey(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	cfg := filepath.Join(dir, "allmyram", "client.json") // neither exists yet
	k1, err := ClientKey(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`^nodekey:[0-9a-f]{64}$`).MatchString(k1) {
		t.Errorf("key %q is not nodekey:<64 hex>", k1)
	}
	info, err := os.Stat(filepath.Join(dir, "allmyram", "tailcat.json"))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("identity file: %v %v", info, err)
	}
	if k2, err := ClientKey(cfg); err != nil || k2 != k1 {
		t.Errorf("second call = %q, %v; want the same key %q", k2, err, k1)
	}
	// A config naming its own tailcat_key is followed.
	custom := filepath.Join(dir, "custom.json")
	if err := os.WriteFile(cfg, []byte(`{"runners":{},"tailcat_key":"`+custom+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	k3, err := ClientKey(cfg)
	if err != nil || k3 == k1 {
		t.Errorf("with tailcat_key: %q, %v; want a new key", k3, err)
	}
	if _, err := os.Stat(custom); err != nil {
		t.Errorf("tailcat_key file: %v", err)
	}
}

func TestLoadRefusesExpiredCertificate(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	cfgDir := filepath.Dir(g.configPath)
	keyPEM, err := os.ReadFile(filepath.Join(cfgDir, "client"))
	if err != nil {
		t.Fatal(err)
	}
	key, err := ssh.ParsePrivateKey(keyPEM)
	if err != nil {
		t.Fatal(err)
	}
	approval, err := trust.SignApproval(g.owner, key.PublicKey())
	if err != nil {
		t.Fatal(err)
	}
	oldDay, _, err := trust.NewDayKey(g.owner, time.Now().Add(-48*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	cert, err := oldDay.SignClient(key.PublicKey(), approval, time.Now().Add(-48*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "client-cert.pub"), ssh.MarshalAuthorizedKey(cert), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(g.configPath, runnerName, Options{}); err == nil || !strings.Contains(err.Error(), "expired") || !strings.Contains(err.Error(), "`allmyram renew-day-key"+g.cfg()+"`") {
		t.Errorf("expired client certificate: %v, want a refusal naming renew-day-key with the config", err)
	}
	// A new day key is the remedy, so serve can tell Hoard by this.
	if _, err := Load(g.configPath, runnerName, Options{}); laptopdir.DayKeyProblemOf(err) != laptopdir.DayKeyEnded {
		t.Errorf("expired client certificate: %v, want the day key problem ended", err)
	}
}

func TestSubmitReplayAfterLostReply(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	dir := workRepo(t, map[string]string{"a.txt": "a\n"})
	g.writeLog(criLine("stdout", "F", "once"))
	g.exited(0)

	// The first submit runs on the runner, but its reply never reaches the
	// client: the connection drops right after.
	var submits atomic.Int32
	g.wrapCommands = func(cmds map[string]sshsrv.Handler) {
		submit := cmds["submit"]
		cmds["submit"] = func(ctx context.Context, s sshsrv.Session) error {
			if submits.Add(1) > 1 {
				return submit(ctx, s)
			}
			if err := submit(ctx, replyLostSession{s}); err != nil {
				return err
			}
			g.drop()
			<-ctx.Done()
			return ctx.Err()
		}
	}
	g.mu.Lock()
	r := g.r
	g.mu.Unlock()
	g.start(r)

	var stdout, stderr bytes.Buffer
	code := g.client(runnerName).Run(context.Background(), RunRequest{Dir: dir, Job: testJob(), Self: os.Args[0]}, &stdout, &stderr)
	if code != 0 || stdout.String() != "once\n" {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, stdout.String(), stderr.String())
	}
	if n := submits.Load(); n != 2 {
		t.Errorf("runner saw %d submits, want 2 (the lost one and its replay)", n)
	}
	if n := len(g.backend.runIDs()); n != 1 {
		t.Errorf("runner created %d sandboxes, want 1: the replay must return the same run", n)
	}
}

func TestTimedOutExits124(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	dir := workRepo(t, map[string]string{"a.txt": "a\n"})
	g.writeLog(criLine("stdout", "F", "slow"))
	g.running()
	j := testJob()
	j.TimeLimit = time.Second
	var stdout, stderr bytes.Buffer
	code := g.client(runnerName).Run(context.Background(), RunRequest{Dir: dir, Job: j, Self: os.Args[0]}, &stdout, &stderr)
	if code != 124 || !strings.Contains(stderr.String(), "time limit") {
		t.Errorf("exit %d, stderr %q; want 124 and a time-limit message", code, stderr.String())
	}
}

func TestEndingsWithoutAJobStatus(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		setup func(g *rig)
		want  string
	}{
		"start failed": {func(g *rig) { g.backend.createErr = fmt.Errorf("boom") }, "failed to start on runner \"smaug\": the warden could not create the sandbox"},
		"sandbox lost": {func(g *rig) {
			g.backend.setStatus(warden.StatusResponse{State: warden.StateUnknown, LogPath: g.logPath})
		}, "without an exit status"},
		"status out of range": {func(g *rig) {
			g.backend.setStatus(warden.StatusResponse{State: warden.StateExited, ExitCode: 300, Reason: "Error", LogPath: g.logPath})
		}, "out of range"},
	} {
		t.Run(name, func(t *testing.T) {
			g := newRig(t)
			dir := workRepo(t, map[string]string{"a.txt": "a\n"})
			g.writeLog()
			tc.setup(g)
			var stdout, stderr bytes.Buffer
			code := g.client(runnerName).Run(context.Background(), RunRequest{Dir: dir, Job: testJob(), Self: os.Args[0]}, &stdout, &stderr)
			if code != 125 || !strings.Contains(stderr.String(), tc.want) {
				t.Errorf("exit %d, stderr %q; want 125 mentioning %q", code, stderr.String(), tc.want)
			}
		})
	}
}

// The client's submit is retried with the same idempotency key, so the
// answer it acts on is the failed run's record: the reason must be there.
func TestStartFailureReasonReachesTheClient(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		setup func(g *rig, j *job.Job)
		want  string
	}{
		"registry refusal": {func(g *rig, j *job.Job) {
			g.backend.createErr = errors.New(`warden: image "ghcr.io/o/x:1": registry "ghcr.io" is not in this warden's registries list`)
			g.backend.createDetail = `image "ghcr.io/o/x:1": registry "ghcr.io" is not in this warden's registries list`
		}, `registry "ghcr.io" is not in this warden's registries list`},
		"bad workdir": {func(g *rig, j *job.Job) { j.WorkingDir = "nope" }, `working directory "nope" is not a directory in the snapshot`},
		"oversize snapshot": {func(g *rig, j *job.Job) {
			g.runnerCfg.MaxWorkspaceBytes = 1
			g.restart()
		}, "snapshot is larger than 1 bytes"},
	} {
		t.Run(name, func(t *testing.T) {
			g := newRig(t)
			dir := workRepo(t, map[string]string{"a.txt": "a\n"})
			j := testJob()
			tc.setup(g, &j)
			var stdout, stderr bytes.Buffer
			code := g.client(runnerName).Run(context.Background(), RunRequest{Dir: dir, Job: j, Self: os.Args[0]}, &stdout, &stderr)
			if code != 125 || !strings.Contains(stderr.String(), "failed to start") || !strings.Contains(stderr.String(), tc.want) {
				t.Errorf("exit %d, stderr %q; want 125 and %q", code, stderr.String(), tc.want)
			}
			if strings.Contains(stderr.String(), "details in the runner's log") {
				t.Errorf("stderr %q points to the runner's log for a reason it could give", stderr.String())
			}
		})
	}
}

func TestInterruptedPushSubmitsNothing(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	dir := workRepo(t, map[string]string{"a.txt": "a\n"})
	g.stop()
	var stdout, stderr bytes.Buffer
	code := g.client(runnerName).Run(context.Background(), RunRequest{Dir: dir, Job: testJob(), Self: os.Args[0]}, &stdout, &stderr)
	if code != 125 || !strings.Contains(stderr.String(), "interrupted") || !strings.Contains(stderr.String(), "nothing was submitted") {
		t.Errorf("exit %d, stderr %q", code, stderr.String())
	}
	if len(g.backend.runIDs()) != 0 || g.dials.Load() != 0 {
		t.Error("the client submitted after the push failed")
	}
}

// The suggested command must work when pasted into a shell.
func TestMissingTailcatKeyHintQuotesTheConfig(t *testing.T) {
	t.Parallel()
	for config, want := range map[string]string{
		"/home/me/.config/allmyram/client.json": "--config /home/me/.config/allmyram/client.json`",
		"/Users/me/My Config/client.json":       "--config '/Users/me/My Config/client.json'`",
		"/tmp/it's/client.json":                 `--config '/tmp/it'\''s/client.json'` + "`",
	} {
		if got := missingTailcatKey("/k", config).Error(); !strings.Contains(got, want) {
			t.Errorf("hint %q, want it to contain %q", got, want)
		}
	}
}

// The runner says when a run's sandbox could not be stopped in time to be
// sure its output was all read; the client passes that on.
func TestConcludeWarnsOfIncompleteOutput(t *testing.T) {
	var stderr bytes.Buffer
	f := &follower{c: &Client{name: runnerName}, runID: "r-0123456789abcdef", stderr: &stderr}
	code := f.conclude(context.Background(), finalLine{State: runner.Exited, ExitCode: -1, Reason: "TimedOut", OutputMayBeIncomplete: true})
	if code != ExitTimedOut || !strings.Contains(stderr.String(), "output may be incomplete") {
		t.Errorf("exit %d, stderr %q; want 124 and a warning that output may be incomplete", code, stderr.String())
	}
}

// interruptRun starts a run that follows a running job, with SIGINT and
// SIGTERM going through NotifyInterrupts as in the binary, and returns the
// run's exit status channel once the run is being followed.
func interruptRun(t *testing.T, g *rig, c *Client, stderr *lockedBuffer) <-chan int {
	t.Helper()
	dir := workRepo(t, map[string]string{"a.txt": "a\n"})
	g.writeLog(criLine("stdout", "F", "working"))
	g.running()
	intr := NotifyInterrupts()
	t.Cleanup(intr.Stop)
	c.AbortWaitOn(intr.Abort)
	var stdout lockedBuffer
	code := make(chan int, 1)
	go func() {
		code <- c.Run(intr.Cancel, RunRequest{Dir: dir, Job: testJob(), Self: os.Args[0]}, &stdout, stderr)
	}()
	deadline := time.Now().Add(10 * time.Second)
	for !strings.Contains(stdout.String(), "working") {
		if time.Now().After(deadline) {
			t.Fatalf("the run never started; stderr %q", stderr.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
	return code
}

func signalSelf(t *testing.T, sig syscall.Signal) {
	t.Helper()
	if err := syscall.Kill(os.Getpid(), sig); err != nil {
		t.Fatal(err)
	}
}

func waitCode(t *testing.T, code <-chan int, within time.Duration) int {
	t.Helper()
	select {
	case c := <-code:
		return c
	case <-time.After(within):
		t.Fatalf("run did not return within %v", within)
		return 0
	}
}

// Ctrl-C (or a harness's SIGTERM) cancels the run, and the client waits for
// the runner to confirm before exiting 130.
func TestInterruptCancelsTheRun(t *testing.T) {
	for name, sig := range map[string]syscall.Signal{"SIGINT": syscall.SIGINT, "SIGTERM": syscall.SIGTERM} {
		t.Run(name, func(t *testing.T) {
			g := newRig(t)
			var stderr lockedBuffer
			code := interruptRun(t, g, g.client(runnerName), &stderr)
			signalSelf(t, sig)
			if c := waitCode(t, code, 10*time.Second); c != ExitCancelled || !strings.Contains(stderr.String(), "was cancelled") {
				t.Errorf("exit %d, stderr %q; want 130 and the cancellation", c, stderr.String())
			}
			ids := g.backend.runIDs()
			out, err := g.client(runnerName).call(context.Background(), "status "+ids[0], nil)
			if err != nil || !strings.Contains(string(out), `"reason":"Cancelled"`) {
				t.Errorf("runner status %s, %v; want the run Cancelled", out, err)
			}
		})
	}
}

// If the runner can't confirm the cancel, the client says so, says how to
// get back to the run, and exits 126.
func TestInterruptWithTheRunnerGone(t *testing.T) {
	g := newRig(t)
	c := g.client(runnerName)
	c.cancelTimeout = 2 * time.Second
	var stderr lockedBuffer
	code := interruptRun(t, g, c, &stderr)
	g.stop()
	g.drop()
	signalSelf(t, syscall.SIGINT)
	got := waitCode(t, code, 10*time.Second)
	if got != ExitRunnerLost || !strings.Contains(stderr.String(), "could not confirm") || !strings.Contains(stderr.String(), "allmyram attach"+g.cfg()+" --runner "+runnerName) {
		t.Errorf("exit %d, stderr %q; want 126, the failure and the attach hint", got, stderr.String())
	}
	if ids := g.backend.runIDs(); len(ids) != 1 || !strings.Contains(stderr.String(), "allmyram cancel"+g.cfg()+" --runner "+runnerName+" "+ids[0]) {
		t.Errorf("stderr %q; want a cancel hint naming the runner and run %v", stderr.String(), ids)
	}
}

// A second interrupt while the cancel waits on the runner exits at once.
func TestSecondInterruptStopsWaiting(t *testing.T) {
	g := newRig(t)
	cancelEntered := make(chan struct{}, 1)
	g.wrapCommands = func(cmds map[string]sshsrv.Handler) {
		cmds["cancel"] = func(ctx context.Context, s sshsrv.Session) error {
			cancelEntered <- struct{}{}
			<-ctx.Done() // a runner that never answers
			return ctx.Err()
		}
	}
	g.mu.Lock()
	r := g.r
	g.mu.Unlock()
	g.start(r)
	var stderr lockedBuffer
	code := interruptRun(t, g, g.client(runnerName), &stderr)
	signalSelf(t, syscall.SIGINT)
	<-cancelEntered
	signalSelf(t, syscall.SIGINT)
	got := waitCode(t, code, 5*time.Second)
	if got != ExitRunnerLost || !strings.Contains(stderr.String(), "stopped waiting") || !strings.Contains(stderr.String(), "allmyram attach"+g.cfg()+" --runner "+runnerName) {
		t.Errorf("exit %d, stderr %q; want 126 and the attach hint", got, stderr.String())
	}
}

// holdSubmits makes the rig's runner hold each submit until release is
// closed (or forever, if it never is), signalling entered as one arrives.
func holdSubmits(g *rig) (entered chan struct{}, release chan struct{}) {
	entered, release = make(chan struct{}, 4), make(chan struct{})
	g.wrapCommands = func(cmds map[string]sshsrv.Handler) {
		submit := cmds["submit"]
		cmds["submit"] = func(ctx context.Context, s sshsrv.Session) error {
			entered <- struct{}{}
			select {
			case <-release:
			case <-ctx.Done():
				return ctx.Err()
			}
			return submit(ctx, s)
		}
	}
	g.mu.Lock()
	r := g.r
	g.mu.Unlock()
	g.start(r)
	return entered, release
}

// startInterruptibleRun starts a run with signals going through
// NotifyInterrupts, as in the binary.
func startInterruptibleRun(t *testing.T, g *rig, stderr *lockedBuffer, tweaks ...func(*Client)) <-chan int {
	t.Helper()
	dir := workRepo(t, map[string]string{"a.txt": "a\n"})
	g.writeLog(criLine("stdout", "F", "working"))
	g.running()
	intr := NotifyInterrupts()
	t.Cleanup(intr.Stop)
	c := g.client(runnerName)
	c.AbortWaitOn(intr.Abort)
	for _, tweak := range tweaks {
		tweak(c)
	}
	code := make(chan int, 1)
	go func() {
		code <- c.Run(intr.Cancel, RunRequest{Dir: dir, Job: testJob(), Self: os.Args[0]}, io.Discard, stderr)
	}()
	return code
}

// The runner starts a run before it answers the submit (the image pull
// included), so an interrupt then must still find and cancel that run.
func TestInterruptDuringSubmitCancelsTheRun(t *testing.T) {
	g := newRig(t)
	entered, release := holdSubmits(g)
	var stderr lockedBuffer
	code := startInterruptibleRun(t, g, &stderr)
	<-entered
	signalSelf(t, syscall.SIGINT)
	time.Sleep(100 * time.Millisecond) // the client must keep waiting for the reply
	close(release)
	if c := waitCode(t, code, 10*time.Second); c != ExitCancelled || !strings.Contains(stderr.String(), "was cancelled") {
		t.Errorf("exit %d, stderr %q; want 130 and the cancellation", c, stderr.String())
	}
	ids := g.backend.runIDs()
	if len(ids) != 1 {
		t.Fatalf("runs %v", ids)
	}
	out, err := g.client(runnerName).call(context.Background(), "status "+ids[0], nil)
	if err != nil || !strings.Contains(string(out), `"reason":"Cancelled"`) {
		t.Errorf("runner status %s, %v; want the run Cancelled", out, err)
	}
}

// A detached run's caller has no run ID until the runner answers the submit,
// so an interrupt before then cancels the run, as it does an attached one.
func TestInterruptDuringDetachedSubmitCancelsTheRun(t *testing.T) {
	g := newRig(t)
	entered, release := holdSubmits(g)
	dir := workRepo(t, map[string]string{"a.txt": "a\n"})
	g.running()
	intr := NotifyInterrupts()
	t.Cleanup(intr.Stop)
	c := g.client(runnerName)
	c.AbortWaitOn(intr.Abort)
	var stdout, stderr lockedBuffer
	code := make(chan int, 1)
	go func() {
		code <- c.Run(intr.Cancel, RunRequest{Dir: dir, Job: testJob(), Self: os.Args[0], Detach: true}, &stdout, &stderr)
	}()
	<-entered
	signalSelf(t, syscall.SIGTERM)
	<-intr.Cancel.Done()
	close(release)
	if c := waitCode(t, code, 10*time.Second); c != ExitCancelled || !strings.Contains(stderr.String(), "was cancelled") {
		t.Errorf("exit %d, stderr %q; want 130 and the cancellation", c, stderr.String())
	}
	if stdout.String() != "" {
		t.Errorf("stdout %q, want no run ID for a run that was cancelled", stdout.String())
	}
	ids := g.backend.runIDs()
	if len(ids) != 1 {
		t.Fatalf("runs %v", ids)
	}
	out, err := g.client(runnerName).call(context.Background(), "status "+ids[0], nil)
	if err != nil || !strings.Contains(string(out), `"reason":"Cancelled"`) {
		t.Errorf("runner status %s, %v; want the run Cancelled", out, err)
	}
}

// A detached run's stdout carries its run ID and nothing else: when an
// interrupt before the handoff finds the job already finished, its output
// is not replayed there, so a caller capturing the ID never gets output
// instead.
func TestInterruptedDetachKeepsJobOutputOffStdout(t *testing.T) {
	g := newRig(t)
	entered, release := holdSubmits(g)
	dir := workRepo(t, map[string]string{"a.txt": "a\n"})
	g.writeLog(criLine("stdout", "F", "out"))
	g.exited(0)
	intr := NotifyInterrupts()
	t.Cleanup(intr.Stop)
	c := g.client(runnerName)
	c.AbortWaitOn(intr.Abort)
	var stdout, stderr lockedBuffer
	code := make(chan int, 1)
	go func() {
		code <- c.Run(intr.Cancel, RunRequest{Dir: dir, Job: testJob(), Self: os.Args[0], Detach: true}, &stdout, &stderr)
	}()
	<-entered
	signalSelf(t, syscall.SIGTERM)
	<-intr.Cancel.Done()
	close(release)
	// The exit status is how the run ended, by the cancel or before it,
	// whichever the runner saw first.
	c2 := waitCode(t, code, 10*time.Second)
	if stdout.String() != "" {
		t.Errorf("stdout %q (exit %d), want nothing: neither a run ID nor the job's output", stdout.String(), c2)
	}
}

// A second interrupt before the reply ends the wait, and the client says a
// run may have started, which it can't name.
func TestSecondInterruptDuringSubmit(t *testing.T) {
	g := newRig(t)
	entered, _ := holdSubmits(g)
	var stderr lockedBuffer
	code := startInterruptibleRun(t, g, &stderr)
	<-entered
	signalSelf(t, syscall.SIGINT)
	time.Sleep(100 * time.Millisecond)
	signalSelf(t, syscall.SIGINT)
	got := waitCode(t, code, 5*time.Second)
	if got != ExitRunnerLost || !strings.Contains(stderr.String(), "may have started") || strings.Contains(stderr.String(), "context canceled") {
		t.Errorf("exit %d, stderr %q; want 126 and that a run may have started", got, stderr.String())
	}
}

// A cancel that reaches a run which has already ended, but whose sandbox
// the runner can't stop yet, must not say the run may still be running.
func TestCancelOfAnEndedRunWhoseTeardownIsPending(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	g.backend.mu.Lock()
	g.backend.stopErr = errors.New("warden: dial unix: connection refused")
	g.backend.mu.Unlock()
	dir := workRepo(t, map[string]string{"a.txt": "a\n"})
	g.writeLog(criLine("stdout", "F", "done"))
	g.exited(0)
	c := g.client(runnerName)
	if code := c.Run(context.Background(), RunRequest{Dir: dir, Job: testJob(), Self: os.Args[0]}, io.Discard, io.Discard); code != 0 {
		t.Fatalf("run exited %d", code)
	}
	var stderr bytes.Buffer
	f := &follower{c: c, runID: g.backend.runIDs()[0], stderr: &stderr}
	code := f.cancelRun()
	if code != ExitRunnerLost || !strings.Contains(stderr.String(), "has already ended") || strings.Contains(stderr.String(), "may still be running") {
		t.Errorf("exit %d, stderr %q; want 126 and that the run ended but its sandbox is not stopped", code, stderr.String())
	}
}

// The notice about waiting for the submit belongs to the submit: an
// interrupt once the run is being followed must not print it.
func TestInterruptWhileFollowingSaysNothingOfTheSubmit(t *testing.T) {
	g := newRig(t)
	var stderr lockedBuffer
	code := interruptRun(t, g, g.client(runnerName), &stderr)
	signalSelf(t, syscall.SIGINT)
	waitCode(t, code, 10*time.Second)
	if strings.Contains(stderr.String(), "answer the submit") {
		t.Errorf("stderr %q mentions the submit, which had long been answered", stderr.String())
	}
}

// When the runner's last answer to the interrupted submit was a refusal,
// no run is going: say what the runner said, not that a run may have
// started. Here the second interrupt comes while the client waits to try
// the refused submit again.
func TestInterruptedSubmitThatWasRefused(t *testing.T) {
	g := newRig(t)
	entered, release := make(chan struct{}, 4), make(chan struct{})
	refused := make(chan struct{})
	g.wrapCommands = func(cmds map[string]sshsrv.Handler) {
		cmds["submit"] = func(ctx context.Context, s sshsrv.Session) error {
			entered <- struct{}{}
			<-release
			defer close(refused)
			return errors.New("egress self-check has not passed")
		}
	}
	g.mu.Lock()
	r := g.r
	g.mu.Unlock()
	g.start(r)
	var stderr lockedBuffer
	code := startInterruptibleRun(t, g, &stderr, func(c *Client) { c.retryMin = 5 * time.Second })
	<-entered
	signalSelf(t, syscall.SIGINT)
	close(release)
	<-refused
	time.Sleep(200 * time.Millisecond) // the refusal reaches the client, which waits to retry
	signalSelf(t, syscall.SIGINT)
	got := waitCode(t, code, 4*time.Second)
	if got != ExitFailed || !strings.Contains(stderr.String(), "refused") || !strings.Contains(stderr.String(), "egress self-check has not passed") || strings.Contains(stderr.String(), "may have started") {
		t.Errorf("exit %d, stderr %q; want 125 and the runner's refusal", got, stderr.String())
	}
	lines, _ := g.readLedger()
	if len(lines) != 2 || lines[1].Kind != ledger.KindEnded || lines[1].Key != lines[0].Key || lines[1].End == nil ||
		lines[1].End.Reason != ledger.ReasonRefused || !strings.Contains(lines[1].End.Detail, "egress self-check has not passed") {
		t.Errorf("ledger %+v; want the submit, then an ended line for its key with reason Refused and the refusal", lines)
	}
}

// What a job writes while it is being stopped after Ctrl-C reaches the user
// before the client exits.
func TestInterruptShowsOutputWrittenDuringTheStop(t *testing.T) {
	g := newRig(t)
	g.backend.mu.Lock()
	g.backend.onStop = func() { g.appendLog(criLine("stdout", "F", "cleaning up")) }
	g.backend.mu.Unlock()
	dir := workRepo(t, map[string]string{"a.txt": "a\n"})
	g.writeLog(criLine("stdout", "F", "working"))
	g.running()
	intr := NotifyInterrupts()
	t.Cleanup(intr.Stop)
	c := g.client(runnerName)
	c.AbortWaitOn(intr.Abort)
	var stdout, stderr lockedBuffer
	code := make(chan int, 1)
	go func() {
		code <- c.Run(intr.Cancel, RunRequest{Dir: dir, Job: testJob(), Self: os.Args[0]}, &stdout, &stderr)
	}()
	deadline := time.Now().Add(10 * time.Second)
	for !strings.Contains(stdout.String(), "working") {
		if time.Now().After(deadline) {
			t.Fatalf("the run never started; stderr %q", stderr.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
	signalSelf(t, syscall.SIGINT)
	if c := waitCode(t, code, 10*time.Second); c != ExitCancelled {
		t.Errorf("exit %d, stderr %q; want 130", c, stderr.String())
	}
	if got := stdout.String(); got != "working\ncleaning up\n" {
		t.Errorf("stdout %q, want the output written during the stop too", got)
	}
}

// A cancel can fail while the runner is still stopping an ended run's
// sandbox, and the teardown can finish before the client asks for the
// status. The client then reports how the run ended, not a teardown that is
// over.
func TestCancelFailedButTheTeardownFinished(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	g.wrapCommands = func(cmds map[string]sshsrv.Handler) {
		cmds["cancel"] = func(context.Context, sshsrv.Session) error {
			return errors.New("run is not stopped yet")
		}
	}
	g.mu.Lock()
	r := g.r
	g.mu.Unlock()
	g.start(r)
	dir := workRepo(t, map[string]string{"a.txt": "a\n"})
	g.writeLog(criLine("stdout", "F", "done"))
	g.exited(3)
	c := g.client(runnerName)
	if code := c.Run(context.Background(), RunRequest{Dir: dir, Job: testJob(), Self: os.Args[0]}, io.Discard, io.Discard); code != 3 {
		t.Fatalf("run exited %d", code)
	}
	runID := g.backend.runIDs()[0]
	// Run returns as soon as the job's own exit is recorded, which is before
	// the runner has stopped the sandbox and removed the staged workspace.
	// This test is about a teardown that has finished, so it waits for that.
	deadline := time.Now().Add(10 * time.Second)
	for {
		out, err := c.call(context.Background(), "status "+runID, nil)
		var st struct {
			TeardownPending bool `json:"teardown_pending"`
		}
		if err == nil && json.Unmarshal(out, &st) == nil && !st.TeardownPending {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the run's teardown did not finish: status %s, %v", out, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	var stdout, stderr bytes.Buffer
	f := &follower{c: c, runID: runID, stdout: &stdout, stderr: &stderr, offsets: map[string]int64{}}
	if code := f.cancelRun(); code != 3 || strings.Contains(stderr.String(), "could not stop its sandbox") {
		t.Errorf("exit %d, stderr %q; want the run's own exit 3 and no teardown complaint", code, stderr.String())
	}
}

// submitSpy records what the rig's runner receives in each submit.
func submitSpy(g *rig) func() []runner.SubmitRequest {
	var mu sync.Mutex
	var got []runner.SubmitRequest
	g.wrapCommands = func(cmds map[string]sshsrv.Handler) {
		submit := cmds["submit"]
		cmds["submit"] = func(ctx context.Context, s sshsrv.Session) error {
			body, err := io.ReadAll(s.Stdin())
			if err != nil {
				return err
			}
			var req runner.SubmitRequest
			if err := json.Unmarshal(body, &req); err != nil {
				return err
			}
			mu.Lock()
			got = append(got, req)
			mu.Unlock()
			return submit(ctx, bytesStdinSession{s, bytes.NewReader(body)})
		}
	}
	g.mu.Lock()
	r := g.r
	g.mu.Unlock()
	g.start(r)
	return func() []runner.SubmitRequest {
		mu.Lock()
		defer mu.Unlock()
		return append([]runner.SubmitRequest(nil), got...)
	}
}

// bytesStdinSession replaces a session's stdin.
type bytesStdinSession struct {
	sshsrv.Session
	in io.Reader
}

func (b bytesStdinSession) Stdin() io.Reader { return b.in }

func TestRunSendsPadsAndBranch(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		prepare func(t *testing.T, dir string)
		branch  string
	}{
		"on a branch": {func(t *testing.T, dir string) { testGit(t, dir, "checkout", "-q", "-B", "main") }, "main"},
		"detached":    {func(t *testing.T, dir string) { testGit(t, dir, "checkout", "-q", "--detach") }, ""},
	} {
		t.Run(name, func(t *testing.T) {
			g := newRig(t)
			seen := submitSpy(g)
			dir := workRepo(t, map[string]string{"a.txt": "a\n"})
			tc.prepare(t, dir)
			g.writeLog(criLine("stdout", "F", "ok"))
			g.exited(0)
			j := testJob()
			j.Pads = []job.Pad{
				{Name: "cargo", Scope: job.PadRepo, Path: "/root/.cargo", SoftMaxBytes: 1 << 30},
				{Name: "uv", Scope: job.PadGlobal, Path: "/cache", ReadOnly: true},
			}
			var stdout, stderr bytes.Buffer
			code := g.client(runnerName).Run(context.Background(), RunRequest{Dir: dir, Job: j, Self: os.Args[0]}, &stdout, &stderr)
			if code != 0 {
				t.Fatalf("exit %d, stderr %q", code, stderr.String())
			}
			reqs := seen()
			if len(reqs) != 1 {
				t.Fatalf("runner saw %d submits, want 1", len(reqs))
			}
			if !reflect.DeepEqual(reqs[0].Job.Pads, j.Pads) {
				t.Errorf("pads = %+v, want %+v", reqs[0].Job.Pads, j.Pads)
			}
			if reqs[0].Branch != tc.branch {
				t.Errorf("branch = %q, want %q", reqs[0].Branch, tc.branch)
			}
		})
	}
}

func TestRunRefusesOverlongBranch(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	dir := workRepo(t, map[string]string{"a.txt": "a\n"})
	// Two components, each under the filesystem's 255-byte name limit.
	branch := strings.Repeat("a", 130) + "/" + strings.Repeat("b", 130)
	testGit(t, dir, "checkout", "-q", "-b", branch)

	var stdout, stderr bytes.Buffer
	code := g.client(runnerName).Run(context.Background(), RunRequest{Dir: dir, Job: testJob(), Self: os.Args[0]}, &stdout, &stderr)
	if code != ExitFailed {
		t.Errorf("exit code %d, want %d; stderr %q", code, ExitFailed, stderr.String())
	}
	if want := "allmyram run: the current branch name is unusable: job: branch is 261 bytes"; !strings.HasPrefix(stderr.String(), want) {
		t.Errorf("stderr %q, want it to start %q", stderr.String(), want)
	}
	if ids := g.backend.runIDs(); len(ids) != 0 {
		t.Errorf("runner created %d runs, want none", len(ids))
	}
}

func TestPadWarnings(t *testing.T) {
	t.Parallel()
	const run = "r-0123456789abcdef"
	exited := runner.Exited
	for name, tc := range map[string]struct {
		pads    []runner.PadResult
		pending bool
		want    []string // each line, in order
	}{
		"clean": {pads: []runner.PadResult{{Name: "a", Scope: job.PadRepo, Published: true, Bytes: 5}}},
		"over soft max": {
			pads: []runner.PadResult{{Name: "cargo", Scope: job.PadRepo, Published: true, Bytes: 3 << 30, OverSoftMax: true, SoftMaxBytes: 2 << 30}},
			want: []string{`allmyram: warning: pad "cargo" is 3.0 GiB, over its soft maximum of 2.0 GiB; it is first in line for clean-up`},
		},
		"over soft max, maximum unknown": {
			pads: []runner.PadResult{{Name: "cargo", Scope: job.PadRepo, Published: true, Bytes: 3 << 30, OverSoftMax: true}},
			want: []string{`allmyram: warning: pad "cargo" is 3.0 GiB, over its soft maximum; it is first in line for clean-up`},
		},
		"plain copy once": {
			pads: []runner.PadResult{
				{Name: "a", Scope: job.PadRepo, Published: true, Copied: true},
				{Name: "b", Scope: job.PadGlobal, Published: true, Copied: true},
			},
			want: []string{`allmyram: warning: pad "a" was a plain copy: this runner's filesystem can't clone, so pads are slower and use full disk`},
		},
		"several warnings": {
			pads: []runner.PadResult{
				{Name: "cargo", Scope: job.PadRepo, Published: true, Bytes: 3 << 30, OverSoftMax: true, SoftMaxBytes: 2 << 30},
				{Name: "a", Scope: job.PadRepo, Published: true, Copied: true},
				{Name: "b", Scope: job.PadGlobal, Published: true, Copied: true},
				{Name: "bad", Scope: job.PadRepo, Error: "no space left"},
			},
			want: []string{
				`allmyram: warning: pad "cargo" is 3.0 GiB, over its soft maximum of 2.0 GiB; it is first in line for clean-up`,
				`allmyram: warning: pad "a" was a plain copy: this runner's filesystem can't clone, so pads are slower and use full disk`,
				`allmyram: warning: pad "bad" was not published: no space left`,
			},
		},
		"not published": {
			pads: []runner.PadResult{{Name: "a", Scope: job.PadRepo, Error: "no space left"}},
			want: []string{`allmyram: warning: pad "a" was not published: no space left`},
		},
		"pending": {
			pads:    []runner.PadResult{{Name: "a", Scope: job.PadRepo}},
			pending: true,
			want:    []string{`allmyram: pads are still being published on runner "smaug"; see allmyram status --runner smaug ` + run},
		},
	} {
		var stderr bytes.Buffer
		f := &follower{c: &Client{name: runnerName}, runID: run, stderr: &stderr}
		code := f.conclude(context.Background(), finalLine{State: exited, Reason: "Completed", Pads: tc.pads, PadsPending: tc.pending})
		if code != 0 {
			t.Errorf("%s: exit %d", name, code)
		}
		got := strings.Split(strings.TrimSuffix(stderr.String(), "\n"), "\n")
		if stderr.Len() == 0 {
			got = nil
		}
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: stderr lines %q, want %q", name, got, tc.want)
		}
	}
}

// The hint naming `allmyram status` carries --config when the client was
// loaded from a config other than the default, and only then.
func TestPadsPendingHintNamesTheConfig(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	for name, tc := range map[string]struct{ configPath, want string }{
		"default":     {filepath.Join(home, ".config", "allmyram", "client.json"), "see allmyram status --runner smaug r-1\n"},
		"unspecified": {"", "see allmyram status --runner smaug r-1\n"},
		"other":       {"/srv/laptop/client.json", "see allmyram status --config /srv/laptop/client.json --runner smaug r-1\n"},
		"needs quote": {"/srv/my laptop/client.json", "see allmyram status --config '/srv/my laptop/client.json' --runner smaug r-1\n"},
	} {
		var stderr bytes.Buffer
		f := &follower{c: &Client{name: runnerName, configPath: tc.configPath}, runID: "r-1", stderr: &stderr}
		f.conclude(context.Background(), finalLine{State: runner.Exited, Reason: "Completed", PadsPending: true})
		if !strings.HasSuffix(stderr.String(), tc.want) {
			t.Errorf("%s: stderr %q, want it to end %q", name, stderr.String(), tc.want)
		}
	}
}

func TestSessionErrorAddsTheLaptopVersion(t *testing.T) {
	t.Parallel()
	refusal := &ssh.ExitError{Waitmsg: ssh.Waitmsg{}}
	err := sessionError("smaug", refusal, `allmyram v0.1.0 can't read the request: json: unknown field "pads"`)
	if !strings.Contains(err.Error(), "this laptop runs allmyram") {
		t.Errorf("sessionError = %q, want it to name this laptop's version", err)
	}
	plain := sessionError("smaug", refusal, "run r_123 not found")
	if strings.Contains(plain.Error(), "this laptop runs") {
		t.Errorf("sessionError = %q, want no laptop version on an unrelated refusal", plain)
	}
}

// A run whose output the runner deleted for disk space still ends with its
// own exit status; the client says why there was no output.
func TestConcludeWarnsOfRemovedOutput(t *testing.T) {
	t.Parallel()
	var stderr bytes.Buffer
	f := &follower{c: &Client{name: runnerName}, runID: "r-0123456789abcdef", stderr: &stderr}
	code := f.conclude(context.Background(), finalLine{State: runner.Exited, ExitCode: 3, Reason: "Error", OutputRemoved: true})
	if code != 3 || !strings.Contains(stderr.String(), "deleted run r-0123456789abcdef's output to free disk space") {
		t.Errorf("exit %d, stderr %q; want 3 and a warning that the output was deleted", code, stderr.String())
	}
}
