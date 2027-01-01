// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package artifacts

import (
	"archive/tar"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"filippo.io/age"
	"github.com/klauspost/compress/zstd"
)

// Unpack decrypts, decompresses and unpacks src into dst, which must not
// exist. It unpacks into a new sibling directory and renames it to dst
// only when everything succeeded; on any error nothing is at dst.
func Unpack(src io.Reader, identities []age.Identity, dst string) (Summary, error) {
	return unpack(src, identities, dst, MaxPlaintextBytes)
}

func unpack(src io.Reader, identities []age.Identity, dst string, limit int64) (Summary, error) {
	if _, err := os.Lstat(dst); err == nil {
		return Summary{}, fmt.Errorf("artifacts: %s already exists", dst)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return Summary{}, err
	}
	tmp, err := os.MkdirTemp(filepath.Dir(dst), "."+filepath.Base(dst)+".partial-")
	if err != nil {
		return Summary{}, err
	}
	sum, err := unpackInto(src, identities, tmp, limit)
	if err == nil {
		err = os.Chmod(tmp, 0o755)
	}
	if err == nil {
		// Checked again because unpacking took time; Rename would
		// otherwise replace an empty directory that appeared meanwhile.
		if _, serr := os.Lstat(dst); serr == nil {
			err = fmt.Errorf("artifacts: %s already exists", dst)
		}
	}
	if err == nil {
		err = os.Rename(tmp, dst)
	}
	if err != nil {
		os.RemoveAll(tmp)
		return Summary{}, err
	}
	return sum, nil
}

func unpackInto(src io.Reader, identities []age.Identity, dir string, limit int64) (Summary, error) {
	var sum Summary
	plain, err := age.Decrypt(src, identities...)
	if err != nil {
		return sum, fmt.Errorf("artifacts: decrypt: %w", err)
	}
	zr, err := zstd.NewReader(plain, zstd.WithDecoderConcurrency(1))
	if err != nil {
		return sum, fmt.Errorf("artifacts: decompress: %w", err)
	}
	defer zr.Close()
	root, err := os.OpenRoot(dir)
	if err != nil {
		return sum, err
	}
	defer root.Close()

	// Headers, directories and padding cost work but no content bytes, so
	// the decompressed stream is capped too: twice the content limit plus
	// 1 MiB, enough for any honest archive of that much content.
	tr := tar.NewReader(&cappedReader{r: zr, left: 2*limit + 1<<20})
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return sum, fmt.Errorf("artifacts: read archive: %w", err)
		}
		name := hdr.Name
		if hdr.Typeflag == tar.TypeDir {
			name = strings.TrimSuffix(name, "/")
		}
		if !validName(name) {
			return sum, fmt.Errorf("artifacts: unsafe name %q in archive", hdr.Name)
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := root.MkdirAll(name, 0o755); err != nil {
				return sum, err
			}
		case tar.TypeReg:
			if hdr.Size < 0 || hdr.Size > limit-sum.PlaintextBytes {
				return sum, ErrTooLarge
			}
			if err := writeFile(root, name, hdr, tr); err != nil {
				return sum, err
			}
			sum.Files++
			sum.PlaintextBytes += hdr.Size
		default:
			return sum, fmt.Errorf("artifacts: refused entry %q of type %q", hdr.Name, hdr.Typeflag)
		}
	}
	// The tar end marker is not the end of the ciphertext. Reading to the
	// end makes age check its final chunk, which detects truncation.
	var extra [1]byte
	if n, err := zr.Read(extra[:]); n > 0 {
		return sum, errors.New("artifacts: data after the end of the archive")
	} else if err != io.EOF {
		return sum, fmt.Errorf("artifacts: read archive: %w", err)
	}
	return sum, nil
}

func writeFile(root *os.Root, name string, hdr *tar.Header, r io.Reader) error {
	if dir := path.Dir(name); dir != "." {
		if err := root.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	mode := entryMode(false, fs.FileMode(hdr.Mode))
	f, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, r)
	if err == nil {
		err = f.Chmod(mode)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// cappedReader fails with ErrTooLarge after left bytes.
type cappedReader struct {
	r    io.Reader
	left int64
}

func (c *cappedReader) Read(p []byte) (int, error) {
	if c.left <= 0 {
		return 0, ErrTooLarge
	}
	if int64(len(p)) > c.left {
		p = p[:c.left]
	}
	n, err := c.r.Read(p)
	c.left -= int64(n)
	return n, err
}
