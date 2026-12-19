// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

//go:build linux

package warden

import (
	"context"
	"errors"
	"fmt"
	"os"
)

// A run's CRI logs, <LogRoot>/<runID>/, outlive the run: the runner serves
// a finished run's output from the job's log to a client that attaches
// later, and its telemetry ships the log to the sink, perhaps long after.
// So Stop leaves them, and they go only when the runner asks, which it does
// to get its data filesystem back above the free-space floor. The runner
// cannot delete them itself: the directory is the warden's, and containerd
// writes the logs in it as root.

func (s *server) removeLogs(ctx context.Context, runID string) RemoveLogsResponse {
	if err := s.doRemoveLogs(ctx, runID); err != nil {
		s.log.Warn("remove logs failed", "run_id", runID, "err", err)
		resp := RemoveLogsResponse{Error: err.Error()}
		var ref *refusal
		if errors.As(err, &ref) {
			resp.Detail = ref.detail
		}
		return resp
	}
	s.log.Info("removed logs", "run_id", runID)
	return RemoveLogsResponse{}
}

// doRemoveLogs deletes <LogRoot>/<runID> unless the run has a Create under
// way or a pod: either may still write there. The run's lock keeps a
// Create from making the pod while it looks. LogRoot is the warden's own,
// and the delete stays inside it.
func (s *server) doRemoveLogs(ctx context.Context, runID string) error {
	if !runIDPattern.MatchString(runID) {
		return fmt.Errorf("warden: run id %q is not of the form r-<16 hex digits>", runID)
	}
	if s.isCreating(runID) {
		return refuse(podStillThereDetail, fmt.Errorf("warden: run %s is being created", runID))
	}
	defer s.lockRun(runID)()
	podID, err := s.runPod(ctx, runID)
	if err != nil {
		return err
	}
	if podID != "" {
		return refuse(podStillThereDetail, fmt.Errorf("warden: run %s still has pod sandbox %s", runID, podID))
	}
	// Through a Root, so a link anywhere in place of the run's directory
	// can't take the delete outside LogRoot. In the runner's VM, LogRoot is
	// in the share, which the Mac side can write.
	root, err := os.OpenRoot(s.cfg.LogRoot)
	if err != nil {
		return fmt.Errorf("warden: open the log root: %w", err)
	}
	defer root.Close()
	if err := root.RemoveAll(runID); err != nil {
		return fmt.Errorf("warden: remove the run's logs: %w", err)
	}
	return nil
}
