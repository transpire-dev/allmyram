// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package runner

import (
	"context"
	"path/filepath"
	"slices"
	"time"

	"allmyram.org/job"
)

// A run's logs stay after it ends: attach serves a finished run's output
// from its job's log, and telemetry ships the log to the sink, which may
// be long after if the sink was away. They go only when the data
// filesystem is under its free-space floor and deleting unfetched
// artifacts was not enough: then the finished runs' logs go, oldest
// finished first, until the floor is met. Without that a runner whose
// logs had filled its disk refused every run until someone cleaned up by
// hand.

// LogRemover is a backend that can delete a finished run's logs, the job's
// and its services'. The warden does so on a Linux host; a backend that
// can't is passed over, and its logs stay.
type LogRemover interface {
	RemoveLogs(ctx context.Context, runID string) error
}

// removeLogsTimeout bounds one RemoveLogs call.
const removeLogsTimeout = 30 * time.Second

// logsRemovable reports whether rec's logs may go for disk space: its run
// is over and torn down, no part of this process still has it, its logs
// are not already gone, and they are on the filesystem the floor measures,
// so that deleting them helps.
func (r *Runner) logsRemovable(rec Record) bool {
	return !active(rec.State) && !rec.TeardownPending && rec.LogsRemoved.IsZero() && rec.LogPath != "" &&
		r.ctl(rec.RunID) == nil && r.sameFilesystem(filepath.Dir(rec.LogPath), r.cfg.StagingRoot)
}

// freeLogsForFloor deletes finished runs' logs, oldest finished first,
// while the data filesystem is under its floor, recording each run's
// LogsRemoved, and reports how many runs' logs it deleted. It lists every
// record, which are never pruned; it runs only under the floor.
func (r *Runner) freeLogsForFloor() int {
	r.floorMu.Lock()
	defer r.floorMu.Unlock()
	low, free, floor := r.diskLow()
	if !low {
		return 0
	}
	recs, err := r.store.List()
	if err != nil {
		r.log.Error("list run records to delete finished runs' logs", "err", err)
		return 0
	}
	recs = slices.DeleteFunc(recs, func(rec Record) bool { return !r.logsRemovable(rec) })
	slices.SortFunc(recs, func(a, b Record) int { return a.Finished.Compare(b.Finished) })
	n := 0
	for _, rec := range recs {
		remover, ok := r.sandbox(rec.Job.Target == job.TargetMacOS).(LogRemover)
		if !ok {
			continue
		}
		ctx, cancel := context.WithTimeout(r.ctx, removeLogsTimeout)
		err := remover.RemoveLogs(ctx, rec.RunID)
		cancel()
		if err != nil {
			r.log.Error("delete the run's logs for disk space", "run_id", rec.RunID, "err", err)
			continue
		}
		// Recorded after the delete: a record that fails to say so leaves
		// attach finding no log, which it reports as output no longer here.
		if _, err := r.update(rec.RunID, func(cur *Record) bool {
			if !cur.LogsRemoved.IsZero() {
				return false
			}
			cur.LogsRemoved = time.Now().UTC()
			return true
		}); err != nil {
			r.log.Error("record the run's logs deleted for disk space", "run_id", rec.RunID, "err", err)
		}
		n++
		r.log.Info("deleted the run's logs for disk space", "run_id", rec.RunID)
		if low, _, _ = r.diskLow(); !low {
			break
		}
	}
	if n > 0 {
		r.log.Warn("the data disk is nearly full: deleted finished runs' logs", "runs", n, "free_bytes", free, "floor_bytes", floor)
	}
	return n
}
