// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package runner

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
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
	"allmyram.org/internal/trust/trusttest"
	"allmyram.org/internal/warden"
	"allmyram.org/job"
)

func testArtifactIdentity(t *testing.T) *age.HybridIdentity {
	t.Helper()
	id, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func testClientKey(t *testing.T) (ssh.PublicKey, *age.HybridIdentity) {
	t.Helper()
	return trusttest.HybridSigner(t).PublicKey(), testArtifactIdentity(t)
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
	if _, err := artifacts.Unpack(f, []age.Identity{id}, dst); err != nil {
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
	recipient := ""
	var expiry time.Time
	if pub != nil {
		expiry = time.Now().Add(21 * 24 * time.Hour)
		recipient = testArtifactIdentity(g.t).Recipient().String()
	}
	// A snapshot of its own, so one rig can make several runs.
	repo, snap := g.seed(map[string]string{"a.txt": strconv.FormatInt(time.Now().UnixNano(), 10)})
	id, err := g.r.Submit(context.Background(), SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap, ClientKey: pub, ArtifactKeyExpires: expiry, ArtifactRecipient: recipient})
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
	t.Parallel()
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

func TestHybridSubmitNeedsArtifactRecipient(t *testing.T) {
	g := newTestRig(t)
	repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
	id, err := g.r.Submit(t.Context(), SubmitRequest{
		Job: testJob(), Repo: repo, Snapshot: snap, ClientKey: trusttest.HybridSigner(t).PublicKey(),
	})
	if id != "" || err == nil || !strings.Contains(err.Error(), "artifact recipient") {
		t.Fatalf("missing artifact recipient: run %q, err %v", id, err)
	}
}

func TestInvalidArtifactRecipient(t *testing.T) {
	g := newTestRig(t)
	repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
	pub, id := testClientKey(t)
	for _, req := range []SubmitRequest{
		{ClientKey: pub, ArtifactRecipient: id.Recipient().String()},
		{ClientKey: pub, ArtifactKeyExpires: time.Now().Add(21 * 24 * time.Hour), ArtifactRecipient: id.String()},
		{ClientKey: pub, ArtifactKeyExpires: time.Now().Add(21 * 24 * time.Hour), ArtifactRecipient: string(ssh.MarshalAuthorizedKey(pub))},
		{ArtifactKeyExpires: time.Now().Add(21 * 24 * time.Hour), ArtifactRecipient: id.Recipient().String()},
	} {
		req.Job, req.Repo, req.Snapshot = testJob(), repo, snap
		run, err := g.r.Submit(t.Context(), req)
		if run != "" || err == nil || !strings.Contains(err.Error(), "artifact recipient") || strings.Contains(err.Error(), id.String()) {
			t.Fatal("expected safe artifact recipient refusal")
		}
	}
}

func TestSubmitRecordsClientKey(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	pub, key := testClientKey(t)
	repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
	id, err := g.r.Submit(context.Background(), SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap, ClientKey: pub, ArtifactKeyExpires: time.Now().Add(21 * 24 * time.Hour), ArtifactRecipient: key.Recipient().String()})
	if err != nil {
		t.Fatal(err)
	}
	rec := g.record(id)
	if want := key.Recipient().String(); rec.ArtifactRecipient != want {
		t.Errorf("ClientKey %q, want %q", rec.ArtifactRecipient, want)
	}
	if rec.ClientKeyID != ssh.FingerprintSHA256(pub) {
		t.Errorf("ClientKeyID %q, want %q", rec.ClientKeyID, ssh.FingerprintSHA256(pub))
	}

	id, err = g.r.Submit(context.Background(), SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap})
	if err != nil {
		t.Fatal(err)
	}
	if rec := g.record(id); rec.ArtifactRecipient != "" || rec.ClientKeyID != "" {
		t.Errorf("a submit with no key recorded %q, %q", rec.ArtifactRecipient, rec.ClientKeyID)
	}

	// A valid recipient cannot authorize an unsupported SSH key.
	ecKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	other, err := ssh.NewPublicKey(&ecKey.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	id, err = g.r.Submit(t.Context(), SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap, ClientKey: other, ArtifactKeyExpires: time.Now().Add(21 * 24 * time.Hour), ArtifactRecipient: key.Recipient().String()})
	if id != "" || err == nil || !strings.Contains(err.Error(), "hybrid SSH") {
		t.Fatalf("unsupported client: run %q, err %v", id, err)
	}
}

// The submit command takes the key from the session's certificate.
func TestSubmitCommandRecordsSessionKey(t *testing.T) {
	t.Parallel()
	s := newSSHRig(t)
	repo, snap := s.seed(map[string]string{"a.txt": "a\n"})
	body, err := json.Marshal(SubmitRequest{ArtifactKeyExpires: time.Now().Add(21 * 24 * time.Hour), ArtifactRecipient: testArtifactIdentity(t).Recipient().String(), Job: testJob(), Repo: repo, Snapshot: snap})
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

func TestArtifactKeyExpiry(t *testing.T) {
	for _, tc := range []struct {
		name      string
		remaining time.Duration
		empty     bool
	}{
		{"shortened", time.Minute, false}, {"expired", -time.Minute, false}, {"empty after expiry", -time.Minute, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newTestRig(t)
			pub, key := testClientKey(t)
			repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
			expires := time.Now().UTC().Add(tc.remaining)
			id, err := g.r.Submit(t.Context(), SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap, ClientKey: pub, ArtifactRecipient: key.Recipient().String(), ArtifactKeyExpires: expires})
			if err != nil {
				t.Fatal(err)
			}
			if !tc.empty {
				g.backend.setArtifacts(id, map[string]string{"out.txt": "hello"})
			}
			g.backend.setStatus(id, exitedOK)
			rec := g.waitFor(id, tornDown)
			if rec.Reason != "Completed" || rec.ExitCode != 0 || (rec.Artifacts == nil) != tc.empty {
				t.Fatalf("run %s: %s, artifacts %+v", id, rec.Reason, rec.Artifacts)
			}
			if tc.empty {
				assertEmpty(t, g.cfg.StagingRoot)
				return
			}
			if tc.remaining > 0 {
				if !rec.Artifacts.Available() || !rec.Artifacts.Expires.Equal(expires) {
					t.Fatalf("availability %+v, key expires %v", rec.Artifacts, expires)
				}
			} else {
				if rec.Artifacts.Available() || rec.Artifacts.NotKept != "artifact decryption key expired" {
					t.Fatalf("expired key: %+v", rec.Artifacts)
				}
				if _, err := os.Stat(g.r.artifactPath(id)); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("expired archive: %v", err)
				}
			}
			assertEmpty(t, g.cfg.StagingRoot)
		})
	}
}

func TestRunKeepsArtifacts(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	pub, key := testClientKey(t)
	var pendingAtArtifacts bool
	g.backend.onArtifacts = func(_ context.Context, r warden.ArtifactsRequest) error {
		pendingAtArtifacts = g.record(r.RunID).TeardownPending
		return nil
	}
	repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
	id, err := g.r.Submit(context.Background(), SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap, ClientKey: pub, ArtifactKeyExpires: time.Now().Add(21 * 24 * time.Hour), ArtifactRecipient: key.Recipient().String()})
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
	if calls := archiveCalls(g.backend); len(calls) != 1 || calls[0].Recipient != key.Recipient().String() {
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
	t.Parallel()
	g := newTestRig(t)
	nb := g.nativeRig()
	pub, key := testClientKey(t)
	repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
	id, err := g.r.Submit(context.Background(), SubmitRequest{Job: nativeJob(), Repo: repo, Snapshot: snap, ClientKey: pub, ArtifactKeyExpires: time.Now().Add(21 * 24 * time.Hour), ArtifactRecipient: key.Recipient().String()})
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
	skipIfRoot(t)
	g := newTestRig(t)
	wsRoot := g.useWorkspaceRoot()
	pub, key := testClientKey(t)
	repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
	id, err := g.r.Submit(context.Background(), SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap, ClientKey: pub, ArtifactKeyExpires: time.Now().Add(21 * 24 * time.Hour), ArtifactRecipient: key.Recipient().String()})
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
	t.Parallel()
	g := newTestRig(t)
	pub, key := testClientKey(t)
	g.backend.setStopErr(errors.New("warden: stop: containerd is unavailable"))
	repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
	id, err := g.r.Submit(context.Background(), SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap, ClientKey: pub, ArtifactKeyExpires: time.Now().Add(21 * 24 * time.Hour), ArtifactRecipient: key.Recipient().String()})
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
	t.Parallel()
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
	t.Parallel()
	t.Run("linux", func(t *testing.T) {
		g := newTestRig(t)
		pub, key := testClientKey(t)
		g.backend.createErr = errors.New("warden: create: image pull failed")
		repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
		id, err := g.r.Submit(context.Background(), SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap, ClientKey: pub, ArtifactKeyExpires: time.Now().Add(21 * 24 * time.Hour), ArtifactRecipient: key.Recipient().String()})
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
		pub, key := testClientKey(t)
		nb.createErr = errors.New("tartvm: clone failed")
		repo, snap := g.seed(map[string]string{"a.txt": "a\n"})
		id, err := g.r.Submit(context.Background(), SubmitRequest{Job: nativeJob(), Repo: repo, Snapshot: snap, ClientKey: pub, ArtifactKeyExpires: time.Now().Add(21 * 24 * time.Hour), ArtifactRecipient: key.Recipient().String()})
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
	t.Parallel()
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
	id, err := g.r.Submit(context.Background(), SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap, ClientKey: pub, ArtifactKeyExpires: time.Now().Add(21 * 24 * time.Hour), ArtifactRecipient: key.Recipient().String()})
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
	t.Parallel()
	g := newTestRig(t)
	g.nativeRig()
	key := testArtifactIdentity(t).Recipient().String()
	now := time.Now().UTC()
	running := Record{RunID: "r-0000000000000001", State: Running, Job: nativeJob(), Created: now, ArtifactKeyExpires: time.Now().Add(21 * 24 * time.Hour), ArtifactRecipient: key}
	unstarted := Record{RunID: "r-0000000000000002", State: Stopped, Reason: "StartFailed", ExitCode: -1, TeardownPending: true,
		Job: nativeJob(), Created: now, Finished: now, ArtifactKeyExpires: time.Now().Add(21 * 24 * time.Hour), ArtifactRecipient: key}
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
func (g *testRig) pendingEnding(key *age.HybridIdentity, state State, created time.Time) *ending {
	g.t.Helper()
	rec := Record{RunID: job.NewRunID(), State: state, Job: testJob(), Created: created, TeardownPending: state != Running}
	if state != Running {
		rec.Reason, rec.Finished = "Completed", time.Now().UTC()
	}
	if key != nil {
		rec.ArtifactKeyExpires = time.Now().Add(21 * 24 * time.Hour)
		rec.ArtifactRecipient = key.Recipient().String()
	}
	if err := g.r.store.Put(rec); err != nil {
		g.t.Fatal(err)
	}
	return &ending{runID: rec.RunID, o: outcome{state: Exited, reason: "Completed"}, stopped: true}
}

// The result goes on the record as soon as the archive is stored, before
// the final write: a restart in between must find it there.
func TestKeptArtifactsRecordedAtOnce(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	key := testArtifactIdentity(t)
	e := g.pendingEnding(key, Exited, time.Now().UTC())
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
	t.Parallel()
	g := newTestRig(t)
	key := testArtifactIdentity(t)
	e := g.pendingEnding(key, Exited, time.Now().UTC())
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
	t.Parallel()
	g := newTestRig(t)
	key := testArtifactIdentity(t)
	e := g.pendingEnding(key, Exited, time.Now().UTC())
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
	t.Parallel()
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
	t.Parallel()
	g := newTestRig(t)
	key := testArtifactIdentity(t)
	e := g.pendingEnding(key, Starting, time.Now().UTC())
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
	t.Parallel()
	g := newTestRig(t)
	key := testArtifactIdentity(t)
	before := time.Now().UTC()
	created := before.Add(-time.Hour)
	e := g.pendingEnding(key, Running, created)
	g.backend.setArtifacts(e.runID, map[string]string{"out.txt": "x"})
	if err := g.r.keepArtifacts(e); err != nil {
		t.Fatal(err)
	}
	after := time.Now().UTC()
	// keepFor scales run duration by 24, so wall-clock time between
	// pendingEnding and keepArtifacts shifts Expires by 25x that elapsed
	// time; bracket against [before, after] rather than a fixed +/-1s window.
	lo := before.Add(24 * time.Hour)
	hi := after.Add(24*time.Hour + 24*after.Sub(before))
	if e.artifacts.Expires.Before(lo) || e.artifacts.Expires.After(hi) {
		t.Errorf("Expires %v, want within [%v, %v]", e.artifacts.Expires, lo, hi)
	}
}

// Once the copy is in place the archive is stored, even if its source
// can't be removed (removeStaged tries again).
func TestArtifactsCopiedButSourceStuck(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
	g := newTestRig(t)
	key := testArtifactIdentity(t)
	e := g.pendingEnding(key, Exited, time.Now().UTC())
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

// fetch runs `artifacts RUN` over client and returns its header line and
// the bytes that follow it.
func (s *sshRig) fetch(client *ssh.Client, runID string) (header string, body string) {
	s.t.Helper()
	out, stderr, status := s.runOn(client, "artifacts "+runID, "")
	if status != 0 {
		s.t.Fatalf("artifacts %s: status %d stderr %q", runID, status, stderr)
	}
	header, body, ok := strings.Cut(out, "\n")
	if !ok {
		s.t.Fatalf("artifacts %s: no header line in %q", runID, out)
	}
	return header, body
}

// fields decodes a JSON object into its fields, raw.
func fields(t *testing.T, line string) map[string]json.RawMessage {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal([]byte(line), &m); err != nil {
		t.Fatalf("%q: %v", line, err)
	}
	return m
}

// lastLine is the last line of out: attach's final line.
func lastLine(out string) string {
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	return lines[len(lines)-1]
}

// holdArtifacts makes the fake's archiving calls wait until the returned
// release is called (or their context ends); entered gets a value as each
// begins. Release is also called at the test's end.
func holdArtifacts(t *testing.T, f *fakeBackend) (entered <-chan string, release func()) {
	t.Helper()
	in, hold := make(chan string, 8), make(chan struct{})
	release = sync.OnceFunc(func() { close(hold) })
	t.Cleanup(release)
	f.mu.Lock()
	f.onArtifacts = func(ctx context.Context, r warden.ArtifactsRequest) error {
		if r.Discard {
			return nil
		}
		in <- r.RunID
		select {
		case <-hold:
		case <-ctx.Done():
		}
		return nil
	}
	f.mu.Unlock()
	return in, release
}

// submitArtifactsRun submits a run with the client key pub whose job
// writes files, and ends it, without waiting for its teardown.
func (g *testRig) submitArtifactsRun(pub ssh.PublicKey, files map[string]string) string {
	key := testArtifactIdentity(g.t)
	g.t.Helper()
	repo, snap := g.seed(map[string]string{"a.txt": strconv.FormatInt(time.Now().UnixNano(), 10)})
	id, err := g.r.Submit(context.Background(), SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap, ClientKey: pub, ArtifactKeyExpires: time.Now().Add(21 * 24 * time.Hour), ArtifactRecipient: key.Recipient().String()})
	if err != nil {
		g.t.Fatal(err)
	}
	g.backend.setArtifacts(id, files)
	g.backend.setStatus(id, exitedOK)
	return id
}

func TestFetchServesSubmitter(t *testing.T) {
	t.Parallel()
	s := newSSHRig(t)
	id, rec := s.artifactsRun(s.clientKey, map[string]string{"out.txt": "hello\n"}, exitedOK)
	want, err := os.ReadFile(s.r.artifactPath(id))
	if err != nil {
		t.Fatal(err)
	}

	header, body := s.fetch(s.client, id)
	var h ArtifactsHeader
	if err := json.Unmarshal([]byte(header), &h); err != nil {
		t.Fatalf("header %q: %v", header, err)
	}
	if !h.Available || h.Bytes != int64(len(want)) || h.Files != 1 || !h.Expires.Equal(rec.Artifacts.Expires) || h.Pending || h.Gone != "" || h.NotKept != "" {
		t.Errorf("header %+v, want available, %d bytes, 1 file, expiring %v", h, len(want), rec.Artifacts.Expires)
	}
	if body != string(want) {
		t.Errorf("served %d bytes, want the archive's %d, equal", len(body), len(want))
	}

	before := time.Now().UTC()
	if out, stderr, status := s.run("artifacts-done "+id, ""); status != 0 || out != "" {
		t.Fatalf("artifacts-done: status %d stdout %q stderr %q", status, out, stderr)
	}
	if _, err := os.Stat(s.r.artifactPath(id)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("archive after artifacts-done: %v, want it gone", err)
	}
	a := s.record(id).Artifacts
	if a == nil || a.Gone != GoneFetched || a.GoneAt.Before(before) || a.GoneAt.After(time.Now()) || a.GoneAt.Location() != time.UTC {
		t.Errorf("artifacts after artifacts-done %+v, want gone %q at about now, UTC", a, GoneFetched)
	}

	header, body = s.fetch(s.client, id)
	got := fields(t, header)
	if len(got) != 3 || string(got["available"]) != "false" || string(got["gone"]) != `"fetched"` || got["gone_at"] == nil || body != "" {
		t.Errorf("fetch after artifacts-done: %s then %d bytes, want exactly available false, gone fetched and gone_at", header, len(body))
	}
	var again ArtifactsHeader
	if err := json.Unmarshal([]byte(header), &again); err != nil || !again.GoneAt.Equal(a.GoneAt) {
		t.Errorf("gone_at in %s, want %v", header, a.GoneAt)
	}
	// A second confirmation changes nothing.
	if _, stderr, status := s.run("artifacts-done "+id, ""); status != 0 {
		t.Fatalf("second artifacts-done: status %d stderr %q", status, stderr)
	}
	if b := s.record(id).Artifacts; b == nil || *b != *a {
		t.Errorf("artifacts after a second artifacts-done %+v, want %+v", b, a)
	}
}

func TestOtherKeySeesNoArtifacts(t *testing.T) {
	t.Parallel()
	s := newSSHRig(t)
	other, _ := s.dial()
	id, _ := s.artifactsRun(s.clientKey, map[string]string{"out.txt": "hello\n"}, exitedOK)
	none, _ := s.artifactsRun(s.clientKey, nil, exitedOK)

	ownNone, _, _ := s.runOn(s.client, "artifacts "+none, "")
	if ownNone != `{"available":false}`+"\n" {
		t.Fatalf("the submitter's fetch of a run with no artifacts: %q", ownNone)
	}
	if got, stderr, status := s.runOn(other, "artifacts "+id, ""); got != ownNone || status != 0 {
		t.Errorf("another key's fetch: %q (status %d, stderr %q), want exactly %q", got, status, stderr, ownNone)
	}

	for _, command := range []string{"attach " + id, "status " + id} {
		out, stderr, status := s.runOn(other, command, "")
		if status != 0 {
			t.Fatalf("%s as another key: status %d stderr %q", command, status, stderr)
		}
		got := fields(t, lastLine(out))
		if _, ok := got["artifacts"]; ok {
			t.Errorf("%s as another key shows artifacts: %s", command, lastLine(out))
		}
		if _, ok := got["artifacts_pending"]; ok {
			t.Errorf("%s as another key shows artifacts_pending: %s", command, lastLine(out))
		}
		// The submitter sees them.
		out, _, _ = s.run(command, "")
		var own struct {
			Artifacts *ArtifactsResult `json:"artifacts"`
		}
		if err := json.Unmarshal([]byte(lastLine(out)), &own); err != nil || own.Artifacts == nil || own.Artifacts.Files != 1 {
			t.Errorf("%s as the submitter: %s, want its artifacts", command, lastLine(out))
		}
	}

	if _, stderr, status := s.runOn(other, "artifacts-done "+id, ""); status != 0 {
		t.Fatalf("artifacts-done as another key: status %d stderr %q", status, stderr)
	}
	if _, err := os.Stat(s.r.artifactPath(id)); err != nil {
		t.Errorf("archive after another key's artifacts-done: %v", err)
	}
	if a := s.record(id).Artifacts; !a.Available() {
		t.Errorf("artifacts after another key's artifacts-done %+v, want still available", a)
	}
}

func TestFetchPendingWhileTearingDown(t *testing.T) {
	t.Parallel()
	s := newSSHRig(t)
	other, _ := s.dial()
	entered, release := holdArtifacts(t, s.backend)
	repo, snap := s.seed(map[string]string{"a.txt": "a\n"})
	id, err := s.r.Submit(context.Background(), SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap, ClientKey: s.clientKey, ArtifactKeyExpires: time.Now().Add(21 * 24 * time.Hour), ArtifactRecipient: testArtifactIdentity(t).Recipient().String()})
	if err != nil {
		t.Fatal(err)
	}
	// While the run is going, its artifacts are still to come.
	if header, _ := s.fetch(s.client, id); header != `{"available":false,"pending":true}` {
		t.Errorf("fetch of a running run: %s", header)
	}
	s.backend.setArtifacts(id, map[string]string{"out.txt": "hello\n"})
	s.backend.setStatus(id, exitedOK)
	<-entered
	if header, _ := s.fetch(s.client, id); header != `{"available":false,"pending":true}` {
		t.Errorf("fetch while the archive is made: %s", header)
	}
	if header, _ := s.fetch(other, id); header != `{"available":false}` {
		t.Errorf("another key's fetch while the archive is made: %s", header)
	}
	release()
	s.waitFor(id, tornDown)
	var h ArtifactsHeader
	if header, _ := s.fetch(s.client, id); json.Unmarshal([]byte(header), &h) != nil || !h.Available || h.Pending {
		t.Errorf("fetch once the run is torn down: %s", header)
	}
}

func TestAttachWaitsForArtifacts(t *testing.T) {
	t.Parallel()
	s := newSSHRig(t)
	other, _ := s.dial()
	entered, release := holdArtifacts(t, s.backend)
	id := s.submitArtifactsRun(s.clientKey, map[string]string{"out.txt": "hello\n"})
	<-entered

	// Another key's attach doesn't wait for artifacts it can't have.
	out, stderr, status := s.runOn(other, "attach "+id, "")
	if status != 0 {
		t.Fatalf("attach as another key: status %d stderr %q", status, stderr)
	}
	if got := fields(t, lastLine(out)); got["artifacts"] != nil || got["artifacts_pending"] != nil {
		t.Errorf("another key's final line %s", lastLine(out))
	}

	type result struct {
		out    string
		status int
	}
	done := make(chan result, 1)
	go func() {
		out, _, status := s.run("attach "+id, "")
		done <- result{out, status}
	}()
	select {
	case r := <-done:
		t.Fatalf("the submitter's attach ended while the archive was being made: %q", r.out)
	case <-time.After(200 * time.Millisecond):
	}
	release()
	r := <-done
	var final finalLine
	if err := json.Unmarshal([]byte(lastLine(r.out)), &final); err != nil || r.status != 0 {
		t.Fatalf("attach: status %d, %q: %v", r.status, r.out, err)
	}
	if final.Artifacts == nil || final.Artifacts.Files != 1 || final.ArtifactsPending || final.OutputMayBeIncomplete {
		t.Errorf("final line %s, want 1 file, not pending, output complete", lastLine(r.out))
	}

	// One whose archive takes longer than artifactsWait says so.
	s.r.artifactsWait = 100 * time.Millisecond
	entered, release = holdArtifacts(t, s.backend)
	id = s.submitArtifactsRun(s.clientKey, map[string]string{"out.txt": "hello\n"})
	<-entered
	out, stderr, status = s.run("attach "+id, "")
	if status != 0 {
		t.Fatalf("attach: status %d stderr %q", status, stderr)
	}
	got := fields(t, lastLine(out))
	if string(got["artifacts_pending"]) != "true" || got["artifacts"] != nil {
		t.Errorf("final line %s, want artifacts_pending and no artifacts", lastLine(out))
	}
	release()
	s.waitFor(id, tornDown)
}

func TestFetchNotKept(t *testing.T) {
	t.Parallel()
	s := newSSHRig(t)
	other, _ := s.dial()
	s.backend.artifactsNotKept = artifacts.NotKeptTooLarge
	id, _ := s.artifactsRun(s.clientKey, map[string]string{"out.txt": "hello\n"}, exitedOK)
	want, err := json.Marshal(map[string]any{"available": false, "not_kept": artifacts.NotKeptTooLarge})
	if err != nil {
		t.Fatal(err)
	}
	if header, body := s.fetch(s.client, id); header != string(want) || body != "" {
		t.Errorf("fetch: %s then %d bytes, want %s alone", header, len(body), want)
	}
	if header, _ := s.fetch(other, id); header != `{"available":false}` {
		t.Errorf("another key's fetch: %s", header)
	}
}

func TestFetchUnknownRun(t *testing.T) {
	t.Parallel()
	s := newSSHRig(t)
	const unknown = "r-0000000000000009"
	for _, command := range []string{"artifacts", "artifacts-done"} {
		_, wantErr, wantStatus := s.run("status "+unknown, "")
		out, stderr, status := s.run(command+" "+unknown, "")
		if status != wantStatus || stderr != wantErr || out != "" || !strings.Contains(stderr, "no run "+unknown) {
			t.Errorf("%s of an unknown run: status %d stdout %q stderr %q, want status's %d %q", command, status, out, stderr, wantStatus, wantErr)
		}
		if _, stderr, status := s.run(command+" ../x", ""); status != 1 || !strings.Contains(stderr, "is not a run ID") {
			t.Errorf("%s ../x: status %d stderr %q", command, status, stderr)
		}
		if _, stderr, status := s.run(command, ""); status != 1 || !strings.Contains(stderr, "usage: "+command+" RUN") {
			t.Errorf("%s with no run: status %d stderr %q", command, status, stderr)
		}
	}
}

func TestFetchMissingArchive(t *testing.T) {
	t.Parallel()
	s := newSSHRig(t)
	id, _ := s.artifactsRun(s.clientKey, map[string]string{"out.txt": "hello\n"}, exitedOK)
	if err := os.Remove(s.r.artifactPath(id)); err != nil {
		t.Fatal(err)
	}
	header, body := s.fetch(s.client, id)
	got := fields(t, header)
	if string(got["available"]) != "false" || string(got["gone"]) != `"missing"` || got["gone_at"] == nil || body != "" {
		t.Errorf("fetch of a missing archive: %s then %d bytes", header, len(body))
	}
	if a := s.record(id).Artifacts; a == nil || a.Gone != GoneMissing || a.GoneAt.IsZero() {
		t.Errorf("artifacts %+v, want gone missing", a)
	}
	if !strings.Contains(s.logs.String(), "archive missing") || !strings.Contains(s.logs.String(), id) {
		t.Errorf("no log of the missing archive in %q", s.logs.String())
	}
}

func TestCancelWhileArchivingSucceeds(t *testing.T) {
	t.Parallel()
	s := newSSHRig(t)
	// Long enough that the archive, which this Cancel's stop sets off,
	// has begun when the wait runs out; the archive is held past it.
	s.r.stopWait = time.Second
	s.r.outputWait = 100 * time.Millisecond
	s.r.artifactsWait = 300 * time.Millisecond
	entered, release := holdArtifacts(t, s.backend)
	repo, snap := s.seed(map[string]string{"a.txt": "a\n"})
	id, err := s.r.Submit(context.Background(), SubmitRequest{Job: testJob(), Repo: repo, Snapshot: snap, ClientKey: s.clientKey, ArtifactKeyExpires: time.Now().Add(21 * 24 * time.Hour), ArtifactRecipient: testArtifactIdentity(t).Recipient().String()})
	if err != nil {
		t.Fatal(err)
	}
	s.backend.setArtifacts(id, map[string]string{"out.txt": "hello\n"})
	// The job is stopped and its artifacts are being archived when the
	// cancel's wait runs out: the cancel has done its work.
	cancelled := make(chan error, 1)
	go func() { cancelled <- s.r.Cancel(context.Background(), id) }()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the cancel never set off the archive")
	}
	if err := <-cancelled; err != nil {
		t.Errorf("Cancel while the artifacts are archived: %v", err)
	}
	if err := s.r.Cancel(context.Background(), id); err != nil {
		t.Errorf("a second Cancel while the artifacts are archived: %v", err)
	}
	// Its output is complete once its sandbox is stopped, however long the
	// archive takes.
	time.Sleep(s.r.outputWait)
	out, stderr, status := s.run("attach "+id, "")
	if status != 0 {
		t.Fatalf("attach: status %d stderr %q", status, stderr)
	}
	if got := fields(t, lastLine(out)); got["output_may_be_incomplete"] != nil || string(got["artifacts_pending"]) != "true" {
		t.Errorf("final line %s, want the output complete and the artifacts pending", lastLine(out))
	}
	release()
	s.waitFor(id, tornDown)
}

func TestDefaultArtifactsWaitCoversArchiving(t *testing.T) {
	t.Parallel()
	if defaultArtifactsWait < defaultArtifactsTimeout+defaultPadResultWait {
		t.Errorf("defaultArtifactsWait %v is shorter than one Artifacts call (%v) and the pads after it (%v)", defaultArtifactsWait, defaultArtifactsTimeout, defaultPadResultWait)
	}
	if r := New(Config{ArtifactsRoot: t.TempDir()}, &fakeBackend{}); r.artifactsWait != defaultArtifactsWait {
		t.Errorf("artifactsWait %v, want %v", r.artifactsWait, defaultArtifactsWait)
	}
}

// A Stop that keeps failing holds back the archive of a run that is not
// native, so attach gives up on its artifacts as it does on its output.
func TestAttachDoesNotWaitForArtifactsBehindAFailingStop(t *testing.T) {
	t.Parallel()
	s := newSSHRig(t)
	s.r.outputWait = 100 * time.Millisecond
	s.backend.setStopErr(errors.New("warden: dial unix: connection refused"))
	id := s.submitArtifactsRun(s.clientKey, map[string]string{"out.txt": "hello\n"})
	s.waitFor(id, finished)
	type result struct {
		out    string
		status int
	}
	done := make(chan result, 1)
	go func() {
		out, _, status := s.run("attach "+id, "")
		done <- result{out, status}
	}()
	select {
	case r := <-done:
		got := fields(t, lastLine(r.out))
		if r.status != 0 || string(got["artifacts_pending"]) != "true" || got["artifacts"] != nil {
			t.Errorf("attach: status %d final line %s, want artifacts pending", r.status, lastLine(r.out))
		}
	case <-time.After(5 * time.Second):
		t.Fatal("attach waited for artifacts behind a Stop that keeps failing")
	}
}

// A run that left no artifacts records none, so once the backend has said
// so, the submitter's attach gives its final line without waiting for the
// rest of the teardown. The teardown here is held after the archive by a
// final record write that fails until the test lets it through.
func TestAttachDoesNotWaitForTeardownWhenNoArtifacts(t *testing.T) {
	t.Parallel()
	skipIfRoot(t)
	s := newSSHRig(t)
	s.r.artifactsWait = time.Minute
	runs := filepath.Join(s.cfg.StateDir, "runs")
	t.Cleanup(func() { os.Chmod(runs, 0o755) })
	archived := make(chan struct{})
	s.backend.mu.Lock()
	s.backend.onArtifacts = func(_ context.Context, r warden.ArtifactsRequest) error {
		if !r.Discard {
			if err := os.Chmod(runs, 0o555); err != nil {
				t.Error(err)
			}
			close(archived)
		}
		return nil
	}
	s.backend.mu.Unlock()
	id := s.submitArtifactsRun(s.clientKey, nil)
	select {
	case <-archived:
	case <-time.After(5 * time.Second):
		t.Fatal("the run's artifacts were never asked for")
	}
	type result struct {
		out    string
		status int
	}
	done := make(chan result, 1)
	go func() {
		out, _, status := s.run("attach "+id, "")
		done <- result{out, status}
	}()
	select {
	case r := <-done:
		got := fields(t, lastLine(r.out))
		if r.status != 0 || got["artifacts"] != nil || got["artifacts_pending"] != nil {
			t.Errorf("attach: status %d final line %s, want no artifacts and none pending", r.status, lastLine(r.out))
		}
	case <-time.After(5 * time.Second):
		t.Fatal("attach waited for the teardown of a run that left no artifacts")
	}
	if header, _ := s.fetch(s.client, id); header != `{"available":false}` {
		t.Errorf("fetch while the teardown is pending: %s, want none and none pending", header)
	}
	if err := os.Chmod(runs, 0o755); err != nil {
		t.Fatal(err)
	}
	if rec := s.waitFor(id, tornDown); rec.Artifacts != nil {
		t.Errorf("artifacts %+v, want none", rec.Artifacts)
	}
}

// Once a Stop fails, attach stops waiting for the artifacts and keeps only
// the pads' shorter wait.
func TestTeardownWaitDropsArtifactsWhenStopFails(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	g.r.padResultWait = 200 * time.Millisecond
	g.r.artifactsWait = time.Minute
	pub, key := testClientKey(t)
	rec := Record{RunID: "r-0000000000000001", JobStarted: true, State: Exited, Reason: "Completed", TeardownPending: true,
		Job: padJob(targetPad), Created: time.Now().UTC(), Finished: time.Now().UTC(),
		ArtifactKeyExpires: time.Now().Add(21 * 24 * time.Hour), ArtifactRecipient: key.Recipient().String(), ClientKeyID: ssh.FingerprintSHA256(pub)}
	if err := g.r.store.Put(rec); err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(50*time.Millisecond, func() { g.r.stopFailed.Store(rec.RunID, struct{}{}) })
	done := make(chan error, 1)
	go func() {
		_, err := g.r.waitForTeardownResults(context.Background(), rec, true)
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("waitForTeardownResults: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("attach kept the artifacts' wait after the Stop failed")
	}
}

// Artifacts recorded before the pads are published keep the artifacts'
// deadline for the pads that follow them.
func TestTeardownWaitKeepsArtifactsDeadlineForPadsAfterIt(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	g.r.padResultWait = 100 * time.Millisecond
	g.r.artifactsWait = time.Minute
	pub, key := testClientKey(t)
	rec := Record{RunID: "r-0000000000000001", JobStarted: true, State: Exited, Reason: "Completed", TeardownPending: true,
		Job: padJob(targetPad), Created: time.Now().UTC(), Finished: time.Now().UTC(),
		ArtifactKeyExpires: time.Now().Add(21 * 24 * time.Hour), ArtifactRecipient: key.Recipient().String(), ClientKeyID: ssh.FingerprintSHA256(pub)}
	if err := g.r.store.Put(rec); err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(50*time.Millisecond, func() {
		g.r.recordArtifacts(rec.RunID, &ArtifactsResult{Files: 1, Bytes: 9})
	})
	time.AfterFunc(400*time.Millisecond, func() {
		g.r.update(rec.RunID, func(cur *Record) bool {
			cur.TeardownPending, cur.PadResults = false, []PadResult{{}}
			return true
		})
	})
	got, err := g.r.waitForTeardownResults(context.Background(), rec, true)
	if err != nil || got.TeardownPending || got.Artifacts == nil {
		t.Errorf("waitForTeardownResults = %+v, %v; want the teardown done, artifacts and pads", got, err)
	}
}

// The mark that a run left no artifacts goes once its final end is
// written, so a record read before then, with no mark left to find, is
// read again: the artifacts are not called pending when the record says
// the teardown is done.
func TestArtifactsToComeRereadsAStaleRecord(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	pub, key := testClientKey(t)
	stale := Record{RunID: "r-0000000000000001", JobStarted: true, State: Exited, Reason: "Completed", TeardownPending: true,
		Job: testJob(), Created: time.Now().UTC(), Finished: time.Now().UTC(),
		ArtifactKeyExpires: time.Now().Add(21 * 24 * time.Hour), ArtifactRecipient: key.Recipient().String(), ClientKeyID: ssh.FingerprintSHA256(pub)}
	done := stale
	done.TeardownPending = false
	if err := g.r.store.Put(done); err != nil {
		t.Fatal(err)
	}
	if got, toCome := g.r.artifactsToCome(stale); toCome || got.TeardownPending {
		t.Errorf("artifactsToCome of a stale record = %+v, %v; want the record as written and none to come", got, toCome)
	}
	if err := g.r.store.Put(stale); err != nil {
		t.Fatal(err)
	}
	if _, toCome := g.r.artifactsToCome(stale); !toCome {
		t.Error("artifactsToCome of a run still being ended = false, want true")
	}
	g.r.noArtifacts.Store(stale.RunID, struct{}{})
	if _, toCome := g.r.artifactsToCome(stale); toCome {
		t.Error("artifactsToCome of a run that left none = true, want false")
	}
}

// Finding that a run left no artifacts, after the pads' own wait has run
// out, keeps the artifacts' deadline for the pads that follow, as
// artifacts recorded do.
func TestTeardownWaitKeepsArtifactsDeadlineForPadsAfterNone(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	g.r.padResultWait = 100 * time.Millisecond
	g.r.artifactsWait = time.Minute
	pub, key := testClientKey(t)
	rec := Record{RunID: "r-0000000000000001", JobStarted: true, State: Exited, Reason: "Completed", TeardownPending: true,
		Job: padJob(targetPad), Created: time.Now().UTC(), Finished: time.Now().UTC(),
		ArtifactKeyExpires: time.Now().Add(21 * 24 * time.Hour), ArtifactRecipient: key.Recipient().String(), ClientKeyID: ssh.FingerprintSHA256(pub)}
	if err := g.r.store.Put(rec); err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(200*time.Millisecond, func() { g.r.noArtifacts.Store(rec.RunID, struct{}{}) })
	time.AfterFunc(400*time.Millisecond, func() {
		g.r.update(rec.RunID, func(cur *Record) bool {
			cur.TeardownPending, cur.PadResults = false, []PadResult{{}}
			return true
		})
	})
	got, err := g.r.waitForTeardownResults(context.Background(), rec, true)
	if err != nil || got.TeardownPending || got.PadResults == nil {
		t.Errorf("waitForTeardownResults = %+v, %v; want the teardown done and the pads", got, err)
	}
}

// A Stop that works on a retry during the wait brings the artifacts'
// deadline back, and it holds for the pads after the archive.
func TestTeardownWaitResumesArtifactsDeadlineAfterStopRetry(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	g.r.padResultWait = 100 * time.Millisecond
	g.r.artifactsWait = time.Minute
	pub, key := testClientKey(t)
	rec := Record{RunID: "r-0000000000000001", JobStarted: true, State: Exited, Reason: "Completed", TeardownPending: true,
		Job: padJob(targetPad), Created: time.Now().UTC(), Finished: time.Now().UTC(),
		ArtifactKeyExpires: time.Now().Add(21 * 24 * time.Hour), ArtifactRecipient: key.Recipient().String(), ClientKeyID: ssh.FingerprintSHA256(pub)}
	if err := g.r.store.Put(rec); err != nil {
		t.Fatal(err)
	}
	g.r.stopFailed.Store(rec.RunID, struct{}{})
	time.AfterFunc(50*time.Millisecond, func() { g.r.stopFailed.Delete(rec.RunID) })
	time.AfterFunc(200*time.Millisecond, func() {
		g.r.recordArtifacts(rec.RunID, &ArtifactsResult{Files: 1, Bytes: 9})
	})
	time.AfterFunc(400*time.Millisecond, func() {
		g.r.update(rec.RunID, func(cur *Record) bool {
			cur.TeardownPending, cur.PadResults = false, []PadResult{{}}
			return true
		})
	})
	got, err := g.r.waitForTeardownResults(context.Background(), rec, true)
	if err != nil || got.TeardownPending || got.Artifacts == nil {
		t.Errorf("waitForTeardownResults = TeardownPending %v, artifacts %+v, %v; want the teardown done with artifacts", got.TeardownPending, got.Artifacts, err)
	}
}

// setExpires makes the run's kept archive expire at at.
func (g *testRig) setExpires(id string, at time.Time) {
	g.t.Helper()
	if _, err := g.r.update(id, func(rec *Record) bool {
		rec.Artifacts.Expires = at
		return true
	}); err != nil {
		g.t.Fatal(err)
	}
}

// assertArchiveGone checks that the run's archive file is gone and its
// record says why and when.
func (g *testRig) assertArchiveGone(id, why string, at time.Time) {
	g.t.Helper()
	if _, err := os.Lstat(g.r.artifactPath(id)); !errors.Is(err, fs.ErrNotExist) {
		g.t.Errorf("run %s's archive: %v, want it gone", id, err)
	}
	if a := g.record(id).Artifacts; a == nil || a.Gone != why || !a.GoneAt.Equal(at) || a.GoneAt.Location() != time.UTC {
		g.t.Errorf("run %s's artifacts %+v, want gone %q at %v, UTC", id, a, why, at)
	}
}

// assertArchiveKept checks that the run's archive is still there to fetch.
func (g *testRig) assertArchiveKept(id string) {
	g.t.Helper()
	if _, err := os.Lstat(g.r.artifactPath(id)); err != nil {
		g.t.Errorf("run %s's archive: %v, want it kept", id, err)
	}
	if a := g.record(id).Artifacts; !a.Available() {
		g.t.Errorf("run %s's artifacts %+v, want available", id, a)
	}
}

func TestSweepDeletesExpired(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	pub, _ := testClientKey(t)
	old, _ := g.artifactsRun(pub, map[string]string{"out.txt": "old"}, exitedOK)
	fresh, _ := g.artifactsRun(pub, map[string]string{"out.txt": "fresh"}, exitedOK)
	now := time.Now().UTC()
	expired := now.Add(-time.Nanosecond)
	g.setExpires(old, expired)
	g.setExpires(fresh, now.Add(time.Hour))

	g.r.sweepArtifacts(now)
	g.assertArchiveGone(old, GoneExpired, expired)
	g.assertArchiveKept(fresh)
	if logs := g.logs.String(); !strings.Contains(logs, "expired") || !strings.Contains(logs, old) {
		t.Errorf("no log of the expired archive in %q", logs)
	}
}

// A record whose archive went without it saying so is marked all the
// same: the record is what is served from.
func TestSweepMarksAnArchiveAlreadyGone(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	pub, _ := testClientKey(t)
	id, _ := g.artifactsRun(pub, map[string]string{"out.txt": "x"}, exitedOK)
	at := time.Now().UTC().Add(-time.Minute)
	g.setExpires(id, at)
	// Removed by hand after the sweep listed it, as a race would.
	path := g.r.artifactPath(id)
	removed, err := g.r.dropArchive(id, GoneExpired, func(a *ArtifactsResult) (time.Time, bool) {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		return a.Expires, true
	})
	if err != nil || !removed {
		t.Fatalf("dropArchive = %v, %v", removed, err)
	}
	g.assertArchiveGone(id, GoneExpired, at)
	if logs := g.logs.String(); strings.Contains(logs, "level=ERROR") {
		t.Errorf("an archive already gone was logged as an error:\n%s", logs)
	}
}

func TestReconcileStartsTheSweeper(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	pub, _ := testClientKey(t)
	id, _ := g.artifactsRun(pub, map[string]string{"out.txt": "x"}, exitedOK)
	at := time.Now().UTC().Add(-time.Second)
	g.setExpires(id, at)
	g.r.artifactSweepEvery = 10 * time.Millisecond
	if err := g.r.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	// The record is written before the file goes, so wait for the file.
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Lstat(g.r.artifactPath(id)); errors.Is(err, fs.ErrNotExist) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the sweeper never deleted the expired archive")
		}
		time.Sleep(5 * time.Millisecond)
	}
	g.assertArchiveGone(id, GoneExpired, at)
}

func TestDefaultArtifactSweepEvery(t *testing.T) {
	t.Parallel()
	if defaultArtifactSweepEvery != time.Minute {
		t.Errorf("defaultArtifactSweepEvery %v, want a minute", defaultArtifactSweepEvery)
	}
	if r := New(newTestRig(t).cfg, &fakeBackend{}); r.artifactSweepEvery != defaultArtifactSweepEvery {
		t.Errorf("New's artifactSweepEvery %v", r.artifactSweepEvery)
	}
}

func TestDropArtifactsOfRevokedKey(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	a, _ := testClientKey(t)
	b, _ := testClientKey(t)
	ofA, _ := g.artifactsRun(a, map[string]string{"out.txt": "a"}, exitedOK)
	ofB, _ := g.artifactsRun(b, map[string]string{"out.txt": "b"}, exitedOK)

	before := time.Now().UTC()
	g.r.DropArtifactsOf([]ssh.PublicKey{a})
	if _, err := os.Lstat(g.r.artifactPath(ofA)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("A's archive: %v, want it gone", err)
	}
	if got := g.record(ofA).Artifacts; got == nil || got.Gone != GoneRevoked || got.GoneAt.Before(before) || got.GoneAt.After(time.Now()) {
		t.Errorf("A's artifacts %+v, want gone revoked at about now", got)
	}
	g.assertArchiveKept(ofB)
	// No keys, or keys with nothing kept, change nothing.
	g.r.DropArtifactsOf(nil)
	g.r.DropArtifactsOf([]ssh.PublicKey{a})
	g.assertArchiveKept(ofB)
}

func TestReconcileRemovesOrphanArchives(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	pub, _ := testClientKey(t)
	kept, _ := g.artifactsRun(pub, map[string]string{"out.txt": "kept"}, exitedOK)
	fetched, _ := g.artifactsRun(pub, map[string]string{"out.txt": "fetched"}, exitedOK)
	// A crash between artifacts-done's record write and its remove.
	if _, err := g.r.update(fetched, func(rec *Record) bool {
		rec.Artifacts.Gone, rec.Artifacts.GoneAt = GoneFetched, time.Now().UTC()
		return true
	}); err != nil {
		t.Fatal(err)
	}
	// A crash between the move into the store and the record's write.
	unrecorded, _ := g.artifactsRun(pub, nil, exitedOK)
	write := func(path string) {
		t.Helper()
		if err := os.WriteFile(path, []byte("age-encryption.org/v1\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(g.r.artifactPath(unrecorded))
	write(g.r.artifactPath("r-00000000000000aa")) // no record at all
	// What a copy across filesystems left half done.
	write(filepath.Join(g.r.cfg.ArtifactsRoot, "."+unrecorded+".age123"))
	// Files the runner did not make are not its to remove: the store may
	// be a directory the owner shares.
	write(filepath.Join(g.r.cfg.ArtifactsRoot, "notes.txt"))
	write(filepath.Join(g.r.cfg.ArtifactsRoot, "r-00000000000000ae.age.bak"))
	if err := os.Mkdir(filepath.Join(g.r.cfg.ArtifactsRoot, "r-00000000000000af.age"), 0o700); err != nil {
		t.Fatal(err)
	}
	// Truncated archives a crash mid-collect left in staging.
	write(g.r.stagedArchive("r-00000000000000ab", false))
	if err := os.MkdirAll(g.r.nativeRoot(), 0o700); err != nil {
		t.Fatal(err)
	}
	write(g.r.stagedArchive("r-00000000000000ac", true))

	if err := g.r.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(g.r.cfg.ArtifactsRoot)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	want := []string{"notes.txt", "r-00000000000000ae.age.bak", "r-00000000000000af.age", kept + ".age"}
	slices.Sort(want) // as ReadDir lists them
	if !slices.Equal(names, want) {
		t.Errorf("artifacts store holds %v, want %v", names, want)
	}
	g.assertArchiveKept(kept)
	assertEmpty(t, g.cfg.StagingRoot)
	assertEmpty(t, g.r.nativeRoot())
}

// An archive whose run is still being ended may be on its way into the
// store, its record not yet written: the sweep leaves it.
func TestOrphanSweepLeavesRunsBeingEnded(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	key := testArtifactIdentity(t).Recipient().String()
	now := time.Now().UTC()
	ending := Record{RunID: "r-00000000000000ad", State: Exited, Reason: "Completed", Job: testJob(),
		Created: now, Finished: now, ArtifactKeyExpires: time.Now().Add(21 * 24 * time.Hour), ArtifactRecipient: key, TeardownPending: true}
	if err := g.r.store.Put(ending); err != nil {
		t.Fatal(err)
	}
	path := g.r.artifactPath(ending.RunID)
	if err := os.WriteFile(path, []byte("age-encryption.org/v1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	g.r.removeOrphanArchives()
	if _, err := os.Lstat(path); err != nil {
		t.Errorf("the archive of a run being ended: %v, want it left", err)
	}
}

func TestFetchRefusesExpiredArchive(t *testing.T) {
	t.Parallel()
	s := newSSHRig(t)
	id, _ := s.artifactsRun(s.clientKey, map[string]string{"out.txt": "hello\n"}, exitedOK)
	at := time.Now().UTC().Add(-time.Second)
	s.setExpires(id, at)
	header, body := s.fetch(s.client, id)
	got := fields(t, header)
	if string(got["available"]) != "false" || string(got["gone"]) != `"expired"` || body != "" {
		t.Errorf("fetch of an expired archive: %s then %d bytes", header, len(body))
	}
	var h ArtifactsHeader
	if err := json.Unmarshal([]byte(header), &h); err != nil || !h.GoneAt.Equal(at) {
		t.Errorf("gone_at in %s, want %v", header, at)
	}
	s.assertArchiveGone(id, GoneExpired, at)
}

// A record no longer available by the time the fetch finds its file gone
// (an expiry got there first) is not logged as a missing archive.
func TestArtifactsMissingLogsOnlyWhatItRecords(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	pub, _ := testClientKey(t)
	id, _ := g.artifactsRun(pub, map[string]string{"out.txt": "x"}, exitedOK)
	at := time.Now().UTC().Add(-time.Second)
	g.setExpires(id, at)
	g.r.sweepArtifacts(time.Now())
	rec := g.r.artifactsMissing(id)
	if a := rec.Artifacts; a == nil || a.Gone != GoneExpired || !a.GoneAt.Equal(at) {
		t.Errorf("artifacts %+v, want still gone expired", a)
	}
	if strings.Contains(g.logs.String(), "missing") {
		t.Errorf("logged a missing archive for one that expired:\n%s", g.logs)
	}
}

// A run that ends after its submitter's key was revoked keeps nothing to
// fetch: the runner remembers the keys it was told of.
func TestArchiveOfRevokedKeyIsDropped(t *testing.T) {
	t.Parallel()
	g := newTestRig(t)
	a, _ := testClientKey(t)
	b, _ := testClientKey(t)
	g.r.DropArtifactsOf([]ssh.PublicKey{a})
	ofA, _ := g.artifactsRun(a, map[string]string{"out.txt": "a"}, exitedOK)
	ofB, _ := g.artifactsRun(b, map[string]string{"out.txt": "b"}, exitedOK)
	if _, err := os.Lstat(g.r.artifactPath(ofA)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("A's archive: %v, want it gone", err)
	}
	if got := g.record(ofA).Artifacts; got == nil || got.Gone != GoneRevoked {
		t.Errorf("A's artifacts %+v, want gone revoked", got)
	}
	g.assertArchiveKept(ofB)
}
