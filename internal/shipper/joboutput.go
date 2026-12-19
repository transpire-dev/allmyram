// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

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

	"allmyram.org/internal/crilog"
	"allmyram.org/internal/otlplink"
	"allmyram.org/internal/telemetry"

	"github.com/google/renameio/v2"
)

// A run's job output goes to the sink in batches of up to
// maxJobOutputBatchRecords records and maxJobOutputBatchBytes bytes, and a
// batch goes as soon as the read reaches the end of the log.
const (
	maxJobOutputBatchRecords = 1000
	maxJobOutputBatchBytes   = 1 << 20
)

// jobOutputBatch is job output records waiting to go to the sink as one
// request. Marshalled LogsData messages concatenate into one LogsData
// holding all their records, so body is the request as it stands.
type jobOutputBatch struct {
	body    []byte
	records int
	// ends is, per stream, the job output offset just past the batch.
	ends map[string]int64
}

func (b *jobOutputBatch) add(record []byte, f crilog.Frame) {
	b.body = append(b.body, record...)
	b.records++
	if b.ends == nil {
		b.ends = map[string]int64{}
	}
	b.ends[f.Stream] = f.Offset + int64(len(f.Data))
}

// position is how far a run's job output has been confirmed by the sink:
// From counts the job output bytes of each stream already sent, as
// crilog.ReadFrames skips them.
type position struct {
	LogPath string
	From    map[string]int64
}

// FollowRun ships the job output in the run's CRI log at logPath, from the
// saved position if there is one, on its own goroutine. Frames go out in
// batches, one batch at a time, so a run's output stays in order; the CRI
// log itself is the buffer, and the run's position moves past a batch once
// the sink is done with it. It keeps following the file while active
// reports true, and stops once active is false and the end of the file is
// read, or ctx is done. Before returning, it saves the positions file on
// the caller's goroutine if the file does not hold this run's log yet, so
// the run is resumed even if the runner dies before the first checkpoint.
func (s *Shipper) FollowRun(ctx context.Context, runID, logPath string, active func() bool) {
	s.load()
	s.mu.Lock()
	s.startFollower(ctx, runID, logPath, active)
}

// resume follows the job output of every run in the positions file, unless
// a Reset has forgotten them. The runner stops every run left from before a
// restart, so these runs are over: their logs are read to the end and not
// followed.
func (s *Shipper) resume(ctx context.Context) {
	s.load()
	s.mu.Lock()
	generation := s.generation
	saved := maps.Clone(s.saved)
	s.mu.Unlock()
	for runID, logPath := range saved {
		s.mu.Lock()
		if s.generation != generation {
			s.mu.Unlock()
			return
		}
		if _, ok := s.saved[runID]; !ok {
			// Forgotten since the clone: its log is being deleted.
			s.mu.Unlock()
			continue
		}
		s.startFollower(ctx, runID, logPath, func() bool { return false })
	}
}

// startFollower is FollowRun once the positions are loaded. s.mu must be
// held; it is released.
func (s *Shipper) startFollower(ctx context.Context, runID, logPath string, active func() bool) {
	if s.following[runID] {
		// Two followers would send the run's output twice.
		s.mu.Unlock()
		return
	}
	s.following[runID] = true
	ctx, cancel := context.WithCancel(ctx)
	s.cancels[runID] = cancel
	done := make(chan struct{})
	s.done[runID] = done
	generation := s.generation
	p, ok := s.positions[runID]
	if !ok || p.LogPath != logPath || p.From == nil {
		p = position{LogPath: logPath, From: map[string]int64{}}
		s.positions[runID] = p
		s.dirty = true
	}
	from := maps.Clone(p.From)
	// Counted before s.mu is released, so whoever sees the run in
	// s.following and then waits for the followers waits for this one.
	s.followers.Add(1)
	s.mu.Unlock()
	// Saving now means a runner that dies before the first checkpoint
	// still resumes this run.
	s.save()

	go func() {
		defer s.followers.Done()
		defer close(done)
		defer cancel()
		s.follow(ctx, generation, runID, logPath, from, active)
	}()
}

// Forget stops following runID's job output and forgets its read position,
// returning once its follower has let go of the log, or when ctx is done:
// the runner is about to delete the log, and a file held open keeps its
// space. Output not yet sent is not sent. The positions file catches up at
// the next save; a stale entry in it finds the log gone and is dropped.
func (s *Shipper) Forget(ctx context.Context, runID string) {
	s.load()
	s.mu.Lock()
	cancel, done := s.cancels[runID], s.done[runID]
	if _, had := s.positions[runID]; had {
		delete(s.positions, runID)
		s.dirty = true
	}
	delete(s.saved, runID)
	s.mu.Unlock()
	if cancel != nil {
		cancel()
		select {
		case <-done:
		case <-ctx.Done():
		}
	}
}

// errForgotten stops a follower whose run Forget has forgotten.
var errForgotten = errors.New("shipper: run forgotten")

// errReset stops a follower whose run a Reset has forgotten.
var errReset = errors.New("shipper: read positions reset")

// Reset stops following every run, those resumed by Run included, forgets
// every read position and deletes the positions file, so no job output from
// before reaches a later sink. It does not wait for the followers to return.
func (s *Shipper) Reset() error {
	s.load()
	s.saveMu.Lock()
	defer s.saveMu.Unlock()
	s.mu.Lock()
	s.generation++
	for _, cancel := range s.cancels {
		cancel()
	}
	s.cancels = map[string]context.CancelFunc{}
	s.done = map[string]chan struct{}{}
	s.positions = map[string]position{}
	s.following = map[string]bool{}
	s.saved = map[string]string{}
	s.dirty = false
	s.mu.Unlock()
	err := os.Remove(s.PositionsFile)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

func (s *Shipper) follow(ctx context.Context, generation uint64, runID, logPath string, from map[string]int64, active func() bool) {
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

	var batch jobOutputBatch
	// warned is set once a rejected batch of this run is logged.
	warned := false
	// send delivers the batch and, once the sink is done with it, moves the
	// run's position past it.
	send := func() error {
		if batch.records == 0 {
			return nil
		}
		rejected, err := s.deliver(ctx, batch.body)
		if err != nil {
			return err
		}
		if rejected != nil && !warned {
			s.warnRejected(rejected, Logs.Path(), len(batch.body), "for this run", "run_id", runID)
			warned = true
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.generation != generation {
			return errReset
		}
		p, ok := s.positions[runID]
		if !ok {
			return errForgotten
		}
		maps.Copy(p.From, batch.ends)
		s.dirty = true
		batch = jobOutputBatch{}
		return nil
	}
	err := crilog.ReadFramesFlushing(ctx, logPath, from, active, func(f crilog.Frame) error {
		record := telemetry.JobOutputLog(s.Resource, runID, f, time.Now())
		if batch.records > 0 && len(batch.body)+len(record) > maxJobOutputBatchBytes {
			if err := send(); err != nil {
				return err
			}
		}
		batch.add(record, f)
		if batch.records >= maxJobOutputBatchRecords {
			return send()
		}
		return nil
	}, send)
	if err != nil && ctx.Err() == nil && !errors.Is(err, errReset) && !errors.Is(err, errForgotten) {
		// The read failed part way; what it read before still goes out.
		if sendErr := send(); sendErr != nil {
			err = sendErr
		}
	}
	close(stopCheckpoints)
	<-checkpointsDone

	s.mu.Lock()
	forgotten := s.generation != generation
	if !forgotten {
		delete(s.cancels, runID)
		delete(s.done, runID)
	}
	s.mu.Unlock()
	if forgotten {
		return
	}
	switch {
	case err != nil && ctx.Err() != nil:
		// The runner is stopping; the next start resumes from here.
		s.mu.Lock()
		delete(s.following, runID)
		s.mu.Unlock()
		s.save()
		return
	case errors.Is(err, errForgotten):
		log.Info("shipper: stopped following job output whose log is being deleted")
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

// deliver sends one batch of job output until the sink confirms or rejects
// it, waiting as Run does between tries, and returns the sink's answer if it
// rejected the batch. It fails only when ctx is done.
func (s *Shipper) deliver(ctx context.Context, body []byte) (*otlplink.RejectedError, error) {
	for {
		err := s.Sender.Send(ctx, Logs.Path(), body)
		if err != nil && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		wait, settled, rejected := outcome(err)
		if settled {
			return rejected, nil
		}
		if !s.wait(ctx, err, wait) {
			return nil, ctx.Err()
		}
	}
}

// load reads the positions file once, keeping the runs it held, by run ID,
// with their log paths, in s.saved, which s.mu guards. A file that can't be
// read is logged and treated as empty: that output is not resent, and
// shipping goes on.
func (s *Shipper) load() {
	s.loadOnce.Do(func() {
		s.following = map[string]bool{}
		s.cancels = map[string]context.CancelFunc{}
		s.done = map[string]chan struct{}{}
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
