// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package artifacts

import (
	"archive/tar"
	"bytes"
	"encoding/pem"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func pemBytes(t *testing.T, b *pem.Block) []byte {
	t.Helper()
	return pem.EncodeToMemory(b)
}

func readFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	must(t, err)
	return string(b)
}

func mustStat(t *testing.T, p string) os.FileInfo {
	t.Helper()
	fi, err := os.Stat(p)
	must(t, err)
	return fi
}

// assertEmpty fails if dir holds anything, including a partial directory.
func assertEmpty(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	must(t, err)
	if len(entries) != 0 {
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Fatalf("%s holds %v, want nothing", dir, names)
	}
}

func TestUnpackRefusesEscapes(t *testing.T) {
	k := newKey(t)
	cases := map[string]tar.Header{
		"dotdot":   {Typeflag: tar.TypeReg, Name: "../x", Mode: 0o644, Size: 1},
		"absolute": {Typeflag: tar.TypeReg, Name: "/x", Mode: 0o644, Size: 1},
		"symlink":  {Typeflag: tar.TypeSymlink, Name: "l", Linkname: "/etc"},
		"hardlink": {Typeflag: tar.TypeLink, Name: "h", Linkname: "f"},
		"fifo":     {Typeflag: tar.TypeFifo, Name: "p"},
	}
	for name, h := range cases {
		t.Run(name, func(t *testing.T) {
			h := h
			data := rawArchive(t, k.recipient, func(tw *tar.Writer) {
				must(t, tw.WriteHeader(&h))
				if h.Size > 0 {
					_, err := tw.Write([]byte("x"))
					must(t, err)
				}
			})
			parent := t.TempDir()
			dst := filepath.Join(parent, "out")
			if _, err := Unpack(bytes.NewReader(data), k.identity, dst); err == nil {
				t.Fatal("unpack accepted the entry")
			}
			assertEmpty(t, parent)
		})
	}
}

func TestUnpackStopsAtLimit(t *testing.T) {
	k := newKey(t)
	data, _ := archive(t, k, func(w *Writer) {
		must(t, w.File("f", 0o644, 11, strings.NewReader(strings.Repeat("x", 11))))
	})
	parent := t.TempDir()
	dst := filepath.Join(parent, "out")
	_, err := unpack(bytes.NewReader(data), k.identity, dst, 10)
	if !errors.Is(err, ErrTooLarge) {
		t.Fatalf("err = %v, want ErrTooLarge", err)
	}
	assertEmpty(t, parent)
}

func TestUnpackLeavesNothingOnError(t *testing.T) {
	k := newKey(t)
	data, _ := archive(t, k, func(w *Writer) {
		must(t, w.Dir("d"))
		must(t, w.File("d/f", 0o644, 5, strings.NewReader("hello")))
	})
	parent := t.TempDir()
	dst := filepath.Join(parent, "out")
	if _, err := Unpack(bytes.NewReader(data[:len(data)-1]), k.identity, dst); err == nil {
		t.Fatal("unpack of a truncated archive succeeded")
	}
	assertEmpty(t, parent)
}

func TestUnpackRefusesExistingDst(t *testing.T) {
	k := newKey(t)
	data, _ := archive(t, k, func(w *Writer) {
		must(t, w.File("f", 0o644, 1, strings.NewReader("x")))
	})
	dst := filepath.Join(t.TempDir(), "out")
	must(t, os.Mkdir(dst, 0o755))
	must(t, os.WriteFile(filepath.Join(dst, "keep"), []byte("mine"), 0o644))
	_, err := Unpack(bytes.NewReader(data), k.identity, dst)
	if err == nil || !strings.Contains(err.Error(), dst) {
		t.Fatalf("err = %v, want one naming %s", err, dst)
	}
	if got := readFile(t, filepath.Join(dst, "keep")); got != "mine" {
		t.Fatalf("existing file changed to %q", got)
	}
	assertEmpty2(t, dst, "keep")
}

// assertEmpty2 fails unless dir holds exactly the one named entry.
func assertEmpty2(t *testing.T, dir, only string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	must(t, err)
	if len(entries) != 1 || entries[0].Name() != only {
		t.Fatalf("%s holds %v, want only %s", dir, entries, only)
	}
}

// Repeated directory headers carry no file content but cost CPU and
// compress to almost nothing; the decompressed stream is bounded too.
func TestUnpackBoundsHeaderOnlyArchives(t *testing.T) {
	k := newKey(t)
	data := rawArchive(t, k.recipient, func(tw *tar.Writer) {
		for i := 0; i < 20000; i++ {
			must(t, tw.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: "a/", Mode: 0o755}))
		}
	})
	parent := t.TempDir()
	dst := filepath.Join(parent, "out")
	_, err := unpack(bytes.NewReader(data), k.identity, dst, 10)
	if !errors.Is(err, ErrTooLarge) {
		t.Fatalf("err = %v, want ErrTooLarge", err)
	}
	assertEmpty(t, parent)
}
