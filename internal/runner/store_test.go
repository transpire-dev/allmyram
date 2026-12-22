// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package runner

import (
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"allmyram.org/internal/version"
	"allmyram.org/job"
)

func sampleRecord(id, key string) Record {
	return Record{
		RunID: id, ContentHash: "h-" + id, IdempotencyKey: key, Repo: "r", Snapshot: "abc",
		Job: job.Job{
			Image: "alpine", Command: []string{"true"}, TimeLimit: 90 * time.Second,
			Limits: job.Limits{MemoryBytes: 1 << 30, Pids: 100, CPUMillis: 1000},
		},
		State: Exited, ExitCode: 3, Reason: "Error", PodIP: "10.0.0.2", JobStarted: true,
		Created:  time.Date(2026, 11, 22, 10, 0, 0, 5, time.UTC),
		Finished: time.Date(2026, 11, 22, 10, 1, 0, 0, time.UTC),
	}
}

func TestStoreRoundTrip(t *testing.T) {
	t.Parallel()
	s := &Store{Dir: t.TempDir()}
	rec := sampleRecord("run1", "k1")
	if err := s.Put(rec); err != nil {
		t.Fatal(err)
	}
	got, err := s.Get("run1")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, rec) {
		t.Fatalf("got %+v want %+v", got, rec)
	}

	list, err := s.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].RunID != "run1" {
		t.Fatalf("list %+v", list)
	}

	// Put replaces the record.
	rec.State = Stopped
	if err := s.Put(rec); err != nil {
		t.Fatal(err)
	}
	got, err = s.Get("run1")
	if err != nil || got.State != Stopped {
		t.Fatalf("got %+v %v", got, err)
	}
}

// A job's environments can hold secrets (an --env value, a tracked
// env_file's), and no one reads them from the record once the sandbox is
// made, so the store never writes them. Put leaves the caller's record as
// it was.
func TestStoreLeavesEnvironmentsOut(t *testing.T) {
	t.Parallel()
	s := &Store{Dir: t.TempDir()}
	rec := sampleRecord("run1", "k1")
	rec.Job.Env = map[string]string{"TOKEN": "job-secret"}
	rec.Job.Services = []job.Service{{Name: "db", Image: "postgres:17", Env: map[string]string{"PASSWORD": "db-secret"}}}
	if err := s.Put(rec); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(s.Dir, "run1.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"job-secret", "db-secret", "TOKEN", "PASSWORD"} {
		if strings.Contains(string(raw), secret) {
			t.Errorf("record file holds %q:\n%s", secret, raw)
		}
	}
	got, err := s.Get("run1")
	if err != nil {
		t.Fatal(err)
	}
	want := sampleRecord("run1", "k1")
	want.Job.Services = []job.Service{{Name: "db", Image: "postgres:17"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
	if rec.Job.Env["TOKEN"] != "job-secret" || rec.Job.Services[0].Env["PASSWORD"] != "db-secret" {
		t.Errorf("Put changed the caller's record: %+v", rec.Job)
	}
}

// The first Put makes the runs directory, as on a fresh install.
func TestStorePutCreatesItsDirectory(t *testing.T) {
	t.Parallel()
	s := &Store{Dir: filepath.Join(t.TempDir(), "state", "runs")}
	if err := s.Put(Record{RunID: "r1", State: Starting}); err != nil {
		t.Fatal(err)
	}
	if rec, err := s.Get("r1"); err != nil || rec.State != Starting {
		t.Fatalf("Get = %+v, %v", rec, err)
	}
}

func TestStoreGetMissing(t *testing.T) {
	t.Parallel()
	s := &Store{Dir: t.TempDir()}
	if _, err := s.Get("nope"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("want not-exist error, got %v", err)
	}
}

func TestStoreFindByIdempotencyKey(t *testing.T) {
	t.Parallel()
	s := &Store{Dir: t.TempDir()}
	for _, r := range []Record{sampleRecord("a", "ka"), sampleRecord("b", "kb")} {
		if err := s.Create(r); err != nil {
			t.Fatal(err)
		}
	}
	rec, ok, err := s.FindByIdempotencyKey("", "kb")
	if err != nil || !ok || rec.RunID != "b" {
		t.Fatalf("got %+v %v %v", rec, ok, err)
	}
	_, ok, err = s.FindByIdempotencyKey("", "zz")
	if err != nil || ok {
		t.Fatalf("got ok=%v err=%v", ok, err)
	}
}

func TestStoreFindByIdempotencyKeyIgnoresEmptyKey(t *testing.T) {
	t.Parallel()
	s := &Store{Dir: t.TempDir()}
	if err := s.Create(sampleRecord("nokey", "")); err != nil {
		t.Fatal(err)
	}
	_, ok, err := s.FindByIdempotencyKey("", "")
	if err != nil || ok {
		t.Fatalf("empty key matched: ok=%v err=%v", ok, err)
	}
}

// A key belongs to the client that sent it: another client's run under the
// same key is not a duplicate.
func TestStoreIdempotencyKeyIsPerClient(t *testing.T) {
	t.Parallel()
	s := &Store{Dir: t.TempDir()}
	a, b := sampleRecord("a", "k"), sampleRecord("b", "k")
	a.ClientKeyID, b.ClientKeyID = "SHA256:alice", "SHA256:bob"
	for _, r := range []Record{a, b} {
		if err := s.Create(r); err != nil {
			t.Fatal(err)
		}
	}
	for client, want := range map[string]string{"SHA256:alice": "a", "SHA256:bob": "b"} {
		if rec, ok, err := s.FindByIdempotencyKey(client, "k"); err != nil || !ok || rec.RunID != want {
			t.Errorf("client %s: got %q %v %v, want run %q", client, rec.RunID, ok, err, want)
		}
	}
	if _, ok, err := s.FindByIdempotencyKey("SHA256:carol", "k"); err != nil || ok {
		t.Errorf("a third client found another's run: ok=%v err=%v", ok, err)
	}
	// The fields are kept apart before hashing, so moving text from one to
	// the other names a different entry.
	if _, ok, err := s.FindByIdempotencyKey("SHA256:alic", "ek"); err != nil || ok {
		t.Errorf("a shifted client ID and key found a run: ok=%v err=%v", ok, err)
	}
}

// A lookup reads only the record its key names, so a damaged record of
// another run does not stop keyed submits.
func TestStoreFindByIdempotencyKeyIgnoresOtherDamagedRecords(t *testing.T) {
	t.Parallel()
	s := &Store{Dir: t.TempDir(), Log: slog.New(slog.NewTextHandler(&logBuffer{}, nil))}
	if err := s.Create(sampleRecord("good", "k")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.Dir, "r-00000000000000bd.json"), []byte("{half"), 0o644); err != nil {
		t.Fatal(err)
	}
	if rec, ok, err := s.FindByIdempotencyKey("", "k"); err != nil || !ok || rec.RunID != "good" {
		t.Errorf("hit: %+v %v %v", rec, ok, err)
	}
	if _, ok, err := s.FindByIdempotencyKey("", "other"); err != nil || ok {
		t.Errorf("miss: ok=%v err=%v", ok, err)
	}
}

// A damaged record that the key names might be the run: the lookup refuses
// rather than start the job twice.
func TestStoreFindByIdempotencyKeyRefusesItsOwnDamagedRecord(t *testing.T) {
	t.Parallel()
	logs := &logBuffer{}
	s := &Store{Dir: t.TempDir(), Log: slog.New(slog.NewTextHandler(logs, nil))}
	if err := s.Create(sampleRecord("r-00000000000000bd", "k")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.Dir, "r-00000000000000bd.json"), []byte("{half"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, _, err := s.FindByIdempotencyKey("", "k")
	var unreadable *UnreadableRecordsError
	if !errors.As(err, &unreadable) || !slices.Equal(unreadable.RunIDs, []string{"r-00000000000000bd"}) {
		t.Errorf("got %v, want an UnreadableRecordsError naming the run", err)
	}
	if got := logs.String(); !strings.Contains(got, "unreadable run record") || !strings.Contains(got, "run_id=r-00000000000000bd") {
		t.Errorf("the damaged record is not logged:\n%s", got)
	}
}

// An entry whose record is gone, because the runner stopped between the
// two writes or the record was pruned, is no run: the key is free again.
func TestStoreDanglingIdempotencyEntry(t *testing.T) {
	t.Parallel()
	s := &Store{Dir: t.TempDir()}
	if err := s.Create(sampleRecord("gone", "k")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(s.Dir, "gone.json")); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := s.FindByIdempotencyKey("", "k"); err != nil || ok {
		t.Fatalf("dangling entry: ok=%v err=%v", ok, err)
	}
	if err := s.Create(sampleRecord("new", "k")); err != nil {
		t.Fatal(err)
	}
	if rec, ok, err := s.FindByIdempotencyKey("", "k"); err != nil || !ok || rec.RunID != "new" {
		t.Errorf("after a new run: %+v %v %v", rec, ok, err)
	}
}

// IndexKeys gives the keyed records of a runner from before the index, or
// of one rolled back to such a release, their entries; until then a lookup
// does not find them, which shows it no longer scans the records.
func TestStoreIndexKeysCatchesUpOldRecords(t *testing.T) {
	t.Parallel()
	s := &Store{Dir: t.TempDir(), Log: slog.New(slog.NewTextHandler(&logBuffer{}, nil))}
	if err := s.Create(sampleRecord("indexed", "k1")); err != nil {
		t.Fatal(err)
	}
	old := sampleRecord("old", "k2")
	old.ClientKeyID = "SHA256:alice"
	for _, r := range []Record{old, sampleRecord("nokey", "")} {
		if err := s.Put(r); err != nil { // Put alone, as runners before the index did
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(s.Dir, "r-00000000000000bd.json"), []byte("{half"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := s.FindByIdempotencyKey("SHA256:alice", "k2"); err != nil || ok {
		t.Fatalf("an unindexed record was found: ok=%v err=%v", ok, err)
	}
	recs, unreadable, err := s.ListAll()
	if err != nil || len(recs) != 3 || len(unreadable) != 1 {
		t.Fatalf("ListAll = %d records, %v, %v; the index must not be listed as a record", len(recs), unreadable, err)
	}
	if err := s.IndexKeys(recs); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ client, key, want string }{{"SHA256:alice", "k2", "old"}, {"", "k1", "indexed"}} {
		if rec, ok, err := s.FindByIdempotencyKey(c.client, c.key); err != nil || !ok || rec.RunID != c.want {
			t.Errorf("key %s: %q %v %v, want run %q", c.key, rec.RunID, ok, err, c.want)
		}
	}
}

// IndexKeys leaves an entry that is there alone, even when another record
// holds the same key.
func TestStoreIndexKeysKeepsExistingEntries(t *testing.T) {
	t.Parallel()
	s := &Store{Dir: t.TempDir()}
	if err := s.Create(sampleRecord("first", "k")); err != nil {
		t.Fatal(err)
	}
	if err := s.Put(sampleRecord("second", "k")); err != nil {
		t.Fatal(err)
	}
	recs, err := s.List()
	if err != nil {
		t.Fatal(err)
	}
	if err := s.IndexKeys(recs); err != nil {
		t.Fatal(err)
	}
	if rec, ok, err := s.FindByIdempotencyKey("", "k"); err != nil || !ok || rec.RunID != "first" {
		t.Errorf("got %q %v %v, want run first", rec.RunID, ok, err)
	}
}

// An entry that names no record, as one a crash left before its record was
// written, is replaced by IndexKeys when a record holds its key.
func TestStoreIndexKeysReplacesADanglingEntry(t *testing.T) {
	t.Parallel()
	s := &Store{Dir: t.TempDir()}
	if err := s.Create(sampleRecord("gone", "k")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(s.Dir, "gone.json")); err != nil {
		t.Fatal(err)
	}
	if err := s.Put(sampleRecord("later", "k")); err != nil { // as a rolled-back runner would
		t.Fatal(err)
	}
	recs, err := s.List()
	if err != nil {
		t.Fatal(err)
	}
	if err := s.IndexKeys(recs); err != nil {
		t.Fatal(err)
	}
	if rec, ok, err := s.FindByIdempotencyKey("", "k"); err != nil || !ok || rec.RunID != "later" {
		t.Errorf("got %q %v %v, want run later", rec.RunID, ok, err)
	}
}

// IndexKeys replaces a damaged entry, keeps one it can't read or whose
// record is damaged (lookups of that key refuse), and indexes the rest.
func TestStoreIndexKeysWithDamagedEntries(t *testing.T) {
	t.Parallel()
	s := &Store{Dir: t.TempDir(), Log: slog.New(slog.NewTextHandler(&logBuffer{}, nil))}
	if err := s.Create(sampleRecord("r-00000000000000bd", "damaged-record")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.Dir, "r-00000000000000bd.json"), []byte("{half"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(s.indexPath("", "directory"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.indexPath("", "damaged-entry"), []byte("{half"), 0o644); err != nil {
		t.Fatal(err)
	}
	var recs []Record
	for _, r := range []Record{sampleRecord("a", "directory"), sampleRecord("b", "damaged-entry"), sampleRecord("c", "damaged-record"), sampleRecord("d", "new")} {
		if err := s.Put(r); err != nil {
			t.Fatal(err)
		}
		recs = append(recs, r)
	}
	if err := s.IndexKeys(recs); err != nil {
		t.Fatalf("IndexKeys: %v", err)
	}
	for key, want := range map[string]string{"damaged-entry": "b", "new": "d"} {
		if rec, ok, err := s.FindByIdempotencyKey("", key); err != nil || !ok || rec.RunID != want {
			t.Errorf("key %s: %q %v %v, want run %q", key, rec.RunID, ok, err, want)
		}
	}
	var unreadable *UnreadableRecordsError
	if _, _, err := s.FindByIdempotencyKey("", "damaged-record"); !errors.As(err, &unreadable) {
		t.Errorf("key damaged-record: %v, want the entry kept and the lookup refused", err)
	}
	if _, _, err := s.FindByIdempotencyKey("", "directory"); err == nil {
		t.Error("key directory: the lookup did not refuse")
	}
}

// Runners before v0.1.4 recorded no client key, so a retry that now comes
// with one still finds the run they started; a run of its own client wins.
func TestStoreFindsARunRecordedWithoutAClientKey(t *testing.T) {
	t.Parallel()
	s := &Store{Dir: t.TempDir()}
	if err := s.Put(sampleRecord("legacy", "k")); err != nil {
		t.Fatal(err)
	}
	recs, err := s.List()
	if err != nil {
		t.Fatal(err)
	}
	if err := s.IndexKeys(recs); err != nil {
		t.Fatal(err)
	}
	if rec, ok, err := s.FindByIdempotencyKey("SHA256:alice", "k"); err != nil || !ok || rec.RunID != "legacy" {
		t.Errorf("got %q %v %v, want run legacy", rec.RunID, ok, err)
	}
	own := sampleRecord("own", "k")
	own.ClientKeyID = "SHA256:bob"
	if err := s.Create(own); err != nil {
		t.Fatal(err)
	}
	if rec, ok, err := s.FindByIdempotencyKey("SHA256:bob", "k"); err != nil || !ok || rec.RunID != "own" {
		t.Errorf("got %q %v %v, want run own", rec.RunID, ok, err)
	}
}

// One damaged record must not take every other run with it, but it must
// not vanish either: ListAll names it.
func TestStoreUnreadableRecord(t *testing.T) {
	t.Parallel()
	logs := &logBuffer{}
	s := &Store{Dir: t.TempDir(), Log: slog.New(slog.NewTextHandler(logs, nil))}
	if err := s.Put(sampleRecord("good", "k")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.Dir, "r-00000000000000bd.json"), []byte("{half"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(s.Dir, "r-00000000000000dd.json"), 0o755); err != nil {
		t.Fatal(err)
	}
	list, unreadable, err := s.ListAll()
	if err != nil {
		t.Fatalf("ListAll: %v", err)
	}
	if len(list) != 1 || list[0].RunID != "good" {
		t.Errorf("list %+v, want only the readable record", list)
	}
	if !slices.Equal(unreadable, []string{"r-00000000000000bd", "r-00000000000000dd"}) {
		t.Errorf("unreadable %v", unreadable)
	}
	if got := logs.String(); !strings.Contains(got, "unreadable run record") || !strings.Contains(got, "run_id=r-00000000000000bd") {
		t.Errorf("unreadable record not logged with its run ID:\n%s", got)
	}
}

// A run ID becomes a file name, so one that isn't a plain name can't reach
// outside the store's directory.
func TestStoreRefusesRunIDThatIsNotAFileName(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := &Store{Dir: filepath.Join(dir, "runs")}
	for _, id := range []string{"", ".", "..", "../x", "a/b", ".hidden"} {
		if err := s.Put(sampleRecord(id, "")); err == nil {
			t.Errorf("Put accepted run ID %q", id)
		}
		if _, err := s.Get(id); err == nil || errors.Is(err, fs.ErrNotExist) {
			t.Errorf("Get(%q) err %v, want a refusal", id, err)
		}
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Errorf("refused IDs left %v beside the store", entries)
	}
}

// The laptop adds its version only to messages that name a version; this
// refusal is about corrupt records, which upgrading cannot fix.
func TestUnreadableRecordsErrorGetsNoLaptopVersion(t *testing.T) {
	t.Parallel()
	msg := (&UnreadableRecordsError{RunIDs: []string{"r_1"}}).Error()
	if got := version.AddLocal(msg); got != msg {
		t.Errorf("AddLocal(%q) = %q, want it unchanged", msg, got)
	}
}
