// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package runner

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"allmyram.org/job"

	"github.com/google/renameio/v2"
)

// State is where a run is in its life.
type State string

const (
	Starting State = "Starting"
	// WaitingForServices: the run's sandbox exists, and the runner is
	// waiting for services to pass their healthchecks before it starts the
	// containers that wait on them, the job's own last.
	WaitingForServices State = "WaitingForServices"
	Running            State = "Running"
	Exited             State = "Exited"
	Stopped            State = "Stopped"
)

// Record is everything the runner remembers about one run.
type Record struct {
	RunID          string
	ContentHash    string
	IdempotencyKey string
	Repo           string
	Snapshot       string
	// Job is the job as submitted, but for its own and its services'
	// environments, which the store never writes: they may hold secrets,
	// and only the sandbox's containers need them, which are made from the
	// job the runner holds in memory.
	Job job.Job
	// Serve is the ports the run serves and its idle length; nil for a run
	// that serves none.
	Serve *Serve `json:",omitempty"`
	State State
	// ExitCode is the job's exit status when Reason is "Completed", "Error"
	// or "OOMKilled", and -1 when the job did not exit on its own.
	ExitCode int
	// Reason is one of "Completed", "Error", "OOMKilled", "TimedOut", "DiskFull",
	// "Idle", "Cancelled", "RunnerRestarted" or "StartFailed".
	Reason string
	PodIP  string
	// WaitingFor lists, while the run is WaitingForServices, the services
	// whose health a container not yet started waits on.
	WaitingFor []string `json:",omitempty"`
	// LogPath is the main container's CRI log, as the warden reports it.
	LogPath string
	// FailureDetail says why a StartFailed run did not start, in the words
	// the client was given at submit: no host paths, no tailcat addresses.
	// For an Idle run it says how long nothing used a forward to it.
	FailureDetail string
	// JobStarted says whether the warden's Stop saw the job's own container
	// started in containerd; it is false when no Stop could tell (the run's
	// pod was already gone, as after a Stop whose answer was lost, or
	// containerd could not say in time). It is written with the run's end, in the write
	// that clears TeardownPending, and means nothing before. Only a run
	// whose job started publishes its pads.
	JobStarted bool `json:",omitempty"`
	// TeardownPending is set while a run that has ended may still have a
	// sandbox: a Stop has not yet succeeded. The runner keeps retrying it,
	// and after a restart Reconcile does.
	TeardownPending bool
	// Branch is the client's branch at submit, "" for a detached HEAD: the
	// branch whose pads the run starts from and publishes to.
	Branch string
	// PadResults says what became of each of the job's pads, in the job's
	// order. It is set in the same write that clears TeardownPending, for
	// runs that got as far as a Stop.
	PadResults []PadResult
	// Usage is what the run used and what its job left behind, as measured
	// while it ran. It is written with the run's outcome and again, with
	// the Stop's final reading, once the sandbox is stopped. Nil when
	// nothing was measured.
	Usage *RunUsage `json:",omitempty"`
	// ClientKey is the submitting laptop's client key, one authorized_keys
	// line with no newline, and ClientKeyID its ssh.FingerprintSHA256. Both
	// are empty for a run submitted with no ssh-ed25519 client key, which
	// keeps no artifacts.
	ClientKey   string `json:",omitempty"`
	ClientKeyID string `json:",omitempty"`
	// Artifacts is what became of the run's artifacts, written with the
	// end of its teardown; nil when it had none.
	Artifacts *ArtifactsResult `json:",omitempty"`
	// LogsRemoved is when the runner had the run's logs deleted to get its
	// data filesystem back above the free-space floor; zero while they are
	// kept. Attach has no output to serve after.
	LogsRemoved time.Time `json:",omitzero"`
	Created     time.Time
	Finished    time.Time
}

// Store keeps one JSON file per run, <Dir>/<runID>.json.
type Store struct {
	Dir string
	// Log receives a line for each record List skips; nil means slog.Default().
	Log *slog.Logger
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
// one, never a partial write, even if the runner dies mid-Put. It leaves
// out the job's environments (see Record.Job).
func (s *Store) Put(r Record) error {
	if err := checkRunID(r.RunID); err != nil {
		return err
	}
	r.Job.Env = nil
	r.Job.Services = slices.Clone(r.Job.Services)
	for i := range r.Job.Services {
		r.Job.Services[i].Env = nil
	}
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(s.Dir, 0o755); err != nil {
		return err
	}
	// The temp file goes in Dir itself, named ".<runID>.json<random>", which
	// List skips; without WithTempDir renameio probes $TMPDIR on every call.
	return renameio.WriteFile(s.path(r.RunID), b, 0o644, renameio.WithTempDir(s.Dir))
}

// Get returns the record for runID. A missing run satisfies
// errors.Is(err, fs.ErrNotExist).
func (s *Store) Get(runID string) (Record, error) {
	if err := checkRunID(runID); err != nil {
		return Record{}, err
	}
	b, err := os.ReadFile(s.path(runID))
	if errors.Is(err, syscall.EISDIR) {
		return Record{}, fmt.Errorf("run %s: %w: %w", runID, errRecordDamaged, err)
	}
	if err != nil {
		return Record{}, err
	}
	var r Record
	if err := json.Unmarshal(b, &r); err != nil {
		return Record{}, fmt.Errorf("run %s: %w: %w", runID, errRecordDamaged, err)
	}
	return r, nil
}

// errRecordDamaged is in the error Get returns for a record that is there
// but will never read: it doesn't parse, or a directory holds its name.
// Other read errors may pass.
var errRecordDamaged = errors.New("run record is damaged")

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

// UnreadableRecordsError refuses a keyed lookup while the record its key
// names can't be read: it might be the run. Its text is fit for a client.
type UnreadableRecordsError struct{ RunIDs []string }

func (e *UnreadableRecordsError) Error() string {
	return fmt.Sprintf("this runner can't read the records of runs %s, so it can't tell whether this idempotency key was used already; the owner must repair or remove them (see the runner's log)", strings.Join(e.RunIDs, ", "))
}

// The idempotency index is <Dir>/idempotency/<hash>.json, one entry per
// key a client has used, naming the run it was used for. ListAll skips the
// directory, whose name has no .json suffix. Nothing deletes an entry: one
// whose record is gone is no run.
const idempotencyDir = "idempotency"

type idempotencyEntry struct{ RunID string }

func (s *Store) indexDir() string { return filepath.Join(s.Dir, idempotencyDir) }

// indexPath is the index entry for a key from one client. Each field is
// length-prefixed before hashing, so no two pairs hash the same bytes.
func (s *Store) indexPath(clientKeyID, key string) string {
	h := sha256.New()
	for _, f := range []string{clientKeyID, key} {
		h.Write(binary.AppendUvarint(nil, uint64(len(f))))
		h.Write([]byte(f))
	}
	return filepath.Join(s.indexDir(), hex.EncodeToString(h.Sum(nil))+".json")
}

func (s *Store) writeIndexEntry(r Record) error {
	b, err := json.Marshal(idempotencyEntry{r.RunID})
	if err != nil {
		return err
	}
	if err := os.MkdirAll(s.indexDir(), 0o755); err != nil {
		return err
	}
	return renameio.WriteFile(s.indexPath(r.ClientKeyID, r.IdempotencyKey), b, 0o644, renameio.WithTempDir(s.indexDir()))
}

// Create records a new run, and indexes its idempotency key if it has one.
// The entry is written before the record, so a crash between the two
// leaves an entry with no record, which FindByIdempotencyKey treats as no
// run, rather than a record that a retry of its submit can't find.
// Callers serialise Create and FindByIdempotencyKey.
func (s *Store) Create(r Record) error {
	if err := checkRunID(r.RunID); err != nil {
		return err
	}
	if r.IdempotencyKey != "" {
		if err := s.writeIndexEntry(r); err != nil {
			return err
		}
	}
	return s.Put(r)
}

// IndexKeys indexes keyed records that a lookup would not find: those a
// runner from before the index, or one rolled back to such a release,
// recorded. An entry is replaced only when the record it names is missing
// or the entry itself is damaged; any other doubt keeps it, and lookups of
// that key refuse until the owner repairs it. Reconcile calls it with every
// record it can read, before the runner takes submits. A record that can't
// be read gets no entry (ListAll logs it), so a repeated submit of that run
// starts a new one; the other choice is refusing every keyed submit until
// the owner repairs it. One entry it can't write does not stop the rest.
func (s *Store) IndexKeys(recs []Record) error {
	var errs []error
	for _, r := range recs {
		if r.IdempotencyKey == "" {
			continue
		}
		_, found, err := s.findIndexed(r.ClientKeyID, r.IdempotencyKey)
		if found || (err != nil && !errors.Is(err, errIndexEntryDamaged)) {
			continue
		}
		if err := s.writeIndexEntry(r); err != nil {
			errs = append(errs, fmt.Errorf("run %s: %w", r.RunID, err))
		}
	}
	return errors.Join(errs...)
}

// errIndexEntryDamaged is in the error a lookup returns for an index entry
// that is there but names no run: it doesn't parse, or its run ID is not
// one.
var errIndexEntryDamaged = errors.New("idempotency index entry is damaged")

// FindByIdempotencyKey returns the run that the client with clientKeyID
// submitted with key, if any. It reads the key's index entry and the one
// record that names, so other runs' records, damaged or not, don't matter.
// While that record can't be read it refuses with an
// *UnreadableRecordsError, rather than risk starting the same job twice.
func (s *Store) FindByIdempotencyKey(clientKeyID, key string) (Record, bool, error) {
	if key == "" {
		return Record{}, false, nil // records submitted without a key are not duplicates of each other
	}
	r, found, err := s.findIndexed(clientKeyID, key)
	if found || err != nil || clientKeyID == "" {
		return r, found, err
	}
	// Runners before v0.1.4 recorded no client key, so a run they started is
	// indexed under none; a retry of its submit now comes with one.
	return s.findIndexed("", key)
}

func (s *Store) findIndexed(clientKeyID, key string) (Record, bool, error) {
	path := s.indexPath(clientKeyID, key)
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return Record{}, false, nil
	}
	if err != nil {
		return Record{}, false, err
	}
	var e idempotencyEntry
	if err := json.Unmarshal(b, &e); err != nil {
		return Record{}, false, fmt.Errorf("%s: %w: %w", path, errIndexEntryDamaged, err)
	}
	if err := checkRunID(e.RunID); err != nil {
		return Record{}, false, fmt.Errorf("%s: %w: %w", path, errIndexEntryDamaged, err)
	}
	r, err := s.Get(e.RunID)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return Record{}, false, nil // written by a Create that stopped short, or its record was pruned
	case errors.Is(err, errRecordDamaged):
		s.logger().Error("unreadable run record", "run_id", e.RunID, "file", s.path(e.RunID), "err", err)
		return Record{}, false, &UnreadableRecordsError{[]string{e.RunID}}
	case err != nil:
		return Record{}, false, fmt.Errorf("idempotency index entry %s: %w", path, err)
	}
	return r, true, nil
}

func (s *Store) logger() *slog.Logger {
	if s.Log == nil {
		return slog.Default()
	}
	return s.Log
}
