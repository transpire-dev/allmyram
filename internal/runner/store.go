package runner

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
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
}

func (s *Store) path(runID string) string { return filepath.Join(s.Dir, runID+".json") }

// Put writes the record atomically: a reader sees the old record or the new
// one, never a partial write, even if the runner dies mid-Put.
func (s *Store) Put(r Record) error {
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(s.Dir, 0o755); err != nil {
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
	return nil
}

// Get returns the record for runID. A missing run satisfies
// errors.Is(err, fs.ErrNotExist).
func (s *Store) Get(runID string) (Record, error) {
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

// List returns every stored record, ignoring temp files. A record that can't
// be read or parsed is logged and skipped, so one damaged file never hides
// the others.
func (s *Store) List() ([]Record, error) {
	entries, err := os.ReadDir(s.Dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []Record
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || strings.HasPrefix(name, ".") || !strings.HasSuffix(name, ".json") {
			continue
		}
		r, err := s.Get(strings.TrimSuffix(name, ".json"))
		if err != nil {
			s.logger().Error("skipping unreadable run record", "file", filepath.Join(s.Dir, name), "err", err)
			continue
		}
		out = append(out, r)
	}
	return out, nil
}

// FindByIdempotencyKey returns the run submitted with key, if any.
func (s *Store) FindByIdempotencyKey(key string) (Record, bool, error) {
	if key == "" {
		return Record{}, false, nil // records submitted without a key are not duplicates of each other
	}
	recs, err := s.List()
	if err != nil {
		return Record{}, false, err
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
