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
const runScript = `
export PATH="/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin"
dir=$1
shift
export ALLMYRAM_ARTIFACTS="$dir/artifacts"
cd "$dir/work"
status=0
(exec -- "$@") </dev/null || status=$?
printf '%d' "$status" > "$dir/status"
`

// archiveScript streams the guest's artifacts directory as a tar. The
// guest's own tar (bsdtar) does not follow symlinks when creating unless
// asked (-H/-L), and --no-mac-metadata keeps it from adding AppleDouble
// "._" files for extended attributes, which would read as the job's own;
// artifacts.ArchiveTar drops what is not a directory or a regular file.
const archiveScript = `
cd "$1/artifacts"
exec /usr/bin/tar --no-mac-metadata -cf - .
`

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
// holds must be thrown away. A stream cut short at an entry's end reads as
// a whole one, so the guest's exit status decides.
func archiveStream(cmd *exec.Cmd, dst io.Writer, recipient string) (artifacts.Summary, error) {
	w, err := artifacts.NewWriter(dst, recipient)
	if err != nil {
		return artifacts.Summary{}, err
	}
	var stderr guestStderr
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err == nil {
		err = cmd.Start()
	}
	if err != nil {
		_, _ = w.Close() // releases the compressor; the output is discarded
		return artifacts.Summary{}, err
	}
	if err := artifacts.ArchiveTar(stdout, w); err != nil {
		// Over the limit or a bad stream: nothing more of it is wanted.
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		_, _ = w.Close()
		if errors.Is(err, artifacts.ErrTooLarge) {
			return artifacts.Summary{}, err
		}
		return artifacts.Summary{}, stderr.wrap(err)
	}
	// tar pads its last record past the end-of-archive blocks.
	_, err = io.Copy(io.Discard, stdout)
	if err = errors.Join(err, cmd.Wait()); err != nil {
		_, _ = w.Close()
		return artifacts.Summary{}, stderr.wrap(err)
	}
	return w.Close()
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
	if err := unpack.Start(); err != nil {
		return err
	}
	tw := tar.NewWriter(stdin)
	err = tw.AddFS(root.FS())
	if err == nil {
		err = tw.Close()
	}
	closeErr := stdin.Close()
	return errors.Join(err, closeErr, unpack.Wait())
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
