// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package hostinstall

import (
	"archive/tar"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/klauspost/compress/zstd"
)

// maxGVisorFile bounds one unpacked member, so a hostile tarball cannot fill
// the disk. gVisor's largest file is runsc, about 100 MB.
const maxGVisorFile = 512 << 20

// These are the top-level names of gVisor's release tarball that install
// keeps: runsc finds its sidecar binaries in gvisor-bin/ next to itself.
const (
	gvisorRunsc   = "runsc"
	gvisorShim    = "containerd-shim-runsc-v1"
	gvisorSidecar = "gvisor-bin"
)

// checksumMatches hashes the file at p with want's algorithm ("sha256:<hex>" or
// "sha512:<hex>") and reports whether it matches.
func checksumMatches(p, want string) error {
	algo, digest, ok := strings.Cut(want, ":")
	var h hash.Hash
	switch {
	case !ok:
		return fmt.Errorf("checksum %q is not <algorithm>:<hex>", want)
	case algo == "sha256":
		h = sha256.New()
	case algo == "sha512":
		h = sha512.New()
	default:
		return fmt.Errorf("checksum algorithm %q is not sha256 or sha512", algo)
	}
	f, err := os.Open(p)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != digest {
		return fmt.Errorf("%s: checksum is %s:%s, the pin says %s", p, algo, got, want)
	}
	return nil
}

// unpackGVisor checks tarball against wantChecksum, then unpacks runsc,
// containerd-shim-runsc-v1 and gvisor-bin/ from it into binDir, every file
// 0755. Every member name is checked first, and links are refused, so nothing
// can land outside binDir. The files are written to a temp directory in
// binDir and renamed in only when the whole tarball was good.
func unpackGVisor(tarball, wantChecksum, binDir string) error {
	if err := checksumMatches(tarball, wantChecksum); err != nil {
		return fmt.Errorf("gvisor checksum: %w", err)
	}
	f, err := os.Open(tarball)
	if err != nil {
		return err
	}
	defer f.Close()
	zr, err := zstd.NewReader(f)
	if err != nil {
		return fmt.Errorf("gvisor: %w", err)
	}
	defer zr.Close()

	tmp, err := os.MkdirTemp(binDir, ".gvisor-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)

	tr := tar.NewReader(zr)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("gvisor: reading tarball: %w", err)
		}
		name := path.Clean(h.Name)
		if path.IsAbs(name) || name == ".." || strings.HasPrefix(name, "../") {
			return fmt.Errorf("gvisor: tarball member %q escapes the unpack directory", h.Name)
		}
		top, _, _ := strings.Cut(name, "/")
		if top != gvisorRunsc && top != gvisorShim && top != gvisorSidecar {
			continue
		}
		dst := filepath.Join(tmp, filepath.FromSlash(name))
		switch h.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(dst, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
				return err
			}
			if err := writeLimited(dst, tr); err != nil {
				return fmt.Errorf("gvisor: %s: %w", h.Name, err)
			}
		default:
			return fmt.Errorf("gvisor: tarball member %q is not a file or directory", h.Name)
		}
	}
	for _, name := range []string{gvisorRunsc, gvisorShim} {
		if st, err := os.Stat(filepath.Join(tmp, name)); err != nil || !st.Mode().IsRegular() {
			return fmt.Errorf("gvisor: tarball has no %s", name)
		}
	}
	if st, err := os.Stat(filepath.Join(tmp, gvisorSidecar)); err != nil || !st.IsDir() {
		return fmt.Errorf("gvisor: tarball has no %s/", gvisorSidecar)
	}

	if err := os.RemoveAll(filepath.Join(binDir, gvisorSidecar)); err != nil {
		return err
	}
	for _, name := range []string{gvisorSidecar, gvisorRunsc, gvisorShim} {
		if err := os.Rename(filepath.Join(tmp, name), filepath.Join(binDir, name)); err != nil {
			return err
		}
	}
	return nil
}

// writeLimited writes r to a new 0755 file at dst, failing if r is over
// maxGVisorFile.
func writeLimited(dst string, r io.Reader) error {
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o755)
	if err != nil {
		return err
	}
	n, err := io.Copy(out, io.LimitReader(r, maxGVisorFile+1))
	if err == nil && n > maxGVisorFile {
		err = errors.New("file is over the size limit")
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Chmod(dst, 0o755) // the umask may have cut the mode
}

// haveGVisor reports whether binDir holds all of an unpacked gVisor.
func haveGVisor(binDir string) bool {
	for _, name := range []string{gvisorRunsc, gvisorShim} {
		if st, err := os.Stat(filepath.Join(binDir, name)); err != nil || !st.Mode().IsRegular() {
			return false
		}
	}
	st, err := os.Stat(filepath.Join(binDir, gvisorSidecar))
	return err == nil && st.IsDir()
}
