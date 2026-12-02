// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package cri

import (
	"context"
	"errors"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// statusConfig is the shape of a verbose CRI Status's info["config"], cut
// down from containerd 1.7.24 (smaug) and 2.4.2 (the Bazzite desktop),
// which both report it this way.
const statusConfig = `{"containerd": {"defaultRuntimeName": "runc", "runtimes": {
	"runc": {"runtimeType": "io.containerd.runc.v2"},
	"runsc-gpu": {"runtimeType": "io.containerd.runsc.v1", "options": {"ConfigPath": "/etc/containerd/runsc-gpu.toml"}}
}}}`

func TestRuntimeTypeFromInfo(t *testing.T) {
	info := map[string]string{"config": statusConfig}
	for handler, want := range map[string]string{"runc": "io.containerd.runc.v2", "runsc-gpu": "io.containerd.runsc.v1"} {
		if got, err := runtimeTypeFromInfo(info, handler); err != nil || got != want {
			t.Errorf("%s: %q, %v; want %q", handler, got, err, want)
		}
	}
	if _, err := runtimeTypeFromInfo(info, "nvidia"); err == nil || !strings.Contains(err.Error(), `"nvidia"`) {
		t.Errorf("unknown handler: err = %v, want one naming it", err)
	}
	if _, err := runtimeTypeFromInfo(map[string]string{}, "runc"); err == nil {
		t.Error("missing config accepted")
	}
	if _, err := runtimeTypeFromInfo(map[string]string{"config": "{"}, "runc"); err == nil {
		t.Error("unparsable config accepted")
	}
}

func TestRuntimeHandlersFromInfo(t *testing.T) {
	got, err := runtimeHandlersFromInfo(map[string]string{"config": statusConfig})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]RuntimeHandler{
		"runc":      {Type: "io.containerd.runc.v2"},
		"runsc-gpu": {Type: "io.containerd.runsc.v1", ConfigPath: "/etc/containerd/runsc-gpu.toml"},
	}
	if len(got) != len(want) {
		t.Fatalf("handlers %v, want %v", got, want)
	}
	for name, h := range want {
		if got[name] != h {
			t.Errorf("%s: %+v, want %+v", name, got[name], h)
		}
	}
}

// containerd's own timeout and a command it could not start are told apart
// from each other and from every other failure, by the error alone
// (experiment 28's texts).
func TestExecError(t *testing.T) {
	live := context.Background()
	expired, cancel := context.WithCancel(context.Background())
	cancel()
	timeout := status.Error(codes.DeadlineExceeded, "failed to exec in container: timeout 2s exceeded: context deadline exceeded")
	missing := status.Error(codes.Unknown, `failed to exec in container: failed to start exec "x": OCI runtime exec failed: executing command "no-such-binary" in sandbox: no such file or directory: unknown`)
	for _, tc := range []struct {
		name string
		ctx  context.Context
		err  error
		want error // nil: neither sentinel
	}{
		{"containerd's timeout", live, timeout, ErrExecTimedOut},
		{"missing binary", live, missing, ErrExecCannotRun},
		{"containerd unreachable", live, status.Error(codes.Unavailable, "connection refused"), nil},
		{"own deadline passed", expired, status.Error(codes.DeadlineExceeded, "context deadline exceeded"), nil},
		{"cancelled while failing", expired, missing, nil},
		{"not a gRPC error", live, errors.New("boom"), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := execError(tc.ctx, tc.err)
			for _, sentinel := range []error{ErrExecTimedOut, ErrExecCannotRun} {
				if errors.Is(got, sentinel) != (sentinel == tc.want) {
					t.Errorf("execError = %v; errors.Is(%v) = %v", got, sentinel, errors.Is(got, sentinel))
				}
			}
			if !strings.Contains(got.Error(), status.Convert(tc.err).Message()) {
				t.Errorf("execError = %v, lost the original %v", got, tc.err)
			}
		})
	}
}
