package helper

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"

	"allmyram/internal/job"
)

// The runner talks to the helper with JSON over a unix socket, one request
// and one response per connection.

// CreateRequest asks the helper to start a run. The workspace is not named
// here: the helper takes <StagingRoot>/<RunID> from its own configuration.
type CreateRequest struct {
	RunID string
	Job   job.Job
}

// CreateResponse reports the started pod's IP address.
type CreateResponse struct {
	PodIP string
	Error string
	// Detail says why a Create failed in words fit for the client, with no
	// host paths. It is empty when the reason lies with the host (the
	// runner then points to its log).
	Detail string `json:",omitempty"`
}

// StopRequest asks the helper to tear a run down.
type StopRequest struct {
	RunID string
}

// StopResponse reports whether Stop worked.
type StopResponse struct {
	Error string
}

// StatusRequest asks for a run's state.
type StatusRequest struct {
	RunID string
}

// Run states in StatusResponse.State.
const (
	StateRunning = "running"
	StateExited  = "exited"
	StateUnknown = "unknown"
)

// StatusResponse describes a run's main container.
type StatusResponse struct {
	State      string // StateRunning, StateExited or StateUnknown
	ExitCode   int
	Reason     string // CRI reason, e.g. "Completed", "Error", "OOMKilled"
	MemoryPeak int64  // the job cgroup's memory.peak, in bytes; 0 when the kernel has none
	LogPath    string // the main container's CRI log file
	Error      string
}

// request is the envelope on the wire; exactly one field is set.
type request struct {
	Create *CreateRequest `json:",omitempty"`
	Stop   *StopRequest   `json:",omitempty"`
	Status *StatusRequest `json:",omitempty"`
}

// maxRequestBytes bounds what the helper reads from one connection.
const maxRequestBytes = 1 << 20

// Client calls the helper over its socket.
type Client struct {
	Socket string
}

// Create starts a run. A refusal from the helper is returned as the error.
//
// Cancelling ctx closes the connection, and the helper then cancels the
// Create. A runner abandoning a Create must cancel the Create call before it
// calls Stop for that run: Stop cancels every Create the helper has begun,
// but a Create still in flight to the helper when Stop returns would go on
// to start the run.
func (c Client) Create(ctx context.Context, r CreateRequest) (CreateResponse, error) {
	var resp CreateResponse
	if err := c.call(ctx, request{Create: &r}, &resp); err != nil {
		return CreateResponse{}, err
	}
	if resp.Error != "" {
		return resp, errors.New(resp.Error)
	}
	return resp, nil
}

// Stop tears a run down, first cancelling any Create of it in progress.
// Stopping a run the helper doesn't know is not an error.
func (c Client) Stop(ctx context.Context, runID string) error {
	var resp StopResponse
	if err := c.call(ctx, request{Stop: &StopRequest{RunID: runID}}, &resp); err != nil {
		return err
	}
	if resp.Error != "" {
		return errors.New(resp.Error)
	}
	return nil
}

// Status reports a run's state.
func (c Client) Status(ctx context.Context, runID string) (StatusResponse, error) {
	var resp StatusResponse
	if err := c.call(ctx, request{Status: &StatusRequest{RunID: runID}}, &resp); err != nil {
		return StatusResponse{}, err
	}
	if resp.Error != "" {
		return resp, errors.New(resp.Error)
	}
	return resp, nil
}

func (c Client) call(ctx context.Context, req request, resp any) error {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", c.Socket)
	if err != nil {
		return fmt.Errorf("helper: %w", err)
	}
	defer conn.Close()
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	// Unblock the read below if ctx is cancelled without a deadline.
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	if err := json.NewEncoder(conn).Encode(req); err != nil {
		return fmt.Errorf("helper: send request: %w", err)
	}
	if err := json.NewDecoder(conn).Decode(resp); err != nil {
		if ctx.Err() != nil {
			return fmt.Errorf("helper: %w", ctx.Err())
		}
		return fmt.Errorf("helper: read response: %w", err)
	}
	return nil
}

// Unreachable reports whether err is a failure to dial the helper's socket
// (the helper is not running, or still starting) rather than an answer from
// it.
func Unreachable(err error) bool {
	var op *net.OpError
	return errors.As(err, &op) && op.Op == "dial"
}
