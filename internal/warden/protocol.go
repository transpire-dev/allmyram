// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package warden

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"time"

	"allmyram.org/job"
)

// The runner talks to the warden with JSON over a unix socket, one request
// and one response per connection, each ended by a newline. After a Dial
// that worked, the connection carries the stream to the pod.

// CreateRequest asks the warden to start a run. The workspace is not named
// here: the warden takes <StagingRoot>/<RunID> from its own configuration.
type CreateRequest struct {
	RunID string
	Job   job.Job
	// Artifacts asks for the run's artifacts directory. Off for the egress
	// self-check's probe (internal/selfcheck), which stages no directory.
	Artifacts bool `json:",omitempty"`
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

// StopRequest asks the warden to tear a run down.
type StopRequest struct {
	RunID string
}

// Usage is what a job's cgroup has used. A figure the kernel does not
// provide is 0.
type Usage struct {
	MemoryPeak    int64 // memory.peak, in bytes
	MemoryCurrent int64 // memory.current, in bytes
	CPUUsec       int64 // CPU time used, in microseconds
}

// StopResponse reports whether Stop worked, with the job's final usage.
type StopResponse struct {
	Usage
	// JobStarted says whether the job's own container (job.MainContainer)
	// started, as containerd saw it before Stop removed the run's pod: only
	// if CRI gives it a start time, whatever its state. It is nil when the
	// warden can't tell: the run had no pod left, or containerd could not
	// say in time.
	JobStarted *bool `json:",omitempty"`
	Error      string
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
	State    string // StateRunning, StateExited or StateUnknown
	ExitCode int
	Reason   string // CRI reason, e.g. "Completed", "Error", "OOMKilled"
	Usage           // the job cgroup's usage so far
	LogPath  string // the main container's CRI log file
	Error    string
}

// StartRequest asks the warden to start one more container in a run's pod:
// a service, or the job's own container (job.MainContainer). The warden
// builds the container from Job, as Create does, never from anything else
// in the request.
type StartRequest struct {
	RunID     string
	Job       job.Job
	Container string // a service's name or job.MainContainer
}

// StartResponse reports whether Start worked.
type StartResponse struct {
	Error  string
	Detail string `json:",omitempty"` // as in CreateResponse
}

// HealthcheckRequest asks the warden to run Service's healthcheck, as Job
// declares it, once in that service's container.
type HealthcheckRequest struct {
	RunID   string
	Job     job.Job
	Service string
}

// MaxReportBytes bounds a healthcheck's output and a log tail in a
// HealthcheckResponse.
const MaxReportBytes = 4096

// HealthcheckResponse is one healthcheck's result. A check that ran past its
// timeout is unhealthy, with Output saying so. A check that could not run at
// all (its program is missing from the image) is an Error.
type HealthcheckResponse struct {
	Healthy bool
	Exited  bool   // the service's container is not running; no check ran
	Output  string // the check's stdout then stderr, at most MaxReportBytes
	// LogTail is the end of the service's log when it is not healthy: the
	// text it wrote, with CRI's timestamps and stream tags taken out, at
	// most MaxReportBytes.
	LogTail string
	// Usage is the run's usage so far, as in StatusResponse, so that a run
	// whose job waits on its services is metered before its job starts.
	Usage
	Error  string
	Detail string `json:",omitempty"` // as in CreateResponse
}

// ProbeRequest asks the warden to measure, from inside the run's job
// container, what the job holds in /tmp and has written to its root
// filesystem. Both are discarded when the container exits, so the runner
// asks while the job runs. Without Walk only the totals are read, which is
// cheap; with it the warden also walks the tree to name the largest
// directories, which can take seconds of the job's own CPU.
type ProbeRequest struct {
	RunID string
	Walk  bool
}

// ProbeDir is one directory a probe named and what the job has written in it.
type ProbeDir struct {
	Path  string
	Bytes int64
	// Memory says the directory is in the job's /tmp, which is memory, and
	// not on disk.
	Memory bool
}

// ProbeResponse is what a probe measured. A probe that could not measure is
// an Error with nothing else set: usage is a report, so the caller treats it
// as a missing sample.
type ProbeResponse struct {
	// TmpBytes is what /tmp holds. It is memory, and counts against the
	// job's memory limit. It is 0 when the image's /tmp is not a memory
	// filesystem of its own but part of the root filesystem.
	TmpBytes int64
	// OverlayBytes is what the job has written to the root filesystem, which
	// is disk.
	OverlayBytes int64
	// Largest names the directories the job wrote the most in, biggest
	// first, from a walk of / and /tmp. Only with Walk.
	Largest []ProbeDir `json:",omitempty"`
	// Truncated says the walk stopped at a cap or could not keep every
	// directory, so Largest may be missing one and its sizes are lower
	// bounds. The totals are exact.
	Truncated bool `json:",omitempty"`
	Error     string
	Detail    string `json:",omitempty"` // as in CreateResponse
}

// ArtifactsRequest asks the warden, after the run's Stop, to archive the
// run's artifacts directory to Recipient (one authorized_keys line,
// ssh-ed25519), leaving the ciphertext at <StagingRoot>/<RunID>.artifacts.age,
// or with Discard to drop it unread.
type ArtifactsRequest struct {
	RunID     string
	Recipient string `json:",omitempty"`
	Discard   bool   `json:",omitempty"`
}

// ArtifactsResponse reports what the warden archived.
type ArtifactsResponse struct {
	Files          int // 0: no archive was written
	PlaintextBytes int64
	Skipped        int
	NotKept        string `json:",omitempty"` // why nothing was kept, fit for the client
	Error          string `json:",omitempty"`
	Detail         string `json:",omitempty"` // as in CreateResponse
}

// RemoveLogsRequest asks the warden to delete a stopped run's log
// directory, <LogRoot>/<RunID>, with the job's and its services' CRI logs.
type RemoveLogsRequest struct {
	RunID string
}

// RemoveLogsResponse reports whether the logs went.
type RemoveLogsResponse struct {
	Error  string `json:",omitempty"`
	Detail string `json:",omitempty"` // as in CreateResponse
}

// DialRequest asks the warden to connect to a TCP port of the run's own pod.
type DialRequest struct {
	RunID string
	Port  int
}

// DialResponse reports whether the warden connected. If it did, the bytes
// after the response's newline are the pod's, and what the runner sends goes
// to the pod.
type DialResponse struct {
	Error  string `json:",omitempty"`
	Detail string `json:",omitempty"` // as in CreateResponse
}

// DialCheckRequest asks whether the warden would connect to pods: it does
// only on a host that denies it every other address.
type DialCheckRequest struct{}

// DialCheckResponse has no Error if the warden would connect to pods.
type DialCheckResponse struct {
	Error  string `json:",omitempty"`
	Detail string `json:",omitempty"` // as in CreateResponse
}

// NothingListeningDetail is the Detail of a Dial the pod refused, a format
// for the port.
const NothingListeningDetail = "nothing is listening on port %d; a server must listen on 0.0.0.0, not 127.0.0.1"

// DialUnconfinedDetail is the Detail of a Dial or DialCheck on a host that
// lets the warden connect to other addresses than the pods'.
const DialUnconfinedDetail = "this runner cannot confine the warden's connections, so it serves no previews"

// Error is a failure the warden reported for an operation whose client
// method returns only an error. Detail says why in words fit for the client,
// as CreateResponse.Detail does, and is empty when the reason lies with the
// host.
type Error struct {
	Message string
	Detail  string
}

func (e *Error) Error() string { return e.Message }

// SandboxGoneDetail is the Detail of a refusal of an operation on a run
// whose sandbox is not there: never created, already stopped, or (on a Mac
// runner) gone with the VM.
const SandboxGoneDetail = "the run's sandbox is gone"

// request is the envelope on the wire; exactly one field is set.
type request struct {
	Create      *CreateRequest      `json:",omitempty"`
	Stop        *StopRequest        `json:",omitempty"`
	Status      *StatusRequest      `json:",omitempty"`
	Start       *StartRequest       `json:",omitempty"`
	Healthcheck *HealthcheckRequest `json:",omitempty"`
	Probe       *ProbeRequest       `json:",omitempty"`
	Artifacts   *ArtifactsRequest   `json:",omitempty"`
	RemoveLogs  *RemoveLogsRequest  `json:",omitempty"`
	Dial        *DialRequest        `json:",omitempty"`
	DialCheck   *DialCheckRequest   `json:",omitempty"`
}

// count is how many operations the request names.
func (r request) count() int {
	n := 0
	for _, set := range []bool{r.Create != nil, r.Stop != nil, r.Status != nil, r.Start != nil, r.Healthcheck != nil, r.Probe != nil, r.Artifacts != nil, r.RemoveLogs != nil, r.Dial != nil, r.DialCheck != nil} {
		if set {
			n++
		}
	}
	return n
}

// maxRequestBytes bounds a request, not counting the newline that ends it.
const maxRequestBytes = 1 << 20

// Client calls the warden over its socket.
type Client struct {
	Socket string
}

// Create starts a run. A refusal from the warden is returned as the error.
//
// Cancelling ctx closes the connection, and the warden then cancels the
// Create. A runner abandoning a Create must cancel the Create call before it
// calls Stop for that run: Stop cancels every Create the warden has begun,
// but a Create still in flight to the warden when Stop returns would go on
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
// Stopping a run the warden doesn't know is not an error. It returns the
// job's usage as of the stop, which is zero for a run with no slice, and
// whether the job's container started. A failed Stop still returns what
// the warden learnt before it failed.
func (c Client) Stop(ctx context.Context, runID string) (StopResponse, error) {
	var resp StopResponse
	if err := c.call(ctx, request{Stop: &StopRequest{RunID: runID}}, &resp); err != nil {
		return StopResponse{}, err
	}
	if resp.Error != "" {
		return resp, errors.New(resp.Error)
	}
	return resp, nil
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

// Start starts one more container in a run's pod. A refusal from the warden
// is returned as an *Error.
func (c Client) Start(ctx context.Context, r StartRequest) error {
	var resp StartResponse
	if err := c.call(ctx, request{Start: &r}, &resp); err != nil {
		return err
	}
	if resp.Error != "" {
		return &Error{Message: resp.Error, Detail: resp.Detail}
	}
	return nil
}

// Healthcheck runs a service's healthcheck once. A check that ran and failed
// is not an error: it comes back with Healthy false. A refusal, or a check
// that could not run, is returned as an *Error beside the response.
func (c Client) Healthcheck(ctx context.Context, r HealthcheckRequest) (HealthcheckResponse, error) {
	var resp HealthcheckResponse
	if err := c.call(ctx, request{Healthcheck: &r}, &resp); err != nil {
		return HealthcheckResponse{}, err
	}
	if resp.Error != "" {
		return resp, &Error{Message: resp.Error, Detail: resp.Detail}
	}
	return resp, nil
}

// Probe measures what the run's job holds in /tmp and has written to its
// root filesystem. A probe that could not measure, including one that finds
// the job's container gone, is returned as an *Error.
func (c Client) Probe(ctx context.Context, r ProbeRequest) (ProbeResponse, error) {
	var resp ProbeResponse
	if err := c.call(ctx, request{Probe: &r}, &resp); err != nil {
		return ProbeResponse{}, err
	}
	if resp.Error != "" {
		return ProbeResponse{}, &Error{Message: resp.Error, Detail: resp.Detail}
	}
	return resp, nil
}

// Artifacts archives a stopped run's artifacts directory. A refusal is an
// *Error, returned beside the response.
func (c Client) Artifacts(ctx context.Context, r ArtifactsRequest) (ArtifactsResponse, error) {
	var resp ArtifactsResponse
	if err := c.call(ctx, request{Artifacts: &r}, &resp); err != nil {
		return ArtifactsResponse{}, err
	}
	if resp.Error != "" {
		return resp, &Error{Message: resp.Error, Detail: resp.Detail}
	}
	return resp, nil
}

// RemoveLogs deletes a stopped run's logs. Logs already gone are no error.
// A refusal, as of a run that still has a pod, is an *Error.
func (c Client) RemoveLogs(ctx context.Context, runID string) error {
	var resp RemoveLogsResponse
	if err := c.call(ctx, request{RemoveLogs: &RemoveLogsRequest{RunID: runID}}, &resp); err != nil {
		return err
	}
	if resp.Error != "" {
		return &Error{Message: resp.Error, Detail: resp.Detail}
	}
	return nil
}

// Dial connects to a TCP port of the run's pod and returns the stream to
// it, a *net.UnixConn, so its write side can be closed on its own. ctx
// bounds the dialling only. A refusal is returned as an *Error.
func (c Client) Dial(ctx context.Context, runID string, port int) (net.Conn, error) {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", c.Socket)
	if err != nil {
		return nil, fmt.Errorf("warden: %w", err)
	}
	// Unblocks the exchange below if ctx ends.
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	err = requestDial(conn, DialRequest{RunID: runID, Port: port})
	if !stop() {
		err = fmt.Errorf("warden: %w", ctx.Err())
	}
	if err != nil {
		conn.Close()
		return nil, err
	}
	return conn, nil
}

// requestDial sends r and reads the answer, and nothing after it.
func requestDial(conn net.Conn, r DialRequest) error {
	if err := json.NewEncoder(conn).Encode(request{Dial: &r}); err != nil {
		return fmt.Errorf("warden: send request: %w", err)
	}
	line, err := readLine(conn)
	if err != nil {
		return fmt.Errorf("warden: read response: %w", err)
	}
	var resp DialResponse
	if err := json.Unmarshal(line, &resp); err != nil {
		return fmt.Errorf("warden: read response: %w", err)
	}
	if resp.Error != "" {
		return &Error{Message: resp.Error, Detail: resp.Detail}
	}
	return nil
}

// readLine reads up to a newline, which it takes off. It reads a byte at a
// time so as to take nothing that follows.
func readLine(r io.Reader) ([]byte, error) {
	var line []byte
	var b [1]byte
	for {
		if _, err := io.ReadFull(r, b[:]); err != nil {
			return nil, err
		}
		if b[0] == '\n' {
			return line, nil
		}
		line = append(line, b[0])
	}
}

// dialCheckTimeout bounds a DialCheck, which the warden answers in about a
// second. A variable so tests can shorten it.
var dialCheckTimeout = 10 * time.Second

// DialCheck reports whether the warden would connect to pods on this host;
// if not, the reason is an *Error.
func (c Client) DialCheck(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, dialCheckTimeout)
	defer cancel()
	var resp DialCheckResponse
	if err := c.call(ctx, request{DialCheck: &DialCheckRequest{}}, &resp); err != nil {
		return err
	}
	if resp.Error != "" {
		return &Error{Message: resp.Error, Detail: resp.Detail}
	}
	return nil
}

func (c Client) call(ctx context.Context, req request, resp any) error {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", c.Socket)
	if err != nil {
		return fmt.Errorf("warden: %w", err)
	}
	defer conn.Close()
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	// Unblock the read below if ctx is cancelled without a deadline.
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	if err := json.NewEncoder(conn).Encode(req); err != nil {
		return fmt.Errorf("warden: send request: %w", err)
	}
	if err := json.NewDecoder(conn).Decode(resp); err != nil {
		if ctx.Err() != nil {
			return fmt.Errorf("warden: %w", ctx.Err())
		}
		return fmt.Errorf("warden: read response: %w", err)
	}
	return nil
}

// Unreachable reports whether err is a failure to dial the warden's socket
// (the warden is not running, or still starting) rather than an answer from
// it.
func Unreachable(err error) bool {
	var op *net.OpError
	return errors.As(err, &op) && op.Op == "dial"
}
