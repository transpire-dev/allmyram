// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

// Package cri is a thin client for containerd's Kubernetes runtime interface
// (CRI), the only path that drives gVisor correctly on our hosts (experiment 7).
package cri

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	runtimeapi "k8s.io/cri-api/pkg/apis/runtime/v1"
)

// Client talks to one CRI endpoint over a unix socket.
type Client struct {
	conn    *grpc.ClientConn
	runtime runtimeapi.RuntimeServiceClient
	images  runtimeapi.ImageServiceClient
	// execGrace is how long past a command's own timeout ExecSync waits
	// for containerd to answer before giving up on it.
	execGrace time.Duration
}

// New returns a client for the CRI socket at path. It does not connect until
// the first call, so a bad path shows up as that call's error.
func New(path string) (*Client, error) {
	conn, err := grpc.NewClient("unix://"+path, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return nil, fmt.Errorf("cri: %w", err)
	}
	return &Client{
		conn:      conn,
		runtime:   runtimeapi.NewRuntimeServiceClient(conn),
		images:    runtimeapi.NewImageServiceClient(conn),
		execGrace: execGrace,
	}, nil
}

// Close releases the connection.
func (c *Client) Close() error { return c.conn.Close() }

// EnsureImage pulls ref unless the runtime already has it.
func (c *Client) EnsureImage(ctx context.Context, ref string) error {
	spec := &runtimeapi.ImageSpec{Image: ref}
	st, err := c.images.ImageStatus(ctx, &runtimeapi.ImageStatusRequest{Image: spec})
	if err != nil {
		return fmt.Errorf("cri: image status %s: %w", ref, err)
	}
	if st.GetImage() != nil {
		return nil
	}
	if _, err := c.images.PullImage(ctx, &runtimeapi.PullImageRequest{Image: spec}); err != nil {
		return fmt.Errorf("cri: pull %s: %w", ref, err)
	}
	return nil
}

// RuntimeType reports the containerd runtime type (such as
// "io.containerd.runsc.v1") behind a CRI runtime handler.
func (c *Client) RuntimeType(ctx context.Context, handler string) (string, error) {
	st, err := c.runtime.Status(ctx, &runtimeapi.StatusRequest{Verbose: true})
	if err != nil {
		return "", fmt.Errorf("cri: status: %w", err)
	}
	return runtimeTypeFromInfo(st.GetInfo(), handler)
}

// runtimeTypeFromInfo reads a handler's runtime type from a verbose Status's
// info.
func runtimeTypeFromInfo(info map[string]string, handler string) (string, error) {
	hs, err := runtimeHandlersFromInfo(info)
	if err != nil {
		return "", err
	}
	h, ok := hs[handler]
	if !ok {
		return "", fmt.Errorf("cri: no runtime handler %q", handler)
	}
	return h.Type, nil
}

// RuntimeHandler is one runtime handler of the config containerd is running
// with.
type RuntimeHandler struct {
	// Type is the containerd runtime type, such as "io.containerd.runsc.v1".
	Type string
	// ConfigPath is the handler's options.ConfigPath, "" when it has none.
	ConfigPath string
}

// RuntimeHandlers reports the runtime handlers of the config containerd is
// running with, which may differ from its config file until it restarts.
func (c *Client) RuntimeHandlers(ctx context.Context) (map[string]RuntimeHandler, error) {
	st, err := c.runtime.Status(ctx, &runtimeapi.StatusRequest{Verbose: true})
	if err != nil {
		return nil, fmt.Errorf("cri: status: %w", err)
	}
	return runtimeHandlersFromInfo(st.GetInfo())
}

// runtimeHandlersFromInfo reads the runtime handlers from a verbose Status's
// info["config"], containerd's CRI config as JSON.
func runtimeHandlersFromInfo(info map[string]string) (map[string]RuntimeHandler, error) {
	raw, ok := info["config"]
	if !ok {
		return nil, fmt.Errorf("cri: status has no config")
	}
	var cfg struct {
		Containerd struct {
			Runtimes map[string]struct {
				RuntimeType string `json:"runtimeType"`
				Options     struct {
					ConfigPath string `json:"ConfigPath"`
				} `json:"options"`
			} `json:"runtimes"`
		} `json:"containerd"`
	}
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		return nil, fmt.Errorf("cri: status config: %w", err)
	}
	hs := make(map[string]RuntimeHandler, len(cfg.Containerd.Runtimes))
	for name, r := range cfg.Containerd.Runtimes {
		hs[name] = RuntimeHandler{Type: r.RuntimeType, ConfigPath: r.Options.ConfigPath}
	}
	return hs, nil
}

// RunPod starts a pod sandbox under the given runtime handler and returns its ID.
func (c *Client) RunPod(ctx context.Context, cfg *runtimeapi.PodSandboxConfig, handler string) (string, error) {
	r, err := c.runtime.RunPodSandbox(ctx, &runtimeapi.RunPodSandboxRequest{Config: cfg, RuntimeHandler: handler})
	if err != nil {
		return "", fmt.Errorf("cri: run pod sandbox: %w", err)
	}
	return r.PodSandboxId, nil
}

// StartContainer creates a container in a pod and starts it.
func (c *Client) StartContainer(ctx context.Context, podID string, cfg *runtimeapi.ContainerConfig, podCfg *runtimeapi.PodSandboxConfig) (string, error) {
	name := cfg.GetMetadata().GetName()
	r, err := c.runtime.CreateContainer(ctx, &runtimeapi.CreateContainerRequest{
		PodSandboxId: podID, Config: cfg, SandboxConfig: podCfg,
	})
	if err != nil {
		return "", fmt.Errorf("cri: create container %s: %w", name, err)
	}
	if _, err := c.runtime.StartContainer(ctx, &runtimeapi.StartContainerRequest{ContainerId: r.ContainerId}); err != nil {
		return "", fmt.Errorf("cri: start container %s: %w", name, err)
	}
	return r.ContainerId, nil
}

// PodIP returns a pod sandbox's primary IP address.
func (c *Client) PodIP(ctx context.Context, podID string) (string, error) {
	r, err := c.runtime.PodSandboxStatus(ctx, &runtimeapi.PodSandboxStatusRequest{PodSandboxId: podID})
	if err != nil {
		return "", fmt.Errorf("cri: pod sandbox status: %w", err)
	}
	return r.GetStatus().GetNetwork().GetIp(), nil
}

// PodsLabelled returns the IDs of every pod sandbox carrying all the given labels.
func (c *Client) PodsLabelled(ctx context.Context, labels map[string]string) ([]string, error) {
	r, err := c.runtime.ListPodSandbox(ctx, &runtimeapi.ListPodSandboxRequest{
		Filter: &runtimeapi.PodSandboxFilter{LabelSelector: labels},
	})
	if err != nil {
		return nil, fmt.Errorf("cri: list pod sandboxes: %w", err)
	}
	ids := make([]string, 0, len(r.Items))
	for _, p := range r.Items {
		ids = append(ids, p.Id)
	}
	return ids, nil
}

// Pod is a pod sandbox as CRI lists it.
type Pod struct {
	ID      string
	Labels  map[string]string
	Created time.Time
	Ready   bool
}

// Pods lists every pod sandbox containerd knows of, whoever made it.
func (c *Client) Pods(ctx context.Context) ([]Pod, error) {
	r, err := c.runtime.ListPodSandbox(ctx, &runtimeapi.ListPodSandboxRequest{})
	if err != nil {
		return nil, fmt.Errorf("cri: list pod sandboxes: %w", err)
	}
	pods := make([]Pod, 0, len(r.Items))
	for _, p := range r.Items {
		pods = append(pods, Pod{
			ID: p.Id, Labels: p.Labels, Created: time.Unix(0, p.CreatedAt),
			Ready: p.State == runtimeapi.PodSandboxState_SANDBOX_READY,
		})
	}
	return pods, nil
}

// RemovePod stops a pod sandbox, killing its containers, and removes it.
func (c *Client) RemovePod(ctx context.Context, podID string) error {
	if _, err := c.runtime.StopPodSandbox(ctx, &runtimeapi.StopPodSandboxRequest{PodSandboxId: podID}); err != nil {
		return fmt.Errorf("cri: stop pod sandbox: %w", err)
	}
	if _, err := c.runtime.RemovePodSandbox(ctx, &runtimeapi.RemovePodSandboxRequest{PodSandboxId: podID}); err != nil {
		return fmt.Errorf("cri: remove pod sandbox: %w", err)
	}
	return nil
}

// ContainerStatus returns the status of the container named name in pod podID,
// or nil if the pod has no such container.
func (c *Client) ContainerStatus(ctx context.Context, podID, name string) (*runtimeapi.ContainerStatus, error) {
	r, err := c.runtime.ListContainers(ctx, &runtimeapi.ListContainersRequest{
		Filter: &runtimeapi.ContainerFilter{PodSandboxId: podID},
	})
	if err != nil {
		return nil, fmt.Errorf("cri: list containers: %w", err)
	}
	for _, ctr := range r.Containers {
		if ctr.GetMetadata().GetName() != name {
			continue
		}
		st, err := c.runtime.ContainerStatus(ctx, &runtimeapi.ContainerStatusRequest{ContainerId: ctr.Id})
		if err != nil {
			return nil, fmt.Errorf("cri: container status %s: %w", name, err)
		}
		return st.GetStatus(), nil
	}
	return nil, nil
}

var (
	// ErrExecTimedOut reports a command that ran past its timeout; the
	// runtime killed it (experiment 28).
	ErrExecTimedOut = errors.New("cri: exec timed out")
	// ErrExecCannotRun reports a command the runtime could not start, as
	// when its program, or the shell a script needs, is missing from the
	// image (experiments 28 and 29).
	ErrExecCannotRun = errors.New("cri: exec could not run the command")
)

// execGrace is Client.execGrace's value.
const execGrace = 10 * time.Second

// ExecSync runs cmd in a running container and waits for it to exit,
// returning its exit code and output. CRI counts the timeout in whole
// seconds, so a timeout is rounded up to the next second; 0 means none.
// A command that times out fails with ErrExecTimedOut, and one the runtime
// could not start with ErrExecCannotRun; neither is an exit code.
func (c *Client) ExecSync(ctx context.Context, containerID string, cmd []string, timeout time.Duration) (exitCode int32, stdout, stderr []byte, err error) {
	var secs int64
	callCtx := ctx
	if timeout > 0 {
		secs = int64((timeout + time.Second - 1) / time.Second)
		var cancel context.CancelFunc
		callCtx, cancel = context.WithTimeout(ctx, time.Duration(secs)*time.Second+c.execGrace)
		defer cancel()
	}
	r, err := c.runtime.ExecSync(callCtx, &runtimeapi.ExecSyncRequest{ContainerId: containerID, Cmd: cmd, Timeout: secs})
	if err != nil {
		// Classified by the caller's context: when only ExecSync's own wait
		// has run out, the command ran past its timeout and containerd was
		// slow to say so, which is a timeout too.
		return 0, nil, nil, execError(ctx, err)
	}
	return r.ExitCode, r.Stdout, r.Stderr, nil
}

// execError classifies a failed ExecSync. containerd reports its own
// timeout as DeadlineExceeded and a command it could not start as Unknown
// (experiment 28); a deadline of ExecSync's own wait reads as containerd's
// timeout. ctx is the caller's context: once it has ended, the failure is
// neither.
func execError(ctx context.Context, err error) error {
	if st, ok := status.FromError(err); ok && ctx.Err() == nil {
		switch st.Code() {
		case codes.DeadlineExceeded:
			return fmt.Errorf("%w: %v", ErrExecTimedOut, err)
		case codes.Unknown:
			return fmt.Errorf("%w: %v", ErrExecCannotRun, err)
		}
	}
	return fmt.Errorf("cri: exec: %w", err)
}
