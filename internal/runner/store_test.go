package runner

import (
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"allmyram/internal/job"
)

func sampleRecord(id, key string) Record {
	return Record{
		RunID: id, ContentHash: "h-" + id, IdempotencyKey: key, Repo: "r", Snapshot: "abc",
		Job: job.Job{
			Image: "alpine", Command: []string{"true"}, TimeLimit: 90 * time.Second,
			Limits: job.Limits{MemoryBytes: 1 << 30, Pids: 100, CPUMillis: 1000},
		},
		State: Exited, ExitCode: 3, Reason: "Error", PodIP: "10.0.0.2",
		Created:  time.Date(2026, 11, 22, 10, 0, 0, 5, time.UTC),
		Finished: time.Date(2026, 11, 22, 10, 1, 0, 0, time.UTC),
	}
}

func TestStoreRoundTripAndAtomic(t *testing.T) {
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

	// Leftover temp files from a crashed Put are ignored.
	if err := os.WriteFile(filepath.Join(s.Dir, ".run2.json.tmp"), []byte("{half"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.Dir, "stray.tmp"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	list, err := s.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].RunID != "run1" {
		t.Fatalf("list %+v", list)
	}

	// Put replaces the record and leaves no temp file behind.
	rec.State = Stopped
	if err := s.Put(rec); err != nil {
		t.Fatal(err)
	}
	got, err = s.Get("run1")
	if err != nil || got.State != Stopped {
		t.Fatalf("got %+v %v", got, err)
	}
	if _, err := os.Stat(filepath.Join(s.Dir, ".run1.json.tmp")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("temp file left: %v", err)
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

// One damaged record must not take every other run with it: Reconcile and
// every idempotency lookup go through List.
func TestStoreListSkipsUnreadableRecord(t *testing.T) {
	logs := &logBuffer{}
	s := &Store{Dir: t.TempDir(), Log: slog.New(slog.NewTextHandler(logs, nil))}
	if err := s.Put(sampleRecord("good", "k")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.Dir, "bad.json"), []byte("{half"), 0o644); err != nil {
		t.Fatal(err)
	}
	list, err := s.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list) != 1 || list[0].RunID != "good" {
		t.Errorf("list %+v, want only the readable record", list)
	}
	if got := logs.String(); !strings.Contains(got, "skipping unreadable run record") || !strings.Contains(got, "bad") {
		t.Errorf("unreadable record not logged:\n%s", got)
	}
}
