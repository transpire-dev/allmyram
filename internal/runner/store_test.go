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

// A parent directory sync that fails on the first Put is retried by the next,
// so the new directories become durable before any Put succeeds.
func TestStoreRetriesAFailedParentSync(t *testing.T) {
	root := t.TempDir()
	s := &Store{Dir: filepath.Join(root, "state", "runs")}
	var synced []string
	fail := true
	s.dirSync = func(dir string) error {
		if dir == root && fail {
			return errors.New("injected sync failure")
		}
		synced = append(synced, dir)
		return syncDir(dir)
	}
	if err := s.Put(Record{RunID: "r1", State: Starting}); err == nil {
		t.Fatal("Put succeeded although its new directory's parent was not synced")
	}
	fail = false
	if err := s.Put(Record{RunID: "r1", State: Starting}); err != nil {
		t.Fatal(err)
	}
	want := []string{filepath.Join(root, "state"), root, s.Dir}
	if !slices.Equal(synced, want) {
		t.Errorf("synced %q, want %q", synced, want)
	}
}

func TestStoreDelete(t *testing.T) {
	s := &Store{Dir: t.TempDir()}
	if err := s.Put(Record{RunID: "r1", State: Starting}); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete("r1"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get("r1"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("Get after Delete: %v, want not-exist", err)
	}
	if err := s.Delete("r1"); err != nil {
		t.Errorf("Delete of a missing record: %v", err)
	}
	if err := s.Delete("../r1"); err == nil {
		t.Error("Delete accepted a path-like run ID")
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
