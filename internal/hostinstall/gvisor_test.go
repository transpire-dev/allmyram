// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package hostinstall

import (
	"archive/tar"
	"bytes"
	"crypto/sha512"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"
)

type tarMember struct {
	name, body string
	typ        byte
	link       string // Linkname of a symlink or hardlink
}

// gvisorTarball writes a zstd tar of members to a file and returns its path
// and its pinned-style checksum.
func gvisorTarball(t *testing.T, members []tarMember) (path, checksum string) {
	t.Helper()
	var tb bytes.Buffer
	tw := tar.NewWriter(&tb)
	for _, m := range members {
		typ := m.typ
		if typ == 0 {
			typ = tar.TypeReg
		}
		h := &tar.Header{Name: m.name, Mode: 0o644, Typeflag: typ, Linkname: m.link}
		if typ == tar.TypeReg {
			h.Size = int64(len(m.body))
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if typ == tar.TypeReg {
			if _, err := tw.Write([]byte(m.body)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	var zb bytes.Buffer
	zw, err := zstd.NewWriter(&zb)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := zw.Write(tb.Bytes()); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	path = filepath.Join(t.TempDir(), "gvisor.tar.zst")
	if err := os.WriteFile(path, zb.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	sum := sha512.Sum512(zb.Bytes())
	return path, "sha512:" + hex.EncodeToString(sum[:])
}

var goodGVisor = []tarMember{
	{name: "runsc", body: "runsc"},
	{name: "containerd-shim-runsc-v1", body: "shim"},
	{name: "gvisor-bin/", typ: tar.TypeDir},
	{name: "gvisor-bin/x", body: "sidecar"},
	{name: "README.txt", body: "not wanted"},
}

func TestUnpackGVisorChecksCopy(t *testing.T) {
	tarball, _ := gvisorTarball(t, goodGVisor)
	binDir := t.TempDir()
	wrong := "sha512:" + strings.Repeat("0", 128)
	err := unpackGVisor(tarball, wrong, binDir)
	if err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Fatalf("err = %v, want a checksum mismatch", err)
	}
	entries, _ := os.ReadDir(binDir)
	if len(entries) != 0 {
		t.Fatalf("binDir holds %d entries after a refused tarball, want none", len(entries))
	}
}

func TestUnpackGVisorLayout(t *testing.T) {
	tarball, sum := gvisorTarball(t, goodGVisor)
	binDir := t.TempDir()
	if err := unpackGVisor(tarball, sum, binDir); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"runsc", "containerd-shim-runsc-v1", "gvisor-bin/x"} {
		st, err := os.Stat(filepath.Join(binDir, name))
		if err != nil {
			t.Fatal(err)
		}
		if st.Mode().Perm() != 0o755 {
			t.Errorf("%s mode = %v, want 0755", name, st.Mode().Perm())
		}
	}
	got, _ := os.ReadFile(filepath.Join(binDir, "gvisor-bin/x"))
	if string(got) != "sidecar" {
		t.Errorf("gvisor-bin/x = %q", got)
	}
	entries, _ := os.ReadDir(binDir)
	if len(entries) != 3 { // runsc, shim, gvisor-bin: no README, no temp dir
		t.Errorf("binDir has %d entries, want 3", len(entries))
	}
}

func TestUnpackGVisorAcceptsDotSlashNames(t *testing.T) {
	tarball, sum := gvisorTarball(t, []tarMember{
		{name: "./runsc", body: "runsc"},
		{name: "./containerd-shim-runsc-v1", body: "shim"},
		{name: "./gvisor-bin/x", body: "sidecar"},
	})
	binDir := t.TempDir()
	if err := unpackGVisor(tarball, sum, binDir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(binDir, "gvisor-bin/x")); err != nil {
		t.Fatal(err)
	}
}

func TestUnpackGVisorRefusesIncomplete(t *testing.T) {
	for name, members := range map[string][]tarMember{
		"missing runsc":   {{name: "containerd-shim-runsc-v1", body: "x"}},
		"missing sidecar": {{name: "runsc", body: "x"}, {name: "containerd-shim-runsc-v1", body: "x"}},
	} {
		t.Run(name, func(t *testing.T) {
			tarball, sum := gvisorTarball(t, members)
			parent := t.TempDir()
			binDir := filepath.Join(parent, "bin")
			if err := os.Mkdir(binDir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := unpackGVisor(tarball, sum, binDir); err == nil {
				t.Fatal("unpackGVisor accepted it")
			}
			entries, _ := os.ReadDir(binDir)
			if len(entries) != 0 {
				t.Errorf("binDir holds %d entries after a refusal", len(entries))
			}
		})
	}
}

// TestUnpackGVisorRefusesEscapes adds one hostile member to an otherwise
// complete tarball, so only that member can cause the refusal, and checks
// the reason named and that nothing was installed.
func TestUnpackGVisorRefusesEscapes(t *testing.T) {
	for _, tc := range []struct {
		name   string
		member tarMember
		want   string
	}{
		{"dotdot", tarMember{name: "gvisor-bin/../../evil", body: "x"}, "escapes"},
		{"absolute", tarMember{name: "/etc/evil", body: "x"}, "escapes"},
		{"symlink", tarMember{name: "gvisor-bin/s", typ: tar.TypeSymlink, link: "/etc"}, "not a file or directory"},
		{"hardlink", tarMember{name: "gvisor-bin/h", typ: tar.TypeLink, link: "runsc"}, "not a file or directory"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			members := append(append([]tarMember{}, goodGVisor...), tc.member)
			tarball, sum := gvisorTarball(t, members)
			parent := t.TempDir()
			binDir := filepath.Join(parent, "bin")
			if err := os.Mkdir(binDir, 0o755); err != nil {
				t.Fatal(err)
			}
			err := unpackGVisor(tarball, sum, binDir)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want one containing %q", err, tc.want)
			}
			if entries, _ := os.ReadDir(binDir); len(entries) != 0 {
				t.Errorf("binDir holds %d entries after a refusal", len(entries))
			}
			if entries, _ := os.ReadDir(parent); len(entries) != 1 {
				t.Errorf("parent holds %d entries, want only bin", len(entries))
			}
		})
	}
}

func TestHaveGVisorNeedsRunsc(t *testing.T) {
	dir := t.TempDir()
	if haveGVisor(dir) {
		t.Fatal("empty dir has gVisor")
	}
	tarball, sum := gvisorTarball(t, goodGVisor)
	if err := unpackGVisor(tarball, sum, dir); err != nil {
		t.Fatal(err)
	}
	if !haveGVisor(dir) {
		t.Fatal("unpacked dir lacks gVisor")
	}
	if err := os.Remove(filepath.Join(dir, "runsc")); err != nil {
		t.Fatal(err)
	}
	if haveGVisor(dir) {
		t.Fatal("a dir without runsc has gVisor")
	}
}
