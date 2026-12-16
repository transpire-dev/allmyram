// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package serve

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"allmyram.org/internal/hoard"
)

// fakeBackend stands in for the laptop's hoard: the sink and the runners
// are the network, so every answer is set by the test. Each call is
// recorded with whether its ctx had a deadline.
type fakeBackend struct {
	health    hoard.Health
	healthErr error
	runs      hoard.RunList
	run       hoard.Run
	runSink   hoard.SinkStatus
	runErr    error
	output    hoard.Output
	outputErr error
	cancelErr error
	// block, when set, makes Output wait for it, or for its ctx to end
	// unless deaf.
	block chan struct{}
	deaf  bool
	// events are what Watch sends before it waits for its ctx to end.
	events []hoard.Event

	mu    sync.Mutex
	calls []call
}

// call is one call to the fake: its method, its arguments as words, and
// how long its ctx had left, 0 for no deadline.
type call struct {
	method string
	args   string
	left   time.Duration
	filter hoard.RunsFilter
}

func (f *fakeBackend) record(ctx context.Context, c call) {
	if d, ok := ctx.Deadline(); ok {
		c.left = time.Until(d)
	}
	f.mu.Lock()
	f.calls = append(f.calls, c)
	f.mu.Unlock()
}

// called is every call so far, in order.
func (f *fakeBackend) called() []call {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]call(nil), f.calls...)
}

func (f *fakeBackend) Health(ctx context.Context) (hoard.Health, error) {
	f.record(ctx, call{method: "Health"})
	return f.health, f.healthErr
}

func (f *fakeBackend) Runs(ctx context.Context, filter hoard.RunsFilter) hoard.RunList {
	f.record(ctx, call{method: "Runs", filter: filter})
	return f.runs
}

func (f *fakeBackend) Run(ctx context.Context, id string) (hoard.Run, hoard.SinkStatus, error) {
	f.record(ctx, call{method: "Run", args: id})
	return f.run, f.runSink, f.runErr
}

func (f *fakeBackend) Output(ctx context.Context, id string, stdout, stderr int64) (hoard.Output, error) {
	f.record(ctx, call{method: "Output", args: strings.Join([]string{id, itoa(stdout), itoa(stderr)}, " ")})
	if f.block != nil {
		done := ctx.Done()
		if f.deaf {
			done = nil
		}
		select {
		case <-f.block:
		case <-done:
			return hoard.Output{}, ctx.Err()
		}
	}
	return f.output, f.outputErr
}

func (f *fakeBackend) Cancel(ctx context.Context, id string) error {
	f.record(ctx, call{method: "Cancel", args: id})
	return f.cancelErr
}

func (f *fakeBackend) Watch(ctx context.Context, out func(hoard.Event) error, warn io.Writer) error {
	for _, e := range f.events {
		if err := out(e); err != nil {
			return err
		}
	}
	<-ctx.Done()
	return ctx.Err()
}

// served is a Server listening on loopback for one test.
type served struct {
	t      *testing.T
	ready  Ready
	base   string // http://ADDR
	client *http.Client
	cancel context.CancelFunc
	done   chan error // Serve's return
}

// serveFor starts a Server over b on 127.0.0.1 and reads its ready line.
// The test's end stops it and checks that it returned nil.
func serveFor(t *testing.T, b Backend) *served {
	t.Helper()
	ln, err := Listen("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	pr, pw := io.Pipe()
	sv := &served{t: t, cancel: cancel, done: make(chan error, 1), client: &http.Client{
		Transport: http.DefaultTransport.(*http.Transport).Clone(),
		// A redirect is an answer serve must not give: show it as it is.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
	go func() { sv.done <- New(b, "v-test", warnings(t)).Serve(ctx, ln, pw) }()
	line, err := bufio.NewReader(pr).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(line), &sv.ready); err != nil {
		t.Fatalf("ready line %q: %v", line, err)
	}
	sv.base = "http://" + sv.ready.Listen
	t.Cleanup(func() {
		sv.client.CloseIdleConnections()
		if err := sv.stop(5 * time.Second); err != nil {
			t.Error(err)
		}
	})
	return sv
}

// stop ends Serve's ctx and waits up to within for it to return; its
// error is Serve's, or one saying it did not return.
func (sv *served) stop(within time.Duration) error {
	sv.cancel()
	select {
	case err := <-sv.done:
		sv.done <- nil // a second stop sees it returned
		return err
	case <-time.After(within):
		return errors.New("Serve did not return")
	}
}

// do sends a request with the token, after edit changes it, and returns
// the status, the headers and the body.
func (sv *served) do(method, path string, edit func(*http.Request)) (int, http.Header, string) {
	sv.t.Helper()
	status, header, body, err := sv.send(method, path, edit)
	if err != nil {
		sv.t.Fatal(err)
	}
	return status, header, body
}

// send is do for a goroutine of its own: it returns its error.
func (sv *served) send(method, path string, edit func(*http.Request)) (int, http.Header, string, error) {
	req, err := http.NewRequest(method, sv.base+path, nil)
	if err != nil {
		return 0, nil, "", err
	}
	req.Header.Set("Allmyram-Token", sv.ready.Token)
	if edit != nil {
		edit(req)
	}
	resp, err := sv.client.Do(req)
	if err != nil {
		return 0, nil, "", err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, string(body), err
}

func itoa(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}

// warnings is a warn writer that fails the test on any warning: the fake
// backend's watch gives none.
func warnings(t *testing.T) io.Writer { return unexpectedWarnings{t} }

type unexpectedWarnings struct{ t *testing.T }

func (w unexpectedWarnings) Write(p []byte) (int, error) {
	w.t.Errorf("unexpected warning: %q", p)
	return len(p), nil
}
