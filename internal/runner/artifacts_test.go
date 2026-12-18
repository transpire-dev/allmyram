// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package runner

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io/fs"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"filippo.io/age"
	"golang.org/x/crypto/ssh"

	"allmyram.org/internal/artifacts"
	"allmyram.org/internal/telemetry"
	"allmyram.org/internal/warden"
	"allmyram.org/job"
)

// testClientKey returns a new laptop client key: its public half, as a
// session's certificate certifies it, and the identity that opens archives
// encrypted to it.
func testClientKey(t *testing.T) (ssh.PublicKey, age.Identity) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	sshPub, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		t.Fatal(err)
	}
	id, err := artifacts.ParseIdentity(pem.EncodeToMemory(block))
	if err != nil {
		t.Fatal(err)
	}
	return sshPub, id
}

// openArchive decrypts and unpacks the archive at path with id and returns
// its files, name to content.
func openArchive(t *testing.T, path string, id age.Identity) map[string]string {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	dst := filepath.Join(t.TempDir(), "out")
	if _, err := artifacts.Unpack(f, id, dst); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{}
	err = filepath.WalkDir(dst, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		rel, _ := filepath.Rel(dst, p)
		files[rel] = string(b)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// artifactsRun submits a run with the client key pub, gives its job files
// in its artifacts directory, ends it with st and waits for its teardown.
func (g *testRig) artifactsRun(pub ssh.PublicKey, files map[string]string, st warden.StatusResponse) (string, Record) {
	g.t.Helper()
	// A snapshot of its own, so one rig can make several runs.
	repo, snap := g.seed(map[string]string{"a.txt": strconv.FormatInt(time.Now().UnixNano(), 10)})
	id, err := g.r.Submit(context.Background(), SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap, ClientKey: pub})
	if err != nil {
		g.t.Fatal(err)
	}
	g.backend.setArtifacts(id, files)
	g.backend.setStatus(id, st)
	return id, g.waitFor(id, tornDown)
}

var exitedOK = warden.StatusResponse{State: warden.StateExited, ExitCode: 0, Reason: "Completed"}

// archiveCalls returns the Artifacts calls that were not Discards.
func archiveCalls(f *fakeBackend) []warden.ArtifactsRequest {
	var calls []warden.ArtifactsRequest
	for _, c := range f.artifactsRequests() {
		if !c.Discard {
			calls = append(calls, c)
		}
	}
	return calls
}

func TestKeepFor(t *testing.T) {
	start := time.Date(2026, 12, 17, 10, 0, 0, 123456789, time.UTC)
	for run, want := range map[time.Duration]time.Duration{
		30 * time.Second:           time.Hour,
		10 * time.Minute:           4 * time.Hour,
		time.Hour:                  24 * time.Hour,
		7*time.Hour + time.Minute:  168 * time.Hour,
		0:                          time.Hour,
		-time.Minute:               time.Hour,
		100 * 365 * 24 * time.Hour: 168 * time.Hour,
		// A record's wild times must not wrap 24 × run around.
		time.Duration(math.MinInt64 / 23): time.Hour,
		math.MinInt64:                     time.Hour,
		math.MaxInt64:                     168 * time.Hour,
	} {
		if got := keepFor(start, start.Add(run)); got != want {
			t.Errorf("keepFor(run of %v) = %v, want %v", run, got, want)
		}
	}
}

func TestSubmitRecordsClientKey(t *testing.T) {
	g := newTestRig(t)
	pub, _ := testClientKey(t)
	repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
	id, err := g.r.Submit(context.Background(), SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap, ClientKey: pub})
	if err != nil {
		t.Fatal(err)
	}
	rec := g.record(id)
	if want := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pub))); rec.ClientKey != want {
		t.Errorf("ClientKey %q, want %q", rec.ClientKey, want)
	}
	if rec.ClientKeyID != ssh.FingerprintSHA256(pub) {
		t.Errorf("ClientKeyID %q, want %q", rec.ClientKeyID, ssh.FingerprintSHA256(pub))
	}

	id, err = g.r.Submit(context.Background(), SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap})
	if err != nil {
		t.Fatal(err)
	}
	if rec := g.record(id); rec.ClientKey != "" || rec.ClientKeyID != "" {
		t.Errorf("a submit with no key recorded %q, %q", rec.ClientKey, rec.ClientKeyID)
	}

	// A key that is not ssh-ed25519 is not a client key: nothing is kept.
	ecKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	other, err := ssh.NewPublicKey(&ecKey.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	id, err = g.r.Submit(context.Background(), SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap, ClientKey: other})
	if err != nil {
		t.Fatal(err)
	}
	if rec := g.record(id); rec.ClientKey != "" || rec.ClientKeyID != "" {
		t.Errorf("a submit with an ECDSA key recorded %q, %q", rec.ClientKey, rec.ClientKeyID)
	}
}

// The submit command takes the key from the session's certificate.
func TestSubmitCommandRecordsSessionKey(t *testing.T) {
	s := newSSHRig(t)
	repo, snap := s.seed(map[string]string{"a.txt": "a\n"})
	body, err := json.Marshal(SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap})
	if err != nil {
		t.Fatal(err)
	}
	out, stderr, status := s.run("submit", string(body))
	if status != 0 {
		t.Fatalf("submit: status %d stderr %q", status, stderr)
	}
	var resp struct {
		RunID string `json:"run_id"`
	}
	if err := json.Unmarshal([]byte(out), &resp); err != nil {
		t.Fatal(err)
	}
	if rec := s.record(resp.RunID); rec.ClientKeyID != ssh.FingerprintSHA256(s.clientKey) {
		t.Errorf("ClientKeyID %q, want the session's %q", rec.ClientKeyID, ssh.FingerprintSHA256(s.clientKey))
	}
}

func TestRunKeepsArtifacts(t *testing.T) {
	g := newTestRig(t)
	pub, key := testClientKey(t)
	var pendingAtArtifacts bool
	g.backend.onArtifacts = func(_ context.Context, r warden.ArtifactsRequest) error {
		pendingAtArtifacts = g.record(r.RunID).TeardownPending
		return nil
	}
	repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
	id, err := g.r.Submit(context.Background(), SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap, ClientKey: pub})
	if err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Lstat(filepath.Join(g.cfg.StagingRoot, id+job.ArtifactsStagingSuffix)); err != nil || !fi.IsDir() {
		t.Fatalf("staged artifacts directory: %v %v", fi, err)
	}
	if !g.backend.lastCreateRequest().Artifacts {
		t.Error("Create did not ask for the artifacts directory")
	}
	g.backend.setArtifacts(id, map[string]string{"out.txt": "hello\n"})
	g.backend.setStatus(id, exitedOK)
	rec := g.waitFor(id, tornDown)

	a := rec.Artifacts
	if a == nil || a.Files != 1 || a.NotKept != "" || a.Gone != "" || !a.Available() {
		t.Fatalf("artifacts %+v", a)
	}
	fi, err := os.Stat(g.r.artifactPath(id))
	if err != nil {
		t.Fatal(err)
	}
	if a.Bytes != fi.Size() {
		t.Errorf("Bytes %d, archive is %d", a.Bytes, fi.Size())
	}
	if d := a.Expires.Sub(time.Now().Add(time.Hour)); d > time.Second || d < -time.Second {
		t.Errorf("Expires %v, want within 1s of an hour from now", a.Expires)
	}
	if a.Expires.Location() != time.UTC {
		t.Errorf("Expires %v is not UTC", a.Expires)
	}
	if got := openArchive(t, g.r.artifactPath(id), key); len(got) != 1 || got["out.txt"] != "hello\n" {
		t.Errorf("archive holds %v", got)
	}
	assertEmpty(t, g.cfg.StagingRoot)
	events := g.backend.eventLog()
	stopAt, artifactsAt := slices.Index(events, "stop"), slices.Index(events, "artifacts")
	if stopAt < 0 || artifactsAt < stopAt {
		t.Errorf("events %v: the Stop must come before Artifacts", events)
	}
	if !pendingAtArtifacts {
		t.Error("the run's final end was recorded before its artifacts were archived")
	}
	if calls := archiveCalls(g.backend); len(calls) != 1 || calls[0].Recipient != strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pub))) {
		t.Errorf("Artifacts calls %+v", calls)
	}
}

// nativeRig makes g's runner a macOS-only runner, whose staging root is
// the native one, with a fake warden as its native backend.
func (g *testRig) nativeRig() *fakeBackend {
	g.t.Helper()
	g.r.cfg.Backend, g.r.cfg.StagingRoot = BackendMacOS, g.r.nativeRoot()
	nb := &fakeBackend{stagingRoot: g.r.nativeRoot()}
	if err := os.MkdirAll(g.r.nativeRoot(), 0o700); err != nil {
		g.t.Fatal(err)
	}
	g.r.native = nb
	return nb
}

func nativeJob() job.Job { return job.Job{Target: job.TargetMacOS, Command: []string{"true"}} }

func TestNativeArchivesBeforeStop(t *testing.T) {
	g := newTestRig(t)
	nb := g.nativeRig()
	pub, key := testClientKey(t)
	repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
	id, err := g.r.Submit(context.Background(), SubmitRequest{Job: nativeJob(), Repo: repo, Snapshot: snap, ClientKey: pub})
	if err != nil {
		t.Fatal(err)
	}
	if !nb.lastCreateRequest().Artifacts {
		t.Error("a native Create did not ask for artifacts")
	}
	nb.setArtifacts(id, map[string]string{"report/summary.json": "{}"})
	nb.setStatus(id, exitedOK)
	rec := g.waitFor(id, tornDown)
	events := nb.eventLog()
	stopAt, artifactsAt := slices.Index(events, "stop"), slices.Index(events, "artifacts")
	if artifactsAt < 0 || stopAt < artifactsAt {
		t.Errorf("events %v: a native run's artifacts must be archived before its Stop", events)
	}
	if rec.Artifacts == nil || rec.Artifacts.Files != 1 {
		t.Fatalf("artifacts %+v", rec.Artifacts)
	}
	if got := openArchive(t, g.r.artifactPath(id), key); got["report/summary.json"] != "{}" {
		t.Errorf("archive holds %v", got)
	}
	assertEmpty(t, g.r.nativeRoot())
}

func TestArtifactsOverLimitRecorded(t *testing.T) {
	g := newTestRig(t)
	pub, _ := testClientKey(t)
	g.backend.artifactsNotKept = artifacts.NotKeptTooLarge
	_, rec := g.artifactsRun(pub, map[string]string{"big": "x"}, warden.StatusResponse{State: warden.StateExited, ExitCode: 3, Reason: "Error"})
	if rec.Artifacts == nil || rec.Artifacts.NotKept != artifacts.NotKeptTooLarge || rec.Artifacts.Available() {
		t.Errorf("artifacts %+v", rec.Artifacts)
	}
	if rec.State != Exited || rec.ExitCode != 3 || rec.Reason != "Error" {
		t.Errorf("record %+v, want the job's own Exited 3 Error", rec)
	}
	assertEmpty(t, g.r.cfg.ArtifactsRoot)
}

func TestArtifactsWardenErrorRecorded(t *testing.T) {
	g := newTestRig(t)
	pub, _ := testClientKey(t)
	// The warden's error names the job's file; it is the runner's log's
	// business, never the record's (whose figures reach the sink).
	g.backend.artifactsErr = errors.New("warden: archive artifacts: read secret-name.txt: input/output error")
	id, rec := g.artifactsRun(pub, map[string]string{"secret-name.txt": "x"}, exitedOK)
	if rec.Artifacts == nil || rec.Artifacts.NotKept != "could not archive the artifacts (details in the runner's log)" {
		t.Errorf("artifacts %+v", rec.Artifacts)
	}
	if rec.State != Exited || rec.Reason != "Completed" || rec.ExitCode != 0 {
		t.Errorf("record %+v, want the job's own outcome", rec)
	}
	b, err := os.ReadFile(g.r.store.path(id))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "secret-name") {
		t.Errorf("the record holds the warden's words: %s", b)
	}
	if n := strings.Count(g.logs.String(), "secret-name.txt"); n != 1 {
		t.Errorf("the warden's error logged %d times, want once:\n%s", n, g.logs)
	}
	// Not retried: a second call to a VM's warden answers "already archived".
	if calls := archiveCalls(g.backend); len(calls) != 1 {
		t.Errorf("%d Artifacts calls, want 1", len(calls))
	}
	assertEmpty(t, g.cfg.StagingRoot)
}

// The other ways nothing is kept each record a fixed reason, never the
// warden's own words.
func TestArtifactsNotKeptReasons(t *testing.T) {
	for name, tc := range map[string]struct {
		setup func(f *fakeBackend)
		want  string
	}{
		"sandbox gone": {func(f *fakeBackend) {
			f.artifactsErr = &warden.Error{Message: "limavm: the VM is not running (Stopped), so run has no sandbox", Detail: warden.SandboxGoneDetail}
		}, "any artifacts were lost with the run's sandbox"},
		"other refusal": {func(f *fakeBackend) {
			f.artifactsErr = &warden.Error{Message: "warden: run: artifacts already archived", Detail: "something"}
		}, "could not archive the artifacts (details in the runner's log)"},
		"unknown reason": {func(f *fakeBackend) {
			f.artifactsNotKept = "file secret-name.txt too odd"
		}, "could not archive the artifacts (details in the runner's log)"},
		"job not stopped": {func(f *fakeBackend) {
			f.artifactsNotKept = artifacts.NotKeptJobNotStopped
		}, "the job could not be stopped, so its artifacts were not archived"},
	} {
		t.Run(name, func(t *testing.T) {
			g := newTestRig(t)
			pub, _ := testClientKey(t)
			tc.setup(g.backend)
			id, rec := g.artifactsRun(pub, nil, exitedOK)
			if rec.Artifacts == nil || rec.Artifacts.NotKept != tc.want {
				t.Errorf("artifacts %+v, want NotKept %q", rec.Artifacts, tc.want)
			}
			if b, _ := os.ReadFile(g.r.store.path(id)); strings.Contains(string(b), "secret-name") {
				t.Errorf("the record holds the warden's words: %s", b)
			}
		})
	}
}

// A run whose job left only links, special files or unreadable entries
// says so.
func TestArtifactsOnlySkippedRecorded(t *testing.T) {
	g := newTestRig(t)
	pub, _ := testClientKey(t)
	sb := &skippingBackend{fakeBackend: g.backend, skipped: 2}
	g.r.backend = sb
	_, rec := g.artifactsRun(pub, nil, exitedOK)
	want := "2 entries were links, special files or unreadable; nothing was kept"
	if rec.Artifacts == nil || rec.Artifacts.NotKept != want || rec.Artifacts.Skipped != 2 {
		t.Errorf("artifacts %+v, want NotKept %q", rec.Artifacts, want)
	}
}

// skippingBackend answers every archive as one that left out skipped
// entries and kept no files, as the warden does for a directory of links.
type skippingBackend struct {
	*fakeBackend
	skipped int
}

func (s *skippingBackend) Artifacts(ctx context.Context, r warden.ArtifactsRequest) (warden.ArtifactsResponse, error) {
	resp, err := s.fakeBackend.Artifacts(ctx, r)
	if err == nil && !r.Discard {
		resp.Skipped = s.skipped
	}
	return resp, err
}

func TestNoClientKeyDiscards(t *testing.T) {
	g := newTestRig(t)
	id, rec := g.artifactsRun(nil, map[string]string{"out.txt": "x"}, exitedOK)
	if rec.Artifacts != nil {
		t.Errorf("artifacts %+v, want none", rec.Artifacts)
	}
	if g.backend.lastCreateRequest().Artifacts {
		t.Error("Create asked for an artifacts directory for a run with no client key")
	}
	calls := g.backend.artifactsRequests()
	if len(calls) != 1 || !calls[0].Discard || calls[0].RunID != id || calls[0].Recipient != "" {
		t.Errorf("Artifacts calls %+v, want one Discard", calls)
	}
	assertEmpty(t, g.cfg.StagingRoot)
	assertEmpty(t, g.r.cfg.ArtifactsRoot)
}

// On a Linux host a job owns its artifacts directory and can close it; the
// runner gives it back before the warden archives it.
func TestKeepRestoresArtifactsDirAccess(t *testing.T) {
	skipIfRoot(t)
	g := newTestRig(t)
	g.r.cfg.Backend = BackendWarden
	pub, _ := testClientKey(t)
	var closeErr error
	g.backend.onStop = func(runID string) {
		closeErr = os.Chmod(filepath.Join(g.cfg.StagingRoot, runID+job.ArtifactsStagingSuffix), 0)
	}
	var seen fs.FileMode
	g.backend.onArtifacts = func(_ context.Context, r warden.ArtifactsRequest) error {
		fi, err := os.Lstat(filepath.Join(g.cfg.StagingRoot, r.RunID+job.ArtifactsStagingSuffix))
		if err != nil {
			return err
		}
		seen = fi.Mode() & (fs.ModePerm | fs.ModeSetgid)
		return nil
	}
	_, rec := g.artifactsRun(pub, map[string]string{"out.txt": "x"}, exitedOK)
	if closeErr != nil {
		t.Fatal(closeErr)
	}
	if want := fs.ModeSetgid | 0o770; seen != want {
		t.Errorf("the warden saw the artifacts directory %v, want %v", seen, want)
	}
	if rec.Artifacts == nil || rec.Artifacts.Files != 1 {
		t.Errorf("artifacts %+v", rec.Artifacts)
	}
	assertEmpty(t, g.cfg.StagingRoot)
}

// A job that takes away its artifacts directory's group write while it is
// in the warden's root would keep the warden's Stop from moving it back;
// the runner restores it, and the run ends.
func TestJobThatClosesItsArtifactsDirStillEnds(t *testing.T) {
	skipIfRoot(t)
	g := newTestRig(t)
	wsRoot := g.useWorkspaceRoot()
	pub, key := testClientKey(t)
	repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
	id, err := g.r.Submit(context.Background(), SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap, ClientKey: pub})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(wsRoot, id+job.ArtifactsStagingSuffix), 0); err != nil {
		t.Fatal(err)
	}
	g.backend.setArtifacts(id, map[string]string{"out.txt": "kept"})
	g.backend.setStatus(id, exitedOK)
	rec := g.waitFor(id, tornDown)
	if rec.Artifacts == nil || rec.Artifacts.Files != 1 {
		t.Fatalf("artifacts %+v", rec.Artifacts)
	}
	if got := openArchive(t, g.r.artifactPath(id), key); got["out.txt"] != "kept" {
		t.Errorf("archive holds %v", got)
	}
	assertEmpty(t, wsRoot)
	assertEmpty(t, g.cfg.StagingRoot)
}

// The Artifacts call follows only a Stop that worked: the job may still be
// writing until then.
func TestNoArtifactsBeforeStopSucceeds(t *testing.T) {
	g := newTestRig(t)
	pub, _ := testClientKey(t)
	g.backend.setStopErr(errors.New("warden: stop: containerd is unavailable"))
	repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
	id, err := g.r.Submit(context.Background(), SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap, ClientKey: pub})
	if err != nil {
		t.Fatal(err)
	}
	g.backend.setArtifacts(id, map[string]string{"out.txt": "x"})
	g.backend.setStatus(id, exitedOK)
	g.waitStops(3)
	if calls := archiveCalls(g.backend); len(calls) != 0 {
		t.Errorf("Artifacts called while the Stop fails: %+v", calls)
	}
	g.backend.setStopErr(nil)
	rec := g.waitFor(id, tornDown)
	if rec.Artifacts == nil || rec.Artifacts.Files != 1 {
		t.Errorf("artifacts %+v", rec.Artifacts)
	}
	if calls := archiveCalls(g.backend); len(calls) != 1 {
		t.Errorf("%d Artifacts calls, want 1", len(calls))
	}
}

// A guest that never answers can't hold the run's ending open.
func TestArtifactsDeadline(t *testing.T) {
	g := newTestRig(t)
	g.r.artifactsTimeout = 50 * time.Millisecond
	pub, _ := testClientKey(t)
	g.backend.onArtifacts = func(ctx context.Context, _ warden.ArtifactsRequest) error {
		<-ctx.Done()
		return ctx.Err()
	}
	_, rec := g.artifactsRun(pub, map[string]string{"out.txt": "x"}, exitedOK)
	if rec.Artifacts == nil || rec.Artifacts.NotKept != "could not archive the artifacts (details in the runner's log)" {
		t.Errorf("artifacts %+v", rec.Artifacts)
	}
}

// A run whose sandbox was never made has no artifacts to archive: nothing
// is asked of the guest, and nothing recorded.
func TestUnstartedRunKeepsNoArtifacts(t *testing.T) {
	t.Run("linux", func(t *testing.T) {
		g := newTestRig(t)
		pub, _ := testClientKey(t)
		g.backend.createErr = errors.New("warden: create: image pull failed")
		repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
		id, err := g.r.Submit(context.Background(), SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap, ClientKey: pub})
		if err == nil {
			t.Fatal("Submit succeeded though Create failed")
		}
		rec := g.waitFor(id, tornDown)
		if rec.Reason != "StartFailed" || rec.Artifacts != nil {
			t.Errorf("record %+v, want StartFailed with no artifacts", rec)
		}
		if calls := archiveCalls(g.backend); len(calls) != 0 {
			t.Errorf("Artifacts called for a run that never started: %+v", calls)
		}
		assertEmpty(t, g.cfg.StagingRoot)
	})
	t.Run("native", func(t *testing.T) {
		g := newTestRig(t)
		nb := g.nativeRig()
		pub, _ := testClientKey(t)
		nb.createErr = errors.New("tartvm: clone failed")
		repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
		id, err := g.r.Submit(context.Background(), SubmitRequest{Job: nativeJob(), Repo: repo, Snapshot: snap, ClientKey: pub})
		if err == nil {
			t.Fatal("Submit succeeded though Create failed")
		}
		rec := g.waitFor(id, tornDown)
		if rec.Reason != "StartFailed" || rec.Artifacts != nil {
			t.Errorf("record %+v, want StartFailed with no artifacts", rec)
		}
		if calls := nb.artifactsRequests(); len(calls) != 0 {
			t.Errorf("Artifacts called for a native run that never started: %+v", calls)
		}
	})
}

func TestReconcileRetriesArtifactsAfterRestart(t *testing.T) {
	g := newTestRig(t)
	pub, key := testClientKey(t)
	entered := make(chan struct{})
	var once sync.Once
	g.backend.onArtifacts = func(ctx context.Context, _ warden.ArtifactsRequest) error {
		once.Do(func() { close(entered) })
		<-ctx.Done()
		return ctx.Err()
	}
	repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
	id, err := g.r.Submit(context.Background(), SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap, ClientKey: pub})
	if err != nil {
		t.Fatal(err)
	}
	g.backend.setArtifacts(id, map[string]string{"out.txt": "after restart"})
	g.backend.setStatus(id, exitedOK)
	<-entered
	g.r.Close()
	if rec := g.record(id); rec.State != Exited || !rec.TeardownPending || rec.Artifacts != nil {
		t.Fatalf("record after Close %+v, want Exited with its teardown pending", rec)
	}

	g.backend.mu.Lock()
	g.backend.onArtifacts = nil
	g.backend.mu.Unlock()
	r := New(g.cfg, g.backend)
	t.Cleanup(r.Close)
	r.SetLog(slog.New(slog.NewTextHandler(g.logs, nil)))
	r.localLog, r.store.Log = r.log, r.log
	if err := r.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	rec, err := r.store.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	if rec.TeardownPending || rec.Artifacts == nil || rec.Artifacts.Files != 1 {
		t.Fatalf("record after Reconcile %+v", rec)
	}
	if got := openArchive(t, r.artifactPath(id), key); got["out.txt"] != "after restart" {
		t.Errorf("archive holds %v", got)
	}
	assertEmpty(t, g.cfg.StagingRoot)
}

// A native run the runner was ending when it stopped lost its guest, and
// with it any artifacts: Reconcile says so.
func TestReconcileNativeRecordsArtifactsLost(t *testing.T) {
	g := newTestRig(t)
	g.nativeRig()
	pub, _ := testClientKey(t)
	key := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pub)))
	now := time.Now().UTC()
	running := Record{RunID: "r-0000000000000001", State: Running, Job: nativeJob(), Created: now, ClientKey: key}
	unstarted := Record{RunID: "r-0000000000000002", State: Stopped, Reason: "StartFailed", ExitCode: -1, TeardownPending: true,
		Job: nativeJob(), Created: now, Finished: now, ClientKey: key}
	keyless := Record{RunID: "r-0000000000000003", State: Running, Job: nativeJob(), Created: now}
	for _, rec := range []Record{running, unstarted, keyless} {
		if err := g.r.store.Put(rec); err != nil {
			t.Fatal(err)
		}
	}
	// A truncated archive a crash mid-collect left is never served.
	partial := filepath.Join(g.r.nativeRoot(), running.RunID+job.ArtifactsArchiveSuffix)
	if err := os.WriteFile(partial, []byte("age-encryption.org/v1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := g.r.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	if rec := g.record(running.RunID); rec.Artifacts == nil || rec.Artifacts.NotKept != "any artifacts were lost: the runner restarted before archiving them" {
		t.Errorf("running run's artifacts %+v", rec.Artifacts)
	}
	if rec := g.record(unstarted.RunID); rec.Artifacts != nil || rec.TeardownPending {
		t.Errorf("unstarted run %+v, want no artifacts", rec)
	}
	if rec := g.record(keyless.RunID); rec.Artifacts != nil {
		t.Errorf("keyless run's artifacts %+v, want none", rec.Artifacts)
	}
	assertEmpty(t, g.r.nativeRoot())
	assertEmpty(t, g.r.cfg.ArtifactsRoot)
}

func TestArtifactsStoredAcrossFilesystemsByCopy(t *testing.T) {
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "staging.age"), filepath.Join(dir, "store", "r.age")
	if err := os.Mkdir(filepath.Dir(dst), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(src, []byte("ciphertext"), 0o640); err != nil {
		t.Fatal(err)
	}
	exdev := func(oldpath, newpath string) error {
		return &os.LinkError{Op: "rename", Old: oldpath, New: newpath, Err: syscall.EXDEV}
	}
	if err := moveArchive(exdev, src, dst); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(dst); err != nil || string(b) != "ciphertext" {
		t.Errorf("stored %q %v", b, err)
	}
	if _, err := os.Lstat(src); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("source left: %v", err)
	}
	entries, err := os.ReadDir(filepath.Dir(dst))
	if err != nil || len(entries) != 1 {
		t.Errorf("store holds %v %v, want only the archive", entries, err)
	}

	// Any other failure is returned, and leaves the source for cleanup.
	if err := os.WriteFile(src, []byte("again"), 0o640); err != nil {
		t.Fatal(err)
	}
	denied := func(oldpath, newpath string) error {
		return &os.LinkError{Op: "rename", Old: oldpath, New: newpath, Err: syscall.EACCES}
	}
	if err := moveArchive(denied, src, dst); !errors.Is(err, syscall.EACCES) {
		t.Errorf("err %v, want EACCES", err)
	}
}

// A store that can't be made leaves each run that kept files saying so,
// and the runner running.
func TestArtifactsStoreUnavailableRecorded(t *testing.T) {
	logs := &logBuffer{}
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(logs, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	g := newTestRig(t)
	notADir := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(notADir, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := g.cfg
	cfg.ArtifactsRoot = filepath.Join(notADir, "artifacts")
	r := New(cfg, g.backend)
	t.Cleanup(r.Close)
	r.SetLog(slog.New(slog.NewTextHandler(g.logs, nil)))
	r.localLog, r.store.Log = r.log, r.log
	r.poll = g.r.poll
	r.SetEgressReady(true)
	if !strings.Contains(logs.String(), "artifacts store") {
		t.Errorf("New did not log the unavailable store:\n%s", logs)
	}
	g.r = r
	pub, _ := testClientKey(t)
	_, rec := g.artifactsRun(pub, map[string]string{"out.txt": "x"}, exitedOK)
	if rec.Artifacts == nil || rec.Artifacts.NotKept != "could not store the artifacts (details in the runner's log)" {
		t.Errorf("artifacts %+v", rec.Artifacts)
	}
	if rec.Reason != "Completed" {
		t.Errorf("record %+v, want the job's own outcome", rec)
	}
	assertEmpty(t, g.cfg.StagingRoot)
}

func TestRunEndReportsArtifactCounts(t *testing.T) {
	g := newTestRig(t)
	ends := g.collectRunEnds()
	pub, _ := testClientKey(t)
	id, rec := g.artifactsRun(pub, map[string]string{"out.txt": "x"}, exitedOK)
	e := nextRunEnd(t, ends)
	if e.RunID != id || e.Artifacts == nil || *e.Artifacts != (telemetry.ArtifactCounts{Files: 1, Bytes: rec.Artifacts.Bytes}) {
		t.Errorf("run end %+v, artifacts %+v", e, e.Artifacts)
	}
	_, _ = g.artifactsRun(pub, nil, exitedOK)
	if e := nextRunEnd(t, ends); e.Artifacts != nil {
		t.Errorf("a run with no artifacts reported %+v", e.Artifacts)
	}
	g.backend.artifactsNotKept = artifacts.NotKeptTooLarge
	_, _ = g.artifactsRun(pub, map[string]string{"out.txt": "x"}, exitedOK)
	if e := nextRunEnd(t, ends); e.Artifacts != nil {
		t.Errorf("a run whose artifacts were not kept reported %+v", e.Artifacts)
	}
}

func TestArtifactsResultAvailable(t *testing.T) {
	for _, tc := range []struct {
		a    *ArtifactsResult
		want bool
	}{
		{nil, false},
		{&ArtifactsResult{}, false},
		{&ArtifactsResult{Files: 2, Bytes: 10}, true},
		{&ArtifactsResult{Files: 2, NotKept: "x"}, false},
		{&ArtifactsResult{Files: 2, Gone: GoneFetched}, false},
	} {
		if got := tc.a.Available(); got != tc.want {
			t.Errorf("%+v.Available() = %v, want %v", tc.a, got, tc.want)
		}
	}
}

func TestLoadConfigArtifactsRoot(t *testing.T) {
	trustPath := writeTrustFile(t, t.TempDir(), validTrustFile(t))
	full := `{"name":"smaug","state_dir":"/s","repo_dir":"/r","staging_root":"/st","workspace_root":"/ws","warden_socket":"/h.sock",
		"trust_file":"` + trustPath + `","host_key":"/hk"`
	cfg, err := LoadConfig(writeConfig(t, full+`}`))
	if err != nil || cfg.ArtifactsRoot != "/s/artifacts" {
		t.Errorf("default artifacts root %q %v, want /s/artifacts", cfg.ArtifactsRoot, err)
	}
	cfg, err = LoadConfig(writeConfig(t, full+`,"artifacts_root":"/data/runner/artifacts"}`))
	if err != nil || cfg.ArtifactsRoot != "/data/runner/artifacts" {
		t.Errorf("set artifacts root %q %v", cfg.ArtifactsRoot, err)
	}
	p := filepath.Join(t.TempDir(), "runner.json")
	if err := WriteConfig(p, cfg); err != nil {
		t.Fatal(err)
	}
	if again, err := LoadConfig(p); err != nil || again.ArtifactsRoot != cfg.ArtifactsRoot {
		t.Errorf("round trip %q %v", again.ArtifactsRoot, err)
	}

	lima := limaConfig(t)
	cfg, err = LoadConfig(writeConfig(t, lima+`}`))
	if err != nil || cfg.ArtifactsRoot != "/Users/me/allmyram/artifacts" {
		t.Errorf("lima artifacts root %q %v", cfg.ArtifactsRoot, err)
	}
	if _, err := LoadConfig(writeConfig(t, lima+`,"artifacts_root":"/a"}`)); err == nil || !strings.Contains(err.Error(), "artifacts_root") {
		t.Errorf("lima with artifacts_root: %v, want a refusal naming it", err)
	}
	macos := `{"name":"mac","backend":"macos","repo_dir":"/r","host_key":"/hk","trust_file":"` + trustPath + `","state_dir":"/state","tart":"/tools/tart"`
	cfg, err = LoadConfig(writeConfig(t, macos+`}`))
	if err != nil || cfg.ArtifactsRoot != "/state/artifacts" {
		t.Errorf("macos artifacts root %q %v", cfg.ArtifactsRoot, err)
	}
	if _, err := LoadConfig(writeConfig(t, macos+`,"artifacts_root":"/a"}`)); err == nil || !strings.Contains(err.Error(), "artifacts_root") {
		t.Errorf("macos with artifacts_root: %v, want a refusal naming it", err)
	}
}

// The log the sink also gets names the run and the fixed reason; the
// backend's own words, which can name the job's files, stay in the local log.
func TestArtifactsErrorStaysOffTheSink(t *testing.T) {
	g := newTestRig(t)
	local := &logBuffer{}
	g.r.localLog = slog.New(slog.NewTextHandler(local, nil))
	pub, _ := testClientKey(t)
	g.backend.artifactsErr = errors.New("warden: archive artifacts: read secret-name.txt: input/output error")
	id, _ := g.artifactsRun(pub, map[string]string{"secret-name.txt": "x"}, exitedOK)
	if strings.Contains(g.logs.String(), "secret-name") {
		t.Errorf("the backend's words reached the shipped log:\n%s", g.logs)
	}
	if !strings.Contains(g.logs.String(), "could not archive the run's artifacts") || !strings.Contains(g.logs.String(), id) {
		t.Errorf("the shipped log does not say the run's artifacts were not archived:\n%s", g.logs)
	}
	if strings.Count(local.String(), "secret-name.txt") != 1 {
		t.Errorf("the local log does not hold the backend's answer once:\n%s", local)
	}
}

// pendingEnding records a Linux run that has ended, with its teardown
// pending, as the runner does before archiving, and returns its ending.
func (g *testRig) pendingEnding(pub ssh.PublicKey, state State, created time.Time) *ending {
	g.t.Helper()
	rec := Record{RunID: job.NewRunID(), State: state, Job: testJob(), Created: created, TeardownPending: state != Running}
	if state != Running {
		rec.Reason, rec.Finished = "Completed", time.Now().UTC()
	}
	if pub != nil {
		rec.ClientKey = strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pub)))
	}
	if err := g.r.store.Put(rec); err != nil {
		g.t.Fatal(err)
	}
	return &ending{runID: rec.RunID, o: outcome{state: Exited, reason: "Completed"}, stopped: true}
}

// The result goes on the record as soon as the archive is stored, before
// the final write: a restart in between must find it there.
func TestKeptArtifactsRecordedAtOnce(t *testing.T) {
	g := newTestRig(t)
	pub, _ := testClientKey(t)
	e := g.pendingEnding(pub, Exited, time.Now().UTC())
	g.backend.setArtifacts(e.runID, map[string]string{"out.txt": "x"})
	if err := g.r.keepArtifacts(e); err != nil {
		t.Fatal(err)
	}
	rec := g.record(e.runID)
	if !rec.TeardownPending || rec.Artifacts == nil || rec.Artifacts.Files != 1 {
		t.Fatalf("record %+v, want the artifacts recorded with the teardown still pending", rec)
	}
}

// A restart after the archive was stored and recorded, but before the
// run's final write, finishes the ending without asking again: the staged
// directory is gone, and a second call would find nothing.
func TestReconcileKeepsArtifactsRecordedBeforeRestart(t *testing.T) {
	g := newTestRig(t)
	pub, _ := testClientKey(t)
	e := g.pendingEnding(pub, Exited, time.Now().UTC())
	kept := &ArtifactsResult{Files: 3, Bytes: 42, Expires: time.Now().UTC().Add(time.Hour)}
	if _, err := g.r.update(e.runID, func(cur *Record) bool { cur.Artifacts = kept; return true }); err != nil {
		t.Fatal(err)
	}
	if err := g.r.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	rec := g.record(e.runID)
	if rec.TeardownPending || rec.Artifacts == nil || rec.Artifacts.Files != 3 || rec.Artifacts.Bytes != 42 {
		t.Errorf("record %+v, want the recorded artifacts kept", rec)
	}
	if calls := archiveCalls(g.backend); len(calls) != 0 {
		t.Errorf("Artifacts asked again: %+v", calls)
	}
}

// A refusal that arrives as the runner stops is still the answer: it is
// recorded, not asked again at the next start.
func TestArtifactsRefusalDuringShutdownSettles(t *testing.T) {
	g := newTestRig(t)
	pub, _ := testClientKey(t)
	e := g.pendingEnding(pub, Exited, time.Now().UTC())
	g.backend.onArtifacts = func(context.Context, warden.ArtifactsRequest) error {
		g.r.cancel()
		return &warden.Error{Message: "warden: archive artifacts: no space left on device"}
	}
	if err := g.r.keepArtifacts(e); err != nil {
		t.Fatalf("keepArtifacts: %v, want the refusal settled", err)
	}
	if e.artifacts == nil || e.artifacts.NotKept != "could not archive the artifacts (details in the runner's log)" {
		t.Errorf("artifacts %+v", e.artifacts)
	}
}

// A record that is missing or malformed holds no key: the artifacts are
// discarded and the ending goes on to clean up. One that can't be read for
// another reason may be read later, so the ending is tried again and the
// files stay.
func TestUnreadableRecordDiscardsArtifacts(t *testing.T) {
	for name, tc := range map[string]struct {
		spoil   func(t *testing.T, path string)
		discard bool
	}{
		"missing": {func(*testing.T, string) {}, true},
		"malformed": {func(t *testing.T, path string) {
			if err := os.WriteFile(path, []byte("{"), 0o644); err != nil {
				t.Fatal(err)
			}
		}, true},
		"bad field": {func(t *testing.T, path string) {
			if err := os.WriteFile(path, []byte(`{"Job":{"time_limit":"bad"}}`), 0o644); err != nil {
				t.Fatal(err)
			}
		}, true},
		"a directory": {func(t *testing.T, path string) {
			if err := os.Mkdir(path, 0o755); err != nil {
				t.Fatal(err)
			}
		}, true},
		"unreadable": {func(t *testing.T, path string) {
			skipIfRoot(t)
			if err := os.WriteFile(path, []byte("{}"), 0); err != nil {
				t.Fatal(err)
			}
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			g := newTestRig(t)
			e := &ending{runID: job.NewRunID(), o: outcome{state: Exited, reason: "Completed"}, stopped: true}
			if err := os.MkdirAll(g.r.store.Dir, 0o755); err != nil {
				t.Fatal(err)
			}
			tc.spoil(t, g.r.store.path(e.runID))
			err := g.r.keepArtifacts(e)
			calls := g.backend.artifactsRequests()
			if tc.discard {
				if err != nil || !e.artifactsDone || e.artifacts != nil {
					t.Fatalf("keepArtifacts: %v, done %v, %+v", err, e.artifactsDone, e.artifacts)
				}
				if len(calls) != 1 || !calls[0].Discard {
					t.Errorf("Artifacts calls %+v, want one Discard", calls)
				}
				return
			}
			if err == nil || e.artifactsDone || len(calls) != 0 {
				t.Errorf("keepArtifacts: %v, done %v, calls %+v; want it tried again", err, e.artifactsDone, calls)
			}
		})
	}
}

// A run still Starting when the runner stopped may have had its sandbox
// made: Reconcile archives what its job wrote.
func TestReconcileArchivesStartingRun(t *testing.T) {
	g := newTestRig(t)
	pub, key := testClientKey(t)
	e := g.pendingEnding(pub, Starting, time.Now().UTC())
	g.backend.setArtifacts(e.runID, map[string]string{"early.txt": "written"})
	if err := g.r.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	rec := g.record(e.runID)
	if rec.Artifacts == nil || rec.Artifacts.Files != 1 {
		t.Fatalf("record %+v", rec)
	}
	if got := openArchive(t, g.r.artifactPath(e.runID), key); got["early.txt"] != "written" {
		t.Errorf("archive holds %v", got)
	}
}

// A run whose end could not be written yet is kept as long as one that
// ends now: an hour-long run's archive for a day.
func TestExpiryOfRunWhoseEndIsUnwritten(t *testing.T) {
	g := newTestRig(t)
	pub, _ := testClientKey(t)
	e := g.pendingEnding(pub, Running, time.Now().UTC().Add(-time.Hour))
	g.backend.setArtifacts(e.runID, map[string]string{"out.txt": "x"})
	if err := g.r.keepArtifacts(e); err != nil {
		t.Fatal(err)
	}
	if d := e.artifacts.Expires.Sub(time.Now().Add(24 * time.Hour)); d > time.Second || d < -time.Second {
		t.Errorf("Expires %v, want a day from now", e.artifacts.Expires)
	}
}

// Once the copy is in place the archive is stored, even if its source
// can't be removed (removeStaged tries again).
func TestArtifactsCopiedButSourceStuck(t *testing.T) {
	skipIfRoot(t)
	dir := t.TempDir()
	stage := filepath.Join(dir, "staging")
	if err := os.Mkdir(stage, 0o755); err != nil {
		t.Fatal(err)
	}
	src, dst := filepath.Join(stage, "r.artifacts.age"), filepath.Join(dir, "r.age")
	if err := os.WriteFile(src, []byte("ciphertext"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(stage, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(stage, 0o755) })
	exdev := func(oldpath, newpath string) error {
		return &os.LinkError{Op: "rename", Old: oldpath, New: newpath, Err: syscall.EXDEV}
	}
	if err := moveArchive(exdev, src, dst); err != nil {
		t.Fatalf("moveArchive: %v, want success once the copy is in place", err)
	}
	if b, err := os.ReadFile(dst); err != nil || string(b) != "ciphertext" {
		t.Errorf("stored %q %v", b, err)
	}
}

// The log the sink gets says only whether there were artifacts, how many
// files and how large; what was left out stays local.
func TestKeptArtifactsLogLine(t *testing.T) {
	g := newTestRig(t)
	local := &logBuffer{}
	g.r.localLog = slog.New(slog.NewTextHandler(local, nil))
	pub, _ := testClientKey(t)
	g.r.backend = &skippingBackend{fakeBackend: g.backend, skipped: 3}
	g.artifactsRun(pub, map[string]string{"out.txt": "x"}, exitedOK)
	if !strings.Contains(g.logs.String(), "kept the run's artifacts") || strings.Contains(g.logs.String(), "skipped") {
		t.Errorf("shipped log:\n%s", g.logs)
	}
	if !strings.Contains(local.String(), "skipped=3") {
		t.Errorf("local log does not say what was left out:\n%s", local)
	}
}

// Reconcile's archive ends with Reconcile's context, so a wedged warden
// can't hold the runner's start, nor a SIGTERM during it: the ending stays
// pending for the next start.
func TestReconcileArchiveEndsWithItsContext(t *testing.T) {
	g := newTestRig(t)
	pub, _ := testClientKey(t)
	e := g.pendingEnding(pub, Exited, time.Now().UTC())
	g.r.Close()
	r := New(g.cfg, g.backend)
	t.Cleanup(r.Close)
	r.SetLog(slog.New(slog.NewTextHandler(g.logs, nil)))
	r.localLog, r.store.Log = r.log, r.log
	ctx, cancel := context.WithCancel(context.Background())
	g.backend.onArtifacts = func(actx context.Context, req warden.ArtifactsRequest) error {
		if req.Discard {
			return nil
		}
		cancel() // SIGTERM arrives while the warden is wedged
		select {
		case <-actx.Done():
			return actx.Err()
		case <-time.After(5 * time.Second):
			return errors.New("the archive outlived Reconcile's context")
		}
	}
	start := time.Now()
	_ = r.Reconcile(ctx)
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("Reconcile took %v after its context ended", d)
	}
	if rec := g.record(e.runID); !rec.TeardownPending || rec.Artifacts != nil {
		t.Errorf("record %+v, want the ending left for the next start", rec)
	}
	if logs := g.logs.String(); strings.Contains(logs, "could not stop run") || !strings.Contains(logs, "left for the next start") {
		t.Errorf("log does not say the ending was left for the next start:\n%s", logs)
	}
}
