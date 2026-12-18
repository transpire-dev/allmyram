// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package client

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"filippo.io/age"

	"allmyram.org/internal/artifacts"
	"allmyram.org/internal/ledger"
	"allmyram.org/internal/runner"
)

// DefaultArtifactsDir is where fetched artifacts go, in the current
// directory, unless SetArtifactsDir says otherwise.
const DefaultArtifactsDir = "allmyram-artifacts"

// SetArtifactsDir sets where fetched artifacts go: <dir>/<run-id>/.
// "" is DefaultArtifactsDir in the current directory.
func (c *Client) SetArtifactsDir(dir string) { c.artifactsDir = dir }

// artifactsRoot is the directory fetched artifacts go in.
func (c *Client) artifactsRoot() string {
	if c.artifactsDir == "" {
		return DefaultArtifactsDir
	}
	return c.artifactsDir
}

// Fetched is a fetch that unpacked.
type Fetched struct {
	Path  string // the directory the artifacts are in
	Files int
	Bytes int64 // their content, summed
	// Skipped is how many entries the runner left out of the archive:
	// links, special files, or ones it could not read.
	Skipped int
}

// ErrNoArtifacts: the runner holds none for this laptop.
var ErrNoArtifacts = errors.New("no artifacts")

// GoneError says what became of an archive that was kept.
type GoneError struct{ Header runner.ArtifactsHeader }

func (e *GoneError) Error() string {
	h := e.Header
	at := localTime(h.GoneAt)
	switch h.Gone {
	case "":
		return h.NotKept
	case runner.GoneFetched:
		return "fetched already at " + at
	case runner.GoneExpired:
		return "expired at " + at
	case runner.GoneDisk:
		return "removed at " + at + " to free the runner's disk"
	case runner.GoneRevoked:
		return "removed at " + at + ": the client key that ran it was revoked"
	case runner.GoneMissing:
		return "missing from the runner since " + at
	default:
		return fmt.Sprintf("gone from the runner (%s) since %s", h.Gone, at)
	}
}

// localTime is t as the laptop's user reads it.
func localTime(t time.Time) string { return t.Local().Format(time.DateTime + " MST") }

// maxArtifactsHeaderBytes bounds the header line of `artifacts`.
const maxArtifactsHeaderBytes = 4 << 10

// FetchArtifacts fetches, decrypts and unpacks a run's artifacts into
// <dir>/<runID>, then confirms with artifacts-done. The unpack is complete
// before the confirmation; a failed confirmation is reported but the files
// stay: it returns the Fetched with the error.
func (c *Client) FetchArtifacts(ctx context.Context, runID string) (Fetched, error) {
	if !runIDPattern.MatchString(runID) {
		return Fetched{}, fmt.Errorf("%q is not a run ID", runID)
	}
	dir := c.artifactsRoot()
	dst := filepath.Join(dir, runID)
	// Checked before fetching as well as by Unpack, so a destination in
	// the way costs no download.
	if _, err := os.Lstat(dst); err == nil {
		return Fetched{}, fmt.Errorf("%s already exists; move it away, or fetch into another directory", dst)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return Fetched{}, err
	}
	key, err := os.ReadFile(c.keyPath)
	if err != nil {
		return Fetched{}, fmt.Errorf("read the client key: %w", err)
	}
	identity, err := artifacts.ParseIdentity(key)
	if err != nil {
		return Fetched{}, fmt.Errorf("%s: %w", c.keyPath, err)
	}
	if err := makeArtifactsDir(dir); err != nil {
		return Fetched{}, err
	}
	// The artifacts are unpacked and checked in a directory of this fetch's
	// own, and only then put at dst, so a failure never touches dst.
	stage, err := os.MkdirTemp(dir, "."+runID+".fetching-")
	if err != nil {
		return Fetched{}, err
	}
	defer os.RemoveAll(stage)
	sum, err := c.fetchInto(ctx, runID, identity, filepath.Join(stage, runID))
	if err != nil {
		return Fetched{}, err
	}
	// Checked again because fetching took time; Rename would otherwise
	// replace an empty directory that appeared meanwhile.
	if _, err := os.Lstat(dst); err == nil {
		return Fetched{}, fmt.Errorf("%s already exists; move it away, or fetch into another directory", dst)
	}
	// The artifacts were encrypted to this laptop's key alone; whatever
	// the directory they go in allows, they are the owner's to read.
	if err := os.Chmod(filepath.Join(stage, runID), 0o700); err != nil {
		return Fetched{}, err
	}
	if err := os.Rename(filepath.Join(stage, runID), dst); err != nil {
		return Fetched{}, err
	}
	got := Fetched{Path: dst, Files: sum.Files, Bytes: sum.PlaintextBytes, Skipped: sum.Skipped}
	if _, err := c.call(ctx, "artifacts-done "+runID, nil); err != nil {
		return got, fmt.Errorf("could not tell runner %q that they were fetched, so it keeps them until they expire: %w", c.name, err)
	}
	return got, nil
}

// runIDPattern is the form of a run ID, which names a directory here.
var runIDPattern = regexp.MustCompile(`^r-[0-9a-f]{16}$`)

// makeArtifactsDir makes dir, if it is not there, with a .gitignore that
// ignores everything in it: fetched artifacts are often put in a working
// tree, and must stay out of the snapshots of the runs that follow. A
// DefaultArtifactsDir directory that is there without one gets one too (it
// may be left by a fetch that could not write it); any other directory
// that is there, or a symlink, is the user's, and is left as it is, as is
// a .gitignore that is there.
func makeArtifactsDir(dir string) error {
	fi, err := os.Lstat(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	case err != nil:
		return err
	case filepath.Base(dir) != DefaultArtifactsDir || !fi.IsDir():
		// A symlink is the user's too: a .gitignore written through it
		// would land wherever it leads.
		return nil
	}
	f, err := os.OpenFile(filepath.Join(dir, ".gitignore"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if errors.Is(err, fs.ErrExist) {
		return nil
	}
	if err != nil {
		return err
	}
	_, err = f.WriteString("# Written by allmyram: fetched artifacts stay out of git.\n*\n")
	return errors.Join(err, f.Close())
}

// fetchInto runs `artifacts RUN` and unpacks the archive it sends into dst,
// which the caller removes on failure. The archive streams straight into
// the unpacking, which age authenticates; that exactly the announced bytes
// arrived, and that the command succeeded, can only be known once it has
// unpacked.
func (c *Client) fetchInto(ctx context.Context, runID string, identity age.Identity, dst string) (artifacts.Summary, error) {
	client, err := c.connect(ctx, nil)
	if err != nil {
		return artifacts.Summary{}, err
	}
	defer client.Close()
	stop := context.AfterFunc(ctx, func() { client.Close() })
	defer stop()
	sess, err := client.NewSession()
	if err != nil {
		return artifacts.Summary{}, fmt.Errorf("lost the connection to %s: %w", c.member(), err)
	}
	defer sess.Close()
	out, err := sess.StdoutPipe()
	if err != nil {
		return artifacts.Summary{}, err
	}
	var stderr bytes.Buffer
	sess.Stderr = &limitedBuffer{buf: &stderr, max: 64 << 10}
	if err := sess.Start("artifacts " + runID); err != nil {
		return artifacts.Summary{}, fmt.Errorf("lost the connection to %s: %w", c.member(), err)
	}
	// wait ends the command, reading what is left of its output so that it
	// can finish, and returns its failure.
	wait := func() error {
		io.Copy(io.Discard, out)
		if err := sess.Wait(); err != nil {
			err = sessionError(c.member(), err, stderr.String())
			if r, ok := errors.AsType[refusalError](err); ok && r.status == unknownCommandStatus {
				return fmt.Errorf("runner %q is older than this client and keeps no artifacts", c.name)
			}
			return err
		}
		return nil
	}

	br := bufio.NewReaderSize(out, maxArtifactsHeaderBytes)
	line, err := br.ReadSlice('\n')
	if err != nil {
		if werr := wait(); werr != nil {
			return artifacts.Summary{}, werr
		}
		return artifacts.Summary{}, fmt.Errorf("runner %q sent no artifacts header: %w", c.name, err)
	}
	var h runner.ArtifactsHeader
	if err := json.Unmarshal(line, &h); err != nil {
		wait()
		return artifacts.Summary{}, fmt.Errorf("runner %q sent an unreadable artifacts header: %w", c.name, err)
	}
	if !h.Available {
		if err := wait(); err != nil {
			return artifacts.Summary{}, err
		}
		switch {
		case h.Gone != "" || h.NotKept != "":
			return artifacts.Summary{}, &GoneError{Header: h}
		case h.Pending:
			return artifacts.Summary{}, fmt.Errorf("runner %q is still archiving them; try again shortly", c.name)
		default:
			return artifacts.Summary{}, ErrNoArtifacts
		}
	}
	stream := &countingReader{r: br}
	body := io.LimitReader(stream, h.Bytes)
	sum, err := artifacts.Unpack(body, identity, dst)
	if err != nil {
		if stream.err != nil {
			// The stream ended short: the runner's own failure, if it had
			// one, says why.
			if werr := wait(); werr != nil {
				return artifacts.Summary{}, werr
			}
		}
		// Otherwise the archive failed here (a bad archive, a full
		// disk), and the rest of it is not worth reading: returning
		// closes the session.
		return artifacts.Summary{}, err
	}
	io.Copy(io.Discard, body) // counted in stream.n
	got := stream.n
	extra, _ := io.Copy(io.Discard, br)
	switch werr := wait(); {
	case werr != nil:
		return artifacts.Summary{}, werr
	case got != h.Bytes:
		return artifacts.Summary{}, fmt.Errorf("runner %q sent %d bytes of artifacts, not the %d it announced", c.name, got, h.Bytes)
	case extra > 0:
		return artifacts.Summary{}, fmt.Errorf("runner %q sent more than the %d bytes of artifacts it announced", c.name, h.Bytes)
	}
	// The archive holds none of the entries the runner left out; only its
	// header counts them.
	sum.Skipped = h.Skipped
	return sum, nil
}

// unknownCommandStatus is the exit status of a command the runner does not
// have (sshsrv's runCommand), as an older runner answers `artifacts`.
const unknownCommandStatus = 127

// countingReader counts what is read through it, and keeps the error that
// ended it.
type countingReader struct {
	r   io.Reader
	n   int64
	err error
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	if err != nil {
		c.err = err
	}
	return n, err
}

// ledgerArtifacts is the runner's report of a run's artifacts as the
// ledger keeps it.
func ledgerArtifacts(a *runner.ArtifactsResult) *ledger.Artifacts {
	if a == nil {
		return nil
	}
	return &ledger.Artifacts{Files: a.Files, Bytes: a.Bytes, Skipped: a.Skipped, Expires: a.Expires, NotKept: a.NotKept}
}

// reportArtifacts fetches the run's artifacts when the runner kept them for
// this laptop, and says what became of them. Nothing here changes the
// run's exit status.
func (f *follower) reportArtifacts(ctx context.Context, final finalLine) {
	later := func() string { return f.c.command("artifacts", "--runner", f.c.name, f.runID) }
	a := final.Artifacts
	switch {
	case a.Available():
		got, err := f.c.FetchArtifacts(ctx, f.runID)
		if got.Path != "" {
			fmt.Fprintf(f.stderr, "allmyram: run %s's artifacts (%d files, %s) are in %s\n", f.runID, got.Files, FormatBytes(got.Bytes), got.Path)
			if a.Skipped > 0 {
				fmt.Fprintf(f.stderr, "allmyram: %d entries were left out (links, special files or unreadable)\n", a.Skipped)
			}
			if err != nil {
				fmt.Fprintf(f.stderr, "allmyram: warning: %v\n", err)
			}
			return
		}
		if _, gone := errors.AsType[*GoneError](err); gone {
			// There is nothing left to fetch later.
			fmt.Fprintf(f.stderr, "allmyram: could not fetch run %s's artifacts: %v\n", f.runID, err)
			return
		}
		fmt.Fprintf(f.stderr, "allmyram: could not fetch run %s's artifacts: %v; fetch them until %s with: %s\n", f.runID, err, localTime(a.Expires), later())
	case a != nil && a.NotKept != "":
		fmt.Fprintf(f.stderr, "allmyram: run %s's artifacts were not kept: %s\n", f.runID, a.NotKept)
	case final.ArtifactsPending:
		fmt.Fprintf(f.stderr, "allmyram: run %s's artifacts are still being archived; fetch them with: %s\n", f.runID, later())
	}
}

// Artifacts fetches a run's artifacts for `allmyram artifacts`, says where
// they are on stdout, and returns its exit status: 0 when they were
// fetched, 1 when there are none, they are gone, or the fetch failed.
func (c *Client) Artifacts(ctx context.Context, runID string, stdout, stderr io.Writer) int {
	got, err := c.FetchArtifacts(ctx, runID)
	if got.Path != "" {
		fmt.Fprintf(stdout, "run %s's artifacts (%d files, %s) are in %s\n", runID, got.Files, FormatBytes(got.Bytes), got.Path)
		if got.Skipped > 0 {
			fmt.Fprintf(stderr, "allmyram artifacts: %d entries were left out (links, special files or unreadable)\n", got.Skipped)
		}
		if err != nil {
			fmt.Fprintf(stderr, "allmyram artifacts: warning: %v\n", err)
		}
		return 0
	}
	if errors.Is(err, ErrNoArtifacts) {
		fmt.Fprintf(stderr, "allmyram artifacts: runner %q holds no artifacts of run %s for this laptop\n", c.name, runID)
	} else {
		fmt.Fprintf(stderr, "allmyram artifacts: could not fetch run %s's artifacts: %v\n", runID, err)
	}
	return 1
}
