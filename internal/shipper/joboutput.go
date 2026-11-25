package shipper

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"time"

	"allmyram/internal/crilog"
	"allmyram/internal/telemetry"

	"github.com/google/renameio/v2"
)

// position is how far a run's job output has been confirmed by the sink:
// From counts the job output bytes of each stream already sent, as
// crilog.ReadFrames skips them.
type position struct {
	LogPath string
	From    map[string]int64
}

// FollowRun ships the job output in the run's CRI log at logPath, from the
// saved position if there is one, on its own goroutine. Each frame is sent
// as it is read, one at a time, so a run's output stays in order; the CRI
// log itself is the buffer. It keeps following the file while active
// reports true, and stops once active is false and the end of the file is
// read, or ctx is done. Before returning, it writes the positions file on
// the caller's goroutine, so the run is resumed even if the runner dies
// before the first checkpoint.
func (s *Shipper) FollowRun(ctx context.Context, runID, logPath string, active func() bool) {
	s.load()
	s.mu.Lock()
	if s.following[runID] {
		// Two followers would send the run's output twice.
		s.mu.Unlock()
		return
	}
	s.following[runID] = true
	p, ok := s.positions[runID]
	if !ok || p.LogPath != logPath || p.From == nil {
		p = position{LogPath: logPath, From: map[string]int64{}}
		s.positions[runID] = p
		s.dirty = true
	}
	from := maps.Clone(p.From)
	s.mu.Unlock()
	// Saving now means a runner that dies before the first checkpoint
	// still resumes this run.
	s.save()

	s.followers.Add(1)
	go func() {
		defer s.followers.Done()
		s.follow(ctx, runID, logPath, from, active)
	}()
}

func (s *Shipper) follow(ctx context.Context, runID, logPath string, from map[string]int64, active func() bool) {
	log := s.logger().With("run_id", runID, "log", logPath)

	stopCheckpoints := make(chan struct{})
	checkpointsDone := make(chan struct{})
	go func() {
		defer close(checkpointsDone)
		every := s.checkpointEvery
		if every == 0 {
			every = defaultCheckpointEvery
		}
		t := time.NewTicker(every)
		defer t.Stop()
		for {
			select {
			case <-stopCheckpoints:
				return
			case <-t.C:
				s.save()
			}
		}
	}()

	err := crilog.ReadFrames(ctx, logPath, from, active, func(f crilog.Frame) error {
		body := telemetry.JobOutputLog(s.Resource, runID, f, time.Now())
		if err := s.deliver(ctx, body, "run_id", runID); err != nil {
			return err
		}
		s.mu.Lock()
		s.positions[runID].From[f.Stream] = f.Offset + int64(len(f.Data))
		s.dirty = true
		s.mu.Unlock()
		return nil
	})
	close(stopCheckpoints)
	<-checkpointsDone

	switch {
	case err != nil && ctx.Err() != nil:
		// The runner is stopping; the next start resumes from here.
		s.mu.Lock()
		delete(s.following, runID)
		s.mu.Unlock()
		s.save()
		return
	case errors.Is(err, fs.ErrNotExist):
		log.Info("shipper: job output log is gone; dropping its read position")
	case errors.Is(err, crilog.ErrTruncatedFinalLine):
		log.Warn("shipper: job output ends in an unfinished line, which was not sent", "err", err)
	case err != nil:
		log.Error("shipper: cannot read job output; dropping its read position", "err", err)
	}
	s.mu.Lock()
	delete(s.positions, runID)
	delete(s.following, runID)
	s.dirty = true
	s.mu.Unlock()
	s.save()
}

// deliver sends one job output record until the sink confirms or rejects
// it, waiting as Run does between tries. It fails only when ctx is done.
func (s *Shipper) deliver(ctx context.Context, body []byte, attrs ...any) error {
	kind := Logs.Path()
	for {
		err := s.Sender.Send(ctx, kind, body)
		if err != nil && ctx.Err() != nil {
			return ctx.Err()
		}
		wait, settled := s.outcome(err, kind, len(body), attrs...)
		if settled {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
	}
}

// load reads the positions file once, and returns the runs it held, by
// run ID, with their log paths. A file that can't be read is logged and
// treated as empty: that output is not resent, and shipping goes on.
func (s *Shipper) load() map[string]string {
	s.loadOnce.Do(func() {
		s.following = map[string]bool{}
		data, err := os.ReadFile(s.PositionsFile)
		if err == nil {
			err = json.Unmarshal(data, &s.positions)
		}
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			s.logger().Warn("shipper: cannot read the job output positions; starting without them", "file", s.PositionsFile, "err", err)
			s.positions = nil
		}
		if s.positions == nil {
			s.positions = map[string]position{}
		}
		s.saved = make(map[string]string, len(s.positions))
		for runID, p := range s.positions {
			s.saved[runID] = p.LogPath
		}
	})
	return s.saved
}

// save writes the positions file if the positions changed since the last
// save.
func (s *Shipper) save() {
	s.saveMu.Lock()
	defer s.saveMu.Unlock()
	s.mu.Lock()
	if !s.dirty {
		s.mu.Unlock()
		return
	}
	data, err := json.Marshal(s.positions)
	s.dirty = false
	s.mu.Unlock()
	if err == nil {
		err = renameio.WriteFile(s.PositionsFile, data, 0o600, renameio.WithTempDir(filepath.Dir(s.PositionsFile)))
	}
	if err != nil {
		s.mu.Lock()
		s.dirty = true
		s.mu.Unlock()
		s.logger().Warn("shipper: cannot save the job output positions", "file", s.PositionsFile, "err", err)
	}
}
