// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/tailscale/tailcat"
	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"
	"golang.org/x/crypto/ssh"
	"google.golang.org/protobuf/proto"

	"allmyram.org/internal/hoard"
	"allmyram.org/internal/hosttrust"
	"allmyram.org/internal/otlplink"
	"allmyram.org/internal/runner"
	"allmyram.org/internal/sink"
	"allmyram.org/internal/sink/sinktest"
	"allmyram.org/internal/sinkquery"
	"allmyram.org/internal/sshsrv"
	"allmyram.org/internal/telemetry"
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
	addr        string
	auth        ssh.Signer
	clientKey   ssh.PublicKey
	client      *ssh.Client
	log         syncBuffer
	hub         *sink.Hub // fed by the stores openStore returns
}

// noQueries is a queryFunc for tests that ask no queries.
func noQueries(context.Context, sinkquery.Request) ([]byte, error) {
	return nil, errors.New("this test asks no queries")
}

func newSinkSSH(t *testing.T, query queryFunc, limits queryLimits) *sinkSSH {
	t.Helper()
	s := &sinkSSH{t: t, runnersPath: filepath.Join(t.TempDir(), "runners.json"), dials: newDialRecorder()}
	owner := trusttest.Ed25519Signer(t)
	day, _, err := trust.NewDayKey(owner, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	hostKey := trusttest.HybridSigner(t)
	hostCert, err := day.SignHost(hostKey.PublicKey(), "collector", trust.RoleSink, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	log := slog.New(slog.NewTextHandler(&s.log, nil))
	pool := &sink.Pool{Dial: s.dials.dial, Handle: func(string, string, []byte) error { return nil }, Log: log}
	s.hub = sink.NewHub(sink.HubOptions{Log: log})
	srv, err := sshsrv.NewServer(sshsrv.Config{
		Role: trust.RoleSink, Name: "collector", Owner: owner.PublicKey(), HostKey: hostKey, HostCert: hostCert,
		Revocations: trust.NewRevocations(owner.PublicKey()), Store: trusttest.DiscardStore{},
		Commands:   sinkCommands(ctx, s.runnersPath, pool, s.hub, log, query, limits),
		OneAtATime: sinkOneAtATime,
		Log:        log,
	})
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s.addr = ln.Addr().String()
	var served sync.WaitGroup
	t.Cleanup(func() {
		ln.Close()
		cancel()
		served.Wait()
		pool.Set(ctx, nil)
	})
	served.Go(func() { s.hub.Run(ctx) })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			served.Go(func() { srv.ServeConn(ctx, c) })
		}
	}()

	clientKey := trusttest.HybridSigner(t)
	approval, err := trust.SignApproval(owner, clientKey.PublicKey())
	if err != nil {
		t.Fatal(err)
	}
	cert, err := day.SignClient(clientKey.PublicKey(), approval, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if s.auth, err = ssh.NewCertSigner(cert, clientKey); err != nil {
		t.Fatal(err)
	}
	s.clientKey = clientKey.PublicKey()
	s.client = s.connect()
	return s
}

// connect opens another connection to the sink, closed when the test ends.
func (s *sinkSSH) connect() *ssh.Client {
	s.t.Helper()
	c, err := ssh.Dial("tcp", s.addr, &ssh.ClientConfig{
		HostKeyAlgorithms: []string{ssh.CertAlgoMLDSA87P384},
		User:              trust.ClientPrincipal,
		Auth:              []ssh.AuthMethod{ssh.PublicKeys(s.auth)},
		HostKeyCallback:   ssh.InsecureIgnoreHostKey(),
		Timeout:           5 * time.Second,
	})
	if err != nil {
		s.t.Fatal(err)
	}
	s.t.Cleanup(func() { c.Close() })
	return c
}

// run runs command with stdin on the sink and returns its output and exit status.
func (s *sinkSSH) run(command string, stdin []byte) (stdout, stderr string, status int) {
	s.t.Helper()
	stdout, stderr, status, err := runOn(s.client, command, stdin)
	if err != nil {
		s.t.Fatal(err)
	}
	return stdout, stderr, status
}

// runOn runs command with stdin over c. It does not touch a testing.T, so
// a test's goroutines can call it.
func runOn(c *ssh.Client, command string, stdin []byte) (stdout, stderr string, status int, err error) {
	sess, err := c.NewSession()
	if err != nil {
		return "", "", 0, err
	}
	defer sess.Close()
	var out, errb strings.Builder
	sess.Stdin = bytes.NewReader(stdin)
	sess.Stdout, sess.Stderr = &out, &errb
	err = sess.Run(command)
	if ee, ok := errors.AsType[*ssh.ExitError](err); ok {
		return out.String(), errb.String(), ee.ExitStatus(), nil
	}
	if err != nil {
		return "", "", 0, err
	}
	return out.String(), errb.String(), 0, nil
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
	t.Parallel()
	s := newSinkSSH(t, noQueries, sinkQueryLimits)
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
	t.Parallel()
	s := newSinkSSH(t, noQueries, sinkQueryLimits)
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

// The sink starts from its own trust.json: one without the owner key is
// refused, and a state directory without a host certificate has not joined.
func TestSinkLoadsItsState(t *testing.T) {
	t.Parallel()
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

	noOwner := good
	noOwner.OwnerPublicKey = ""
	if _, err := loadSinkState(sinkStateDir(t, noOwner, owner)); err == nil || !strings.Contains(err.Error(), "owner_public_key is required") {
		t.Errorf("a trust.json without the owner key: %v, want it refused", err)
	}

	if err := os.Remove(filepath.Join(dir, "host-cert.pub")); err != nil {
		t.Fatal(err)
	}
	if _, err := loadSinkState(dir); err == nil || !strings.Contains(err.Error(), "`sudo allmyram-warden install --role sink --name NAME --join` (`allmyram install --role sink --name NAME --join` on a Mac)") {
		t.Errorf("no host certificate: %v, want it to say to join", err)
	}
	if _, err := loadSinkState(t.TempDir()); err == nil || !strings.Contains(err.Error(), "`sudo allmyram-warden install --role sink --name NAME --join` (`allmyram install --role sink --name NAME --join` on a Mac)") {
		t.Errorf("an empty state directory: %v, want it to say to join", err)
	}
}

// A body the store cannot parse is malformed to the collector, which answers
// 400; a good one is stored under the runner's name.
func TestStoreBatchMapsMalformed(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
	code, _, errs := runCmd(t, "sink", "-h")
	if code != 0 || !strings.Contains(errs, "-state-dir") || !strings.Contains(errs, "-retention") || !strings.Contains(errs, "-duckdb") {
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
	if code != 1 || !strings.Contains(errs, "`sudo allmyram-warden install --role sink --name NAME --join` (`allmyram install --role sink --name NAME --join` on a Mac)") {
		t.Errorf("sink before joining: code=%d stderr=%q", code, errs)
	}
}

// fakeQuery is a queryFunc that records the requests it is asked and how
// many it is answering at once. Until release is closed or sent to, each
// call waits there (if block is set) before answering.
type fakeQuery struct {
	answer  []byte
	block   bool
	release chan struct{}
	entered chan struct{}

	mu     sync.Mutex
	asked  []sinkquery.Request
	inside int
	most   int
}

func newFakeQuery(answer string, block bool) *fakeQuery {
	return &fakeQuery{answer: []byte(answer), block: block, release: make(chan struct{}), entered: make(chan struct{}, 8)}
}

func (f *fakeQuery) run(ctx context.Context, req sinkquery.Request) ([]byte, error) {
	f.mu.Lock()
	f.asked = append(f.asked, req)
	f.inside++
	f.most = max(f.most, f.inside)
	f.mu.Unlock()
	defer func() {
		f.mu.Lock()
		f.inside--
		f.mu.Unlock()
	}()
	f.entered <- struct{}{}
	if f.block {
		<-f.release
	}
	return f.answer, nil
}

func (f *fakeQuery) requests() []sinkquery.Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.asked)
}

func (f *fakeQuery) counts() (inside, most int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.inside, f.most
}

func (f *fakeQuery) waitEntered(t *testing.T, why string) {
	t.Helper()
	select {
	case <-f.entered:
	case <-time.After(5 * time.Second):
		t.Fatalf("the query func was not called: %s", why)
	}
}

func (f *fakeQuery) staysOut(t *testing.T, why string) {
	t.Helper()
	select {
	case <-f.entered:
		t.Fatalf("the query func was called: %s", why)
	case <-time.After(200 * time.Millisecond):
	}
}

// queryResult is one query's outcome, run from a goroutine.
type queryResult struct {
	stdout, stderr string
	status         int
	err            error
}

func startQuery(c *ssh.Client, command string) <-chan queryResult {
	done := make(chan queryResult, 1)
	go func() {
		var r queryResult
		r.stdout, r.stderr, r.status, r.err = runOn(c, command, nil)
		done <- r
	}()
	return done
}

func waitQuery(t *testing.T, done <-chan queryResult) queryResult {
	t.Helper()
	select {
	case r := <-done:
		if r.err != nil {
			t.Fatal(r.err)
		}
		return r
	case <-time.After(10 * time.Second):
		t.Fatal("the query did not end")
		return queryResult{}
	}
}

// oneLine fails t unless s is exactly one line, and returns it.
func oneLine(t *testing.T, what, s string) string {
	t.Helper()
	line, ok := strings.CutSuffix(s, "\n")
	if !ok || strings.Contains(line, "\n") {
		t.Errorf("%s: stderr %q, want exactly one line", what, s)
	}
	return line
}

// query answers with what the func returned, which gets the parsed
// request: arguments from the command line, run IDs from stdin.
func TestQueryCommandRunsTheQuery(t *testing.T) {
	t.Parallel()
	f := newFakeQuery(`{"a":1}`+"\n", false)
	s := newSinkSSH(t, f.run, sinkQueryLimits)

	out, errs, status := s.run("query usage 24", nil)
	if status != 0 || out != `{"a":1}`+"\n" || errs != "" {
		t.Errorf("query usage 24: status %d stdout %q stderr %q", status, out, errs)
	}
	ids := []string{"r-0000000000000001", "r-00000000000000ab"}
	if _, errs, status := s.run("query runs 48", []byte(strings.Join(ids, "\n")+"\n")); status != 0 {
		t.Errorf("query runs 48: status %d stderr %q", status, errs)
	}
	want := []sinkquery.Request{{Name: "usage", Hours: 24}, {Name: "runs", Hours: 48, RunIDs: ids}}
	if got := f.requests(); !reflect.DeepEqual(got, want) {
		t.Errorf("requests = %+v, want %+v", got, want)
	}
}

// Arguments that do not parse are refused before the func is called, with
// Parse's one line.
func TestQueryCommandRefusesBadArguments(t *testing.T) {
	t.Parallel()
	f := newFakeQuery("", false)
	s := newSinkSSH(t, f.run, sinkQueryLimits)
	for _, c := range []struct{ command, stdin string }{
		{"query", ""},
		{"query nope", ""},
		{"query runs", "r-123\n"},
	} {
		out, errs, status := s.run(c.command, []byte(c.stdin))
		if line := oneLine(t, c.command, errs); status != 1 || out != "" || !strings.HasPrefix(line, "query: ") {
			t.Errorf("%s: status %d stdout %q stderr %q, want 1 and one line starting query: ", c.command, status, out, errs)
		}
	}
	if got := f.requests(); len(got) != 0 {
		t.Errorf("the func was asked %+v", got)
	}
}

// A sink with no DuckDB says so, in one line, and names the flag.
func TestQueryCommandWithoutDuckDB(t *testing.T) {
	t.Parallel()
	q := &sink.Querier{Dir: t.TempDir(), DuckDB: filepath.Join(t.TempDir(), "no-duckdb")}
	query := func(ctx context.Context, req sinkquery.Request) ([]byte, error) {
		out, err := q.Run(ctx, req)
		if !errors.Is(err, sink.ErrNoDuckDB) {
			t.Errorf("the Querier answered %v, want ErrNoDuckDB", err)
		}
		return out, err
	}
	s := newSinkSSH(t, query, sinkQueryLimits)
	out, errs, status := s.run("query runners", nil)
	line := oneLine(t, "query runners", errs)
	if status != 1 || out != "" || !strings.HasPrefix(line, "query: ") ||
		!strings.Contains(line, "DuckDB is not installed") || !strings.Contains(line, "--duckdb") {
		t.Errorf("query without DuckDB: status %d stdout %q stderr %q", status, out, errs)
	}
}

// At most sink.MaxConcurrentQueries queries run at once across the sink's
// connections; the next starts when one ends.
func TestQueryCommandLimitsConcurrency(t *testing.T) {
	t.Parallel()
	f := newFakeQuery("", true)
	s := newSinkSSH(t, f.run, sinkQueryLimits)
	var done []<-chan queryResult
	for range 3 {
		done = append(done, startQuery(s.connect(), "query runners"))
	}
	f.waitEntered(t, "the first query")
	f.waitEntered(t, "the second query")
	f.staysOut(t, "a third query while two run")
	f.release <- struct{}{}
	f.waitEntered(t, "the third query once one ended")
	close(f.release)
	for _, d := range done {
		if r := waitQuery(t, d); r.status != 0 {
			t.Errorf("a query: status %d stderr %q", r.status, r.stderr)
		}
	}
	if _, most := f.counts(); most != sink.MaxConcurrentQueries {
		t.Errorf("at most %d queries ran at once, want %d", most, sink.MaxConcurrentQueries)
	}
}

// The sink says it is busy before the laptop stops waiting for it, so a
// busy sink is not taken for one that is asleep or off.
func TestQuerySlotWaitEndsBeforeTheLaptopGivesUp(t *testing.T) {
	t.Parallel()
	if sink.QuerySlotWait != 3*time.Second {
		t.Errorf("QuerySlotWait = %v, want 3s", sink.QuerySlotWait)
	}
	if sink.QuerySlotWait >= hoard.SinkBudget || sink.QuerySlotWait >= sink.QueryTimeLimit {
		t.Errorf("QuerySlotWait %v, want it under the laptop's budget %v and the query's limit %v",
			sink.QuerySlotWait, hoard.SinkBudget, sink.QueryTimeLimit)
	}
	if sinkQueryLimits != (queryLimits{slotWait: sink.QuerySlotWait, whole: sink.QueryTimeLimit}) {
		t.Errorf("the sink serves queries with %+v", sinkQueryLimits)
	}
}

// A query that cannot get a slot within the slot wait says the sink is
// busy, though the query's whole limit is longer.
func TestQueryCommandSaysBusy(t *testing.T) {
	t.Parallel()
	f := newFakeQuery("", true)
	s := newSinkSSH(t, f.run, queryLimits{slotWait: 200 * time.Millisecond, whole: sink.QueryTimeLimit})
	held := []<-chan queryResult{startQuery(s.connect(), "query runners"), startQuery(s.connect(), "query runners")}
	f.waitEntered(t, "the first query")
	f.waitEntered(t, "the second query")

	start := time.Now()
	r := waitQuery(t, startQuery(s.connect(), "query active"))
	line := oneLine(t, "a third query", r.stderr)
	if r.status != 1 || line != "query: the sink is busy with other queries; try again" {
		t.Errorf("a third query: status %d stderr %q, want 1 saying the sink is busy", r.status, r.stderr)
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Errorf("the busy answer took %v, want under 2s", took)
	}
	close(f.release)
	for _, d := range held {
		waitQuery(t, d)
	}
}

// A query still running when the limit ends is stopped and says so.
func TestQueryCommandTimeLimit(t *testing.T) {
	t.Parallel()
	query := func(ctx context.Context, req sinkquery.Request) ([]byte, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	s := newSinkSSH(t, query, queryLimits{slotWait: sink.QuerySlotWait, whole: 200 * time.Millisecond})
	out, errs, status := s.run("query runners", nil)
	line := oneLine(t, "query runners", errs)
	if status != 1 || out != "" || line != "query runners: took longer than 200ms, so the sink stopped it" {
		t.Errorf("a slow query: status %d stdout %q stderr %q", status, out, errs)
	}
}

// A query that waited for a slot runs only for what is left of its whole
// limit: the wait and the run share it.
func TestQueryWaitCountsAgainstTheLimit(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		slots := make(chan struct{}, sink.MaxConcurrentQueries)
		for range sink.MaxConcurrentQueries {
			slots <- struct{}{}
		}
		var left time.Duration
		query := func(ctx context.Context, req sinkquery.Request) ([]byte, error) {
			deadline, _ := ctx.Deadline()
			left = time.Until(deadline)
			<-ctx.Done()
			return nil, ctx.Err()
		}
		var err error
		done := make(chan struct{})
		go func() {
			defer close(done)
			_, err = runQuery(context.Background(), slots, query, sinkquery.Request{Name: sinkquery.Active},
				queryLimits{slotWait: 5 * time.Second, whole: time.Second})
		}()
		time.Sleep(500 * time.Millisecond)
		<-slots // one query ends
		<-done
		if left != 500*time.Millisecond {
			t.Errorf("after 500ms waiting for a slot the query had %v left; want 500ms", left)
		}
		if err == nil || err.Error() != "query active: took longer than 1s, so the sink stopped it" {
			t.Errorf("runQuery = %v; want it to say it took longer than 1s", err)
		}
	})
}

// Each query is logged with its name, the client and how long it took, and
// never with the run IDs it asked about.
func TestQueryCommandLogsTheQuery(t *testing.T) {
	t.Parallel()
	f := newFakeQuery("", false)
	s := newSinkSSH(t, f.run, sinkQueryLimits)
	id := "r-00000000000000cd"
	if _, errs, status := s.run("query runs", []byte(id+"\n")); status != 0 {
		t.Fatalf("query runs: status %d stderr %q", status, errs)
	}
	var found bool
	for line := range strings.Lines(s.log.String()) {
		if strings.Contains(line, "query=runs") {
			found = true
			if !strings.Contains(line, ssh.FingerprintSHA256(s.clientKey)) || !strings.Contains(line, "took=") {
				t.Errorf("log line %q, want the client's key ID and a duration", line)
			}
		}
	}
	if !found {
		t.Errorf("no log line names the query:\n%s", s.log.String())
	}
	if strings.Contains(s.log.String(), id) {
		t.Errorf("the log holds the run ID:\n%s", s.log.String())
	}
}

// Over SSH, with a real Querier and DuckDB, runners answers from the
// telemetry directory.
func TestQueryOverSSHWithDuckDB(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	store, err := sink.OpenStore(sink.StoreOptions{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	h := telemetry.Heartbeat{At: time.Now().Add(-10 * time.Second), Uptime: time.Hour, Hoardable: 8 << 30, IdleCores: 2}
	if err := store.Append("alpha", "metrics", telemetry.HeartbeatMetrics(telemetry.Resource{Runner: "alpha"}, h)); err != nil {
		t.Fatal(err)
	}
	q := &sink.Querier{Dir: dir, DuckDB: sinktest.DuckDB(t)}
	s := newSinkSSH(t, q.Run, sinkQueryLimits)
	out, errs, status := s.run("query runners", nil)
	if status != 0 || errs != "" {
		t.Fatalf("query runners: status %d stderr %q", status, errs)
	}
	rows, err := sinkquery.Decode[sinkquery.Runner]([]byte(out))
	if err != nil || len(rows) != 1 || rows[0].Runner != "alpha" {
		t.Errorf("query runners = %+v, %v; want one row for alpha\n%s", rows, err, out)
	}
}

// Over SSH, a query that finds no rows answers with no bytes, so a reader
// that parses each line never meets a blank one.
func TestQueryOverSSHWithNoRowsAnswersNothing(t *testing.T) {
	t.Parallel()
	q := &sink.Querier{Dir: t.TempDir(), DuckDB: sinktest.DuckDB(t)}
	s := newSinkSSH(t, q.Run, sinkQueryLimits)
	for _, cmd := range []string{"query active", "query runners"} {
		out, errs, status := s.run(cmd, nil)
		if status != 0 || out != "" || errs != "" {
			t.Errorf("%s: status %d stdout %q stderr %q; want success and nothing", cmd, status, out, errs)
		}
	}
	out, errs, status := s.run("query runs", []byte("r-0000000000000001\n"))
	if status != 0 || out != "" || errs != "" {
		t.Errorf("query runs with an unknown ID: status %d stdout %q stderr %q; want success and nothing", status, out, errs)
	}
}

// The sink warns once at start, naming --duckdb, when it cannot find
// DuckDB, and keeps going; with DuckDB it says nothing.
func TestSinkWarnsWhenDuckDBIsMissing(t *testing.T) {
	t.Parallel()
	var logged syncBuffer
	log := slog.New(slog.NewTextHandler(&logged, nil))
	warnIfNoDuckDB(log, &sink.Querier{Dir: t.TempDir(), DuckDB: filepath.Join(t.TempDir(), "no-duckdb")})
	lines := slices.Collect(strings.Lines(logged.String()))
	if len(lines) != 1 || !strings.Contains(lines[0], "level=WARN") || !strings.Contains(lines[0], "--duckdb") {
		t.Errorf("without DuckDB the sink logged %q, want one warning naming --duckdb", lines)
	}

	logged.take()
	warnIfNoDuckDB(log, &sink.Querier{Dir: t.TempDir(), DuckDB: sinktest.DuckDB(t)})
	if got := logged.String(); got != "" {
		t.Errorf("with DuckDB the sink logged %q, want nothing", got)
	}
}

// openStore opens a store over dir that feeds s's hub, as serveSink's does.
func (s *sinkSSH) openStore(dir string) *sink.Store {
	s.t.Helper()
	store, err := sink.OpenStore(sink.StoreOptions{Dir: dir, Hub: s.hub})
	if err != nil {
		s.t.Fatal(err)
	}
	return store
}

// heartbeatBody is a metrics batch holding a heartbeat of runner at at,
// listing runs runs.
func heartbeatBody(runner string, at time.Time, runs int) []byte {
	h := telemetry.Heartbeat{At: at, Uptime: time.Hour, Hoardable: 8 << 30, IdleCores: 2}
	for i := range runs {
		h.Runs = append(h.Runs, telemetry.RunGauge{RunID: fmt.Sprintf("r-%016x", i+1), Memory: 1 << 20, CPU: time.Second})
	}
	return telemetry.HeartbeatMetrics(telemetry.Resource{Runner: runner}, h)
}

// appendHeartbeat stores a heartbeat of runner at at, listing runs runs.
func appendHeartbeat(t *testing.T, store *sink.Store, runner string, at time.Time, runs int) {
	t.Helper()
	if err := store.Append(runner, "metrics", heartbeatBody(runner, at, runs)); err != nil {
		t.Fatal(err)
	}
}

// following is one follow session whose stdout lines arrive on lines.
type following struct {
	sess   *ssh.Session
	lines  chan string
	stderr strings.Builder
}

// startFollow runs follow over c and reads its lines as they come.
func startFollow(t *testing.T, c *ssh.Client) *following {
	t.Helper()
	sess, err := c.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sess.Close() })
	f := &following{sess: sess, lines: make(chan string, 16)}
	sess.Stderr = &f.stderr
	out, err := sess.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := sess.Start(sinkquery.FollowCommand); err != nil {
		t.Fatal(err)
	}
	go func() {
		defer close(f.lines)
		sc := bufio.NewScanner(out)
		sc.Buffer(nil, sinkquery.MaxFollowLineBytes)
		for sc.Scan() {
			f.lines <- sc.Text()
		}
	}()
	return f
}

// next returns the follower's next line, decoded.
func (f *following) next(t *testing.T) sinkquery.FollowLine {
	t.Helper()
	select {
	case line, ok := <-f.lines:
		if !ok {
			t.Fatal("the follow stream ended")
		}
		l, err := sinkquery.DecodeFollowLine([]byte(line))
		if err != nil {
			t.Fatalf("%v: %q", err, line)
		}
		return l
	case <-time.After(5 * time.Second):
		t.Fatal("no follow line within 5s")
	}
	panic("unreachable")
}

// waitLog waits until the sink's log holds a line with every one of want.
func (s *sinkSSH) waitLog(want ...string) {
	s.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		for line := range strings.Lines(s.log.String()) {
			if !slices.ContainsFunc(want, func(w string) bool { return !strings.Contains(line, w) }) {
				return
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	s.t.Fatalf("no log line holds all of %q:\n%s", want, s.log.String())
}

// follow's first line is a snapshot; a heartbeat the store then appends is
// its next line.
func TestFollowOverSSH(t *testing.T) {
	t.Parallel()
	s := newSinkSSH(t, noQueries, sinkQueryLimits)
	store := s.openStore(t.TempDir())
	f := startFollow(t, s.client)
	if l := f.next(t); l.Type != sinkquery.FollowSnapshot {
		t.Fatalf("first line is a %s, want a snapshot", l.Type)
	}
	at := time.Now().UTC()
	appendHeartbeat(t, store, "alpha", at, 1)
	l := f.next(t)
	if l.Type != sinkquery.FollowHeartbeat || l.Heartbeat.Runner != "alpha" || l.Heartbeat.Time.UnixNano() != at.UnixNano() {
		t.Fatalf("next line = %+v, want alpha's heartbeat at %v", l, at)
	}
	s.waitLog("follower joined", "client=")
}

func TestFollowTakesNoArguments(t *testing.T) {
	t.Parallel()
	s := newSinkSSH(t, noQueries, sinkQueryLimits)
	out, errs, status := s.run("follow x", nil)
	if status != 1 || out != "" || errs != "usage: follow\n" {
		t.Errorf("follow x: status %d stdout %q stderr %q; want 1 and usage: follow", status, out, errs)
	}
}

// With eight followers, the ninth is refused at once, in words.
func TestFollowNinthIsRefusedOverSSH(t *testing.T) {
	t.Parallel()
	s := newSinkSSH(t, noQueries, sinkQueryLimits)
	for range sinkquery.MaxFollowers {
		if l := startFollow(t, s.client).next(t); l.Type != sinkquery.FollowSnapshot {
			t.Fatalf("a follower's first line is a %s, want a snapshot", l.Type)
		}
	}
	out, errs, status := s.run("follow", nil)
	if status != 1 || out != "" || errs != sinkquery.ErrTooManyFollowers.Error()+"\n" {
		t.Errorf("the ninth follow: status %d stdout %q stderr %q; want 1 and %q", status, out, errs, sinkquery.ErrTooManyFollowers)
	}
	s.waitLog("follower refused", sinkquery.ErrTooManyFollowers.Error())
}

// A follower that never reads is dropped without making the store wait, and
// its session ends.
func TestFollowerThatNeverReadsIsDroppedOverSSH(t *testing.T) {
	t.Parallel()
	s := newSinkSSH(t, noQueries, sinkQueryLimits)
	store := s.openStore(t.TempDir())
	sess, err := s.client.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()
	// Taken and never read, so the client opens no more of its window once
	// the first 2 MiB arrive.
	if _, err := sess.StdoutPipe(); err != nil {
		t.Fatal(err)
	}
	if err := sess.Start(sinkquery.FollowCommand); err != nil {
		t.Fatal(err)
	}
	s.waitLog("follower joined")

	// Each line lists 40 runs, about 2 KiB, so 2000 of them overfill the
	// client's 2 MiB window and then the follower's queue. A store that
	// waited for this follower would wait for good, so a second is a wide
	// enough bound; a tighter one meets the disk's own pauses, which reach
	// 50 ms on a Mac with no follower at all.
	start := time.Now().UTC()
	for i := range 2000 {
		body := heartbeatBody("alpha", start.Add(time.Duration(i)*time.Millisecond), 40)
		appended := make(chan error, 1)
		// In its own goroutine, so an append that waits for good fails the
		// test here rather than hanging it.
		go func() { appended <- store.Append("alpha", "metrics", body) }()
		select {
		case err := <-appended:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(time.Second):
			t.Fatalf("append %d took over a second; the store waited for the follower", i)
		}
	}
	ended := make(chan error, 1)
	go func() { ended <- sess.Wait() }()
	select {
	case err := <-ended:
		if _, ok := errors.AsType[*ssh.ExitMissingError](err); !ok {
			t.Errorf("the dropped follower's session ended with %v, want no exit status", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the dropped follower's session did not end within 5s")
	}
	s.waitLog("follower left", "fell behind")
}

// follow needs no DuckDB: it serves from the hub's memory.
func TestFollowWorksWithoutDuckDB(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	q := &sink.Querier{Dir: dir, DuckDB: filepath.Join(t.TempDir(), "no-duckdb")}
	s := newSinkSSH(t, q.Run, sinkQueryLimits)
	store := s.openStore(dir)
	f := startFollow(t, s.client)
	if l := f.next(t); l.Type != sinkquery.FollowSnapshot {
		t.Fatalf("first line is a %s, want a snapshot", l.Type)
	}
	appendHeartbeat(t, store, "alpha", time.Now().UTC(), 0)
	if l := f.next(t); l.Type != sinkquery.FollowHeartbeat || l.Heartbeat.Runner != "alpha" {
		t.Fatalf("next line = %+v, want alpha's heartbeat", l)
	}
}
