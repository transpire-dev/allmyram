// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package warden

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestUnreachable(t *testing.T) {
	_, err := Client{Socket: filepath.Join(t.TempDir(), "absent.sock")}.Status(context.Background(), "r-0000000000000000")
	if err == nil {
		t.Fatal("status through a missing socket succeeded")
	}
	if !Unreachable(err) || !Unreachable(fmt.Errorf("start the probe job: %w", err)) {
		t.Errorf("a failed dial (%v) is not Unreachable", err)
	}
	if Unreachable(errors.New("warden: image refused")) || Unreachable(nil) {
		t.Error("an answer from the warden counts as Unreachable")
	}
}

// The runner and the Mac runner read these keys off the wire.
func TestStatusJSONKeys(t *testing.T) {
	b, err := json.Marshal(StatusResponse{Usage: Usage{MemoryPeak: 1, MemoryCurrent: 2, CPUUsec: 3}})
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]float64{"MemoryPeak": 1, "MemoryCurrent": 2, "CPUUsec": 3} {
		if got, ok := m[key]; !ok || got != want {
			t.Errorf("%s = %v (present %v) in %s, want %v at the top level", key, got, ok, b, want)
		}
	}
}

func TestRequestCount(t *testing.T) {
	for _, tc := range []struct {
		req  request
		want int
	}{
		{request{}, 0},
		{request{Create: &CreateRequest{}}, 1},
		{request{Start: &StartRequest{}}, 1},
		{request{Healthcheck: &HealthcheckRequest{}}, 1},
		{request{Start: &StartRequest{}, Healthcheck: &HealthcheckRequest{}}, 2},
		{request{Create: &CreateRequest{}, Stop: &StopRequest{}, Status: &StatusRequest{}, Start: &StartRequest{}, Healthcheck: &HealthcheckRequest{}}, 5},
		{request{Artifacts: &ArtifactsRequest{}}, 1},
		{request{Stop: &StopRequest{}, Artifacts: &ArtifactsRequest{}}, 2},
		{request{RemoveLogs: &RemoveLogsRequest{}}, 1},
		{request{Stop: &StopRequest{}, RemoveLogs: &RemoveLogsRequest{}}, 2},
		{request{Dial: &DialRequest{}}, 1},
		{request{DialCheck: &DialCheckRequest{}}, 1},
		{request{Dial: &DialRequest{}, DialCheck: &DialCheckRequest{}}, 2},
	} {
		if got := tc.req.count(); got != tc.want {
			t.Errorf("%+v: count %d, want %d", tc.req, got, tc.want)
		}
	}
}

// answerOnce serves one connection on a fresh socket, reading a request and
// answering with resp, and returns a client for it and the request it read.
func answerOnce(t *testing.T, resp any) (Client, <-chan request) {
	t.Helper()
	// A short path: the temp dir can be too long for a unix socket's name.
	dir, err := os.MkdirTemp("", "wd")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "s")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	got := make(chan request, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		var req request
		if json.NewDecoder(conn).Decode(&req) == nil {
			got <- req
			_ = json.NewEncoder(conn).Encode(resp)
		}
	}()
	return Client{Socket: sock}, got
}

// A refusal of Start or Healthcheck reaches the caller as an *Error that
// keeps the warden's detail.
func TestClientStartAndHealthcheckRefusals(t *testing.T) {
	client, sent := answerOnce(t, StartResponse{Error: "warden: run r-1 has no pod sandbox", Detail: "the run's sandbox is gone"})
	err := client.Start(context.Background(), StartRequest{RunID: "r-1", Container: "main"})
	var werr *Error
	if !errors.As(err, &werr) || werr.Detail != "the run's sandbox is gone" || werr.Error() != "warden: run r-1 has no pod sandbox" {
		t.Errorf("Start: err = %#v", err)
	}
	if req := <-sent; req.Start == nil || req.Start.Container != "main" || req.count() != 1 {
		t.Errorf("Start sent %+v", req)
	}

	client, sent = answerOnce(t, HealthcheckResponse{LogTail: "tail", Error: "cri: exec could not run the command", Detail: `service "db"'s healthcheck could not run in its image`})
	resp, err := client.Healthcheck(context.Background(), HealthcheckRequest{RunID: "r-1", Service: "db"})
	if !errors.As(err, &werr) || werr.Detail != `service "db"'s healthcheck could not run in its image` || resp.LogTail != "tail" {
		t.Errorf("Healthcheck = %+v, %#v", resp, err)
	}
	if req := <-sent; req.Healthcheck == nil || req.Healthcheck.Service != "db" || req.count() != 1 {
		t.Errorf("Healthcheck sent %+v", req)
	}

	client, _ = answerOnce(t, HealthcheckResponse{Output: "no response", Healthy: false})
	if resp, err := client.Healthcheck(context.Background(), HealthcheckRequest{RunID: "r-1", Service: "db"}); err != nil || resp.Output != "no response" {
		t.Errorf("an unhealthy check: %+v, %v; want no error", resp, err)
	}
}

// Artifacts sends one ArtifactsRequest and returns the warden's response; a
// refusal comes back as an *Error with the warden's detail beside it.
func TestArtifactsRoundTrip(t *testing.T) {
	want := ArtifactsResponse{Files: 3, PlaintextBytes: 1234, Skipped: 1}
	client, sent := answerOnce(t, want)
	r := ArtifactsRequest{RunID: "r-0123456789abcdef", Recipient: "ssh-ed25519 AAAA test"}
	got, err := client.Artifacts(context.Background(), r)
	if err != nil || got != want {
		t.Errorf("Artifacts = %+v, %v; want %+v", got, err, want)
	}
	if req := <-sent; req.Artifacts == nil || *req.Artifacts != r || req.count() != 1 {
		t.Errorf("Artifacts sent %+v", req)
	}

	client, _ = answerOnce(t, ArtifactsResponse{NotKept: "artifacts over 1 GiB, not kept"})
	if got, err := client.Artifacts(context.Background(), r); err != nil || got.NotKept != "artifacts over 1 GiB, not kept" {
		t.Errorf("Artifacts not kept = %+v, %v; want NotKept and no error", got, err)
	}

	client, _ = answerOnce(t, ArtifactsResponse{Error: "warden: run r-1 has no artifacts directory", Detail: "the run's artifacts directory is gone"})
	_, err = client.Artifacts(context.Background(), ArtifactsRequest{RunID: "r-1", Discard: true})
	var werr *Error
	if !errors.As(err, &werr) || werr.Error() != "warden: run r-1 has no artifacts directory" || werr.Detail != "the run's artifacts directory is gone" {
		t.Errorf("Artifacts refusal: err = %#v", err)
	}
}

// RemoveLogs sends one RemoveLogsRequest; a refusal comes back as an *Error
// with the warden's detail.
func TestRemoveLogsRoundTrip(t *testing.T) {
	client, sent := answerOnce(t, RemoveLogsResponse{})
	if err := client.RemoveLogs(context.Background(), "r-0123456789abcdef"); err != nil {
		t.Errorf("RemoveLogs: %v", err)
	}
	if req := <-sent; req.RemoveLogs == nil || req.RemoveLogs.RunID != "r-0123456789abcdef" || req.count() != 1 {
		t.Errorf("RemoveLogs sent %+v", req)
	}

	client, _ = answerOnce(t, RemoveLogsResponse{Error: "warden: run r-1 still has pod sandbox p", Detail: "the run's sandbox is still there; stop it first"})
	err := client.RemoveLogs(context.Background(), "r-1")
	var werr *Error
	if !errors.As(err, &werr) || werr.Error() != "warden: run r-1 still has pod sandbox p" || werr.Detail != "the run's sandbox is still there; stop it first" {
		t.Errorf("RemoveLogs refusal: err = %#v", err)
	}
}

// A warden that takes the request and never answers fails the check: a Mac's
// VM is held while the runner waits for it.
func TestDialCheckGivesUpOnASilentWarden(t *testing.T) {
	old := dialCheckTimeout
	dialCheckTimeout = 50 * time.Millisecond
	t.Cleanup(func() { dialCheckTimeout = old })
	dir, err := os.MkdirTemp("/tmp", "wdn") // t.TempDir is too long for a unix socket on macOS
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	l, err := net.Listen("unix", filepath.Join(dir, "s"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	asked := make(chan bool, 1)
	go func() {
		conn, err := l.Accept()
		if err != nil {
			asked <- false
			return
		}
		defer conn.Close()
		var r request
		asked <- json.NewDecoder(conn).Decode(&r) == nil && r.DialCheck != nil
		_, _ = conn.Read(make([]byte, 1)) // until the client hangs up
	}()
	done := make(chan error, 1)
	go func() { done <- Client{Socket: l.Addr().String()}.DialCheck(context.Background()) }()
	deadline := time.After(5 * time.Second)
	select {
	case err := <-done:
		// The socket's deadline and the context's are the same moment;
		// either may be the one reported.
		if !errors.Is(err, os.ErrDeadlineExceeded) && !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("DialCheck = %v, want a timeout", err)
		}
	case <-deadline:
		t.Fatal("DialCheck still waits")
	}
	select {
	case ok := <-asked:
		if !ok {
			t.Error("the warden was not asked for a DialCheck")
		}
	case <-deadline:
		t.Fatal("DialCheck returned without connecting to the warden")
	}
}
