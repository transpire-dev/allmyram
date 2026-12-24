// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package tartvm

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"filippo.io/age"
	"golang.org/x/crypto/ssh"
	"golang.org/x/sys/unix"

	"allmyram.org/internal/artifacts"
	"allmyram.org/internal/crilog"
	"allmyram.org/internal/warden"
	"allmyram.org/job"
)

func TestGuestWorkspace(t *testing.T) {
	t.Parallel()
	src := t.TempDir()
	if err := os.Mkdir(filepath.Join(src, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, ".git", "HEAD"), []byte("head"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../outside", filepath.Join(src, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "run"), []byte("#!/bin/bash\ncat .git/HEAD; printf '%s' \"$1\"; printf 'oops' >&2; exit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}

	dest := filepath.Join(t.TempDir(), "guest")
	unpack := exec.CommandContext(t.Context(), "/bin/bash", "-ec", unpackScript, "unpack", dest)
	if err := transfer(unpack, src); err != nil {
		t.Fatal(err)
	}
	if link, err := os.Readlink(filepath.Join(dest, "work", "link")); err != nil || link != "../outside" {
		t.Fatalf("link %q: %v", link, err)
	}
	arg := "a * $(echo expanded)\n' --"
	cmd := exec.CommandContext(t.Context(), "/bin/bash", "-ec", runScript, "run", dest, "./run", arg)
	logPath := filepath.Join(t.TempDir(), "run.log")
	if err := runLogged(cmd, logPath); err != nil {
		t.Fatal(err)
	}
	status := exec.CommandContext(t.Context(), "/bin/cat", filepath.Join(dest, "status"))
	if code, err := readStatus(status); err != nil || code != 1 {
		t.Fatalf("guest exit: %d %v", code, err)
	}
	assertLog(t, logPath, "head"+arg, "oops")
}

func assertLog(t *testing.T, path, stdout, stderr string) {
	t.Helper()
	got := map[string]string{}
	err := crilog.ReadFrames(t.Context(), path, nil, func() bool { return false }, func(f crilog.Frame) error {
		got[f.Stream] += string(f.Data)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if got["stdout"] != stdout || got["stderr"] != stderr {
		t.Fatalf("wrong streams: stdout %d bytes, stderr %d bytes", len(got["stdout"]), len(got["stderr"]))
	}
}

func TestGuestLogs(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "job")
	data := strings.Repeat("x", 200000) + "\r\n\n\x00tail"
	cmd := exec.CommandContext(t.Context(), "/bin/cat")
	cmd.Stdin = strings.NewReader(data)
	if err := runLogged(cmd, path); err != nil {
		t.Fatal(err)
	}
	assertLog(t, path, data, "")
	if err := runLogged(exec.CommandContext(t.Context(), "/usr/bin/false"), path); err == nil {
		t.Fatal("transport failure treated as a job exit")
	}
}

func TestGuestStatus(t *testing.T) {
	t.Parallel()
	for _, text := range []string{"", "1junk", "-1", "256", strings.Repeat("0", 1<<16)} {
		cmd := exec.CommandContext(t.Context(), "/bin/cat")
		cmd.Stdin = bytes.NewBufferString(text)
		if _, err := readStatus(cmd); err == nil {
			t.Fatal("accepted malformed guest status")
		}
	}
	cmd := exec.CommandContext(t.Context(), "/bin/bash", "-c", "printf 0; exit 1")
	if _, err := readStatus(cmd); err == nil {
		t.Fatal("accepted status after transport failed")
	}
}

func TestIncompleteWorkspace(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := transfer(exec.CommandContext(ctx, "/bin/cat"), t.TempDir()); err == nil {
		t.Fatal("cancelled transfer succeeded")
	}
	if err := transfer(exec.CommandContext(t.Context(), "/bin/cat"), filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Fatal("missing directory succeeded")
	}
}

func TestGuestStopsReadingWorkspace(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "large"), make([]byte, 4<<20), 0600); err != nil {
		t.Fatal(err)
	}
	// Even a zero exit is a failure if the guest closes stdin before EOF.
	if err := transfer(exec.CommandContext(t.Context(), "/usr/bin/true"), dir); err == nil {
		t.Fatal("accepted incomplete workspace transfer")
	}
}

// TestTransferSaysWhatTheGuestSaid: why a copy into the guest failed is in
// the error, which is all the runner logs of it.
func TestTransferSaysWhatTheGuestSaid(t *testing.T) {
	t.Parallel()
	cmd := exec.CommandContext(t.Context(), "/bin/bash", "-c", "cat >/dev/null; echo 'Transport became inactive' >&2; exit 1")
	err := transfer(cmd, t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "Transport became inactive") {
		t.Fatalf("transfer error = %v, want it to hold the guest's words", err)
	}
}

// TestGuestArtifactsEnv: the guest directory holds an artifacts directory
// beside the workspace, and the job finds it in $ALLMYRAM_ARTIFACTS.
func TestGuestArtifactsEnv(t *testing.T) {
	t.Parallel()
	dest := unpackEmpty(t)
	if info, err := os.Stat(filepath.Join(dest, "artifacts")); err != nil || !info.IsDir() {
		t.Fatalf("artifacts directory after unpack: %v", err)
	}
	cmd := exec.CommandContext(t.Context(), "/bin/bash", "-ec", runScript, "run", dest,
		"sh", "-c", `printf %s "$ALLMYRAM_ARTIFACTS" > out; echo x > "$ALLMYRAM_ARTIFACTS/a"`)
	if err := runLogged(cmd, filepath.Join(t.TempDir(), "run.log")); err != nil {
		t.Fatal(err)
	}
	if out, err := os.ReadFile(filepath.Join(dest, "work", "out")); err != nil || string(out) != filepath.Join(dest, "artifacts") {
		t.Fatalf("ALLMYRAM_ARTIFACTS = %q, %v; want %q", out, err, filepath.Join(dest, "artifacts"))
	}
	if _, err := os.Stat(filepath.Join(dest, "artifacts", "a")); err != nil {
		t.Fatal(err)
	}
}

// TestGuestArchive: the guest's tar stream of its artifacts directory is
// archived encrypted to the laptop's key; a link and a FIFO are left out
// and counted.
func TestGuestArchive(t *testing.T) {
	t.Parallel()
	dest := unpackEmpty(t)
	dir := filepath.Join(dest, "artifacts")
	if err := os.Mkdir(filepath.Join(dir, "d"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "d", "f"), []byte("guest output\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc/passwd", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(dir, "fifo"), 0600); err != nil {
		t.Fatal(err)
	}
	// macOS tar stores extended attributes as AppleDouble "._" files
	// unless told not to; they must not reach the laptop as files.
	for _, p := range []string{dir, filepath.Join(dir, "d"), filepath.Join(dir, "d", "f")} {
		if err := unix.Setxattr(p, "org.allmyram.test", []byte("x"), 0); err != nil {
			t.Fatal(err)
		}
	}
	k := newLaptopKey(t)
	out := filepath.Join(t.TempDir(), "r.artifacts.age")
	resp, err := collect(archiveCommand(t, dest), k.recipient, out)
	if err != nil {
		t.Fatal(err)
	}
	if resp != (warden.ArtifactsResponse{Files: 1, PlaintextBytes: int64(len("guest output\n")), Skipped: 2}) {
		t.Fatalf("collect = %+v", resp)
	}
	f, err := os.Open(out)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	got := filepath.Join(t.TempDir(), "got")
	if _, err := artifacts.Unpack(f, k.identity, got); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(got, "d", "f")); err != nil || string(data) != "guest output\n" {
		t.Fatalf("d/f = %q, %v", data, err)
	}
	for sub, want := range map[string]string{".": "d", "d": "f"} {
		entries, err := os.ReadDir(filepath.Join(got, sub))
		if err != nil || len(entries) != 1 || entries[0].Name() != want {
			t.Fatalf("unpacked %s holds %v, %v; want only %s", sub, entries, err, want)
		}
	}

	// A second call never replaces a finished archive.
	if _, err := collect(archiveCommand(t, dest), k.recipient, out); !errors.Is(err, fs.ErrExist) {
		t.Fatalf("second collect: %v, want the archive kept and an error", err)
	}
	if _, err := os.Stat(out); err != nil {
		t.Fatal(err)
	}
}

// TestGuestArchiveEmpty: an empty artifacts directory leaves no archive.
func TestGuestArchiveEmpty(t *testing.T) {
	t.Parallel()
	dest := unpackEmpty(t)
	out := filepath.Join(t.TempDir(), "r.artifacts.age")
	resp, err := collect(archiveCommand(t, dest), newLaptopKey(t).recipient, out)
	if err != nil || resp != (warden.ArtifactsResponse{}) {
		t.Fatalf("collect = %+v, %v; want nothing", resp, err)
	}
	assertNoFile(t, out)
}

// TestGuestArchiveOverLimit: content over the limit keeps nothing and says
// why. The file is sparse, and the writer refuses it on its header alone.
func TestGuestArchiveOverLimit(t *testing.T) {
	t.Parallel()
	dest := unpackEmpty(t)
	big := filepath.Join(dest, "artifacts", "big")
	if err := os.WriteFile(big, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(big, artifacts.MaxPlaintextBytes+1); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "r.artifacts.age")
	resp, err := collect(archiveCommand(t, dest), newLaptopKey(t).recipient, out)
	if err != nil || resp != (warden.ArtifactsResponse{NotKept: artifacts.NotKeptTooLarge}) {
		t.Fatalf("collect = %+v, %v; want not kept", resp, err)
	}
	assertNoFile(t, out)
}

// TestGuestArchiveFails: a guest whose artifacts directory is gone, or a
// stream cut short, is an error and leaves no archive; so is a bad key.
func TestGuestArchiveFails(t *testing.T) {
	prevDelay := guestWaitDelay
	if prevDelay != 5*time.Second {
		t.Fatalf("default guestWaitDelay = %v, want 5s", prevDelay)
	}
	guestWaitDelay = 200 * time.Millisecond
	t.Cleanup(func() { guestWaitDelay = prevDelay })

	k := newLaptopKey(t)
	for name, tt := range map[string]struct {
		cmd       func(t *testing.T) *exec.Cmd
		recipient string
		says      string
		is        error // when set, the error must wrap it
	}{
		"no directory": {func(t *testing.T) *exec.Cmd { return archiveCommand(t, filepath.Join(t.TempDir(), "missing")) }, k.recipient, "No such file or directory", nil},
		"cut short": {func(t *testing.T) *exec.Cmd {
			dest := unpackEmpty(t)
			if err := os.WriteFile(filepath.Join(dest, "artifacts", "a"), []byte("a"), 0600); err != nil {
				t.Fatal(err)
			}
			// The directory and the whole file, then the guest goes: a tar
			// reader sees a clean end, but the marker never came.
			archive, _, end := guestTar(t, filepath.Join(dest, "artifacts"))
			return exec.CommandContext(t.Context(), "/bin/bash", "-c",
				`head -c "$2" "$1"; exit 1`, "archive", archive, strconv.FormatInt(end, 10))
		}, k.recipient, "end-of-archive marker", nil},
		"cut short after a warning": {func(t *testing.T) *exec.Cmd {
			dest := unpackEmpty(t)
			if err := os.WriteFile(filepath.Join(dest, "artifacts", "a"), []byte("a"), 0600); err != nil {
				t.Fatal(err)
			}
			// The script's own exit for a tar that warned, but the stream
			// has no end-of-archive marker: never a whole archive.
			archive, _, end := guestTar(t, filepath.Join(dest, "artifacts"))
			return exec.CommandContext(t.Context(), "/bin/bash", "-c",
				`head -c "$2" "$1"; exit 70`, "archive", archive, strconv.FormatInt(end, 10))
		}, k.recipient, "end-of-archive marker", nil},
		"whole stream, exit 1": {func(t *testing.T) *exec.Cmd {
			dest := unpackEmpty(t)
			if err := os.WriteFile(filepath.Join(dest, "artifacts", "a"), []byte("a"), 0600); err != nil {
				t.Fatal(err)
			}
			// Only the script's 70 means tar warned; tart and the guest
			// going away exit otherwise.
			return exec.CommandContext(t.Context(), "/bin/bash", "-c",
				`cd "$1/artifacts" && /usr/bin/tar --no-mac-metadata -cf - .; exit 1`, "archive", dest)
		}, k.recipient, "exit status 1", nil},
		"link at the top": {func(t *testing.T) *exec.Cmd {
			dest := unpackEmpty(t)
			if err := os.WriteFile(filepath.Join(dest, "work", "secret"), []byte("s"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(filepath.Join(dest, "artifacts")); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("work", filepath.Join(dest, "artifacts")); err != nil {
				t.Fatal(err)
			}
			return archiveCommand(t, dest)
		}, k.recipient, "is a link", nil},
		"link to a name ending in a newline": {func(t *testing.T) *exec.Cmd {
			dest := unpackEmpty(t)
			// Command substitution strips the newline, so comparing paths
			// would take this sibling for the artifacts directory.
			other := filepath.Join(dest, "artifacts\n")
			if err := os.Mkdir(other, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(other, "secret"), []byte("s"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(filepath.Join(dest, "artifacts")); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("artifacts\n", filepath.Join(dest, "artifacts")); err != nil {
				t.Fatal(err)
			}
			return archiveCommand(t, dest)
		}, k.recipient, "is a link", nil},
		"data past the end": {func(t *testing.T) *exec.Cmd {
			dest := unpackEmpty(t)
			if err := os.WriteFile(filepath.Join(dest, "artifacts", "a"), []byte("a"), 0600); err != nil {
				t.Fatal(err)
			}
			// A whole archive, then no end. The background sleep holds
			// stderr after the kill, as a tart child could.
			return exec.CommandContext(t.Context(), "/bin/bash", "-c",
				`cd "$1/artifacts" && /usr/bin/tar --no-mac-metadata -cf - .; (sleep 60 &); cat /dev/zero`, "archive", dest)
		}, k.recipient, "past the end of its archive", nil},
		"cut mid-file": {func(t *testing.T) *exec.Cmd {
			dest := unpackEmpty(t)
			if err := os.WriteFile(filepath.Join(dest, "artifacts", "a"), bytes.Repeat([]byte("a"), 2048), 0600); err != nil {
				t.Fatal(err)
			}
			// A file's header and half its content, then the guest goes
			// and says so.
			archive, content, _ := guestTar(t, filepath.Join(dest, "artifacts"))
			return exec.CommandContext(t.Context(), "/bin/bash", "-c",
				`head -c "$2" "$1"; echo guest gone >&2; exit 1`, "archive", archive, strconv.FormatInt(content+1024, 10))
		}, k.recipient, "guest gone", io.ErrUnexpectedEOF},
		"bad key": {func(t *testing.T) *exec.Cmd { return archiveCommand(t, unpackEmpty(t)) }, "ssh-rsa AAAA", "recipient", nil},
	} {
		t.Run(name, func(t *testing.T) {
			out := filepath.Join(t.TempDir(), "r.artifacts.age")
			start := time.Now()
			resp, err := collect(tt.cmd(t), tt.recipient, out)
			if d := time.Since(start); d > 20*time.Second {
				t.Errorf("collect took %v: a child holding the guest's pipes kept it waiting", d)
			}
			if err == nil || !strings.Contains(err.Error(), tt.says) || (tt.is != nil && !errors.Is(err, tt.is)) {
				t.Fatalf("collect = %+v, %v; want an error saying %q", resp, err, tt.says)
			}
			assertNoFile(t, out)
		})
	}
}

// TestGuestArchiveWarned: a tar that warns (here, a file the job made
// unreadable) still ends its stream properly; the rest is kept and the
// warning counted as a skipped entry.
func TestGuestArchiveWarned(t *testing.T) {
	t.Parallel()
	dest := unpackEmpty(t)
	dir := filepath.Join(dest, "artifacts")
	if err := os.WriteFile(filepath.Join(dir, "ok"), []byte("kept\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "closed"), []byte("hidden\n"), 0); err != nil {
		t.Fatal(err)
	}
	k := newLaptopKey(t)
	out := filepath.Join(t.TempDir(), "r.artifacts.age")
	resp, err := collect(archiveCommand(t, dest), k.recipient, out)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Files != 1 || resp.Skipped < 1 || resp.NotKept != "" {
		t.Fatalf("collect = %+v; want the readable file kept and the warning skipped", resp)
	}
	f, err := os.Open(out)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	got := filepath.Join(t.TempDir(), "got")
	if _, err := artifacts.Unpack(f, k.identity, got); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(got, "ok")); err != nil || string(data) != "kept\n" {
		t.Fatalf("ok = %q, %v", data, err)
	}
}

// TestGuestStreamCapped: a guest that sends directory headers without end,
// which carry no file content for the plaintext limit to count, is cut
// off at the stream cap as too large, and nothing is kept.
func TestGuestStreamCapped(t *testing.T) {
	old := maxGuestStream
	maxGuestStream = 1 << 20
	t.Cleanup(func() { maxGuestStream = old })

	var headers bytes.Buffer
	tw := tar.NewWriter(&headers)
	for i := range 128 {
		if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: fmt.Sprintf("d%d/", i), Mode: 0o755}); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Flush(); err != nil { // no Close: no end-of-archive marker
		t.Fatal(err)
	}
	chunk := filepath.Join(t.TempDir(), "headers.tar")
	if err := os.WriteFile(chunk, headers.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "r.artifacts.age")
	cmd := exec.CommandContext(t.Context(), "/bin/bash", "-c", `while :; do cat "$1"; done`, "endless", chunk)
	resp, err := collect(cmd, newLaptopKey(t).recipient, out)
	if err != nil || resp != (warden.ArtifactsResponse{NotKept: artifacts.NotKeptTooLarge}) {
		t.Fatalf("collect = %+v, %v; want not kept as too large", resp, err)
	}
	assertNoFile(t, out)
}

// TestGuestStreamAtCap: a whole stream exactly at the cap is kept; one
// byte under the cap, it is too large.
func TestGuestStreamAtCap(t *testing.T) {
	var stream bytes.Buffer
	tw := tar.NewWriter(&stream)
	if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: "f", Mode: 0o644, Size: 3}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write([]byte("abc")); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "whole.tar")
	if err := os.WriteFile(file, stream.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	old := maxGuestStream
	t.Cleanup(func() { maxGuestStream = old })
	for limit, want := range map[int64]warden.ArtifactsResponse{
		int64(stream.Len()):     {Files: 1, PlaintextBytes: 3},
		int64(stream.Len()) - 1: {NotKept: artifacts.NotKeptTooLarge},
	} {
		maxGuestStream = limit
		out := filepath.Join(t.TempDir(), "r.artifacts.age")
		resp, err := collect(exec.CommandContext(t.Context(), "/bin/cat", file), newLaptopKey(t).recipient, out)
		if err != nil || resp != want {
			t.Fatalf("cap %d for a %d-byte stream: collect = %+v, %v; want %+v", limit, stream.Len(), resp, err, want)
		}
	}
}

// TestGuestStderrBounded: a guest's diagnostics are kept for the error up
// to a bound, and the command is never failed for writing more.
func TestGuestStderrBounded(t *testing.T) {
	t.Parallel()
	var e guestStderr
	cmd := exec.CommandContext(t.Context(), "/bin/bash", "-c", `head -c 100000 /dev/zero | tr '\0' x >&2`)
	cmd.Stderr = &e
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	if got := e.String(); got != strings.Repeat("x", maxGuestStderr) {
		t.Fatalf("kept %d bytes, want %d", len(got), maxGuestStderr)
	}
}

// TestArtifactsOnlyForCurrentRun: with no guest for the run, its artifacts
// went with the guest.
func TestArtifactsOnlyForCurrentRun(t *testing.T) {
	t.Parallel()
	b := &Backend{root: t.TempDir()}
	for _, current := range []*run{nil, {id: "r-fedcba9876543210", guestDir: "/private/tmp/allmyram-x"}} {
		b.current = current
		_, err := b.Artifacts(t.Context(), warden.ArtifactsRequest{RunID: "r-0123456789abcdef", Recipient: newLaptopKey(t).recipient})
		var werr *warden.Error
		if !errors.As(err, &werr) || werr.Detail != warden.SandboxGoneDetail {
			t.Fatalf("Artifacts with current %+v: %v, want the sandbox gone", current, err)
		}
	}
	for _, id := range []string{"", "base", "-h"} {
		if _, err := b.Artifacts(t.Context(), warden.ArtifactsRequest{RunID: id}); err == nil {
			t.Fatalf("Artifacts of %q accepted", id)
		}
	}
}

func unpackEmpty(t *testing.T) string {
	t.Helper()
	dest := filepath.Join(t.TempDir(), "guest")
	unpack := exec.CommandContext(t.Context(), "/bin/bash", "-ec", unpackScript, "unpack", dest)
	if err := transfer(unpack, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	return dest
}

// guestTar archives dir as the guest's tar does into a file and says where
// in that stream the last entry's content starts and where the entries
// end, which is where the end-of-archive marker starts, so a test can cut
// the stream at either. Neither is fixed: bsdtar gives
// an entry with extended attributes a pax header of its own, a block for
// it and one for its data, and whether a file has any depends on the
// machine (a Mac's processes can mark every file they make with
// com.apple.provenance; a CI runner's files have none).
func guestTar(t *testing.T, dir string) (archive string, lastContent, end int64) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "/usr/bin/tar", "--no-mac-metadata", "-cf", "-", ".")
	cmd.Dir = dir
	stream, err := cmd.Output()
	if err != nil {
		t.Fatalf("tar %s: %v", dir, err)
	}
	r := &countingReader{r: bytes.NewReader(stream)}
	tr := tar.NewReader(r)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("read tar of %s: %v", dir, err)
		}
		// The reader reads only the blocks it needs, so what it has read is
		// where this entry's content starts.
		lastContent = r.n
		end = lastContent + (h.Size+511)/512*512
	}
	archive = filepath.Join(t.TempDir(), "guest.tar")
	if err := os.WriteFile(archive, stream, 0o600); err != nil {
		t.Fatal(err)
	}
	return archive, lastContent, end
}

type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

func archiveCommand(t *testing.T, dest string) *exec.Cmd {
	return exec.CommandContext(t.Context(), "/bin/bash", "-ec", archiveScript, "archive", dest)
}

func assertNoFile(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("%s left behind: %v", path, err)
	}
}

type laptopKey struct {
	recipient string
	identity  age.Identity
}

func newLaptopKey(t *testing.T) laptopKey {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	sshPub, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		t.Fatal(err)
	}
	id, err := artifacts.ParseIdentity(pem.EncodeToMemory(block))
	if err != nil {
		t.Fatal(err)
	}
	return laptopKey{recipient: string(ssh.MarshalAuthorizedKey(sshPub)), identity: id}
}

// startGuestJob runs runScript on this host as the guest would, with argv
// as the job, and returns its command, whose Stderr is a *bytes.Buffer,
// once the job's group is recorded and the job has made the file ready in
// its working directory, to say it has set itself up.
func startGuestJob(t *testing.T, dest string, argv ...string) (*exec.Cmd, int) {
	t.Helper()
	cmd := exec.Command("/bin/bash", append([]string{"-ec", runScript, "run", dest}, argv...)...)
	cmd.Stderr = &bytes.Buffer{}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if _, err := os.Stat(filepath.Join(dest, "work", "ready")); err != nil {
			continue // the job has not set itself up yet
		}
		b, err := os.ReadFile(filepath.Join(dest, "job.pgid"))
		if err != nil {
			continue
		}
		pgid, err := strconv.Atoi(string(b))
		if err != nil || pgid <= 1 {
			t.Fatalf("job.pgid %q: %v", b, err)
		}
		// Runs before the run script's cleanup: the job's children hold
		// its stderr open.
		t.Cleanup(func() { _ = syscall.Kill(-pgid, syscall.SIGKILL) })
		return cmd, pgid
	}
	t.Fatal("the run script never recorded the job's group")
	return nil, 0
}

// groupAlive reports whether any process is left in the group.
func groupAlive(pgid int) bool { return syscall.Kill(-pgid, 0) == nil }

// TestGuestJobRunsInItsOwnGroup: the run script starts the job in a
// process group of its own, children included, and records its id.
func TestGuestJobRunsInItsOwnGroup(t *testing.T) {
	t.Parallel()
	dest := unpackEmpty(t)
	_, pgid := startGuestJob(t, dest, "sh", "-c", "sleep 30 & touch ready; sleep 30")
	if pgid <= 1 || pgid == syscall.Getpgrp() {
		t.Fatalf("job group %d, want one of its own", pgid)
	}
	if got, err := syscall.Getpgid(pgid); err != nil || got != pgid {
		t.Fatalf("the job's leader is in group %d (%v), want %d", got, err, pgid)
	}
}

// TestGuestStopJob: stopping the job ends its whole group, the run script
// records it ended by a signal, and the job's log gets no notice from bash.
func TestGuestStopJob(t *testing.T) {
	t.Parallel()
	dest := unpackEmpty(t)
	run, pgid := startGuestJob(t, dest, "sh", "-c", "sleep 30 & touch ready; sleep 30")
	stop := exec.CommandContext(t.Context(), "/bin/bash", "-ec", stopJobScript, "stopjob", dest, "50")
	if out, err := stop.CombinedOutput(); err != nil {
		t.Fatalf("stop the job: %v: %s", err, out)
	}
	if groupAlive(pgid) {
		t.Fatal("the job's group is still running")
	}
	if err := run.Wait(); err != nil {
		t.Fatalf("run script: %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(dest, "status")); err != nil || string(b) != "143" {
		t.Errorf("status %q %v, want 143", b, err)
	}
	if said := run.Stderr.(*bytes.Buffer).String(); said != "" {
		t.Errorf("the run script wrote to the job's log: %q", said)
	}
}

// TestGuestStopJobKillsOneIgnoringTerm: a job that ignores TERM is killed
// once the grace runs out.
func TestGuestStopJobKillsOneIgnoringTerm(t *testing.T) {
	t.Parallel()
	dest := unpackEmpty(t)
	_, pgid := startGuestJob(t, dest, "sh", "-c", `trap "" TERM; touch ready; while :; do sleep 0.05; done`)
	stop := exec.CommandContext(t.Context(), "/bin/bash", "-ec", stopJobScript, "stopjob", dest, "3")
	if out, err := stop.CombinedOutput(); err != nil {
		t.Fatalf("stop the job: %v: %s", err, out)
	}
	if groupAlive(pgid) {
		t.Fatal("the job's group is still running")
	}
}

func stopGuestJob(t *testing.T, dest string) error {
	return exec.CommandContext(t.Context(), "/bin/bash", "-ec", stopJobScript, "stopjob", dest, "3", "3").Run()
}

// TestStopJobScriptDefaultsWaitCountWithTwoArgs verifies that production's
// 2-argument invocation of stopJobScript evaluates ${3:-50} cleanly under
// bash -eu without an unbound-variable error.
func TestStopJobScriptDefaultsWaitCountWithTwoArgs(t *testing.T) {
	t.Parallel()
	dest := unpackEmpty(t)
	run, pgid := startGuestJob(t, dest, "sh", "-c", "touch ready; sleep 30")
	stop := exec.CommandContext(t.Context(), "/bin/bash", "-euc", stopJobScript, "stopjob", dest, "3")
	if out, err := stop.CombinedOutput(); err != nil {
		t.Fatalf("2-arg stopJobScript under bash -eu: %v: %s", err, out)
	}
	if groupAlive(pgid) {
		t.Fatal("the job's group is still running")
	}
	if err := run.Wait(); err != nil {
		t.Fatalf("run script: %v", err)
	}
}

// TestGuestStopJobBeforeItStarts: a stop that comes before the job starts
// keeps it from starting, and it ends as one stopped by TERM would.
func TestGuestStopJobBeforeItStarts(t *testing.T) {
	t.Parallel()
	dest := unpackEmpty(t)
	if err := stopGuestJob(t, dest); err != nil {
		t.Fatalf("stop before the start: %v", err)
	}
	run := exec.CommandContext(t.Context(), "/bin/bash", "-ec", runScript, "run", dest, "touch", "ran")
	if err := run.Run(); err != nil {
		t.Fatal(err)
	}
	assertNoFile(t, filepath.Join(dest, "work", "ran"))
	if b, err := os.ReadFile(filepath.Join(dest, "status")); err != nil || string(b) != "143" {
		t.Errorf("status %q %v, want 143", b, err)
	}
}

// TestGuestStopJobBeforeTheWorkspace: a stop that comes before even the
// workspace keeps it from being unpacked, so no job runs, and leaves an
// empty artifacts directory for the archive.
func TestGuestStopJobBeforeTheWorkspace(t *testing.T) {
	t.Parallel()
	dest := filepath.Join(t.TempDir(), "guest")
	if err := stopGuestJob(t, dest); err != nil {
		t.Fatalf("stop before the workspace: %v", err)
	}
	unpack := exec.CommandContext(t.Context(), "/bin/bash", "-ec", unpackScript, "unpack", dest)
	if err := transfer(unpack, t.TempDir()); err == nil {
		t.Error("the workspace was unpacked after the job was stopped")
	}
	if entries, err := os.ReadDir(filepath.Join(dest, "artifacts")); err != nil || len(entries) != 0 {
		t.Errorf("artifacts directory %v, %v; want it empty", entries, err)
	}
}

// TestGuestStopJobWithNoGroup: a job whose group is gone needs no
// stopping. A started job whose group was not recorded, or whose record is
// not a group id, can't be stopped.
func TestGuestStopJobWithNoGroup(t *testing.T) {
	t.Parallel()
	dest := unpackEmpty(t)
	stop := func() error { return stopGuestJob(t, dest) }
	run, _ := startGuestJob(t, dest, "touch", "ready")
	if err := run.Wait(); err != nil {
		t.Fatal(err)
	}
	if err := stop(); err != nil {
		t.Fatalf("job already ended: %v", err)
	}
	if err := os.Remove(filepath.Join(dest, "job.pgid")); err != nil {
		t.Fatal(err)
	}
	if err := stop(); err == nil {
		t.Error("a started job with no recorded group counted as stopped")
	}
	for _, bad := range []string{"1", "0", "-1", "x", ""} {
		if err := os.WriteFile(filepath.Join(dest, "job.pgid"), []byte(bad), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := stop(); err == nil {
			t.Errorf("group %q accepted", bad)
		}
	}
}

// fakeTart stands in for tart: it lists no guests, records each guest
// command's name and runs it on this host, failing the one named in
// FAKE_TART_FAIL, hanging in the one in FAKE_TART_HANG (noted in the log
// file's name with .hung added), and answering the
// one in FAKE_TART_STUB with the contents of the file FAKE_TART_STUB_OUT.
// The one in FAKE_TART_HANG_HELD hangs too, with a child of its own that
// keeps its stdout open after it is killed, as a child of tart's could.
func fakeTart(t *testing.T, fail string) (tart, log string) {
	t.Helper()
	dir := t.TempDir()
	tart, log = filepath.Join(dir, "tart"), filepath.Join(dir, "calls")
	script := `#!/bin/bash
[ "$1" = list ] && { echo '[]'; exit 0; }
[ "$1" = exec ] || exit 64
echo "$6" >> "$FAKE_TART_LOG"
[ "$6" = "$FAKE_TART_FAIL" ] && exit 1
[ "$6" = "$FAKE_TART_HANG" ] && { echo "$6" >> "$FAKE_TART_LOG.hung"; exec /bin/sleep 30; }
[ "$6" = "$FAKE_TART_HANG_HELD" ] && { /bin/sleep 5 & wait; exit 1; }
[ "$6" = "$FAKE_TART_STUB" ] && exec /bin/cat "$FAKE_TART_STUB_OUT"
shift 2
exec "$@"
`
	if err := os.WriteFile(tart, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_TART_LOG", log)
	t.Setenv("FAKE_TART_FAIL", fail)
	t.Setenv("FAKE_TART_HANG", "")
	t.Setenv("FAKE_TART_HANG_HELD", "")
	t.Setenv("FAKE_TART_STUB", "")
	return tart, log
}

// nativeBackend is a Backend whose current run's guest directory is dest.
func nativeBackend(t *testing.T, tart, dest string) *Backend {
	t.Helper()
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "macos-staging"), 0o700); err != nil {
		t.Fatal(err)
	}
	return &Backend{tart: tart, root: root, current: &run{id: "r-0123456789abcdef", guestDir: dest}}
}

// TestArtifactsStopsTheJobFirst: a native archive first stops the job's
// processes, so nothing writes while it is read; Stop deletes the guest
// after.
func TestArtifactsStopsTheJobFirst(t *testing.T) {
	tart, calls := fakeTart(t, "")
	dest := unpackEmpty(t)
	_, pgid := startGuestJob(t, dest, "sh", "-c", `echo kept > "$ALLMYRAM_ARTIFACTS/out"; touch ready; sleep 30`)
	b := nativeBackend(t, tart, dest)
	key := newLaptopKey(t)
	resp, err := b.Artifacts(t.Context(), warden.ArtifactsRequest{RunID: "r-0123456789abcdef", Recipient: key.recipient})
	if err != nil || resp.Files != 1 {
		t.Fatalf("Artifacts = %+v, %v", resp, err)
	}
	if groupAlive(pgid) {
		t.Error("the job was still running after its archive")
	}
	if got, err := os.ReadFile(calls); err != nil || string(got) != "stopjob\narchive\n" {
		t.Errorf("guest commands %q (%v), want the job stopped, then the archive", got, err)
	}
}

// TestArtifactsJobNotStopped: when the job can't be stopped, nothing is
// archived, and the run records why in words of its own.
func TestArtifactsJobNotStopped(t *testing.T) {
	tart, calls := fakeTart(t, "stopjob")
	dest := unpackEmpty(t)
	if err := os.WriteFile(filepath.Join(dest, "artifacts", "out"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	b := nativeBackend(t, tart, dest)
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	resp, err := b.Artifacts(t.Context(), warden.ArtifactsRequest{RunID: "r-0123456789abcdef", Recipient: newLaptopKey(t).recipient})
	if err != nil || resp != (warden.ArtifactsResponse{NotKept: artifacts.NotKeptJobNotStopped}) {
		t.Fatalf("Artifacts = %+v, %v", resp, err)
	}
	if got := logs.String(); strings.Count(got, "could not stop the native job") != 1 || !strings.Contains(got, "r-0123456789abcdef") {
		t.Errorf("log:\n%s", got)
	}
	if got, _ := os.ReadFile(calls); string(got) != "stopjob\n" {
		t.Errorf("guest commands %q, want no archive", got)
	}
	assertNoFile(t, filepath.Join(b.root, "macos-staging", "r-0123456789abcdef"+job.ArtifactsArchiveSuffix))
}

// TestArtifactsStopOutlivesItsDeadline: a job stop that runs out the
// call's deadline is a job not stopped; one cut short by the runner
// shutting down is an interrupted call, which the runner settles itself.
func TestArtifactsStopOutlivesItsDeadline(t *testing.T) {
	tart, _ := fakeTart(t, "")
	t.Setenv("FAKE_TART_HANG", "stopjob")
	b := nativeBackend(t, tart, unpackEmpty(t))
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	req := warden.ArtifactsRequest{RunID: "r-0123456789abcdef", Recipient: newLaptopKey(t).recipient}

	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	resp, err := b.Artifacts(ctx, req)
	if err != nil || resp.NotKept != artifacts.NotKeptJobNotStopped {
		t.Errorf("past the deadline: %+v, %v; want the job not stopped", resp, err)
	}
	if strings.Count(logs.String(), "could not stop the native job") != 1 {
		t.Errorf("log:\n%s", &logs)
	}

	ctx, cancel = context.WithCancel(t.Context())
	time.AfterFunc(200*time.Millisecond, cancel)
	if _, err := b.Artifacts(ctx, req); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled: %v, want the call interrupted", err)
	}
}

// TestGuestStopJobThatRemovedItsClaim: a job that removed the started
// directory is still stopped by its recorded group.
func TestGuestStopJobThatRemovedItsClaim(t *testing.T) {
	t.Parallel()
	dest := unpackEmpty(t)
	_, pgid := startGuestJob(t, dest, "sh", "-c", `rmdir ../started; touch ready; sleep 30`)
	if err := stopGuestJob(t, dest); err != nil {
		t.Fatalf("stop: %v", err)
	}
	if groupAlive(pgid) {
		t.Fatal("the job's group is still running")
	}
}

// TestGuestStopJobMidUnpack: a stop that comes after the run's directory
// is made, but before its artifacts directory, leaves one for the archive.
func TestGuestStopJobMidUnpack(t *testing.T) {
	t.Parallel()
	dest := filepath.Join(t.TempDir(), "guest")
	if err := os.Mkdir(dest, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := stopGuestJob(t, dest); err != nil {
		t.Fatalf("stop: %v", err)
	}
	if info, err := os.Stat(filepath.Join(dest, "artifacts")); err != nil || !info.IsDir() {
		t.Errorf("no artifacts directory for the archive: %v", err)
	}
}

// TestGuestListsProcessesBeforeTheJob: the run script lists the guest's
// processes before it starts the job: the list holds processes already
// running and not the job.
func TestGuestListsProcessesBeforeTheJob(t *testing.T) {
	t.Parallel()
	dest := unpackEmpty(t)
	cmd := exec.CommandContext(t.Context(), "/bin/bash", "-ec", runScript, "run", dest, "sh", "-c", `printf %s $$ > jobpid; sleep 0.5`)
	if err := runLogged(cmd, filepath.Join(t.TempDir(), "run.log")); err != nil {
		t.Fatal(err)
	}
	jobPID, err := os.ReadFile(filepath.Join(dest, "work", "jobpid"))
	if err != nil {
		t.Fatal(err)
	}
	listed := listedPIDs(t, filepath.Join(dest, "before.pids"))
	if !listed[strconv.Itoa(os.Getpid())] {
		t.Errorf("before.pids leaves out the test's own process %d", os.Getpid())
	}
	if listed[string(jobPID)] {
		t.Errorf("before.pids holds the job's process %s", jobPID)
	}
}

// TestGuestRunsTheJobWithoutAList: a list that can't be written (here a
// directory stands where it goes) leaves no list, still runs the job, and
// puts nothing in the job's log.
func TestGuestRunsTheJobWithoutAList(t *testing.T) {
	t.Parallel()
	dest := unpackEmpty(t)
	if err := os.Mkdir(filepath.Join(dest, "before.pids.new"), 0o700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), "/bin/bash", "-ec", runScript, "run", dest, "touch", "ran")
	logPath := filepath.Join(t.TempDir(), "run.log")
	if err := runLogged(cmd, logPath); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dest, "work", "ran")); err != nil {
		t.Errorf("the job did not run: %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(dest, "status")); err != nil || string(b) != "0" {
		t.Errorf("status %q %v, want 0", b, err)
	}
	assertNoFile(t, filepath.Join(dest, "before.pids"))
	assertLog(t, logPath, "", "")
}

func listedPIDs(t *testing.T, path string) map[string]bool {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	pids := map[string]bool{}
	for _, f := range strings.Fields(string(data)) {
		pids[f] = true
	}
	return pids
}

// listEveryPIDBut writes a before.pids that holds every process ID macOS
// can give (it never gives one above 99999) except those in unlisted, so
// that only those count as new: a test measures only what it started,
// whatever else this machine starts meanwhile.
func listEveryPIDBut(t *testing.T, dest string, unlisted ...int) {
	t.Helper()
	var list bytes.Buffer
	for pid := range 100000 {
		if !slices.Contains(unlisted, pid) {
			fmt.Fprintf(&list, "%5d\n", pid)
		}
	}
	if err := os.WriteFile(filepath.Join(dest, "before.pids"), list.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
}

// guestMemorySum runs memoryScript on this host as the guest would and
// returns what it printed.
func guestMemorySum(t *testing.T, dest string) string {
	t.Helper()
	out, err := exec.CommandContext(t.Context(), "/bin/bash", "-ec", memoryScript, "memory", dest).Output()
	if err != nil {
		t.Fatalf("memory script: %v", err)
	}
	return string(out)
}

func guestMemoryBytes(t *testing.T, dest string) int64 {
	t.Helper()
	said := guestMemorySum(t, dest)
	n, err := strconv.ParseInt(strings.TrimSpace(said), 10, 64)
	if err != nil {
		t.Fatalf("memory script printed %q: %v", said, err)
	}
	return n
}

// residentBytes is the summed resident memory ps reports for the
// processes which picks out: "-A" for every one, "-p", ID for one.
func residentBytes(t *testing.T, which ...string) int64 {
	t.Helper()
	out, err := exec.CommandContext(t.Context(), "/bin/ps", append([]string{"-o", "rss="}, which...)...).Output()
	if err != nil {
		t.Fatal(err)
	}
	var sum int64
	for _, f := range strings.Fields(string(out)) {
		kib, err := strconv.ParseInt(f, 10, 64)
		if err != nil {
			t.Fatalf("ps rss %q: %v", f, err)
		}
		sum += kib << 10
	}
	return sum
}

// TestGuestMemoryCountsOnlyNewProcesses: the sum covers a process that is
// not on the list, at the resident size ps gives it, and none of those on
// it.
func TestGuestMemoryCountsOnlyNewProcesses(t *testing.T) {
	t.Parallel()
	dest := t.TempDir()
	ready := filepath.Join(dest, "ready")
	child := exec.Command("/usr/bin/perl", "-e", `$x = "a" x (64 << 20); open(F, ">", $ARGV[0]) or die; close F; sleep 30`, ready)
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = child.Process.Kill()
		_ = child.Wait()
	})
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the child never set up its memory")
		}
	}
	held := residentBytes(t, "-p", strconv.Itoa(child.Process.Pid))
	if held < 64<<20 {
		t.Fatalf("the child holds %d bytes, want at least 64 MiB", held)
	}
	listEveryPIDBut(t, dest, child.Process.Pid)
	sum := guestMemoryBytes(t, dest)
	if sum < held*9/10 || sum > held*11/10 {
		t.Fatalf("sum %d, want about the child's %d", sum, held)
	}
	if all := residentBytes(t, "-A"); sum >= all {
		t.Fatalf("sum %d, want less than every process's %d", sum, all)
	}
	listEveryPIDBut(t, dest)
	if sum := guestMemoryBytes(t, dest); sum != 0 {
		t.Fatalf("with the child listed the sum is %d, want 0", sum)
	}
}

// TestGuestMemoryLeavesOutItself: the measuring call's own bash, the ps
// and awk it starts, and the processes that started that bash, which may
// all have begun after the list, count for nothing; a new process that is
// none of those counts. The program is fed a process table, since a real
// one measured on this machine would count whatever else it starts.
func TestGuestMemoryLeavesOutItself(t *testing.T) {
	t.Parallel()
	list := filepath.Join(t.TempDir(), "before.pids")
	if err := os.WriteFile(list, []byte("    0\n    1\n  100\n  200\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// pid ppid rss, in KiB: 0, 1, 100 and 200 are on the list; 150 started
	// the measuring bash 160, which started ps 170 and awk 171; the job 300
	// and its child 301 are new.
	table := `    0     0     1
    1     0  1000
  100     1  2000
  150   100     4
  160   150     8
  170   160    16
  171   160    32
  200     1   256
  300     1    64
  301   300   128
`
	cmd := exec.CommandContext(t.Context(), "/usr/bin/awk", "-v", "self=160", "-v", "list="+list, memorySum)
	cmd.Stdin = strings.NewReader(table)
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(out), fmt.Sprintf("%d\n", (64+128)<<10); got != want {
		t.Fatalf("sum %q, want %q: only the job and its child", got, want)
	}
}

// TestGuestMemoryWithoutTheList: before the job starts there is no list,
// and the script says nothing; nor does it for a list the job emptied or
// wrote something other than process IDs into.
func TestGuestMemoryWithoutTheList(t *testing.T) {
	t.Parallel()
	dest := t.TempDir()
	if said := guestMemorySum(t, dest); said != "" {
		t.Errorf("with no list the script printed %q, want nothing", said)
	}
	for _, list := range []string{"", "invalid\n", "    1\n  100\nx\n", "1 2\n"} {
		if err := os.WriteFile(filepath.Join(dest, "before.pids"), []byte(list), 0o600); err != nil {
			t.Fatal(err)
		}
		if said := guestMemorySum(t, dest); said != "" {
			t.Errorf("with the list %q the script printed %q, want nothing", list, said)
		}
	}
}
