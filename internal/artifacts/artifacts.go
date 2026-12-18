// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

// Package artifacts archives a job's files (tar, then zstd, then age to the
// submitting laptop's ssh-ed25519 client key) and unpacks such an archive
// safely on the laptop. It does no cryptography of its own.
package artifacts

import (
	"archive/tar"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"strings"

	"filippo.io/age"
	"filippo.io/age/agessh"
	"github.com/klauspost/compress/zstd"
	"golang.org/x/crypto/ssh"
)

// MaxPlaintextBytes is the most regular-file content one run may keep.
const MaxPlaintextBytes int64 = 1 << 30

// NotKeptTooLarge is what a run records when its artifacts passed the limit.
const NotKeptTooLarge = "artifacts over 1 GiB, not kept"

// NotKeptJobNotStopped is what a native run records when its job's
// processes could not be stopped before archiving: an archive of files
// still being written is not taken.
const NotKeptJobNotStopped = "the job could not be stopped, so its artifacts were not archived"

// ErrTooLarge means the run's content passed MaxPlaintextBytes.
var ErrTooLarge = errors.New("artifacts: over 1 GiB")

// Summary describes what was archived or unpacked.
type Summary struct {
	Files          int   // regular files archived (or unpacked)
	PlaintextBytes int64 // their content, summed
	Skipped        int   // entries left out: links, special files, unsafe names, ones that changed or vanished
}

// validName reports whether name is relative, slash-separated, already
// clean, not ".", and free of ".." elements.
func validName(name string) bool {
	if name == "" || name == "." || strings.ContainsRune(name, 0) {
		return false
	}
	if path.IsAbs(name) || path.Clean(name) != name {
		return false
	}
	for _, elem := range strings.Split(name, "/") {
		if elem == ".." {
			return false
		}
	}
	return true
}

// entryMode is 0o755 for directories and files with any execute bit,
// 0o644 otherwise.
func entryMode(isDir bool, mode fs.FileMode) fs.FileMode {
	if isDir || mode&0o111 != 0 {
		return 0o755
	}
	return 0o644
}

// Writer archives entries into an age-encrypted, zstd-compressed tar.
type Writer struct {
	enc     io.WriteCloser
	zst     *zstd.Encoder
	tw      *tar.Writer
	limit   int64
	summary Summary
}

// NewWriter archives into dst, encrypted to recipient, one authorized_keys
// line of type ssh-ed25519; any other key type is an error.
func NewWriter(dst io.Writer, recipient string) (*Writer, error) {
	pub, _, _, _, err := ssh.ParseAuthorizedKey([]byte(recipient))
	if err != nil {
		return nil, fmt.Errorf("artifacts: parse recipient: %w", err)
	}
	if pub.Type() != ssh.KeyAlgoED25519 {
		return nil, fmt.Errorf("artifacts: recipient key type %s, want %s", pub.Type(), ssh.KeyAlgoED25519)
	}
	rcpt, err := agessh.NewEd25519Recipient(pub)
	if err != nil {
		return nil, fmt.Errorf("artifacts: recipient: %w", err)
	}
	enc, err := age.Encrypt(dst, rcpt)
	if err != nil {
		return nil, fmt.Errorf("artifacts: encrypt: %w", err)
	}
	zst, err := zstd.NewWriter(enc)
	if err != nil {
		return nil, fmt.Errorf("artifacts: compress: %w", err)
	}
	return &Writer{enc: enc, zst: zst, tw: tar.NewWriter(zst), limit: MaxPlaintextBytes}, nil
}

// Dir adds a directory. An unsafe name is Skip()ped.
func (w *Writer) Dir(name string) error {
	if !validName(name) {
		w.Skip()
		return nil
	}
	return w.tw.WriteHeader(&tar.Header{
		Typeflag: tar.TypeDir,
		Name:     name + "/",
		Mode:     int64(entryMode(true, 0)),
		Format:   tar.FormatPAX,
	})
}

// File copies exactly size bytes from r; fewer is io.ErrUnexpectedEOF.
// ErrTooLarge once the run's total would pass the limit. An unsafe name is
// Skip()ped.
func (w *Writer) File(name string, mode fs.FileMode, size int64, r io.Reader) error {
	if !validName(name) {
		w.Skip()
		return nil
	}
	if size < 0 || size > w.limit-w.summary.PlaintextBytes {
		return ErrTooLarge
	}
	err := w.tw.WriteHeader(&tar.Header{
		Typeflag: tar.TypeReg,
		Name:     name,
		Mode:     int64(entryMode(false, mode)),
		Size:     size,
		Format:   tar.FormatPAX,
	})
	if err != nil {
		return err
	}
	n, err := io.Copy(w.tw, io.LimitReader(r, size))
	if err != nil {
		return err
	}
	if n < size {
		return io.ErrUnexpectedEOF
	}
	w.summary.Files++
	w.summary.PlaintextBytes += size
	return nil
}

// Skip counts an entry the caller left out.
func (w *Writer) Skip() { w.summary.Skipped++ }

// Close finishes the archive and reports what it holds.
func (w *Writer) Close() (Summary, error) {
	terr := w.tw.Close()
	zerr := w.zst.Close()
	eerr := w.enc.Close()
	if err := errors.Join(terr, zerr, eerr); err != nil {
		return Summary{}, err
	}
	return w.summary, nil
}

// ArchiveTar re-archives a tar stream into w: directories and regular
// files kept, everything else and every unsafe name Skip()ped, the
// stream's own "." and "./" entries dropped silently.
func ArchiveTar(src io.Reader, w *Writer) error {
	tr := tar.NewReader(src)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		name := strings.TrimPrefix(hdr.Name, "./")
		name = strings.TrimSuffix(name, "/")
		if name == "" || name == "." {
			continue
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			err = w.Dir(name)
		case tar.TypeReg:
			err = w.File(name, fs.FileMode(hdr.Mode), hdr.Size, tr)
		default:
			w.Skip()
		}
		if err != nil {
			return err
		}
	}
}

// ParseIdentity reads an unencrypted OpenSSH ed25519 private key (the
// laptop's client key, laptopdir.ClientKeyFile).
func ParseIdentity(keyPEM []byte) (age.Identity, error) {
	id, err := agessh.ParseIdentity(keyPEM)
	if err != nil {
		return nil, fmt.Errorf("artifacts: parse identity: %w", err)
	}
	if _, ok := id.(*agessh.Ed25519Identity); !ok {
		return nil, errors.New("artifacts: identity is not an ssh-ed25519 key")
	}
	return id, nil
}
