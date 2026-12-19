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
	s := &Store{Dir: filepath.Join(t.TempDir(), "state", "runs")}
	if err := s.Put(Record{RunID: "r1", State: Starting}); err != nil {
		t.Fatal(err)
	}
	if rec, err := s.Get("r1"); err != nil || rec.State != Starting {
		t.Fatalf("Get = %+v, %v", rec, err)
	}
}

func TestStoreGetMissing(t *testing.T) {
	s := &Store{Dir: t.TempDir()}
	if _, err := s.Get("nope"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("want not-exist error, got %v", err)
	}
}

func TestStoreFindByIdempotencyKey(t *testing.T) {
	s := &Store{Dir: t.TempDir()}
	for _, r := range []Record{sampleRecord("a", "ka"), sampleRecord("b", "kb")} {
		if err := s.Put(r); err != nil {
			t.Fatal(err)
		}
	}
	rec, ok, err := s.FindByIdempotencyKey("kb")
	if err != nil || !ok || rec.RunID != "b" {
		t.Fatalf("got %+v %v %v", rec, ok, err)
	}
	_, ok, err = s.FindByIdempotencyKey("zz")
	if err != nil || ok {
		t.Fatalf("got ok=%v err=%v", ok, err)
	}
}

func TestStoreFindByIdempotencyKeyIgnoresEmptyKey(t *testing.T) {
	s := &Store{Dir: t.TempDir()}
	if err := s.Put(sampleRecord("nokey", "")); err != nil {
		t.Fatal(err)
	}
	_, ok, err := s.FindByIdempotencyKey("")
	if err != nil || ok {
		t.Fatalf("empty key matched: ok=%v err=%v", ok, err)
	}
}

// One damaged record must not take every other run with it, but it must
// not vanish either: ListAll names it, and keyed lookups refuse while it is
// there, since it might hold the key.
func TestStoreUnreadableRecord(t *testing.T) {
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
	if _, _, err := s.FindByIdempotencyKey("other"); err == nil || !strings.Contains(err.Error(), "r-00000000000000bd") {
		t.Errorf("keyed lookup with an unreadable record: %v, want a refusal naming it", err)
	}
	if _, found, err := s.FindByIdempotencyKey(""); err != nil || found {
		t.Errorf("unkeyed lookup: %v %v", found, err)
	}
}

// A run ID becomes a file name, so one that isn't a plain name can't reach
// outside the store's directory.
func TestStoreRefusesRunIDThatIsNotAFileName(t *testing.T) {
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
	msg := (&UnreadableRecordsError{RunIDs: []string{"r_1"}}).Error()
	if got := version.AddLocal(msg); got != msg {
		t.Errorf("AddLocal(%q) = %q, want it unchanged", msg, got)
	}
}
