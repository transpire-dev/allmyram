// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

// Package hostpayload packs and unpacks the host payload: containerd, runc and
// the CNI plugins, built into the Linux allmyram-warden as one zstd-compressed
// tar so the install needs no downloads and every file is checked against the
// components file the binary was built from.
package hostpayload

import (
	"archive/tar"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"

	"github.com/klauspost/compress/zstd"

	"allmyram.org/internal/components"
)

// ErrNoPayload means the binary was built without a payload archive.
var ErrNoPayload = errors.New("this build carries no host payload (build it with `just build-linux`)")

const manifestName = "MANIFEST.json"

// manifest is the archive's MANIFEST.json: which components file the archive
// was built from and the sha256 of every file.
type manifest struct {
	ComponentsID string            `json:"components_id"`
	Files        map[string]string `json:"files"`
}

func archivePath(arch string) string {
	return "hostpayload/linux-" + arch + "/payload.tar.zst"
}

func sha(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// Pack writes files (archive path to contents) and their MANIFEST.json as a
// zstd-compressed tar. The same files give the same bytes.
func Pack(w io.Writer, files map[string][]byte) error {
	m := manifest{ComponentsID: components.ID(), Files: map[string]string{}}
	names := make([]string, 0, len(files))
	for name, b := range files {
		if !fs.ValidPath(name) || name == "." {
			return fmt.Errorf("hostpayload: bad file name %q", name)
		}
		m.Files[name] = sha(b)
		names = append(names, name)
	}
	sort.Strings(names)
	mj, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	zw, err := zstd.NewWriter(w)
	if err != nil {
		return err
	}
	tw := tar.NewWriter(zw)
	put := func(name string, b []byte) error {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(b)), Typeflag: tar.TypeReg}); err != nil {
			return err
		}
		_, err := tw.Write(b)
		return err
	}
	if err := put(manifestName, mj); err != nil {
		return err
	}
	for _, name := range names {
		if err := put(name, files[name]); err != nil {
			return err
		}
	}
	if err := tw.Close(); err != nil {
		return err
	}
	return zw.Close()
}

// read decodes and fully checks the archive for arch: the components id, every
// member's name and its hash against the manifest.
func read(fsys fs.FS, arch string) (map[string][]byte, manifest, error) {
	var m manifest
	f, err := fsys.Open(archivePath(arch))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, m, ErrNoPayload
	}
	if err != nil {
		return nil, m, err
	}
	defer f.Close()
	zr, err := zstd.NewReader(f)
	if err != nil {
		return nil, m, fmt.Errorf("hostpayload: %w", err)
	}
	defer zr.Close()

	files := map[string][]byte{}
	tr := tar.NewReader(zr)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, m, fmt.Errorf("hostpayload: reading archive: %w", err)
		}
		if h.Typeflag != tar.TypeReg {
			return nil, m, fmt.Errorf("hostpayload: archive member %q is not a regular file", h.Name)
		}
		// ValidPath refuses "..", absolute and unclean names, so a member
		// cannot land outside the directory it is unpacked into.
		if !fs.ValidPath(h.Name) || h.Name == "." {
			return nil, m, fmt.Errorf("hostpayload: archive member %q escapes the payload directory", h.Name)
		}
		b, err := io.ReadAll(tr)
		if err != nil {
			return nil, m, fmt.Errorf("hostpayload: reading %s: %w", h.Name, err)
		}
		files[h.Name] = b
	}

	mj, ok := files[manifestName]
	if !ok {
		return nil, m, fmt.Errorf("hostpayload: archive has no %s", manifestName)
	}
	delete(files, manifestName)
	if err := json.Unmarshal(mj, &m); err != nil {
		return nil, m, fmt.Errorf("hostpayload: %s: %w", manifestName, err)
	}
	if want := components.ID(); m.ComponentsID != want {
		return nil, m, fmt.Errorf("hostpayload: archive was built from components %s but this binary is %s", m.ComponentsID, want)
	}
	for name, b := range files {
		want, listed := m.Files[name]
		if !listed {
			return nil, m, fmt.Errorf("hostpayload: %s is in the archive but not in %s", name, manifestName)
		}
		if sha(b) != want {
			return nil, m, fmt.Errorf("hostpayload: %s does not match %s", name, manifestName)
		}
	}
	for name := range m.Files {
		if !fs.ValidPath(name) || name == "." {
			return nil, m, fmt.Errorf("hostpayload: %s lists a bad file name %q", manifestName, name)
		}
		if _, ok := files[name]; !ok {
			return nil, m, fmt.Errorf("hostpayload: %s lists %s but the archive lacks it", manifestName, name)
		}
	}
	return files, m, nil
}

// intact reports whether dir holds every manifest file with its listed hash
// and an executable mode.
func intact(dir string, m manifest) bool {
	for name, want := range m.Files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		st, err := os.Stat(p)
		if err != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0o100 == 0 {
			return false
		}
		b, err := os.ReadFile(p)
		if err != nil || sha(b) != want {
			return false
		}
	}
	return true
}

// Unpack writes the payload for arch from fsys into dir. An existing dir whose
// files all match the manifest is left untouched. Otherwise the files are
// written to a temp sibling first and swapped in, so dir is never half-written
// and a failed run leaves any old dir as it was.
func Unpack(fsys fs.FS, arch, dir string) error {
	files, m, err := read(fsys, arch)
	if err != nil {
		return err
	}
	if _, err := os.Stat(dir); err == nil && intact(dir, m) {
		return nil
	}

	parent := filepath.Dir(dir)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp(parent, filepath.Base(dir)+".new-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp) // a no-op once tmp has been renamed in
	if err := os.Chmod(tmp, 0o755); err != nil {
		return err
	}
	for name, b := range files {
		p := filepath.Join(tmp, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(p, b, 0o755); err != nil {
			return err
		}
	}

	aside := ""
	if _, err := os.Lstat(dir); err == nil {
		aside, err = os.MkdirTemp(parent, filepath.Base(dir)+".old-")
		if err != nil {
			return err
		}
		// MkdirTemp made the name; the rename below needs it free.
		if err := os.Remove(aside); err != nil {
			return err
		}
		if err := os.Rename(dir, aside); err != nil {
			return err
		}
	}
	if err := os.Rename(tmp, dir); err != nil {
		if aside != "" {
			os.Rename(aside, dir) // put the old one back
		}
		return err
	}
	if aside != "" {
		return os.RemoveAll(aside)
	}
	return nil
}
