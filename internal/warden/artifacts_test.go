// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

//go:build linux

package warden

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"io/fs"
	"maps"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"filippo.io/age"
	"golang.org/x/crypto/ssh"
	"golang.org/x/sys/unix"

	"allmyram.org/internal/artifacts"
	"allmyram.org/job"
)

// laptopKey is a submitting laptop's client key: the recipient the warden
// encrypts to and the identity that opens the archive.
type laptopKey struct {
	recipient string // authorized_keys line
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

// newArtifactsDir makes run's artifacts directory where the Artifacts
// operation finds it after Stop: back in staging on a Linux host, in the
// workspace root in the runner's VM.
func newArtifactsDir(t *testing.T, cfg ServerConfig, run string) string {
	t.Helper()
	root := cfg.StagingRoot
	if cfg.InRunnerVM {
		root = cfg.WorkspaceRoot
	}
	dir := filepath.Join(root, run+job.ArtifactsStagingSuffix)
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func writeTestFile(t *testing.T, path, content string, mode fs.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

func archivePath(cfg ServerConfig, run string) string {
	return filepath.Join(cfg.StagingRoot, run+job.ArtifactsArchiveSuffix)
}

func assertNoArchive(t *testing.T, cfg ServerConfig, run string) {
	t.Helper()
	if _, err := os.Lstat(archivePath(cfg, run)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("an archive was left in staging (lstat err %v)", err)
	}
}

// unpackArchive opens run's archive with k and returns the tree it holds.
func unpackArchive(t *testing.T, cfg ServerConfig, run string, k laptopKey) map[string]string {
	t.Helper()
	f, err := os.Open(archivePath(cfg, run))
	if err != nil {
		t.Fatalf("no archive: %v", err)
	}
	defer f.Close()
	dst := filepath.Join(t.TempDir(), "out")
	if _, err := artifacts.Unpack(f, k.identity, dst); err != nil {
		t.Fatalf("Unpack: %v", err)
	}
	return treeOf(t, dst)
}

// treeOf maps each entry under dir to its content; a directory's name ends
// in "/" and maps to "".
func treeOf(t *testing.T, dir string) map[string]string {
	t.Helper()
	tree := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || path == dir {
			return err
		}
		rel, _ := filepath.Rel(dir, path)
		if d.IsDir() {
			tree[rel+"/"] = ""
			return nil
		}
		b, err := os.ReadFile(path)
		tree[rel] = string(b)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return tree
}

func requestArtifacts(t *testing.T, client Client, r ArtifactsRequest) (ArtifactsResponse, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return client.Artifacts(ctx, r)
}

// fillOverLimit puts more than artifacts.MaxPlaintextBytes of regular-file
// content in dir without using the disk: a byte, then a sparse file the
// size of the whole limit, which the writer refuses before reading it.
func fillOverLimit(t *testing.T, dir string) {
	t.Helper()
	writeTestFile(t, filepath.Join(dir, "a.txt"), "x", 0o644)
	big := filepath.Join(dir, "b.bin")
	writeTestFile(t, big, "", 0o644)
	if err := os.Truncate(big, artifacts.MaxPlaintextBytes); err != nil {
		t.Fatal(err)
	}
}

// Directories and regular files are archived, encrypted to the client key,
// and come back as they were.
func TestArchiveKeepsFilesAndDirs(t *testing.T) {
	cfg, _ := testConfig(t)
	client := startFakeServer(t, cfg, newFakeCRI(false), nil)
	k := newLaptopKey(t)
	run := job.NewRunID()
	dir := newArtifactsDir(t, cfg, run)
	writeTestFile(t, filepath.Join(dir, "a", "b.txt"), "hello\n", 0o644)
	if err := os.Mkdir(filepath.Join(dir, "c"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(dir, "run.sh"), "#!/bin/sh\necho hi\n", 0o755)

	resp, err := requestArtifacts(t, client, ArtifactsRequest{RunID: run, Recipient: k.recipient})
	if err != nil {
		t.Fatalf("Artifacts: %v (%+v)", err, resp)
	}
	want := ArtifactsResponse{Files: 2, PlaintextBytes: int64(len("hello\n") + len("#!/bin/sh\necho hi\n"))}
	if resp != want {
		t.Errorf("response = %+v, want %+v", resp, want)
	}
	fi, err := os.Lstat(archivePath(cfg, run))
	if err != nil {
		t.Fatal(err)
	}
	if !fi.Mode().IsRegular() || fi.Mode().Perm() != 0o640 {
		t.Errorf("archive is %v, want a 0640 regular file", fi.Mode())
	}
	got := unpackArchive(t, cfg, run, k)
	wantTree := map[string]string{"a/": "", "a/b.txt": "hello\n", "c/": "", "run.sh": "#!/bin/sh\necho hi\n"}
	if !maps.Equal(got, wantTree) {
		t.Errorf("unpacked %v, want %v", got, wantTree)
	}
}

// Links and special files are left out and counted, and a FIFO does not
// hold the archive up.
func TestArchiveLeavesOutLinksAndSpecials(t *testing.T) {
	cfg, _ := testConfig(t)
	client := startFakeServer(t, cfg, newFakeCRI(false), nil)
	k := newLaptopKey(t)
	run := job.NewRunID()
	dir := newArtifactsDir(t, cfg, run)
	writeTestFile(t, filepath.Join(dir, "keep.txt"), "kept", 0o644)
	if err := os.Symlink("/etc/passwd", filepath.Join(dir, "passwd")); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	writeTestFile(t, filepath.Join(outside, "secret"), "outside", 0o644)
	if err := os.Symlink(outside, filepath.Join(dir, "outside")); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mkfifo(filepath.Join(dir, "fifo"), 0o644); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", filepath.Join(dir, "sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	resp, err := requestArtifacts(t, client, ArtifactsRequest{RunID: run, Recipient: k.recipient})
	if err != nil {
		t.Fatalf("Artifacts: %v (%+v)", err, resp)
	}
	if want := (ArtifactsResponse{Files: 1, PlaintextBytes: 4, Skipped: 4}); resp != want {
		t.Errorf("response = %+v, want %+v", resp, want)
	}
	if got, want := unpackArchive(t, cfg, run, k), map[string]string{"keep.txt": "kept"}; !maps.Equal(got, want) {
		t.Errorf("unpacked %v, want %v", got, want)
	}
}

// What the warden cannot read (the job's 0600 files and 0700 directories,
// on a Linux host) is left out and counted; the rest is kept.
func TestArchiveCountsUnreadable(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads every file, so nothing here is unreadable")
	}
	cfg, _ := testConfig(t)
	client := startFakeServer(t, cfg, newFakeCRI(false), nil)
	k := newLaptopKey(t)
	run := job.NewRunID()
	dir := newArtifactsDir(t, cfg, run)
	writeTestFile(t, filepath.Join(dir, "keep.txt"), "kept", 0o644)
	writeTestFile(t, filepath.Join(dir, "secret"), "hidden", 0o644)
	writeTestFile(t, filepath.Join(dir, "closed", "inner.txt"), "hidden", 0o644)
	// Listable, but its entries cannot be looked up.
	writeTestFile(t, filepath.Join(dir, "unsearchable", "inner.txt"), "hidden", 0o644)
	for name, mode := range map[string]fs.FileMode{"secret": 0, "closed": 0, "unsearchable": 0o600} {
		path := filepath.Join(dir, name)
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
		// Opened again so the temp dir can be removed.
		t.Cleanup(func() { _ = os.Chmod(path, 0o700) })
	}

	resp, err := requestArtifacts(t, client, ArtifactsRequest{RunID: run, Recipient: k.recipient})
	if err != nil {
		t.Fatalf("Artifacts: %v (%+v)", err, resp)
	}
	if want := (ArtifactsResponse{Files: 1, PlaintextBytes: 4, Skipped: 3}); resp != want {
		t.Errorf("response = %+v, want %+v", resp, want)
	}
	if got, want := unpackArchive(t, cfg, run, k), map[string]string{"keep.txt": "kept", "unsearchable/": ""}; !maps.Equal(got, want) {
		t.Errorf("unpacked %v, want %v", got, want)
	}
}

// Over the limit nothing is kept, and the run is told why in the words it
// records.
func TestArchiveOverLimit(t *testing.T) {
	cfg, _ := testConfig(t)
	client := startFakeServer(t, cfg, newFakeCRI(false), nil)
	run := job.NewRunID()
	fillOverLimit(t, newArtifactsDir(t, cfg, run))

	resp, err := requestArtifacts(t, client, ArtifactsRequest{RunID: run, Recipient: newLaptopKey(t).recipient})
	if err != nil {
		t.Fatalf("Artifacts: %v (%+v)", err, resp)
	}
	if resp.NotKept != "artifacts over 1 GiB, not kept" || resp.Files != 0 {
		t.Errorf("response = %+v, want nothing kept for being over 1 GiB", resp)
	}
	assertNoArchive(t, cfg, run)
}

// A run with no files, or no artifacts directory, gets no archive.
func TestArchiveNothingWritesNothing(t *testing.T) {
	for _, c := range []struct {
		name string
		fill func(t *testing.T, cfg ServerConfig, run string)
		want ArtifactsResponse
	}{
		{"empty directory", func(t *testing.T, cfg ServerConfig, run string) { newArtifactsDir(t, cfg, run) }, ArtifactsResponse{}},
		{"no directory", func(*testing.T, ServerConfig, string) {}, ArtifactsResponse{}},
		{"only a link", func(t *testing.T, cfg ServerConfig, run string) {
			if err := os.Symlink("/etc/passwd", filepath.Join(newArtifactsDir(t, cfg, run), "l")); err != nil {
				t.Fatal(err)
			}
		}, ArtifactsResponse{Skipped: 1}},
	} {
		t.Run(c.name, func(t *testing.T) {
			cfg, _ := testConfig(t)
			client := startFakeServer(t, cfg, newFakeCRI(false), nil)
			run := job.NewRunID()
			c.fill(t, cfg, run)
			resp, err := requestArtifacts(t, client, ArtifactsRequest{RunID: run, Recipient: newLaptopKey(t).recipient})
			if err != nil || resp != c.want {
				t.Errorf("Artifacts = %+v, %v; want %+v", resp, err, c.want)
			}
			assertNoArchive(t, cfg, run)
		})
	}
}

// A run whose pod is still there may still be writing: it must be stopped
// first, and its directory is left alone.
func TestArchiveRefusesWhilePodExists(t *testing.T) {
	for _, inVM := range []bool{false, true} {
		cfg, _ := testConfig(t)
		cfg.InRunnerVM = inVM
		fake := newFakeCRI(false)
		fake.pods = []string{"pod-1"}
		client := startFakeServer(t, cfg, fake, nil)
		run := job.NewRunID()
		dir := newArtifactsDir(t, cfg, run)
		writeTestFile(t, filepath.Join(dir, "out.txt"), "x", 0o644)
		for _, r := range []ArtifactsRequest{{RunID: run, Recipient: newLaptopKey(t).recipient}, {RunID: run, Discard: true}} {
			resp, err := requestArtifacts(t, client, r)
			var werr *Error
			if !errors.As(err, &werr) || werr.Detail != "the run's sandbox is still there; stop it first" {
				t.Errorf("in VM %v, discard %v: Artifacts = %+v, %v; want a refusal to stop first", inVM, r.Discard, resp, err)
			}
		}
		if _, err := os.Stat(filepath.Join(dir, "out.txt")); err != nil {
			t.Errorf("in VM %v: the refusal touched the artifacts directory: %v", inVM, err)
		}
		assertNoArchive(t, cfg, run)
	}
}

// Only an ssh-ed25519 client key is a recipient.
func TestArchiveRefusesBadRecipient(t *testing.T) {
	cfg, _ := testConfig(t)
	client := startFakeServer(t, cfg, newFakeCRI(false), nil)
	run := job.NewRunID()
	writeTestFile(t, filepath.Join(newArtifactsDir(t, cfg, run), "out.txt"), "x", 0o644)
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pub, err := ssh.NewPublicKey(&priv.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	for _, recipient := range []string{string(ssh.MarshalAuthorizedKey(pub)), "", "not a key"} {
		resp, err := requestArtifacts(t, client, ArtifactsRequest{RunID: run, Recipient: recipient})
		var werr *Error
		if !errors.As(err, &werr) || werr.Detail != "the client key is not ssh-ed25519" {
			t.Errorf("recipient %q: Artifacts = %+v, %v; want a refusal naming the key type", recipient, resp, err)
		}
	}
	assertNoArchive(t, cfg, run)
}

func TestArtifactsRefusesBadRunID(t *testing.T) {
	cfg, logs := testConfig(t)
	client := startFakeServer(t, cfg, newFakeCRI(false), nil)
	for _, r := range []ArtifactsRequest{{RunID: "../r-0123456789abcdef", Recipient: newLaptopKey(t).recipient}, {RunID: "r-XYZ", Discard: true}} {
		if _, err := requestArtifacts(t, client, r); err == nil || !strings.Contains(err.Error(), "not of the form") {
			t.Errorf("run id %q: err = %v, want a refusal", r.RunID, err)
		}
	}
	if n := strings.Count(logs.String(), "artifacts failed"); n != 2 {
		t.Errorf("%d 'artifacts failed' log lines, want 2:\n%s", n, logs)
	}
}

// In the runner's VM the operation removes the run's artifacts directory
// however it ends, as nothing else would before the warden next starts.
func TestVMArchiveRemovesDir(t *testing.T) {
	k := newLaptopKey(t)
	for _, c := range []struct {
		name      string
		fill      func(t *testing.T, dir string)
		recipient string
		check     func(t *testing.T, cfg ServerConfig, run string, resp ArtifactsResponse, err error)
	}{
		{"archived", func(t *testing.T, dir string) { writeTestFile(t, filepath.Join(dir, "out.txt"), "hi\n", 0o644) }, k.recipient,
			func(t *testing.T, cfg ServerConfig, run string, resp ArtifactsResponse, err error) {
				if err != nil || resp.Files != 1 {
					t.Errorf("Artifacts = %+v, %v; want one file", resp, err)
				}
				if got, want := unpackArchive(t, cfg, run, k), map[string]string{"out.txt": "hi\n"}; !maps.Equal(got, want) {
					t.Errorf("unpacked %v, want %v", got, want)
				}
			}},
		{"over the limit", fillOverLimit, k.recipient,
			func(t *testing.T, cfg ServerConfig, run string, resp ArtifactsResponse, err error) {
				if err != nil || resp.NotKept != artifacts.NotKeptTooLarge {
					t.Errorf("Artifacts = %+v, %v; want nothing kept", resp, err)
				}
				assertNoArchive(t, cfg, run)
			}},
		{"bad recipient", func(t *testing.T, dir string) { writeTestFile(t, filepath.Join(dir, "out.txt"), "hi\n", 0o644) }, "not a key",
			func(t *testing.T, cfg ServerConfig, run string, resp ArtifactsResponse, err error) {
				if err == nil {
					t.Errorf("Artifacts = %+v; want a refusal", resp)
				}
				assertNoArchive(t, cfg, run)
			}},
	} {
		t.Run(c.name, func(t *testing.T) {
			cfg, _ := vmConfig(t)
			client := startFakeServer(t, cfg, newFakeCRI(false), nil)
			run := job.NewRunID()
			dir := newArtifactsDir(t, cfg, run)
			c.fill(t, dir)
			resp, err := requestArtifacts(t, client, ArtifactsRequest{RunID: run, Recipient: c.recipient})
			c.check(t, cfg, run, resp, err)
			if _, err := os.Lstat(dir); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("artifacts directory left in the VM (lstat err %v)", err)
			}
		})
	}
}

// In the runner's VM, Discard removes the directory without archiving it.
func TestVMDiscard(t *testing.T) {
	cfg, _ := vmConfig(t)
	client := startFakeServer(t, cfg, newFakeCRI(false), nil)
	run := job.NewRunID()
	dir := newArtifactsDir(t, cfg, run)
	writeTestFile(t, filepath.Join(dir, "sub", "out.txt"), "x", 0o644)
	resp, err := requestArtifacts(t, client, ArtifactsRequest{RunID: run, Discard: true})
	if err != nil || resp != (ArtifactsResponse{}) {
		t.Errorf("Discard = %+v, %v; want an empty response", resp, err)
	}
	if _, err := os.Lstat(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("artifacts directory left in the VM (lstat err %v)", err)
	}
	assertNoArchive(t, cfg, run)
}

// On a Linux host, Discard leaves the staged directory to the runner, which
// owns it.
func TestDiscardLeavesStagedDir(t *testing.T) {
	cfg, _ := testConfig(t)
	client := startFakeServer(t, cfg, newFakeCRI(false), nil)
	run := job.NewRunID()
	dir := newArtifactsDir(t, cfg, run)
	writeTestFile(t, filepath.Join(dir, "out.txt"), "x", 0o644)
	if resp, err := requestArtifacts(t, client, ArtifactsRequest{RunID: run, Discard: true}); err != nil || resp != (ArtifactsResponse{}) {
		t.Errorf("Discard = %+v, %v; want an empty response", resp, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "out.txt")); err != nil {
		t.Errorf("Discard touched the staged directory: %v", err)
	}
	assertNoArchive(t, cfg, run)
}

// An archive left by an attempt that was cut off is replaced, or removed
// when there is nothing to archive, so a half archive is never served.
func TestArchiveReplacesStaleOutput(t *testing.T) {
	cfg, _ := testConfig(t)
	client := startFakeServer(t, cfg, newFakeCRI(false), nil)
	k := newLaptopKey(t)

	run := job.NewRunID()
	writeTestFile(t, filepath.Join(newArtifactsDir(t, cfg, run), "out.txt"), "fresh", 0o644)
	writeTestFile(t, archivePath(cfg, run), "half an archive", 0o640)
	if resp, err := requestArtifacts(t, client, ArtifactsRequest{RunID: run, Recipient: k.recipient}); err != nil || resp.Files != 1 {
		t.Fatalf("Artifacts = %+v, %v; want one file", resp, err)
	}
	if got, want := unpackArchive(t, cfg, run, k), map[string]string{"out.txt": "fresh"}; !maps.Equal(got, want) {
		t.Errorf("unpacked %v, want %v", got, want)
	}

	for _, r := range []ArtifactsRequest{{Recipient: k.recipient}, {Discard: true}} {
		r.RunID = job.NewRunID() // no artifacts directory
		writeTestFile(t, archivePath(cfg, r.RunID), "half an archive", 0o640)
		if resp, err := requestArtifacts(t, client, r); err != nil || resp != (ArtifactsResponse{}) {
			t.Errorf("discard %v: Artifacts = %+v, %v; want an empty response", r.Discard, resp, err)
		}
		assertNoArchive(t, cfg, r.RunID)
	}
}

// In the runner's VM a second call, after one that archived and removed the
// directory, keeps the finished archive and says it was archived already,
// rather than answer as a run with no artifacts.
func TestVMArchiveTwiceKeepsArchive(t *testing.T) {
	cfg, _ := vmConfig(t)
	client := startFakeServer(t, cfg, newFakeCRI(false), nil)
	k := newLaptopKey(t)
	run := job.NewRunID()
	writeTestFile(t, filepath.Join(newArtifactsDir(t, cfg, run), "out.txt"), "hi\n", 0o644)
	if resp, err := requestArtifacts(t, client, ArtifactsRequest{RunID: run, Recipient: k.recipient}); err != nil || resp.Files != 1 {
		t.Fatalf("first Artifacts = %+v, %v; want one file", resp, err)
	}
	resp, err := requestArtifacts(t, client, ArtifactsRequest{RunID: run, Recipient: k.recipient})
	if err == nil || !strings.Contains(err.Error(), "artifacts already archived") {
		t.Errorf("second Artifacts = %+v, %v; want an error saying they were archived already", resp, err)
	}
	if got, want := unpackArchive(t, cfg, run, k), map[string]string{"out.txt": "hi\n"}; !maps.Equal(got, want) {
		t.Errorf("unpacked %v, want %v", got, want)
	}
}

// A link in place of the run's artifacts directory is never followed: the
// call fails and writes nothing; in the VM the link itself goes.
func TestArchiveRefusesLinkedDir(t *testing.T) {
	for _, inVM := range []bool{false, true} {
		cfg, _ := testConfig(t)
		cfg.InRunnerVM = inVM
		client := startFakeServer(t, cfg, newFakeCRI(false), nil)
		outside := t.TempDir()
		writeTestFile(t, filepath.Join(outside, "secret"), "outside", 0o644)
		run := job.NewRunID()
		root := cfg.StagingRoot
		if inVM {
			root = cfg.WorkspaceRoot
		}
		link := filepath.Join(root, run+job.ArtifactsStagingSuffix)
		if err := os.Symlink(outside, link); err != nil {
			t.Fatal(err)
		}
		resp, err := requestArtifacts(t, client, ArtifactsRequest{RunID: run, Recipient: newLaptopKey(t).recipient})
		if err == nil {
			t.Errorf("in VM %v: Artifacts = %+v; want an error", inVM, resp)
		}
		assertNoArchive(t, cfg, run)
		if _, err := os.Lstat(link); inVM != errors.Is(err, fs.ErrNotExist) {
			t.Errorf("in VM %v: link lstat err %v; want it removed only in the VM", inVM, err)
		}
		if _, err := os.Stat(filepath.Join(outside, "secret")); err != nil {
			t.Errorf("in VM %v: the link's target was touched: %v", inVM, err)
		}
	}
}
