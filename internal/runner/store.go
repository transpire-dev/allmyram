package runner

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"allmyram/internal/job"
)

// State is where a run is in its life.
type State string

const (
	Starting State = "Starting"
	Running  State = "Running"
	Exited   State = "Exited"
	Stopped  State = "Stopped"
)

// Record is everything the runner remembers about one run.
type Record struct {
	RunID          string
	ContentHash    string
	IdempotencyKey string
	Repo           string
	Snapshot       string
	Job            job.Job
	State          State
	// ExitCode is the job's exit status when Reason is "Completed", "Error"
	// or "OOMKilled", and -1 when the job did not exit on its own.
	ExitCode int
	// Reason is one of "Completed", "Error", "OOMKilled", "TimedOut",
	// "Cancelled", "RunnerRestarted" or "StartFailed".
	Reason string
	PodIP  string
	// LogPath is the main container's CRI log, as the helper reports it.
	LogPath string
	// FailureDetail says why a StartFailed run did not start, in the words
	// the client was given at submit: no host paths, no tailcat addresses.
	FailureDetail string
	// TeardownPending is set while a run that has ended may still have a
	// sandbox: a Stop has not yet succeeded. The runner keeps retrying it,
	// and after a restart Reconcile does.
	TeardownPending bool
	Created         time.Time
	Finished        time.Time
}

// Store keeps one JSON file per run, <Dir>/<runID>.json.
type Store struct {
	Dir string
	// Log receives a line for each record List skips; nil means slog.Default().
	Log *slog.Logger

	// dirSync syncs a directory; nil means fsync. Tests set it to inject a
	// failure.
	dirSync func(dir string) error

	dirMu sync.Mutex
	// dirMade is set once Dir exists. pendingSyncs lists the parents of the
	// directories this store created whose sync has not yet succeeded; Put
	// retries them until it does, so a failed sync is never forgotten.
	dirMade      bool
	pendingSyncs []string
}

func (s *Store) syncDir(dir string) error {
	if s.dirSync != nil {
		return s.dirSync(dir)
	}
	return syncDir(dir)
}

func (s *Store) path(runID string) string { return filepath.Join(s.Dir, runID+".json") }

// checkRunID refuses a run ID that is not a plain file name: it becomes
// part of a path under Dir, and a leading dot marks the store's temp files.
func checkRunID(runID string) error {
	if runID == "" || strings.HasPrefix(runID, ".") || strings.ContainsRune(runID, filepath.Separator) {
		return fmt.Errorf("invalid run ID %q", runID)
	}
	return nil
}

// Put writes the record atomically: a reader sees the old record or the new
// one, never a partial write, even if the runner dies mid-Put.
func (s *Store) Put(r Record) error {
	if err := checkRunID(r.RunID); err != nil {
		return err
	}
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	if err := s.ensureDir(); err != nil {
		return err
	}
	tmp := filepath.Join(s.Dir, "."+r.RunID+".json.tmp")
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.Write(b); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, s.path(r.RunID)); err != nil {
		os.Remove(tmp)
		return err
	}
	// Without this the rename can be lost in a power cut, taking the new
	// record with it. If it fails the record is visible but not durable, so
	// Put fails; a caller that wrote a new record removes it with Delete.
	return s.syncDir(s.Dir)
}

// Delete removes runID's record durably. A record that is already gone is
// not an error.
func (s *Store) Delete(runID string) error {
	if err := checkRunID(runID); err != nil {
		return err
	}
	if err := os.Remove(s.path(runID)); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	// Without this a power cut can bring the record back.
	return s.syncDir(s.Dir)
}

// ensureDir creates Dir and any missing ancestors, and syncs the parent of
// each one it created, so a power cut cannot lose the store's directories
// along with the records in them.
func (s *Store) ensureDir() error {
	s.dirMu.Lock()
	defer s.dirMu.Unlock()
	if !s.dirMade {
		var parents []string // of each missing directory, deepest first
		for d := s.Dir; ; d = filepath.Dir(d) {
			_, err := os.Stat(d)
			if err == nil {
				break
			}
			if !errors.Is(err, fs.ErrNotExist) {
				return err
			}
			parents = append(parents, filepath.Dir(d))
			if filepath.Dir(d) == d {
				break
			}
		}
		// Queued before MkdirAll, which can fail after creating some of them.
		s.pendingSyncs = append(s.pendingSyncs, parents...)
		if err := os.MkdirAll(s.Dir, 0o755); err != nil {
			return err
		}
		s.dirMade = true
	}
	for len(s.pendingSyncs) > 0 {
		if err := s.syncDir(s.pendingSyncs[0]); err != nil {
			return err
		}
		s.pendingSyncs = s.pendingSyncs[1:]
	}
	return nil
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	if err := d.Sync(); err != nil {
		d.Close()
		return err
	}
	return d.Close()
}

// Get returns the record for runID. A missing run satisfies
// errors.Is(err, fs.ErrNotExist).
func (s *Store) Get(runID string) (Record, error) {
	if err := checkRunID(runID); err != nil {
		return Record{}, err
	}
	b, err := os.ReadFile(s.path(runID))
	if err != nil {
		return Record{}, err
	}
	var r Record
	if err := json.Unmarshal(b, &r); err != nil {
		return Record{}, fmt.Errorf("run %s: %w", runID, err)
	}
	return r, nil
}

// List returns every readable record, ignoring temp files. An unreadable
// one is logged and left out; ListAll names those too.
func (s *Store) List() ([]Record, error) {
	recs, _, err := s.ListAll()
	return recs, err
}

// ListAll returns every readable record, and the run IDs (the names of
// their files, which may be directories) of records that can't be read or
// parsed, each of which it logs. A damaged record must not hide the others,
// nor vanish: its run may still have a sandbox.
func (s *Store) ListAll() (recs []Record, unreadable []string, err error) {
	entries, err := os.ReadDir(s.Dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil, nil
		}
		return nil, nil, err
	}
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, ".") || !strings.HasSuffix(name, ".json") {
			continue
		}
		runID := strings.TrimSuffix(name, ".json")
		r, err := s.Get(runID)
		if err == nil && e.IsDir() {
			err = errors.New("is a directory")
		}
		if err != nil {
			s.logger().Error("unreadable run record", "run_id", runID, "file", filepath.Join(s.Dir, name), "err", err)
			unreadable = append(unreadable, runID)
			continue
		}
		recs = append(recs, r)
	}
	return recs, unreadable, nil
}

// UnreadableRecordsError refuses a keyed lookup while records can't be
// read: any of them might hold the key. Its text is fit for a client.
type UnreadableRecordsError struct{ RunIDs []string }

func (e *UnreadableRecordsError) Error() string {
	return fmt.Sprintf("this runner can't read the records of runs %s, so it can't tell whether this idempotency key was used already; the owner must repair or remove them (see the runner's log)", strings.Join(e.RunIDs, ", "))
}

// FindByIdempotencyKey returns the run submitted with key, if any. It reads
// every record. Records are small, but nothing prunes them yet, so this grows
// with the runner's history; an index would be one more thing to keep
// consistent with the files, so it waits until the scan is measurably slow.
// While a record can't be read it refuses with an *UnreadableRecordsError,
// rather than risk starting the same job twice.
func (s *Store) FindByIdempotencyKey(key string) (Record, bool, error) {
	if key == "" {
		return Record{}, false, nil // records submitted without a key are not duplicates of each other
	}
	recs, unreadable, err := s.ListAll()
	if err != nil {
		return Record{}, false, err
	}
	if len(unreadable) > 0 {
		return Record{}, false, &UnreadableRecordsError{unreadable}
	}
	for _, r := range recs {
		if r.IdempotencyKey == key {
			return r, true, nil
		}
	}
	return Record{}, false, nil
}

func (s *Store) logger() *slog.Logger {
	if s.Log == nil {
		return slog.Default()
	}
	return s.Log
}
