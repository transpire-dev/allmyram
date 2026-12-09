// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

//go:build linux

package warden

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"golang.org/x/sys/unix"
	runtimeapi "k8s.io/cri-api/pkg/apis/runtime/v1"

	"allmyram.org/internal/probe"
)

const (
	// probeMaxTime bounds the walk of each of the two roots, so a walk
	// takes at most twice this of the job's own CPU.
	probeMaxTime = 3 * time.Second
	// probeTop is how many directories the probe names for each root.
	probeTop = 5
	// probeExecTimeout bounds the exec: above both walks' caps and the
	// probe's start-up, so a probe the warden cuts short is one that hung.
	probeExecTimeout = 15 * time.Second
)

func (s *server) probe(ctx context.Context, r ProbeRequest) ProbeResponse {
	resp, err := s.doProbe(ctx, r)
	if err != nil {
		// A report, taken often: a job that ended meanwhile is not news.
		s.log.Debug("probe failed", "run_id", r.RunID, "err", err)
		resp = ProbeResponse{Error: err.Error()}
		var ref *refusal
		if errors.As(err, &ref) {
			resp.Detail = ref.detail
		}
	}
	return resp
}

// doProbe runs the probe in the job's running container, which the warden
// mounted it in at ProbeMount. The probe's own output is parsed here, so
// what the runner gets is figures and names, never the probe's text.
func (s *server) doProbe(ctx context.Context, r ProbeRequest) (ProbeResponse, error) {
	if !runIDPattern.MatchString(r.RunID) {
		return ProbeResponse{}, fmt.Errorf("warden: run id %q is not of the form r-<16 hex digits>", r.RunID)
	}
	// Registered first, so a Stop arriving at any later point cancels this
	// probe: a walk may take seconds, and Stop waits on the run's lock.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer s.startOperating(r.RunID, cancel)()

	defer s.lockRun(r.RunID)()
	podID, err := s.runPod(ctx, r.RunID)
	if err != nil {
		return ProbeResponse{}, err
	}
	if podID == "" {
		return ProbeResponse{}, sandboxGone(r.RunID)
	}
	st, err := s.cri.ContainerStatus(ctx, podID, mainName)
	if err != nil {
		return ProbeResponse{}, err
	}
	if st == nil || st.State != runtimeapi.ContainerState_CONTAINER_RUNNING {
		detail := "the job's container is not running"
		return ProbeResponse{}, refuse(detail, errors.New("warden: "+detail))
	}
	code, stdout, stderr, err := s.cri.ExecSync(ctx, st.Id, probeArgv(r.Walk, st.StartedAt), probeExecTimeout)
	if err != nil {
		return ProbeResponse{}, fmt.Errorf("warden: probe: %w", err)
	}
	if code != 0 {
		return ProbeResponse{}, fmt.Errorf("warden: probe exited %d: %s", code, capText(stderr, MaxReportBytes, false))
	}
	return probeResponse(stdout)
}

// probeArgv is the probe's command line. A walk counts only what changed
// since the job's container started: under gVisor that leaves out the
// image's own files, so the directories named are the job's.
func probeArgv(walk bool, startedAt int64) []string {
	roots := []string{"/", "/tmp"}
	if !walk {
		return append([]string{ProbeMount, "statfs"}, roots...)
	}
	argv := []string{ProbeMount, "walk",
		"-max-time", probeMaxTime.String(),
		"-top", fmt.Sprint(probeTop),
		"-since", time.Unix(0, startedAt).UTC().Format(time.RFC3339Nano),
	}
	return append(argv, roots...)
}

// probeResponse reads the probe's JSON: the totals are statfs's (exact, in
// gVisor's pages), the names the walk's.
func probeResponse(stdout []byte) (ProbeResponse, error) {
	var report probe.Report
	if err := json.Unmarshal(stdout, &report); err != nil {
		return ProbeResponse{}, fmt.Errorf("warden: probe output: %w", err)
	}
	var resp ProbeResponse
	roots := map[string]probe.RootReport{}
	for _, root := range report.Roots {
		if root.Filesystem == nil {
			return ProbeResponse{}, fmt.Errorf("warden: probe could not measure %s: %s", root.Path, root.Error)
		}
		roots[root.Path] = root
	}
	overlay, tmp := roots["/"], roots["/tmp"]
	if overlay.Filesystem == nil || tmp.Filesystem == nil {
		return ProbeResponse{}, errors.New("warden: probe output lacks / or /tmp")
	}
	resp.OverlayBytes = int64(overlay.Filesystem.UsedBytes)
	// gVisor mounts a tmpfs at /tmp only when the image's /tmp is empty and
	// the image declares no VOLUME there. With files in it, /tmp is part of
	// the overlay, disk, and / already counts and names its files. A VOLUME
	// is a host directory on another device, whose statfs is the host
	// filesystem's: it is in neither figure. A type of 0 is a probe from an
	// earlier build, still mounted in a job that outlived its warden: it
	// reports no type, so a /tmp of its own is taken for the tmpfs.
	tmpType := tmp.Filesystem.Type
	tmpIsMemory := tmp.Device != overlay.Device && (tmpType == unix.TMPFS_MAGIC || tmpType == 0)
	if tmpIsMemory {
		resp.TmpBytes = int64(tmp.Filesystem.UsedBytes)
	}
	for _, root := range []probe.RootReport{overlay, tmp} {
		if root.Walk == nil || (root.Path == "/tmp" && !tmpIsMemory) {
			continue
		}
		// Unreadable entries are not counted as incomplete: some of the
		// image's own, like /root, always are.
		resp.Truncated = resp.Truncated || root.Walk.Truncated || root.Walk.LargestIncomplete
		for _, d := range root.Walk.Largest {
			resp.Largest = append(resp.Largest, ProbeDir{Path: d.Path, Bytes: int64(d.AllocatedBytes), Memory: root.Path == "/tmp"})
		}
	}
	slices.SortStableFunc(resp.Largest, func(a, b ProbeDir) int {
		switch {
		case a.Bytes > b.Bytes:
			return -1
		case a.Bytes < b.Bytes:
			return 1
		}
		return 0
	})
	return resp, nil
}
