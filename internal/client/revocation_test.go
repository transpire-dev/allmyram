// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package client

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"allmyram.org/internal/artifacts"
	"allmyram.org/internal/runner"
	"allmyram.org/internal/warden"
	"allmyram.org/job"
)

// archivingBackend is the rig's fakeBackend whose runs each leave one real
// archive, encrypted to the run's key, in staging.
type archivingBackend struct {
	*fakeBackend
	staging string
}

func (a archivingBackend) Artifacts(ctx context.Context, r warden.ArtifactsRequest) (warden.ArtifactsResponse, error) {
	if r.Discard {
		return warden.ArtifactsResponse{}, nil
	}
	out, err := os.OpenFile(filepath.Join(a.staging, r.RunID+job.ArtifactsArchiveSuffix), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o640)
	if err != nil {
		return warden.ArtifactsResponse{}, err
	}
	defer out.Close()
	w, err := artifacts.NewWriter(out, r.Recipient)
	if err != nil {
		return warden.ArtifactsResponse{}, err
	}
	const content = "built\n"
	if err := w.File("out.txt", 0o644, int64(len(content)), strings.NewReader(content)); err != nil {
		return warden.ArtifactsResponse{}, err
	}
	sum, err := w.Close()
	if err != nil {
		return warden.ArtifactsResponse{}, err
	}
	return warden.ArtifactsResponse{Files: sum.Files, PlaintextBytes: sum.PlaintextBytes}, out.Close()
}

// The runner deletes the archives of a revoked key's runs as soon as a
// laptop's trust exchange delivers the revocation, through the same
// OnRevoked wiring cmd/allmyram's runner has.
func TestRevocationDeletesArtifacts(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	// The rig's runner, replaced by one whose runs keep archives.
	g.mu.Lock()
	g.srvCancel()
	old := g.r
	g.mu.Unlock()
	old.Close()
	g.runnerCfg.ArtifactsRoot = filepath.Join(filepath.Dir(g.runnerCfg.StateDir), "artifacts")
	g.start(g.newRunner(archivingBackend{g.backend, g.runnerCfg.StagingRoot}))

	// A run from the laptop puts a snapshot on the runner for the two runs
	// under test.
	dir := workRepo(t, map[string]string{"a.txt": "a\n"})
	g.writeLog(criLine("stdout", "F", "out"))
	g.exited(0)
	var stdout, stderr bytes.Buffer
	if code := g.client(runnerName).Run(context.Background(), RunRequest{Dir: dir, Job: testJob(), Self: os.Args[0]}, &stdout, &stderr); code != 0 {
		t.Fatalf("run exit %d: %s", code, stderr.String())
	}
	store := runner.Store{Dir: filepath.Join(g.runnerCfg.StateDir, "runs")}
	first, err := store.Get(g.backend.runIDs()[0])
	if err != nil {
		t.Fatal(err)
	}
	other := newSigner(t).PublicKey()
	g.mu.Lock()
	r := g.r
	g.mu.Unlock()
	submit := func(key ssh.PublicKey) string {
		t.Helper()
		id, err := r.Submit(context.Background(), runner.SubmitRequest{Job: testJob(), Repo: first.Repo, Snapshot: first.Snapshot, ArtifactKeyExpires: first.ArtifactKeyExpires, ArtifactRecipient: first.ArtifactRecipient, ClientKey: key})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	archive := func(id string) string { return filepath.Join(g.runnerCfg.ArtifactsRoot, id+".age") }
	waitFor := func(id string, done func(error) bool) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for {
			_, err := os.Lstat(archive(id))
			if done(err) {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("run %s's archive: %v", id, err)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	stored := func(err error) bool { return err == nil }
	ours, theirs := submit(g.clientKey), submit(other)
	waitFor(ours, stored)
	waitFor(theirs, stored)

	g.laptopRevokes(g.revoke(other))
	// Any command's trust exchange delivers the revocation.
	if err := g.client(runnerName).Status(context.Background(), ours, io.Discard); err != nil {
		t.Fatal(err)
	}
	waitFor(theirs, func(err error) bool { return errors.Is(err, fs.ErrNotExist) })
	if rec, err := store.Get(theirs); err != nil || rec.Artifacts == nil || rec.Artifacts.Gone != runner.GoneRevoked {
		t.Errorf("revoked key's run: %+v %v, want its artifacts gone revoked", rec.Artifacts, err)
	}
	if _, err := os.Lstat(archive(ours)); err != nil {
		t.Errorf("the laptop's own run's archive: %v, want it kept", err)
	}
	if rec, err := store.Get(ours); err != nil || !rec.Artifacts.Available() {
		t.Errorf("the laptop's own run: %+v %v, want its artifacts available", rec.Artifacts, err)
	}
}
