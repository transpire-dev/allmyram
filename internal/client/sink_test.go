// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"tailscale.com/types/key"

	"allmyram.org/internal/laptopdir"
	"allmyram.org/internal/sinkquery"
	"allmyram.org/internal/sshsrv"
	"allmyram.org/internal/trust"
)

// serveSink serves, on loopback, an sshsrv in role sink named name, with a
// host certificate from the rig's day key and commands (nil for none), and
// returns its address, its host key and its store.
func (g *rig) serveSink(name string, commands map[string]sshsrv.Handler) (string, ssh.PublicKey, *recordingStore) {
	g.t.Helper()
	hostKey := newSigner(g.t)
	cert, err := g.day.SignHost(hostKey.PublicKey(), name, trust.RoleSink, time.Now())
	if err != nil {
		g.t.Fatal(err)
	}
	store := &recordingStore{}
	srv, err := sshsrv.NewServer(sshsrv.Config{
		Role: trust.RoleSink, Name: name, Owner: g.owner.PublicKey(), HostKey: hostKey, HostCert: cert,
		Revocations: trust.NewRevocations(g.owner.PublicKey()), Store: store, Commands: commands,
	})
	if err != nil {
		g.t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		g.t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	var served sync.WaitGroup
	g.t.Cleanup(func() {
		ln.Close()
		cancel()
		served.Wait()
	})
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			served.Add(1)
			go func() {
				defer served.Done()
				srv.ServeConn(ctx, c)
			}()
		}
	}()
	return ln.Addr().String(), hostKey.PublicKey(), store
}

// A client finds a sink in client.json's sinks and checks its host
// certificate as a sink's, renewing it in that role; the same sink listed as
// a runner fails the host check.
func TestClientLoadsSinkWithSinkRole(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	addr, hostKey, store := g.serveSink("collector", nil)
	hostLine := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(hostKey)))
	err := g.laptop().UpdateConfig(func(c *laptopdir.Config) error {
		return c.AddSink("collector", laptopdir.SinkEntry{Address: addr, HostKey: hostLine, ClientNodeKey: key.NewNode().Public().String()})
	})
	if err != nil {
		t.Fatal(err)
	}

	var signedAs []trust.Role
	signHost := func(k ssh.PublicKey, name string, role trust.Role) (*ssh.Certificate, error) {
		signedAs = append(signedAs, role)
		return g.day.SignHost(k, name, role, time.Now().Add(time.Minute))
	}
	var warn strings.Builder
	c := g.clientWith("collector", Options{SignHost: signHost, Warn: &warn})
	if err := c.RenewHostCert(context.Background()); err != nil {
		t.Fatalf("renewing the sink's host certificate: %v", err)
	}
	if warn.Len() != 0 {
		t.Errorf("warnings: %s", warn.String())
	}
	if len(signedAs) != 1 || signedAs[0] != trust.RoleSink {
		t.Errorf("SignHost was asked for roles %v, want [sink]", signedAs)
	}
	store.mu.Lock()
	renewed := len(store.hostCerts)
	store.mu.Unlock()
	if renewed != 1 {
		t.Errorf("the sink saved %d host certificates, want the renewal", renewed)
	}

	// The same sink named as a runner.
	err = g.laptop().UpdateConfig(func(c *laptopdir.Config) error {
		delete(c.Sinks, "collector")
		return c.AddRunner("collector", laptopdir.RunnerEntry{Address: addr, HostKey: hostLine})
	})
	if err != nil {
		t.Fatal(err)
	}
	err = g.clientWith("collector", Options{}).SyncTrust(context.Background())
	if err == nil || !strings.Contains(err.Error(), "role") {
		t.Fatalf("a sink listed as a runner: %v, want a host check failure over its role", err)
	}
}

// A name listed as both a runner and a sink, which AddRunner and AddSink
// never write, is refused rather than guessed at.
func TestClientLoadRefusesNameInBothKinds(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	err := g.laptop().UpdateConfig(func(c *laptopdir.Config) error {
		c.Sinks = map[string]laptopdir.SinkEntry{runnerName: {Address: "127.0.0.1:1", HostKey: "x", ClientNodeKey: "y"}}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Load(g.configPath, runnerName, Options{Dial: g.dial}); err == nil || !strings.Contains(err.Error(), "both") {
		t.Fatalf("Load = %v, want a refusal of a name that is both a runner and a sink", err)
	}
}

// SendRunnerList is for a sink only, and refuses a list over what the sink
// takes; neither dials.
func TestSendRunnerListRefusals(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	addr, hostKey, _ := g.serveSink("collector", nil)
	err := g.laptop().UpdateConfig(func(c *laptopdir.Config) error {
		return c.AddSink("collector", laptopdir.SinkEntry{
			Address: addr, HostKey: strings.TrimSpace(string(ssh.MarshalAuthorizedKey(hostKey))), ClientNodeKey: key.NewNode().Public().String(),
		})
	})
	if err != nil {
		t.Fatal(err)
	}

	err = g.clientWith(runnerName, Options{}).SendRunnerList(context.Background(), nil)
	if err == nil || !strings.Contains(err.Error(), "not a sink") {
		t.Errorf("SendRunnerList to a runner = %v, want a refusal", err)
	}
	big := []ListedRunner{{Name: "a", Address: strings.Repeat("x", maxRunnerList)}}
	err = g.clientWith("collector", Options{}).SendRunnerList(context.Background(), big)
	if err == nil || !strings.Contains(err.Error(), "more than") {
		t.Errorf("SendRunnerList of %d bytes = %v, want a refusal", maxRunnerList, err)
	}
	if n := g.dials.Load(); n != 0 {
		t.Errorf("dialled %d times, want none", n)
	}
}

// Errors about a sink call it a sink.
func TestSinkErrorsNameASink(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	addr, _, _ := g.serveSink("collector", nil)
	otherKey := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(newSigner(t).PublicKey())))
	for name, entry := range map[string]laptopdir.SinkEntry{
		// A port nothing listens on, held by a listener closed at once.
		`could not reach sink "collector"`: {Address: closedAddr(t), HostKey: otherKey},
		// The sink's certificate does not certify the pinned host key.
		`sink "collector" failed its host check`: {Address: addr, HostKey: otherKey},
	} {
		err := g.laptop().UpdateConfig(func(c *laptopdir.Config) error {
			delete(c.Sinks, "collector")
			entry.ClientNodeKey = key.NewNode().Public().String()
			return c.AddSink("collector", entry)
		})
		if err != nil {
			t.Fatal(err)
		}
		err = g.clientWith("collector", Options{}).SyncTrust(context.Background())
		if err == nil || !strings.Contains(err.Error(), name) || strings.Contains(err.Error(), "runner") {
			t.Errorf("SyncTrust = %v, want an error saying %s and never runner", err, name)
		}
	}
}

// closedAddr returns a loopback address nothing listens on.
func closedAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	return addr
}

// addSinkEntry names the sink collector, at addr with hostKey, under sinks
// in client.json.
func (g *rig) addSinkEntry(addr string, hostKey ssh.PublicKey) {
	g.t.Helper()
	err := g.laptop().UpdateConfig(func(c *laptopdir.Config) error {
		return c.AddSink("collector", laptopdir.SinkEntry{
			Address: addr, HostKey: strings.TrimSpace(string(ssh.MarshalAuthorizedKey(hostKey))), ClientNodeKey: key.NewNode().Public().String(),
		})
	})
	if err != nil {
		g.t.Fatal(err)
	}
}

// querySink serves the sink collector with query as its query command (nil
// for none), names it in client.json and returns a client for it.
func (g *rig) querySink(query sshsrv.Handler) *Client {
	g.t.Helper()
	var commands map[string]sshsrv.Handler
	if query != nil {
		commands = map[string]sshsrv.Handler{"query": query}
	}
	addr, hostKey, _ := g.serveSink("collector", commands)
	g.addSinkEntry(addr, hostKey)
	return g.clientWith("collector", Options{})
}

// echoedQuery is what echoQuery answers: the words it was given and its
// standard input.
type echoedQuery struct {
	Args  []string `json:"args"`
	Stdin string   `json:"stdin"`
}

// echoQuery is a query command that answers with its arguments and standard
// input as one JSON line.
func echoQuery(_ context.Context, s sshsrv.Session) error {
	in, err := io.ReadAll(s.Stdin())
	if err != nil {
		return err
	}
	return json.NewEncoder(s.Stdout()).Encode(echoedQuery{Args: s.Args(), Stdin: string(in)})
}

const (
	queryID1 = "r-0000000000000001"
	queryID2 = "r-0000000000000002"
)

// Query sends the request's words as the query command's arguments and its
// run IDs on standard input, and returns what the sink printed.
func TestQuerySendsTheRequest(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	c := g.querySink(echoQuery)
	out, err := c.Query(context.Background(), sinkquery.Request{Name: sinkquery.Runs, Hours: 48, RunIDs: []string{queryID1, queryID2}})
	if err != nil {
		t.Fatal(err)
	}
	rows, err := sinkquery.Decode[echoedQuery](out)
	if err != nil {
		t.Fatalf("decoding %q: %v", out, err)
	}
	want := echoedQuery{Args: []string{"runs", "48"}, Stdin: queryID1 + "\n" + queryID2 + "\n"}
	if len(rows) != 1 || !slices.Equal(rows[0].Args, want.Args) || rows[0].Stdin != want.Stdin {
		t.Errorf("the sink got %+v, want %+v", rows, want)
	}
}

// A sink older than its query command answers "unknown command"; Query says
// the sink is too old, once naming it.
func TestQueryOlderSink(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	c := g.querySink(nil)
	_, err := c.Query(context.Background(), sinkquery.Request{Name: sinkquery.Runners})
	if !errors.Is(err, sinkquery.ErrUnsupported) {
		t.Fatalf("Query = %v, want sinkquery.ErrUnsupported", err)
	}
	if want := `sink "collector": the sink is too old to answer queries; upgrade it`; err.Error() != want {
		t.Errorf("Query = %q, want %q", err.Error(), want)
	}
}

// A query the sink refuses is not taken for an older sink, and its error
// carries what the sink said.
func TestQueryRefusalIsNotOldAge(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	const refusal = "query: DuckDB is not installed where the sink can run it"
	c := g.querySink(func(context.Context, sshsrv.Session) error { return errors.New(refusal) })
	_, err := c.Query(context.Background(), sinkquery.Request{Name: sinkquery.Usage, Hours: 24})
	if err == nil || errors.Is(err, sinkquery.ErrUnsupported) || !strings.Contains(err.Error(), refusal) {
		t.Fatalf("Query = %v, want an error carrying %q and not sinkquery.ErrUnsupported", err, refusal)
	}
}

// Query is for a sink only, and refuses without dialling.
func TestQueryOnARunner(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	_, err := g.clientWith(runnerName, Options{}).Query(context.Background(), sinkquery.Request{Name: sinkquery.Runners})
	if err == nil || !strings.Contains(err.Error(), "is not a sink") {
		t.Errorf("Query on a runner = %v, want a refusal", err)
	}
	if n := g.dials.Load(); n != 0 {
		t.Errorf("dialled %d times, want none", n)
	}
}

// A request that does not validate is refused before dialling.
func TestQueryInvalidRequest(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	g.addSinkEntry(closedAddr(t), newSigner(t).PublicKey())
	_, err := g.clientWith("collector", Options{}).Query(context.Background(), sinkquery.Request{Name: sinkquery.Runs, RunIDs: []string{"r-123"}})
	if err == nil {
		t.Error("Query of a bad run ID succeeded")
	}
	if n := g.dials.Load(); n != 0 {
		t.Errorf("dialled %d times, want none", n)
	}
}

// A sink that accepts the connection and never speaks holds Query no longer
// than its context.
func TestQueryDeadSink(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var held sync.WaitGroup
	t.Cleanup(func() {
		ln.Close()
		held.Wait()
	})
	held.Add(1)
	go func() {
		defer held.Done()
		var conns []net.Conn
		defer func() {
			for _, c := range conns {
				c.Close()
			}
		}()
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			conns = append(conns, c) // held open, never written to
		}
	}()
	g.addSinkEntry(ln.Addr().String(), newSigner(t).PublicKey())

	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err = g.clientWith("collector", Options{}).Query(ctx, sinkquery.Request{Name: sinkquery.Runners})
	if !errors.Is(err, context.DeadlineExceeded) || strings.Count(err.Error(), "collector") != 1 {
		t.Errorf("Query of a silent sink = %v, want context.DeadlineExceeded naming the sink once", err)
	}
	if took := time.Since(start); took > 3*time.Second {
		t.Errorf("Query took %s, want under 3s", took)
	}
}

// A sink that takes the query and does not answer in time: Query's error is
// the context's, naming the sink once, so the caller can tell a slow sink
// from a broken connection.
func TestQuerySlowSink(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	release := make(chan struct{})
	c := g.querySink(func(ctx context.Context, _ sshsrv.Session) error {
		select {
		case <-ctx.Done():
		case <-release:
		}
		return nil
	})
	t.Cleanup(func() { close(release) }) // runs before the sink's own cleanup

	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	_, err := c.Query(ctx, sinkquery.Request{Name: sinkquery.Runners})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Query of a slow sink = %v, want context.DeadlineExceeded", err)
	}
	if n := strings.Count(err.Error(), "collector"); n != 1 {
		t.Errorf("Query = %q, naming the sink %d times, want once", err.Error(), n)
	}
}

// followSink serves the sink collector with follow as its follow command
// (nil for none), names it in client.json and returns a client for it.
func (g *rig) followSink(follow sshsrv.Handler) *Client {
	g.t.Helper()
	var commands map[string]sshsrv.Handler
	if follow != nil {
		commands = map[string]sshsrv.Handler{sinkquery.FollowCommand: follow}
	}
	addr, hostKey, _ := g.serveSink("collector", commands)
	g.addSinkEntry(addr, hostKey)
	return g.clientWith("collector", Options{})
}

// followed is a Follow running aside, with the lines it was handed.
type followed struct {
	lines chan string
	done  chan error
}

// startFollow runs c.Follow aside on ctx, handing each line to lines.
func startFollow(ctx context.Context, c *Client) *followed {
	f := &followed{lines: make(chan string, 16), done: make(chan error, 1)}
	go func() {
		f.done <- c.Follow(ctx, func(b []byte) error {
			f.lines <- string(b)
			return nil
		})
	}()
	return f
}

func (f *followed) next(t *testing.T) string {
	t.Helper()
	select {
	case l := <-f.lines:
		return l
	case err := <-f.done:
		t.Fatalf("Follow ended before the next line: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("no line within 5s")
	}
	return ""
}

func (f *followed) result(t *testing.T, within time.Duration) error {
	t.Helper()
	select {
	case err := <-f.done:
		return err
	case <-time.After(within):
		t.Fatalf("Follow did not return within %s", within)
		return nil
	}
}

// Follow hands over each line the sink sends, in order and without its
// newline, until ctx ends; it then returns promptly, saying so, and leaves
// no connection or goroutine behind.
func TestFollowDeliversEachLine(t *testing.T) {
	// Not parallel: the goroutine count below is the whole process's, and tests
	// beside this one would start goroutines of their own. The testing package
	// holds the parallel tests until the others are done.
	g := newRig(t)
	handlerDone := make(chan struct{})
	c := g.followSink(func(ctx context.Context, s sshsrv.Session) error {
		defer close(handlerDone)
		if len(s.Args()) != 0 {
			return fmt.Errorf("follow got arguments %q", s.Args())
		}
		if _, err := io.WriteString(s.Stdout(), "{\"n\":1}\n{\"n\":2}\n{\"n\":3}\n"); err != nil {
			return err
		}
		<-ctx.Done()
		return nil
	})
	before := runtime.NumGoroutine()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f := startFollow(ctx, c)
	for _, want := range []string{`{"n":1}`, `{"n":2}`, `{"n":3}`} {
		if got := f.next(t); got != want {
			t.Errorf("line %q, want %q", got, want)
		}
	}
	cancel()
	err := f.result(t, 2*time.Second)
	if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), `sink "collector"`) {
		t.Errorf("Follow = %v, want context.Canceled naming the sink", err)
	}
	select {
	case <-handlerDone:
	case <-time.After(2 * time.Second):
		t.Error("the sink's follow is still running: the connection was not closed")
	}
	g.connMu.Lock()
	conns := slices.Clone(g.conns)
	g.connMu.Unlock()
	for i, conn := range conns {
		select {
		case <-conn.closed:
		default:
			t.Errorf("connection %d is still open", i)
		}
	}
	deadline := time.Now().Add(2 * time.Second)
	for runtime.NumGoroutine() > before && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if n := runtime.NumGoroutine(); n > before {
		t.Errorf("%d goroutines after Follow returned, %d before it started", n, before)
	}
}

// A sink older than its follow command answers "unknown command"; Follow
// says the sink is too old, once naming it.
func TestFollowOlderSink(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	c := g.followSink(nil)
	err := c.Follow(context.Background(), func([]byte) error { return nil })
	if !errors.Is(err, sinkquery.ErrFollowUnsupported) {
		t.Fatalf("Follow = %v, want sinkquery.ErrFollowUnsupported", err)
	}
	if want := `sink "collector": the sink is too old to follow; upgrade it`; err.Error() != want {
		t.Errorf("Follow = %q, want %q", err.Error(), want)
	}
}

// A follow the sink refuses is not taken for an older sink, and its error
// carries what the sink said.
func TestFollowRefusalCarriesTheSinksWords(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	c := g.followSink(func(context.Context, sshsrv.Session) error { return sinkquery.ErrTooManyFollowers })
	err := c.Follow(context.Background(), func([]byte) error { return nil })
	if err == nil || errors.Is(err, sinkquery.ErrFollowUnsupported) || !strings.Contains(err.Error(), sinkquery.ErrTooManyFollowers.Error()) {
		t.Fatalf("Follow = %v, want an error carrying %q and not ErrFollowUnsupported", err, sinkquery.ErrTooManyFollowers)
	}
}

// A line the caller fails ends Follow at once with the caller's error, and
// the sink's follow sees the connection go.
func TestFollowStopsWhenLineFails(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	handlerDone := make(chan struct{})
	c := g.followSink(func(ctx context.Context, s sshsrv.Session) error {
		defer close(handlerDone)
		if _, err := io.WriteString(s.Stdout(), "{}\n"); err != nil {
			return err
		}
		<-ctx.Done()
		return nil
	})
	errStop := errors.New("stop")
	done := make(chan error, 1)
	go func() { done <- c.Follow(context.Background(), func([]byte) error { return errStop }) }()
	select {
	case err := <-done:
		if !errors.Is(err, errStop) {
			t.Errorf("Follow = %v, want errStop", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Follow did not return within 5s of line failing")
	}
	select {
	case <-handlerDone:
	case <-time.After(2 * time.Second):
		t.Error("the sink's follow is still running: the connection was not closed")
	}
}

// Once ctx ends, Follow hands over no more lines, even ones it has already
// read, and says ctx ended.
func TestFollowHandsNoLineAfterCtxEnds(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	c := g.followSink(func(ctx context.Context, s sshsrv.Session) error {
		if _, err := io.WriteString(s.Stdout(), "{\"n\":1}\n{\"n\":2}\n{\"n\":3}\n"); err != nil {
			return err
		}
		<-ctx.Done()
		return nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// Lines handed over after the first would wait on a read already
	// buffered, so the first line waits for the others to arrive.
	var handed int
	err := c.Follow(ctx, func([]byte) error {
		handed++
		time.Sleep(100 * time.Millisecond)
		cancel()
		return nil
	})
	if handed != 1 {
		t.Errorf("handed over %d lines, want 1", handed)
	}
	if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), `sink "collector"`) {
		t.Errorf("Follow = %v, want context.Canceled naming the sink", err)
	}
}

// A sink that closes the follow session without an exit status, as it
// does to a follower that fell behind, gives ErrFollowClosed naming the
// sink: neither a lost connection nor a refusal.
func TestFollowSinkClosedTheStream(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	c := g.followSink(func(ctx context.Context, s sshsrv.Session) error {
		if _, err := io.WriteString(s.Stdout(), "{}\n"); err != nil {
			return err
		}
		return s.Close()
	})
	err := c.Follow(context.Background(), func([]byte) error { return nil })
	if !errors.Is(err, ErrFollowClosed) || !strings.Contains(err.Error(), `sink "collector"`) {
		t.Fatalf("Follow = %v, want ErrFollowClosed naming the sink", err)
	}
	if strings.Contains(err.Error(), "lost the connection") || errors.Is(err, sinkquery.ErrFollowUnsupported) {
		t.Errorf("Follow = %v, want neither a lost connection nor an older sink", err)
	}
}

// Follow is for a sink only, and refuses without dialling.
func TestFollowOnARunner(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	err := g.clientWith(runnerName, Options{}).Follow(context.Background(), func([]byte) error { return nil })
	if err == nil || !strings.Contains(err.Error(), "is not a sink") {
		t.Errorf("Follow on a runner = %v, want a refusal", err)
	}
	if n := g.dials.Load(); n != 0 {
		t.Errorf("dialled %d times, want none", n)
	}
}

// A line longer than the laptop reads ends the stream with an error naming
// the cap in bytes; it is neither skipped nor handed over in pieces. A line exactly
// at the cap is handed over whole.
func TestFollowLineTooLong(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	atCap := strings.Repeat("a", sinkquery.MaxFollowLineBytes)
	c := g.followSink(func(ctx context.Context, s sshsrv.Session) error {
		// It returns at once, so a Follow that took the long line would end
		// with the stream rather than wait.
		_, err := io.WriteString(s.Stdout(), atCap+"\n"+strings.Repeat("b", 2<<20)+"\n{}\n")
		return err
	})
	var got []string
	err := c.Follow(context.Background(), func(b []byte) error {
		got = append(got, string(b))
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "1048576 bytes") || !strings.Contains(err.Error(), `sink "collector"`) {
		t.Errorf("Follow = %v, want an error naming the sink and 1048576 bytes", err)
	}
	if len(got) != 1 || got[0] != atCap {
		lens := []int{}
		for _, l := range got {
			lens = append(lens, len(l))
		}
		t.Errorf("handed over lines of %v bytes, want one of %d", lens, len(atCap))
	}
}

// A sink that stops answering, keepalives included, ends Follow within
// twice the keepalive timeout, as a lost connection.
func TestFollowEndsWhenKeepalivesGoUnanswered(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	c := g.followSink(func(ctx context.Context, s sshsrv.Session) error {
		if _, err := io.WriteString(s.Stdout(), "{}\n"); err != nil {
			return err
		}
		<-ctx.Done()
		return nil
	})
	const timeout = 200 * time.Millisecond
	c.keepaliveEvery, c.keepaliveTimeout = timeout/4, timeout

	var frozeAt time.Time
	err := c.Follow(context.Background(), func([]byte) error {
		g.freeze()
		frozeAt = time.Now()
		return nil
	})
	took := time.Since(frozeAt)
	if frozeAt.IsZero() {
		t.Fatalf("Follow = %v before any line", err)
	}
	if err == nil || !strings.Contains(err.Error(), `lost the connection to sink "collector"`) {
		t.Errorf("Follow = %v, want a lost connection to the sink", err)
	}
	if took > 2*timeout {
		t.Errorf("Follow took %s after the sink went silent, want under %s", took, 2*timeout)
	}
}
