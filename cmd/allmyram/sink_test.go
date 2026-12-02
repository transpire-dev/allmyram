// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tailscale/tailcat"
	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"
	"golang.org/x/crypto/ssh"
	"google.golang.org/protobuf/proto"

	"allmyram.org/internal/hosttrust"
	"allmyram.org/internal/otlplink"
	"allmyram.org/internal/runner"
	"allmyram.org/internal/sink"
	"allmyram.org/internal/sshsrv"
	"allmyram.org/internal/trust"
	"allmyram.org/internal/trust/trusttest"
)

// dialRecorder stands in for dialing runners over tailcat: each dial waits
// until its collector is stopped, and the recorder tracks which addresses
// are being dialed.
type dialRecorder struct {
	mu      sync.Mutex
	dialing map[tailcat.Addr]int
	changed chan struct{}
}

func newDialRecorder() *dialRecorder {
	return &dialRecorder{dialing: map[tailcat.Addr]int{}, changed: make(chan struct{}, 64)}
}

func (d *dialRecorder) dial(ctx context.Context, addr tailcat.Addr) (net.Conn, error) {
	d.mu.Lock()
	d.dialing[addr]++
	d.mu.Unlock()
	d.changed <- struct{}{}
	<-ctx.Done()
	d.mu.Lock()
	if d.dialing[addr]--; d.dialing[addr] == 0 {
		delete(d.dialing, addr)
	}
	d.mu.Unlock()
	d.changed <- struct{}{}
	return nil, ctx.Err()
}

// waitFor waits until exactly the addresses in want are being dialed.
func (d *dialRecorder) waitFor(t *testing.T, want ...string) {
	t.Helper()
	slices.Sort(want)
	deadline := time.After(5 * time.Second)
	for {
		d.mu.Lock()
		var got []string
		for a := range d.dialing {
			got = append(got, string(a))
		}
		d.mu.Unlock()
		slices.Sort(got)
		if slices.Equal(got, want) {
			return
		}
		select {
		case <-d.changed:
		case <-deadline:
			t.Fatalf("dialing %d runners, want %d", len(got), len(want))
		}
	}
}

// sinkSSH serves the sink's commands from an sshsrv in role sink on
// loopback, with a client certified by the same owner.
type sinkSSH struct {
	t           *testing.T
	runnersPath string
	dials       *dialRecorder
	client      *ssh.Client
	log         bytes.Buffer
}

func newSinkSSH(t *testing.T) *sinkSSH {
	t.Helper()
	s := &sinkSSH{t: t, runnersPath: filepath.Join(t.TempDir(), "runners.json"), dials: newDialRecorder()}
	owner := trusttest.Ed25519Signer(t)
	day, _, err := trust.NewDayKey(owner, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	hostKey := trusttest.Ed25519Signer(t)
	hostCert, err := day.SignHost(hostKey.PublicKey(), "collector", trust.RoleSink, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	log := slog.New(slog.NewTextHandler(&s.log, nil))
	pool := &sink.Pool{Dial: s.dials.dial, Handle: func(string, string, []byte) error { return nil }, Log: log}
	srv, err := sshsrv.NewServer(sshsrv.Config{
		Role: trust.RoleSink, Name: "collector", Owner: owner.PublicKey(), HostKey: hostKey, HostCert: hostCert,
		Revocations: trust.NewRevocations(owner.PublicKey()), Store: trusttest.DiscardStore{},
		Commands: sinkCommands(ctx, s.runnersPath, pool, log),
		Log:      log,
	})
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var served sync.WaitGroup
	t.Cleanup(func() {
		ln.Close()
		cancel()
		served.Wait()
		pool.Set(ctx, nil)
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

	clientKey := trusttest.Ed25519Signer(t)
	approval, err := trust.SignApproval(owner, clientKey.PublicKey())
	if err != nil {
		t.Fatal(err)
	}
	cert, err := day.SignClient(clientKey.PublicKey(), approval, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	certSigner, err := ssh.NewCertSigner(cert, clientKey)
	if err != nil {
		t.Fatal(err)
	}
	s.client, err = ssh.Dial("tcp", ln.Addr().String(), &ssh.ClientConfig{
		User:            trust.ClientPrincipal,
		Auth:            []ssh.AuthMethod{ssh.PublicKeys(certSigner)},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
		Timeout:         5 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.client.Close() })
	return s
}

// run runs command with stdin on the sink and returns its output and exit status.
func (s *sinkSSH) run(command string, stdin []byte) (stdout, stderr string, status int) {
	s.t.Helper()
	sess, err := s.client.NewSession()
	if err != nil {
		s.t.Fatal(err)
	}
	defer sess.Close()
	var out, errb strings.Builder
	sess.Stdin = bytes.NewReader(stdin)
	sess.Stdout, sess.Stderr = &out, &errb
	err = sess.Run(command)
	if ee, ok := errors.AsType[*ssh.ExitError](err); ok {
		return out.String(), errb.String(), ee.ExitStatus()
	}
	if err != nil {
		s.t.Fatal(err)
	}
	return out.String(), errb.String(), 0
}

func runnerListJSON(t *testing.T, rs ...sink.RunnerEntry) []byte {
	t.Helper()
	b, err := json.Marshal(rs)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// The runner list pushed over the sink's sshsrv is saved and applied at
// once: new runners are dialed, removed ones stopped.
func TestRunnerListApplied(t *testing.T) {
	s := newSinkSSH(t)
	a, b := string(testAddr(t)), string(testAddr(t))
	both := []sink.RunnerEntry{{Name: "alpha", Address: a}, {Name: "beta", Address: b}}
	out, errs, status := s.run("runner-list", runnerListJSON(t, both...))
	if status != 0 || out != "" || errs != "" {
		t.Fatalf("runner-list: status %d stdout %q stderr %q", status, out, errs)
	}
	if got, err := sink.LoadRunners(s.runnersPath); err != nil || !slices.Equal(got, both) {
		t.Errorf("saved runners = %v, %v; want alpha and beta", got, err)
	}
	assertMode(t, s.runnersPath, 0o600)
	s.dials.waitFor(t, a, b)

	out, errs, status = s.run("runner-list", runnerListJSON(t, both[0]))
	if status != 0 || out != "" || errs != "" {
		t.Fatalf("runner-list: status %d stdout %q stderr %q", status, out, errs)
	}
	if got, err := sink.LoadRunners(s.runnersPath); err != nil || !slices.Equal(got, both[:1]) {
		t.Errorf("saved runners = %v, %v; want alpha", got, err)
	}
	s.dials.waitFor(t, a)

	if logged := s.log.String(); strings.Contains(logged, a) || strings.Contains(logged, b) {
		t.Errorf("the log holds a runner's address: %s", logged)
	}
}

// A list with an address that does not parse, or one too large, is refused
// whole: nothing is saved and the runners being dialed are unchanged.
func TestRunnerListBadAddressRefused(t *testing.T) {
	s := newSinkSSH(t)
	a := string(testAddr(t))
	if _, errs, status := s.run("runner-list", runnerListJSON(t, sink.RunnerEntry{Name: "alpha", Address: a})); status != 0 {
		t.Fatalf("runner-list: status %d stderr %q", status, errs)
	}
	s.dials.waitFor(t, a)
	saved := mustReadFile(t, s.runnersPath)

	bad := runnerListJSON(t, sink.RunnerEntry{Name: "beta", Address: string(testAddr(t))}, sink.RunnerEntry{Name: "gamma", Address: "tcnot-base64!"})
	out, errs, status := s.run("runner-list", bad)
	if status != 1 || out != "" || !strings.Contains(errs, `runner "gamma": address`) {
		t.Errorf("runner-list with a bad address: status %d stdout %q stderr %q, want 1 naming gamma", status, out, errs)
	}
	huge := append([]byte(`[{"name":"alpha","address":"`+a+`"}]`), bytes.Repeat([]byte(" "), maxRunnerListBytes)...)
	out, errs, status = s.run("runner-list", huge)
	if status != 1 || out != "" || !strings.Contains(errs, "larger than") {
		t.Errorf("runner-list too large: status %d stdout %q stderr %q, want 1", status, out, errs)
	}
	out, errs, status = s.run("runner-list extra", runnerListJSON(t))
	if status != 1 || out != "" || !strings.Contains(errs, "usage") {
		t.Errorf("runner-list with an argument: status %d stdout %q stderr %q, want 1 with usage", status, out, errs)
	}

	if got := mustReadFile(t, s.runnersPath); !bytes.Equal(got, saved) {
		t.Errorf("runners.json changed to %s after refused lists", got)
	}
	s.dials.waitFor(t, a)
}

// sinkStateDir makes the state directory a sink's join leaves: trust.json,
// host_key with its owner-signed host-cert.pub, and no revocations yet.
func sinkStateDir(t *testing.T, tf runner.TrustFile, owner ssh.Signer) string {
	t.Helper()
	dir := t.TempDir()
	hostKey, err := sinkHostKey(dir)
	if err != nil {
		t.Fatal(err)
	}
	day, _, err := trust.NewDayKey(owner, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	cert, err := day.SignHost(hostKey.PublicKey(), "collector", trust.RoleSink, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := (runner.FileStore{Config: runner.Config{StateDir: dir}}).SaveHostCert(cert); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(tf)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, hosttrust.TrustFileName), b, 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

// The sink starts from its own trust.json: a runner's, which names an
// egress-check peer, is refused, as is one without the owner key, and a
// state directory without a host certificate has not joined.
func TestSinkRefusesRunnerTrustFile(t *testing.T) {
	owner := trusttest.Ed25519Signer(t)
	good := runner.TrustFile{OwnerPublicKey: authorizedLine(owner.PublicKey()), Allowed: []string{nodeKeyText(t)}}

	dir := sinkStateDir(t, good, owner)
	st, err := loadSinkState(dir)
	if err != nil {
		t.Fatalf("a sink's state directory: %v", err)
	}
	if !keysEqual(st.owner, owner.PublicKey()) || len(st.allowed) != 1 || st.hostCert == nil || st.revocations == nil {
		t.Errorf("loaded %+v, want the owner, one allowed key, the host certificate and revocations", st)
	}

	runnerTrust := good
	runnerTrust.EgressCheckTailnetPeer = "100.64.1.2"
	if _, err := loadSinkState(sinkStateDir(t, runnerTrust, owner)); err == nil || !strings.Contains(err.Error(), "egress_check_tailnet_peer") {
		t.Errorf("a runner's trust.json: %v, want it refused over egress_check_tailnet_peer", err)
	}

	noOwner := good
	noOwner.OwnerPublicKey = ""
	if _, err := loadSinkState(sinkStateDir(t, noOwner, owner)); err == nil || !strings.Contains(err.Error(), "owner_public_key is required") {
		t.Errorf("a trust.json without the owner key: %v, want it refused", err)
	}

	if err := os.Remove(filepath.Join(dir, "host-cert.pub")); err != nil {
		t.Fatal(err)
	}
	if _, err := loadSinkState(dir); err == nil || !strings.Contains(err.Error(), "allmyram join --sink") {
		t.Errorf("no host certificate: %v, want it to say to join", err)
	}
	if _, err := loadSinkState(t.TempDir()); err == nil || !strings.Contains(err.Error(), "allmyram join --sink") {
		t.Errorf("an empty state directory: %v, want it to say to join", err)
	}
}

// A body the store cannot parse is malformed to the collector, which answers
// 400; a good one is stored under the runner's name.
func TestStoreBatchMapsMalformed(t *testing.T) {
	dir := t.TempDir()
	store, err := sink.OpenStore(sink.StoreOptions{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	handle := storeBatch(store)
	if err := handle("alpha", "metrics", []byte{0xff}); !errors.Is(err, otlplink.ErrMalformed) {
		t.Errorf("a malformed body: %v, want otlplink.ErrMalformed", err)
	}
	body, err := proto.Marshal(&metricspb.MetricsData{ResourceMetrics: []*metricspb.ResourceMetrics{{}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := handle("alpha", "metrics", body); err != nil {
		t.Fatalf("a batch: %v", err)
	}
	files, err := filepath.Glob(filepath.Join(dir, "metrics-*.jsonl"))
	if err != nil || len(files) != 1 {
		t.Fatalf("metrics files %v, %v; want one", files, err)
	}
	if b := mustReadFile(t, files[0]); !bytes.Contains(b, []byte(`"alpha"`)) {
		t.Errorf("stored %s, want it labelled alpha", b)
	}
}

func TestSinkUsage(t *testing.T) {
	code, _, errs := runCmd(t, "sink", "-h")
	if code != 0 || !strings.Contains(errs, "-state-dir") || !strings.Contains(errs, "-retention") {
		t.Errorf("sink -h: code=%d stderr=%q", code, errs)
	}
	code, _, errs = runCmd(t, "sink", "--name", "collector", "--state-dir", t.TempDir())
	if code != 2 || !strings.Contains(errs, "--dir is required") {
		t.Errorf("sink without --dir: code=%d stderr=%q", code, errs)
	}
	code, _, errs = runCmd(t, "sink", "--name", "collector", "--state-dir", t.TempDir(), "--dir", t.TempDir(), "--retention", "-1h")
	if code != 2 || !strings.Contains(errs, "--retention") {
		t.Errorf("sink with a negative retention: code=%d stderr=%q", code, errs)
	}
	code, _, errs = runCmd(t, "sink", "--name", "collector", "--state-dir", t.TempDir(), "--dir", t.TempDir())
	if code != 1 || !strings.Contains(errs, "allmyram join --sink") {
		t.Errorf("sink before joining: code=%d stderr=%q", code, errs)
	}
}
