// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package tartvm

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"allmyram.org/internal/artifacts"
	"allmyram.org/internal/warden"
)

// Use a fresh directory on the guest disk, never a shared host mount. The
// job's artifacts directory sits beside its workspace.
const unpackScript = `
umask 077
/bin/mkdir "$1" "$1/work" "$1/artifacts"
cd "$1/work"
/usr/bin/tar -xf -
`

// Tart also exits 1 when the guest disappears. Keep the job's exit code
// separate from the transport, including when the job exits 1 itself.
// Only positional parameters carry user input.
//
// The job runs in a process group of its own (set -m gives each
// background job one, led by $!), whose id goes in job.pgid, so that
// stopJobScript can end it and its children before the artifacts are
// archived. Making the started directory claims the start; if
// stopJobScript claimed it first, the job never runs, and ends as one
// stopped by TERM would. wait's stderr is hidden: with job control on,
// bash reports a job ended by a signal there, and it would read as the
// job's own output.
//
// Just before the job starts, the guest's process IDs go in before.pids,
// for memoryScript to leave out. The list is written whole under another
// name and moved into place, so memoryScript never reads half of one. A
// list that can't be made is no reason to fail the job, nor to write in
// its log: the run then has no memory figure.
const runScript = `
export PATH="/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin"
dir=$1
shift
export ALLMYRAM_ARTIFACTS="$dir/artifacts"
cd "$dir/work"
/bin/mkdir "$dir/started" 2>/dev/null || { printf 143 > "$dir/status"; exit 0; }
{ /bin/ps -A -o pid= > "$dir/before.pids.new" && /bin/mv -f "$dir/before.pids.new" "$dir/before.pids"; } 2>/dev/null || true
set -m
(exec -- "$@") </dev/null &
job=$!
set +m
printf '%d' "$job" > "$dir/job.pgid.new"
/bin/mv -f "$dir/job.pgid.new" "$dir/job.pgid"
status=0
wait "$job" 2>/dev/null || status=$?
printf '%d' "$status" > "$dir/status"
`

// memoryScript prints the summed resident memory, in bytes, of every guest
// process whose ID is not in $1/before.pids, or nothing when there is no
// list: before the job starts, or when the job removed, emptied or
// garbled it. ps
// reports rss in KiB. pipefail fails the call when ps does, rather than
// letting awk sum nothing into a 0 that reads as a measurement.
const memoryScript = `
set -o pipefail
/bin/ps -A -o pid=,ppid=,rss= | /usr/bin/awk -v self=$$ -v list="$1/before.pids" '` + memorySum + `'
`

// memorySum is memoryScript's awk program. It reads lines of pid, ppid
// and rss in KiB, with self the measuring bash and list the before.pids
// file. The measuring call's own processes are left out: self, the ps and
// awk it starts (their parent is self), and whatever started self for the
// call, its ancestors, which may have begun after the list. The walk up
// stops at a process already seen, so a parent loop (pid 0 is its own
// parent) ends it. The job can rewrite the list: one with a line that is
// not a process ID counts as no list. memoryScript quotes the program in
// single quotes, so it must hold none.
const memorySum = `
BEGIN {
  while ((getline line < list) > 0) {
    if (line !~ /^ *[0-9]+ *$/) { listed = 0; break }
    before[line + 0] = 1; listed++
  }
}
{ parent[$1] = $2; rss[$1] = $3 }
END {
  if (!listed || !NR) exit
  skip[self] = 1
  for (p = parent[self]; (p in parent) && !(p in skip); p = parent[p]) skip[p] = 1
  sum = 0
  # A process of the job that reuses an ID on the list, freed during the
  # run, is not counted.
  for (pid in rss) if (!(pid in before) && !(pid in skip) && parent[pid] != self) sum += rss[pid]
  printf "%.0f\n", sum * 1024
}`

// stopJobScript ends the job's process group: TERM, then, after $2 tenths
// of a second, KILL. Optional $3 bounds the 0.1s wait iterations for
// job.pgid (default 50). A job whose group is gone needs nothing. One not yet
// started never will be: making the run's directory keeps the workspace
// from being unpacked (unpackScript's mkdir fails), and making started
// keeps runScript from starting the job (a group already recorded is
// stopped all the same: the job may have removed started); either way an
// artifacts directory is left for the archive, which unpackScript may not
// have made yet. A job that has started has its group recorded moments
// later. The job can rewrite job.pgid, so only a group id other
// than 0 and 1 is used (kill -- -1 signals every process the user may);
// one it removed means a job that can't be stopped.
const stopJobScript = `
umask 077
if /bin/mkdir "$1" 2>/dev/null; then /bin/mkdir "$1/artifacts" "$1/started"; exit 0; fi
if /bin/mkdir "$1/started" 2>/dev/null && [ ! -e "$1/job.pgid" ]; then
  /bin/mkdir -p "$1/artifacts"
  exit 0
fi
for ((i = 0; i < ${3:-50}; i++)); do
  [ -e "$1/job.pgid" ] && break
  /bin/sleep 0.1
done
pgid=$(/bin/cat "$1/job.pgid") || { echo "the job's process group was not recorded" >&2; exit 1; }
[[ $pgid =~ ^[0-9]+$ ]] && [ "$pgid" -gt 1 ] || { echo "job.pgid holds no process group" >&2; exit 1; }
kill -TERM -- "-$pgid" 2>/dev/null || exit 0
for ((i = 0; i < $2; i++)); do
  /bin/sleep 0.1
  kill -0 -- "-$pgid" 2>/dev/null || exit 0
done
kill -KILL -- "-$pgid" 2>/dev/null || exit 0
for ((i = 0; i < 50; i++)); do
  kill -0 -- "-$pgid" 2>/dev/null || exit 0
  /bin/sleep 0.1
done
echo "the job's processes did not end" >&2
exit 1
`

// jobStopGrace is how long a job has to end after TERM before it is
// killed, when it is stopped for its artifacts to be archived.
const jobStopGrace = 5 * time.Second

// archiveScript streams the guest's artifacts directory as a tar. A link
// in the directory's place is refused, as the Linux warden refuses one:
// the directory cd landed in must be the very entry, by device and inode
// (stat without -L does not follow a link), so a link swapped in after the
// check changes nothing tar reads, and no path text is compared. Each
// stat is its own assignment so that under -e a failed one ends the
// script, rather than two empty strings comparing equal.
// The guest's own tar (bsdtar) does not follow symlinks when creating
// unless asked (-H/-L), and --no-mac-metadata keeps it from adding
// AppleDouble "._" files for extended attributes, which would read as the
// job's own; artifacts.ArchiveTar drops what is not a directory or a
// regular file. tar's own failure exits tarWarned, apart from every exit
// of tart and of the guest going away: tar exits 1 when it skips a file it
// cannot read, and still ends its stream properly.
const archiveScript = `
cd "$1/artifacts"
here=$(/usr/bin/stat -f %d:%i .)
entry=$(/usr/bin/stat -f %d:%i "$1/artifacts")
[ "$here" = "$entry" ] || { echo "the artifacts directory is a link" >&2; exit 1; }
/usr/bin/tar --no-mac-metadata -cf - . || exit 70
`

// tarWarned is archiveScript's exit status when the guest's tar failed.
const tarWarned = 70

// maxGuestStream bounds the tar stream read from a guest. The plaintext
// limit counts only file content, so a hostile guest could otherwise send
// headers without end and fill the Mac's disk with their ciphertext. It
// matches the cap artifacts.Unpack puts on the stream it reads: anything
// larger the laptop would refuse anyway.
var maxGuestStream = 2*artifacts.MaxPlaintextBytes + 1<<20

// maxGuestTrailer bounds what a guest may send after its end-of-archive
// marker: tar pads its last 10 KiB record, and more is not tar's.
const maxGuestTrailer = 64 << 10

// guestWaitDelay bounds how long Wait waits for a guest command's pipes
// once it has exited or been killed: a tart child can hold them open.
var guestWaitDelay = 5 * time.Second

// memoryCallLimit bounds one memory sample, so that a guest that does not
// answer costs a missing sample rather than stopping the sampling. The call
// takes about 20 ms on a real guest.
const memoryCallLimit = time.Second

// memoryWaitDelay bounds how long a memory call waits for its pipes once
// it has exited or been killed.
const memoryWaitDelay = 100 * time.Millisecond

// maxMemoryAnswer bounds what the host keeps of a memory sample's answer:
// a decimal byte count and a newline need far less. The job may control
// the guest, and the call runs every second for the whole run.
const maxMemoryAnswer = 32

// memoryAnswer keeps a memory sample's answer, refusing it past
// maxMemoryAnswer, which fails the call.
type memoryAnswer []byte

func (a *memoryAnswer) Write(p []byte) (int, error) {
	if len(*a)+len(p) > maxMemoryAnswer {
		return 0, errors.New("oversized guest memory answer")
	}
	*a = append(*a, p...)
	return len(p), nil
}

// guestMemory asks the guest for memoryScript's sum for the run whose
// directory is dir. Any failure, including ctx ending or the call
// outlasting b.sampleLimit, and any answer that is not a size, is a
// missing sample (ok false).
func (b *Backend) guestMemory(ctx context.Context, vm, dir string) (bytes int64, ok bool) {
	limit := b.sampleLimit
	if limit == 0 {
		limit = memoryCallLimit
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	cmd := b.command(ctx, "exec", vm, "/bin/bash", "-ec", memoryScript, "memory", dir)
	var out memoryAnswer
	cmd.Stdout, cmd.WaitDelay = &out, memoryWaitDelay
	if err := cmd.Run(); err != nil {
		return 0, false
	}
	n, err := strconv.ParseInt(strings.TrimSuffix(string(out), "\n"), 10, 64)
	if err != nil || n < 0 {
		return 0, false
	}
	return n, true
}

// newGuestDir names a fresh directory for a run on the guest disk.
func newGuestDir() string {
	return "/private/tmp/allmyram-" + rand.Text()
}

func (b *Backend) execute(ctx context.Context, vm, dir, workspace, logPath string, argv []string) (int, error) {
	if len(argv) == 0 || argv[0] == "" {
		return -1, errors.New("empty guest command")
	}
	unpack := b.command(ctx, "exec", "-i", vm, "/bin/bash", "-ec", unpackScript, "unpack", dir)
	if err := transfer(unpack, workspace); err != nil {
		return -1, fmt.Errorf("transfer workspace: %w", err)
	}
	args := []string{"exec", vm, "/bin/bash", "-ec", runScript, "run", dir}
	if err := runLogged(b.command(ctx, append(args, argv...)...), logPath); err != nil {
		return -1, fmt.Errorf("guest execution: %w", err)
	}
	return readStatus(b.command(ctx, "exec", vm, "/bin/cat", dir+"/status"))
}

// collect runs cmd, a tar stream on its stdout, and archives the stream
// into out, encrypted to recipient; out is removed unless files were kept.
// Only ciphertext reaches the disk. An existing out is never replaced: a
// second call for a run whose answer was lost must not misreport it.
func collect(cmd *exec.Cmd, recipient, out string) (warden.ArtifactsResponse, error) {
	f, err := os.OpenFile(out, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return warden.ArtifactsResponse{}, fmt.Errorf("create the archive: %w", err)
	}
	sum, err := archiveStream(cmd, f, recipient)
	kept := err == nil && sum.Files > 0
	if kept {
		err = errors.Join(f.Sync(), f.Close())
	} else {
		_ = f.Close() // removed below
	}
	if kept && err == nil {
		return warden.ArtifactsResponse{Files: sum.Files, PlaintextBytes: sum.PlaintextBytes, Skipped: sum.Skipped}, nil
	}
	if rerr := os.Remove(out); rerr != nil {
		return warden.ArtifactsResponse{}, errors.Join(err, fmt.Errorf("remove the unfinished archive: %w", rerr))
	}
	switch {
	case errors.Is(err, artifacts.ErrTooLarge):
		return warden.ArtifactsResponse{NotKept: artifacts.NotKeptTooLarge}, nil
	case err != nil:
		return warden.ArtifactsResponse{}, fmt.Errorf("archive the guest's artifacts: %w", err)
	}
	return warden.ArtifactsResponse{Skipped: sum.Skipped}, nil // no files: no archive
}

// archiveStream archives cmd's tar stream into dst. On an error what dst
// holds must be thrown away. The stream must reach its end-of-archive
// marker, and the command must exit 0, or tarWarned for a tar that skipped
// what it could not read, which counts as one entry skipped.
func archiveStream(cmd *exec.Cmd, dst io.Writer, recipient string) (artifacts.Summary, error) {
	w, err := artifacts.NewWriter(dst, recipient)
	if err != nil {
		return artifacts.Summary{}, err
	}
	var stderr guestStderr
	cmd.Stderr = &stderr
	cmd.WaitDelay = guestWaitDelay
	stdout, err := cmd.StdoutPipe()
	if err == nil {
		err = cmd.Start()
	}
	if err != nil {
		_, _ = w.Close() // releases the compressor; the output is discarded
		return artifacts.Summary{}, err
	}
	stream := &guestStream{r: stdout, left: maxGuestStream}
	err = artifacts.ArchiveTar(stream, w)
	if err == nil {
		err = stream.finish()
	}
	if err != nil {
		// Over the limit or a bad stream: nothing more of it is wanted.
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		_, _ = w.Close()
		if errors.Is(err, artifacts.ErrTooLarge) {
			return artifacts.Summary{}, err
		}
		return artifacts.Summary{}, stderr.wrap(err)
	}
	err = cmd.Wait()
	if exit := (*exec.ExitError)(nil); errors.As(err, &exit) && exit.ExitCode() == tarWarned {
		w.Skip()
		err = nil
	}
	if err != nil {
		_, _ = w.Close()
		return artifacts.Summary{}, stderr.wrap(err)
	}
	return w.Close()
}

// guestStream reads a guest's tar stream, failing with ErrTooLarge past
// maxGuestStream and noting whether the stream itself ended. The tar
// reader reads exactly the blocks it needs, so a stream that ended while
// it read had no end-of-archive marker: a cut at an entry's end reads as a
// clean end otherwise.
type guestStream struct {
	r     io.Reader
	left  int64
	ended bool
}

// Read lets one byte past the cap through to the guest, so that a stream
// ending exactly at the cap is seen to end rather than refused.
func (s *guestStream) Read(p []byte) (int, error) {
	if s.left < 0 {
		return 0, artifacts.ErrTooLarge
	}
	if int64(len(p)) > s.left+1 {
		p = p[:s.left+1]
	}
	n, err := s.r.Read(p)
	s.left -= int64(n)
	if s.left < 0 {
		return n - 1, artifacts.ErrTooLarge
	}
	if err == io.EOF {
		s.ended = true
	}
	return n, err
}

// finish checks the stream reached its marker and reads tar's padding
// after it, at most maxGuestTrailer bytes.
func (s *guestStream) finish() error {
	if s.ended {
		return errors.New("the guest's tar stream ended without its end-of-archive marker")
	}
	n, err := io.Copy(io.Discard, io.LimitReader(s, maxGuestTrailer+1))
	if err != nil {
		return err
	}
	if n > maxGuestTrailer {
		return errors.New("the guest sent data past the end of its archive")
	}
	return nil
}

// maxGuestStderr bounds what of a guest's diagnostics an error carries.
const maxGuestStderr = 4 << 10

// guestStderr keeps the start of a guest command's stderr. It never
// fails a write, so a chatty guest cannot fail the command. The buffer is
// a field, not embedded: an embedded one's ReadFrom would let io.Copy
// pass the bound.
type guestStderr struct{ buf bytes.Buffer }

func (e *guestStderr) Write(p []byte) (int, error) {
	if room := maxGuestStderr - e.buf.Len(); room > 0 {
		e.buf.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}

func (e *guestStderr) String() string { return e.buf.String() }

// wrap adds what the guest said, if anything, to a failure of its tar.
func (e *guestStderr) wrap(err error) error {
	if said := bytes.TrimSpace(e.buf.Bytes()); len(said) > 0 {
		return fmt.Errorf("guest tar: %w: %s", err, said)
	}
	return fmt.Errorf("guest tar: %w", err)
}

// Wait for both sides before launching the command. A guest tar that sees
// a short archive at a file boundary can still report success.
func transfer(unpack *exec.Cmd, workspace string) error {
	root, err := os.OpenRoot(workspace)
	if err != nil {
		return err
	}
	defer root.Close()
	stdin, err := unpack.StdinPipe()
	if err != nil {
		return err
	}
	var said guestStderr
	unpack.Stderr, unpack.WaitDelay = &said, guestWaitDelay
	if err := unpack.Start(); err != nil {
		return err
	}
	tw := tar.NewWriter(stdin)
	err = tw.AddFS(root.FS())
	if err == nil {
		err = tw.Close()
	}
	closeErr := stdin.Close()
	err = errors.Join(err, closeErr, unpack.Wait())
	if words := strings.TrimSpace(said.String()); err != nil && words != "" {
		err = fmt.Errorf("%w: %s", err, words)
	}
	return err
}

func runLogged(cmd *exec.Cmd, path string) error {
	log, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	cmd.Stdout = logStream{log, "stdout"}
	cmd.Stderr = logStream{log, "stderr"}
	return errors.Join(cmd.Run(), log.Close())
}

type logStream struct {
	file *os.File
	name string
}

// A single file Write keeps concurrent stdout and stderr records intact.
// Leave room under crilog's 64 KiB limit for the timestamp and stream tag.
func (s logStream) Write(p []byte) (int, error) {
	written := 0
	for len(p) > 0 {
		n := min(len(p), 32<<10)
		data := p[:n]
		tag := "P"
		if i := bytes.IndexByte(data, '\n'); i >= 0 {
			data, n, tag = data[:i], i+1, "F"
		}
		if _, err := fmt.Fprintf(s.file, "%s %s %s %s\n", time.Now().UTC().Format(time.RFC3339Nano), s.name, tag, data); err != nil {
			return written, err
		}
		written += n
		p = p[n:]
	}
	return written, nil
}

// A guest can replace its status file. Bound the reply on the host.
type exitStatus []byte

func (s *exitStatus) Write(p []byte) (int, error) {
	if len(*s)+len(p) > 3 {
		return 0, errors.New("oversized guest exit status")
	}
	*s = append(*s, p...)
	return len(p), nil
}

func readStatus(cmd *exec.Cmd) (int, error) {
	var status exitStatus
	cmd.Stdout = &status
	if err := cmd.Run(); err != nil {
		return -1, fmt.Errorf("read guest status: %w", err)
	}
	code, err := strconv.ParseUint(string(status), 10, 8)
	if err != nil {
		return -1, fmt.Errorf("guest status: %w", err)
	}
	return int(code), nil
}
