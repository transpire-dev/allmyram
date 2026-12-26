// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package shipper

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"allmyram.org/internal/otlplink"
	"allmyram.org/internal/telemetry"
)

const (
	// maxBatch is the sink's request limit; it answers 413 above it.
	maxBatch = 4 << 20
	// retryWait is how long to wait before trying again after a failure
	// that names no wait. With no sink connected the shipper waits for one
	// instead.
	retryWait = time.Second
	// defaultCheckpointEvery is how often job output read positions are saved.
	defaultCheckpointEvery = 5 * time.Second
)

// Sender sends one OTLP request of kind "logs" or "metrics" to the sink.
// *otlplink.Exporter is one.
type Sender interface {
	Send(ctx context.Context, kind string, body []byte) error
	// Attached returns a channel closed once a sink connection is
	// attached: Send's otlplink.ErrNotConnected is waited out on it.
	Attached() <-chan struct{}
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
	following map[string]bool               // runs with a follower
	cancels   map[string]context.CancelFunc // stops each run's follower
	done      map[string]chan struct{}      // closed when each run's follower has returned
	// generation counts Resets. A follower started before the latest one
	// leaves the positions alone.
	generation uint64
	dirty      bool       // positions changed since they were last saved
	saveMu     sync.Mutex // keeps saves in the order their snapshots were taken
	followers  sync.WaitGroup
}

// Run sends the buffer's records in order until ctx is done. It first
// resumes job output for every run in the positions file.
func (s *Shipper) Run(ctx context.Context) {
	s.resume(ctx)

	// warned is set once a rejected batch is logged, until one goes through.
	warned := false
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
		wait, settled, rejected := outcome(err)
		if settled {
			switch {
			case rejected == nil:
				warned = false
			case !warned:
				s.warnRejected(rejected, kind, len(batch.Body), "until one goes through")
				warned = true
			}
			s.Buffer.Confirm(batch)
			continue
		}
		// Next is asked again after the wait, to take records added
		// meanwhile. With no sink connected that waits for one: Add spills
		// records left waiting meanwhile, and asking Next again would
		// reread the spill for nothing.
		if !s.wait(ctx, err, wait) {
			return
		}
	}
}

// wait waits after a Send that failed with err: for a sink connection if
// none was connected, otherwise for d. It reports false if ctx ended first.
func (s *Shipper) wait(ctx context.Context, err error, d time.Duration) bool {
	if errors.Is(err, otlplink.ErrNotConnected) {
		select {
		case <-ctx.Done():
			return false
		case <-s.Sender.Attached():
			return true
		}
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// outcome reads a Send result. settled means the sink is done with the
// request: it confirmed it, or rejected it for good, in which case rejected
// is the sink's answer. Otherwise the request should be sent again after
// wait.
func outcome(err error) (wait time.Duration, settled bool, rejected *otlplink.RejectedError) {
	if err == nil {
		return 0, true, nil
	}
	if rejected, ok := errors.AsType[*otlplink.RejectedError](err); ok {
		return 0, true, rejected
	}
	if retry, ok := errors.AsType[*otlplink.RetryError](err); ok {
		return retry.After, false, nil
	}
	// Any failure that names no wait. (ErrNotConnected is waited out
	// until a sink connects; see wait.)
	return retryWait, false, nil
}

// warnRejected logs a batch the sink rejected. Callers log only the first of
// a series, so a sink rejecting everything doesn't flood the journal; what
// ends the series is in the message.
func (s *Shipper) warnRejected(rejected *otlplink.RejectedError, kind string, size int, until string, attrs ...any) {
	s.logger().Warn("shipper: the sink rejected a batch; dropping it (further rejections go unlogged "+until+")",
		append([]any{"kind", kind, "bytes", size, "status", rejected.Status}, attrs...)...)
}

func (s *Shipper) logger() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.Default()
}
