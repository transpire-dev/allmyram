// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package cri

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	runtimeapi "k8s.io/cri-api/pkg/apis/runtime/v1"
)

// fakeRuntime is a CRI runtime service whose ExecSync does what exec says.
type fakeRuntime struct {
	runtimeapi.UnimplementedRuntimeServiceServer
	exec func(ctx context.Context, req *runtimeapi.ExecSyncRequest) (*runtimeapi.ExecSyncResponse, error)
}

func (f *fakeRuntime) ExecSync(ctx context.Context, req *runtimeapi.ExecSyncRequest) (*runtimeapi.ExecSyncResponse, error) {
	return f.exec(ctx, req)
}

// serveRuntime serves rt on a unix socket for the rest of the test and
// returns a Client for it.
func serveRuntime(t *testing.T, rt *fakeRuntime) *Client {
	t.Helper()
	// Not t.TempDir: its path, with the test's name in it, can pass the
	// unix socket path limit of about 100 bytes.
	dir, err := os.MkdirTemp("", "cri")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "cri.sock")
	lis, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer()
	runtimeapi.RegisterRuntimeServiceServer(srv, rt)
	go srv.Serve(lis)
	t.Cleanup(srv.Stop)
	c, err := New(sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

// ExecSync tells containerd's answers apart through a real gRPC call,
// including its own wait running out while the caller still waits: the
// command ran past its timeout, and containerd was slow to say so.
func TestExecSync(t *testing.T) {
	blockUntilDone := func(ctx context.Context, _ *runtimeapi.ExecSyncRequest) (*runtimeapi.ExecSyncResponse, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	for _, tc := range []struct {
		name   string
		exec   func(context.Context, *runtimeapi.ExecSyncRequest) (*runtimeapi.ExecSyncResponse, error)
		cancel time.Duration // cancels the caller's context after this long; 0 never
		want   error         // nil: neither sentinel
		ok     bool          // ExecSync returns no error
	}{
		{name: "exits", ok: true, exec: func(_ context.Context, req *runtimeapi.ExecSyncRequest) (*runtimeapi.ExecSyncResponse, error) {
			if req.Timeout != 1 || req.ContainerId != "c1" || strings.Join(req.Cmd, " ") != "pg_isready -q" {
				return nil, status.Errorf(codes.InvalidArgument, "unexpected request %v", req)
			}
			return &runtimeapi.ExecSyncResponse{ExitCode: 3, Stdout: []byte("out"), Stderr: []byte("err")}, nil
		}},
		{name: "runtime timeout", want: ErrExecTimedOut, exec: func(context.Context, *runtimeapi.ExecSyncRequest) (*runtimeapi.ExecSyncResponse, error) {
			return nil, status.Error(codes.DeadlineExceeded, "failed to exec in container: timeout 1s exceeded: context deadline exceeded")
		}},
		{name: "cannot run", want: ErrExecCannotRun, exec: func(context.Context, *runtimeapi.ExecSyncRequest) (*runtimeapi.ExecSyncResponse, error) {
			return nil, status.Error(codes.Unknown, "failed to exec in container: OCI runtime exec failed")
		}},
		{name: "grace runs out", want: ErrExecTimedOut, exec: blockUntilDone},
		{name: "caller cancels", cancel: 100 * time.Millisecond, exec: blockUntilDone},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := serveRuntime(t, &fakeRuntime{exec: tc.exec})
			c.execGrace = 50 * time.Millisecond
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tc.cancel > 0 {
				time.AfterFunc(tc.cancel, cancel)
			}
			code, stdout, stderr, err := c.ExecSync(ctx, "c1", []string{"pg_isready", "-q"}, 500*time.Millisecond)
			if tc.ok {
				if err != nil || code != 3 || string(stdout) != "out" || string(stderr) != "err" {
					t.Errorf("ExecSync = %d, %q, %q, %v; want 3, out, err", code, stdout, stderr, err)
				}
				return
			}
			if err == nil {
				t.Fatal("ExecSync succeeded")
			}
			for _, sentinel := range []error{ErrExecTimedOut, ErrExecCannotRun} {
				if errors.Is(err, sentinel) != (sentinel == tc.want) {
					t.Errorf("ExecSync err = %v; errors.Is(%v) = %v", err, sentinel, errors.Is(err, sentinel))
				}
			}
		})
	}
}
