// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package artifacts

import (
	"archive/tar"
	"bytes"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"filippo.io/age"
	"golang.org/x/crypto/ssh"
)

type testKey struct {
	recipient string // authorized_keys line
	identity  age.Identity
}

func newKey(t *testing.T) testKey {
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
	id, err := ParseIdentity(pemBytes(t, block))
	if err != nil {
		t.Fatal(err)
	}
	return testKey{recipient: string(ssh.MarshalAuthorizedKey(sshPub)), identity: id}
}

// rawArchive encrypts whatever fill writes into a tar stream, bypassing
// Writer, so tests can build archives Writer would never produce.
func rawArchive(t *testing.T, recipient string, fill func(tw *tar.Writer)) []byte {
	t.Helper()
	var buf bytes.Buffer
	w, err := NewWriter(&buf, recipient)
	if err != nil {
		t.Fatal(err)
	}
	// Replace Writer's tar layer with one the test controls, over the
	// same compression and encryption.
	tw := tar.NewWriter(w.zst)
	fill(tw)
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := w.zst.Close(); err != nil {
		t.Fatal(err)
	}
	if err := w.enc.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func archive(t *testing.T, k testKey, fill func(w *Writer)) ([]byte, Summary) {
	t.Helper()
	var buf bytes.Buffer
	w, err := NewWriter(&buf, k.recipient)
	if err != nil {
		t.Fatal(err)
	}
	fill(w)
	sum, err := w.Close()
	if err != nil {
		t.Fatal(err)
	}
	return buf.Bytes(), sum
}

func TestRoundTrip(t *testing.T) {
	k := newKey(t)
	script := "#!/bin/sh\necho hi\n"
	data, sum := archive(t, k, func(w *Writer) {
		must(t, w.Dir("a"))
		must(t, w.File("a/b.txt", 0o600, 5, strings.NewReader("hello")))
		must(t, w.File("run.sh", 0o700, int64(len(script)), strings.NewReader(script)))
	})
	want := Summary{Files: 2, PlaintextBytes: 5 + int64(len(script))}
	if sum != want {
		t.Fatalf("summary = %+v, want %+v", sum, want)
	}
	dst := filepath.Join(t.TempDir(), "out")
	got, err := Unpack(bytes.NewReader(data), k.identity, dst)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("unpack summary = %+v, want %+v", got, want)
	}
	if b := readFile(t, filepath.Join(dst, "a", "b.txt")); b != "hello" {
		t.Fatalf("b.txt = %q", b)
	}
	if b := readFile(t, filepath.Join(dst, "run.sh")); b != script {
		t.Fatalf("run.sh = %q", b)
	}
	if fi := mustStat(t, filepath.Join(dst, "run.sh")); fi.Mode().Perm()&0o100 == 0 {
		t.Fatalf("run.sh mode %v, want executable", fi.Mode())
	}
	if fi := mustStat(t, filepath.Join(dst, "a", "b.txt")); fi.Mode().Perm()&0o111 != 0 {
		t.Fatalf("b.txt mode %v, want not executable", fi.Mode())
	}
}

func TestWrongKeyCannotOpen(t *testing.T) {
	a, b := newKey(t), newKey(t)
	data, _ := archive(t, a, func(w *Writer) {
		must(t, w.File("f", 0o644, 1, strings.NewReader("x")))
	})
	parent := t.TempDir()
	dst := filepath.Join(parent, "out")
	if _, err := Unpack(bytes.NewReader(data), b.identity, dst); err == nil {
		t.Fatal("unpack with the wrong key succeeded")
	}
	assertEmpty(t, parent)
}

func TestCiphertextHoldsNoPlaintext(t *testing.T) {
	k := newKey(t)
	content := strings.Repeat("secret-content-marker-0123456789", 2)
	name := "secret-file-name-marker.txt"
	data, _ := archive(t, k, func(w *Writer) {
		must(t, w.File(name, 0o644, int64(len(content)), strings.NewReader(content)))
	})
	if bytes.Contains(data, []byte(content)) || bytes.Contains(data, []byte(name)) {
		t.Fatal("ciphertext contains plaintext")
	}
}

func TestRefusesNonEd25519Recipient(t *testing.T) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pub, err := ssh.NewPublicKey(&priv.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	_, err = NewWriter(io.Discard, string(ssh.MarshalAuthorizedKey(pub)))
	if err == nil || !strings.Contains(err.Error(), "ecdsa") {
		t.Fatalf("err = %v, want an error naming the ecdsa type", err)
	}
}

func TestWriterSkipsUnsafeNames(t *testing.T) {
	k := newKey(t)
	data, sum := archive(t, k, func(w *Writer) {
		for _, n := range []string{"../x", "/abs", "a/../../b", "."} {
			must(t, w.Dir(n))
			must(t, w.File(n, 0o644, 1, strings.NewReader("x")))
		}
	})
	if sum.Skipped != 8 || sum.Files != 0 {
		t.Fatalf("summary = %+v, want 8 skipped and no files", sum)
	}
	dst := filepath.Join(t.TempDir(), "out")
	if _, err := Unpack(bytes.NewReader(data), k.identity, dst); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(dst)
	if err != nil || len(entries) != 0 {
		t.Fatalf("dst entries = %v, err %v, want none", entries, err)
	}
}

func TestWriterStopsAtLimit(t *testing.T) {
	k := newKey(t)
	w, err := NewWriter(io.Discard, k.recipient)
	if err != nil {
		t.Fatal(err)
	}
	w.limit = 10
	err = w.File("f", 0o644, 11, strings.NewReader(strings.Repeat("x", 11)))
	if !errors.Is(err, ErrTooLarge) {
		t.Fatalf("err = %v, want ErrTooLarge", err)
	}
}

func TestWriterShortFile(t *testing.T) {
	k := newKey(t)
	w, err := NewWriter(io.Discard, k.recipient)
	if err != nil {
		t.Fatal(err)
	}
	err = w.File("f", 0o644, 10, strings.NewReader("abcd"))
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("err = %v, want io.ErrUnexpectedEOF", err)
	}
}

func TestArchiveTarFilters(t *testing.T) {
	k := newKey(t)
	var src bytes.Buffer
	tw := tar.NewWriter(&src)
	for _, h := range []tar.Header{
		{Typeflag: tar.TypeDir, Name: "./", Mode: 0o755},
		{Typeflag: tar.TypeDir, Name: "./d/", Mode: 0o755},
		{Typeflag: tar.TypeReg, Name: "./d/f", Mode: 0o644, Size: 2},
		{Typeflag: tar.TypeSymlink, Name: "./link", Linkname: "d/f"},
		{Typeflag: tar.TypeLink, Name: "./hard", Linkname: "d/f"},
		{Typeflag: tar.TypeFifo, Name: "./fifo"},
		{Typeflag: tar.TypeChar, Name: "./null", Devmajor: 1, Devminor: 3},
		{Typeflag: tar.TypeReg, Name: "../evil", Mode: 0o644, Size: 1},
	} {
		h := h
		must(t, tw.WriteHeader(&h))
		if h.Size > 0 {
			_, err := tw.Write(bytes.Repeat([]byte("z"), int(h.Size)))
			must(t, err)
		}
	}
	must(t, tw.Close())

	var buf bytes.Buffer
	w, err := NewWriter(&buf, k.recipient)
	if err != nil {
		t.Fatal(err)
	}
	must(t, ArchiveTar(&src, w))
	sum, err := w.Close()
	if err != nil {
		t.Fatal(err)
	}
	if want := (Summary{Files: 1, PlaintextBytes: 2, Skipped: 5}); sum != want {
		t.Fatalf("summary = %+v, want %+v", sum, want)
	}
	dst := filepath.Join(t.TempDir(), "out")
	if _, err := Unpack(&buf, k.identity, dst); err != nil {
		t.Fatal(err)
	}
	var names []string
	must(t, filepath.WalkDir(dst, func(p string, _ os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dst, p)
		names = append(names, rel)
		return nil
	}))
	if got := strings.Join(names, ","); got != ".,d,d/f" {
		t.Fatalf("unpacked %q, want \".,d,d/f\"", got)
	}
}

func TestParseIdentityRefusesNonEd25519(t *testing.T) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParseIdentity(pemBytes(t, block)); err == nil {
		t.Fatal("ParseIdentity accepted an ecdsa key")
	}
}

// A size near MaxInt64 must not wrap the limit check and stream the rest
// of the source into the archive.
func TestWriterRefusesOverflowingSize(t *testing.T) {
	k := newKey(t)
	w, err := NewWriter(io.Discard, k.recipient)
	if err != nil {
		t.Fatal(err)
	}
	must(t, w.File("one", 0o644, 1, strings.NewReader("x")))
	src := strings.NewReader(strings.Repeat("y", 4096))
	err = w.File("huge", 0o644, math.MaxInt64, src)
	if !errors.Is(err, ErrTooLarge) {
		t.Fatalf("err = %v, want ErrTooLarge", err)
	}
	if src.Len() != 4096 {
		t.Fatalf("%d bytes of the source were read, want none", 4096-src.Len())
	}
}
