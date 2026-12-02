// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package hostpayload

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/klauspost/compress/zstd"

	"allmyram.org/internal/components"
)

const archiveName = "hostpayload/linux-amd64/payload.tar.zst"

var testFiles = map[string]string{
	"containerd":              "containerd binary",
	"containerd-shim-runc-v2": "shim binary",
	"runc":                    "runc binary",
	"cni/bridge":              "bridge plugin",
	"cni/host-local":          "host-local plugin",
	"cni/loopback":            "loopback plugin",
}

func sum(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

// rawArchive builds a payload archive member by member, so a test can make
// archives Pack would refuse to write. order keeps member order stable.
type member struct{ name, body string }

func rawArchive(t *testing.T, manifest map[string]any, members []member) []byte {
	t.Helper()
	var tarBuf bytes.Buffer
	tw := tar.NewWriter(&tarBuf)
	mj, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	all := append([]member{{"MANIFEST.json", string(mj)}}, members...)
	for _, m := range all {
		if err := tw.WriteHeader(&tar.Header{Name: m.name, Mode: 0o755, Size: int64(len(m.body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(m.body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	zw, err := zstd.NewWriter(&out)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := zw.Write(tarBuf.Bytes()); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func goodMembers() ([]member, map[string]string) {
	var ms []member
	files := map[string]string{}
	for name, body := range testFiles {
		ms = append(ms, member{name, body})
		files[name] = sum(body)
	}
	return ms, files
}

func fsWith(archive []byte) fs.FS {
	return fstest.MapFS{
		"hostpayload/linux-amd64/README": {Data: []byte("readme")},
		archiveName:                      {Data: archive},
	}
}

func goodFS(t *testing.T) fs.FS {
	ms, files := goodMembers()
	return fsWith(rawArchive(t, map[string]any{"components_id": components.ID(), "files": files}, ms))
}

func TestUnpackWritesEveryFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "payload")
	if err := Unpack(goodFS(t), "amd64", dir); err != nil {
		t.Fatal(err)
	}
	for name, body := range testFiles {
		p := filepath.Join(dir, name)
		got, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != body {
			t.Errorf("%s = %q, want %q", name, got, body)
		}
		st, _ := os.Stat(p)
		if st.Mode().Perm() != 0o755 {
			t.Errorf("%s mode = %v, want 0755", name, st.Mode().Perm())
		}
	}
}

func TestUnpackRefusesOtherComponents(t *testing.T) {
	ms, files := goodMembers()
	fsys := fsWith(rawArchive(t, map[string]any{"components_id": "000000000000", "files": files}, ms))
	dir := filepath.Join(t.TempDir(), "payload")
	err := Unpack(fsys, "amd64", dir)
	if err == nil {
		t.Fatal("Unpack accepted an archive built from other components")
	}
	for _, want := range []string{"000000000000", components.ID()} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not name %s", err, want)
		}
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("dir exists after a refused Unpack: %v", err)
	}
}

func TestUnpackRefusesTamperedFile(t *testing.T) {
	ms, files := goodMembers()
	for i := range ms {
		if ms[i].name == "runc" {
			ms[i].body = "not the real runc"
		}
	}
	fsys := fsWith(rawArchive(t, map[string]any{"components_id": components.ID(), "files": files}, ms))
	parent := t.TempDir()
	dir := filepath.Join(parent, "payload")
	err := Unpack(fsys, "amd64", dir)
	if err == nil || !strings.Contains(err.Error(), "runc") {
		t.Fatalf("err = %v, want one naming runc", err)
	}
	entries, _ := os.ReadDir(parent)
	if len(entries) != 0 {
		t.Errorf("refused Unpack left %d entries behind", len(entries))
	}
}

func TestUnpackRefusesPathEscape(t *testing.T) {
	for _, name := range []string{"../x", "/etc/x", "cni/../../x"} {
		_, files := goodMembers()
		files[name] = sum("evil")
		ms, _ := goodMembers()
		ms = append(ms, member{name, "evil"})
		fsys := fsWith(rawArchive(t, map[string]any{"components_id": components.ID(), "files": files}, ms))
		parent := t.TempDir()
		if err := Unpack(fsys, "amd64", filepath.Join(parent, "payload")); err == nil {
			t.Errorf("%q: Unpack accepted it", name)
		}
		if _, err := os.Stat(filepath.Join(parent, "x")); err == nil {
			t.Errorf("%q: wrote outside dir", name)
		}
	}
}

func TestUnpackWithoutPayload(t *testing.T) {
	fsys := fstest.MapFS{"hostpayload/linux-amd64/README": {Data: []byte("readme")}}
	err := Unpack(fsys, "amd64", filepath.Join(t.TempDir(), "payload"))
	if !errors.Is(err, ErrNoPayload) {
		t.Fatalf("err = %v, want ErrNoPayload", err)
	}
}

func mtimes(t *testing.T, dir string) map[string]time.Time {
	t.Helper()
	m := map[string]time.Time{}
	for name := range testFiles {
		st, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		m[name] = st.ModTime()
	}
	return m
}

func TestUnpackReusesIntactDir(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "payload")
	fsys := goodFS(t)
	if err := Unpack(fsys, "amd64", dir); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour)
	for name := range testFiles {
		if err := os.Chtimes(filepath.Join(dir, name), old, old); err != nil {
			t.Fatal(err)
		}
	}
	before := mtimes(t, dir)
	if err := Unpack(fsys, "amd64", dir); err != nil {
		t.Fatal(err)
	}
	for name, mt := range mtimes(t, dir) {
		if !mt.Equal(before[name]) {
			t.Errorf("%s was rewritten", name)
		}
	}
}

func TestUnpackRepairsDamagedDir(t *testing.T) {
	parent := t.TempDir()
	dir := filepath.Join(parent, "payload")
	fsys := goodFS(t)
	if err := Unpack(fsys, "amd64", dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "cni/bridge")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "containerd"), []byte("corrupt"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := Unpack(fsys, "amd64", dir); err != nil {
		t.Fatal(err)
	}
	for name, body := range testFiles {
		got, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil || string(got) != body {
			t.Errorf("%s = %q, %v; want %q", name, got, err, body)
		}
	}
	entries, _ := os.ReadDir(parent)
	if len(entries) != 1 || entries[0].Name() != "payload" {
		t.Errorf("parent holds %v, want only payload", entries)
	}
}

func TestPackRoundTrips(t *testing.T) {
	files := map[string][]byte{}
	for name, body := range testFiles {
		files[name] = []byte(body)
	}
	var buf bytes.Buffer
	if err := Pack(&buf, files); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "payload")
	if err := Unpack(fsWith(buf.Bytes()), "amd64", dir); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(dir, "cni/loopback"))
	if err != nil || string(got) != "loopback plugin" {
		t.Errorf("cni/loopback = %q, %v", got, err)
	}
	var again bytes.Buffer
	if err := Pack(&again, files); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(buf.Bytes(), again.Bytes()) {
		t.Error("Pack is not deterministic")
	}
}
