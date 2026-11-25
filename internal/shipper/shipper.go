package shipper

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"allmyram/internal/otlplink"
	"allmyram/internal/telemetry"
)

const (
	// maxBatch is the sink's request limit; it answers 413 above it.
	maxBatch = 4 << 20
	// notConnectedWait is how long to wait before trying again when no sink
	// is connected, or after any failure the sink gave no wait for.
	notConnectedWait = time.Second
	// defaultCheckpointEvery is how often job output read positions are saved.
	defaultCheckpointEvery = 5 * time.Second
)

// Sender sends one OTLP request of kind "logs" or "metrics" to the sink.
// *otlplink.Exporter is one.
type Sender interface {
	Send(ctx context.Context, kind string, body []byte) error
}

// Shipper sends the runner's telemetry to the sink: the records in Buffer,
// and each run's job output straight from its CRI log file.
type Shipper struct {
	Buffer   *Buffer
	Sender   Sender
	Resource telemetry.Resource
	// PositionsFile keeps how far each run's job output has been confirmed,
	// so a restarted runner resumes there.
	PositionsFile string
	// Log is slog.Default() if nil.
	Log *slog.Logger

	// checkpointEvery overrides the 5 s checkpoint interval in tests.
	checkpointEvery time.Duration

	loadOnce sync.Once
	saved    map[string]string // run ID to log path, as the positions file held them at load

	mu        sync.Mutex
	positions map[string]position
	following map[string]bool // runs with a follower
	dirty     bool            // positions changed since they were last saved
	saveMu    sync.Mutex      // keeps saves in the order their snapshots were taken
	followers sync.WaitGroup
}

// Run sends the buffer's records in order until ctx is done. It first
// resumes job output for every run in the positions file.
func (s *Shipper) Run(ctx context.Context) {
	// The runner stops every run left from before a restart, so these runs
	// are over: their logs are read to the end and not followed.
	for runID, logPath := range s.load() {
		s.FollowRun(ctx, runID, logPath, func() bool { return false })
	}

	for {
		batch, ok := s.Buffer.Next(maxBatch)
		if !ok {
			select {
			case <-ctx.Done():
				return
			case <-s.Buffer.Ready():
			}
			continue
		}
		kind := batch.Kind.Path()
		err := s.Sender.Send(ctx, kind, batch.Body)
		if err != nil && ctx.Err() != nil {
			return
		}
		wait, settled := s.outcome(err, kind, len(batch.Body))
		if settled {
			s.Buffer.Confirm(batch)
			continue
		}
		// Next is asked again after the wait, both to take records added
		// meanwhile and to let the buffer spill records left waiting.
		var added <-chan struct{}
		if errors.Is(err, otlplink.ErrNotConnected) {
			added = s.Buffer.Ready()
		}
		select {
		case <-ctx.Done():
			return
		case <-added:
		case <-time.After(wait):
		}
	}
}

// outcome reads a Send result. settled means the sink is done with the
// request: it confirmed it, or rejected it for good, which is logged once.
// Otherwise the request should be sent again after wait.
func (s *Shipper) outcome(err error, kind string, size int, attrs ...any) (wait time.Duration, settled bool) {
	if err == nil {
		return 0, true
	}
	if rejected, ok := errors.AsType[*otlplink.RejectedError](err); ok {
		s.logger().Warn("shipper: the sink rejected a batch; dropping it",
			append([]any{"kind", kind, "bytes", size, "status", rejected.Status}, attrs...)...)
		return 0, true
	}
	if retry, ok := errors.AsType[*otlplink.RetryError](err); ok {
		return retry.After, false
	}
	// ErrNotConnected, and any failure that names no wait.
	return notConnectedWait, false
}

func (s *Shipper) logger() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.Default()
}
